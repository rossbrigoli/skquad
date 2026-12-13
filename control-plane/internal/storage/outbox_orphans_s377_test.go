package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-377: Agent CRs were left orphaned (no CP row, finalizer, no deletion)
// on the lab. These tests pin the three outbox fixes in the Postgres store.

func outboxEvents(t *testing.T, store *PostgresStore, aggregateType, aggregateID string) []*domain.KubernetesOutboxEvent {
	t.Helper()
	rows, err := store.pool.Query(context.Background(), `
		SELECT id::text, operation, status, coalesce(last_error, '')
		FROM kubernetes_outbox
		WHERE aggregate_type = $1 AND aggregate_id = $2
		ORDER BY created_at, id
	`, aggregateType, aggregateID)
	if err != nil {
		t.Fatalf("list outbox: %v", err)
	}
	defer rows.Close()
	var out []*domain.KubernetesOutboxEvent
	for rows.Next() {
		e := &domain.KubernetesOutboxEvent{}
		var status string
		if err := rows.Scan(&e.ID, &e.Operation, &status, &e.LastError); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		e.Status = domain.KubernetesOutboxStatus(status)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// A stale upsert enqueued after a delete (e.g. the idle-setting fan-out
// read the agent before DeleteAgent committed) must never supersede the
// delete: that left the CR in place forever.
func TestPostgresOutboxUpsertNeverSupersedesDelete(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	stale, err := store.GetAgent(ctx, f.agent.ID)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if err := store.DeleteAgent(ctx, f.agent.ID); err != nil {
		t.Fatalf("delete agent: %v", err)
	}
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := store.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, stale); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("enqueue stale upsert: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var deletes, liveDeletes int
	for _, e := range outboxEvents(t, store, domain.KubernetesAggregateAgent, f.agent.ID) {
		if e.Operation != domain.KubernetesOpDeleteAgent {
			continue
		}
		deletes++
		if e.Status == domain.KubernetesOutboxPending {
			liveDeletes++
		}
	}
	if deletes != 1 || liveDeletes != 1 {
		t.Fatalf("delete_agent events = %d (pending %d), want 1 pending: an upsert must not coalesce a delete", deletes, liveDeletes)
	}
}

// An event coalesced while in flight is 'applied'. If its apply then
// fails, marking it failed must not revive it (it would re-apply a stale
// payload after the newer event, possibly after a delete).
func TestPostgresMarkFailedDoesNotReviveCoalescedEvent(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	if _, err := store.pool.Exec(ctx, `
		UPDATE kubernetes_outbox SET status = 'applied'
		WHERE status IN ('pending','failed') AND aggregate_id <> $1
	`, f.agent.ID); err != nil {
		t.Fatalf("park other events: %v", err)
	}
	var inflight string
	if err := store.pool.QueryRow(ctx, `
		SELECT id::text FROM kubernetes_outbox
		WHERE aggregate_type = $1 AND aggregate_id = $2 AND status IN ('pending','failed')
	`, domain.KubernetesAggregateAgent, f.agent.ID).Scan(&inflight); err != nil {
		t.Fatalf("find pending agent event: %v", err)
	}
	// Simulate the lease, then a newer event coalescing the in-flight one.
	if _, err := store.pool.Exec(ctx, `UPDATE kubernetes_outbox SET locked_until = now() + interval '2 minutes' WHERE id = $1`, inflight); err != nil {
		t.Fatalf("lease: %v", err)
	}
	if err := store.SetAgentStatus(ctx, f.agent.ID, domain.AgentBusy); err != nil {
		t.Fatalf("set status: %v", err)
	}
	if err := store.MarkKubernetesOutboxFailed(ctx, inflight, "apply failed", time.Second); err != nil {
		t.Fatalf("mark failed on a coalesced event: %v", err)
	}
	var status string
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kubernetes_outbox WHERE id = $1`, inflight).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != string(domain.KubernetesOutboxApplied) {
		t.Fatalf("coalesced in-flight event status = %q after MarkFailed, want applied (not revived)", status)
	}

	err := store.MarkKubernetesOutboxFailed(ctx, "00000000-0000-0000-0000-0000000005e7", "x", time.Second)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("MarkFailed on an unknown id = %v, want ErrNotFound", err)
	}
}

// The review's C1 race: a delete coalesces an in-flight upsert; the
// worker's write lands after the delete ran and its corrective delete
// fails. MarkFailed must revive the upsert (its aggregate was deleted) so
// the retry applies the delete. Otherwise the CR stays orphaned.
func TestPostgresMarkFailedRevivesEventCoalescedByDelete(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	var inflight string
	if err := store.pool.QueryRow(ctx, `
		SELECT id::text FROM kubernetes_outbox
		WHERE aggregate_type = $1 AND aggregate_id = $2 AND status IN ('pending','failed')
	`, domain.KubernetesAggregateAgent, f.agent.ID).Scan(&inflight); err != nil {
		t.Fatalf("find pending agent event: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE kubernetes_outbox SET locked_until = now() + interval '2 minutes' WHERE id = $1`, inflight); err != nil {
		t.Fatalf("lease: %v", err)
	}
	if err := store.DeleteAgent(ctx, f.agent.ID); err != nil {
		t.Fatalf("delete agent: %v", err)
	}
	var status string
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kubernetes_outbox WHERE id = $1`, inflight).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != string(domain.KubernetesOutboxApplied) {
		t.Fatalf("precondition: in-flight upsert status = %q, want applied (coalesced by the delete)", status)
	}
	if err := store.MarkKubernetesOutboxFailed(ctx, inflight, "corrective delete failed", time.Second); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT status FROM kubernetes_outbox WHERE id = $1`, inflight).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != string(domain.KubernetesOutboxFailed) {
		t.Fatalf("upsert coalesced by a delete: status = %q after MarkFailed, want failed (revived for retry)", status)
	}
}

// An agent INSERT that is in flight while DeleteSquad runs must not be
// cascade-deleted without a delete_agent event (it would leave its
// committed upsert_agent to create an orphaned CR). DeleteSquad locks the
// squad row first, so it waits for the INSERT and then lists the agent.
func TestPostgresDeleteSquadWaitsForInFlightAgentInsert(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lateID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO agents (squad_id, name) VALUES ($1, $2) RETURNING id::text
	`, f.squad.ID, "late-"+f.agent.ID[:8]).Scan(&lateID); err != nil {
		t.Fatalf("insert late agent: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.pool.Exec(context.Background(), `DELETE FROM kubernetes_outbox WHERE aggregate_id = $1`, lateID)
	})

	done := make(chan error, 1)
	go func() { done <- store.DeleteSquad(ctx, f.squad.ID) }()

	// Wait until DeleteSquad is blocked on a lock: with FOR UPDATE that is
	// the squad row, before it lists agents. Without the lock it would
	// list the agents (missing lateID) and only block at DELETE FROM squads,
	// so the test fails below either way; waiting for the lock wait just
	// makes sure the INSERT commits while DeleteSquad is in progress.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := store.pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query ILIKE '%FROM squads%'
		`).Scan(&waiting); err != nil {
			t.Fatalf("poll pg_stat_activity: %v", err)
		}
		if waiting > 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("DeleteSquad returned while an agent insert was in flight: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("DeleteSquad never blocked on a lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit late agent: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DeleteSquad: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DeleteSquad did not finish after the insert committed")
	}

	var found bool
	for _, e := range outboxEvents(t, store, domain.KubernetesAggregateAgent, lateID) {
		if e.Operation == domain.KubernetesOpDeleteAgent {
			found = true
		}
	}
	if !found {
		t.Fatalf("no delete_agent event for agent %s inserted during DeleteSquad: its CR would be orphaned", lateID)
	}
}
