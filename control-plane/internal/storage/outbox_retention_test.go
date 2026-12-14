package storage

// S-432: unchanged-status heartbeats are throttled and applied outbox
// upserts are pruned, in both stores.

import (
	"context"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func memoryOutboxAgent(t *testing.T) (*MemoryStore, *domain.Agent) {
	t.Helper()
	ctx := context.Background()
	store := NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "s432@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "S432", OwnerID: user.ID, Namespace: "squad-s432"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "beater", Status: domain.AgentIdle})
	if err != nil {
		t.Fatal(err)
	}
	return store, agent
}

func memoryAgentEvents(store *MemoryStore, agentID string) int {
	store.mu.RLock()
	defer store.mu.RUnlock()
	n := 0
	for _, e := range store.k8sOutbox {
		if e.AggregateType == domain.KubernetesAggregateAgent && e.AggregateID == agentID {
			n++
		}
	}
	return n
}

func TestMemorySetAgentStatusThrottlesUnchangedStatus(t *testing.T) {
	ctx := context.Background()
	store, agent := memoryOutboxAgent(t)
	base := memoryAgentEvents(store, agent.ID)

	// A change enqueues; repeated heartbeats with the same status do not.
	for i := 0; i < 5; i++ {
		if err := store.SetAgentStatus(ctx, agent.ID, domain.AgentBusy); err != nil {
			t.Fatal(err)
		}
	}
	if got := memoryAgentEvents(store, agent.ID) - base; got != 1 {
		t.Fatalf("events after 5 busy heartbeats = %d, want 1", got)
	}
	got, err := store.GetAgent(ctx, agent.ID)
	if err != nil || got.Status != domain.AgentBusy {
		t.Fatalf("status = %v (%v), want busy", got, err)
	}

	// Once the last event is older than the re-assert interval, an
	// unchanged status enqueues again.
	store.mu.Lock()
	for _, e := range store.k8sOutbox {
		e.CreatedAt = e.CreatedAt.Add(-AgentStatusReassertInterval - time.Minute)
	}
	store.mu.Unlock()
	if err := store.SetAgentStatus(ctx, agent.ID, domain.AgentBusy); err != nil {
		t.Fatal(err)
	}
	if got := memoryAgentEvents(store, agent.ID) - base; got != 2 {
		t.Fatalf("events after the re-assert interval = %d, want 2", got)
	}

	// RemirrorAgent always enqueues.
	if err := store.RemirrorAgent(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	if got := memoryAgentEvents(store, agent.ID) - base; got != 3 {
		t.Fatalf("events after RemirrorAgent = %d, want 3", got)
	}
	if err := store.RemirrorAgent(ctx, "00000000-0000-0000-0000-000000000432"); err != ErrNotFound {
		t.Fatalf("RemirrorAgent(unknown) = %v, want ErrNotFound", err)
	}
}

func TestMemoryPruneKubernetesOutbox(t *testing.T) {
	ctx := context.Background()
	store, agent := memoryOutboxAgent(t)
	old := time.Now().UTC().Add(-48 * time.Hour)
	add := func(id, op string, status domain.KubernetesOutboxStatus, updated time.Time) {
		store.k8sOutbox[id] = &domain.KubernetesOutboxEvent{
			ID: id, AggregateType: domain.KubernetesAggregateAgent, AggregateID: agent.ID,
			Operation: op, Status: status, CreatedAt: updated, UpdatedAt: updated,
		}
	}
	store.mu.Lock()
	for id := range store.k8sOutbox {
		delete(store.k8sOutbox, id)
	}
	add("old-1", domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxApplied, old)
	add("old-2", domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxApplied, old.Add(time.Minute))
	add("newest", domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxApplied, old.Add(2*time.Minute))
	add("failed", domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxFailed, old)
	add("pending", domain.KubernetesOpUpsertAgent, domain.KubernetesOutboxPending, old)
	add("delete", domain.KubernetesOpDeleteAgent, domain.KubernetesOutboxApplied, old)
	store.mu.Unlock()

	n, err := store.PruneKubernetesOutbox(ctx, time.Now().UTC().Add(-24*time.Hour), 1)
	if err != nil || n != 1 {
		t.Fatalf("first batch = %d (%v), want 1", n, err)
	}
	n, err = store.PruneKubernetesOutbox(ctx, time.Now().UTC().Add(-24*time.Hour), 10)
	if err != nil || n != 1 {
		t.Fatalf("second batch = %d (%v), want 1", n, err)
	}
	for _, id := range []string{"newest", "failed", "pending", "delete"} {
		if _, ok := store.k8sOutbox[id]; !ok {
			t.Fatalf("event %q was pruned, want kept", id)
		}
	}
	if len(store.k8sOutbox) != 4 {
		t.Fatalf("events left = %d, want 4", len(store.k8sOutbox))
	}
	latest, err := store.LatestAppliedAgentUpsert(ctx, agent.ID)
	if err != nil || latest.ID != "newest" {
		t.Fatalf("LatestAppliedAgentUpsert = %v (%v), want newest", latest, err)
	}
}

func pgAgentEvents(t *testing.T, store *PostgresStore, agentID string) int {
	t.Helper()
	var n int
	if err := store.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM kubernetes_outbox WHERE aggregate_type = 'agent' AND aggregate_id = $1
	`, agentID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgresSetAgentStatusThrottlesUnchangedStatus(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()
	base := pgAgentEvents(t, store, f.agent.ID)

	for i := 0; i < 5; i++ {
		if err := store.SetAgentStatus(ctx, f.agent.ID, domain.AgentBusy); err != nil {
			t.Fatal(err)
		}
	}
	if got := pgAgentEvents(t, store, f.agent.ID) - base; got != 1 {
		t.Fatalf("events after 5 busy heartbeats = %d, want 1", got)
	}
	agent, err := store.GetAgent(ctx, f.agent.ID)
	if err != nil || agent.Status != domain.AgentBusy {
		t.Fatalf("status = %v (%v), want busy", agent, err)
	}

	if _, err := store.pool.Exec(ctx, `
		UPDATE kubernetes_outbox SET created_at = created_at - interval '11 minutes'
		WHERE aggregate_type = 'agent' AND aggregate_id = $1
	`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAgentStatus(ctx, f.agent.ID, domain.AgentBusy); err != nil {
		t.Fatal(err)
	}
	if got := pgAgentEvents(t, store, f.agent.ID) - base; got != 2 {
		t.Fatalf("events after the re-assert interval = %d, want 2", got)
	}

	if err := store.RemirrorAgent(ctx, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if got := pgAgentEvents(t, store, f.agent.ID) - base; got != 3 {
		t.Fatalf("events after RemirrorAgent = %d, want 3", got)
	}
	if err := store.RemirrorAgent(ctx, "00000000-0000-0000-0000-000000000432"); err != ErrNotFound {
		t.Fatalf("RemirrorAgent(unknown) = %v, want ErrNotFound", err)
	}
	if err := store.SetAgentStatus(ctx, "00000000-0000-0000-0000-000000000432", domain.AgentBusy); err != ErrNotFound {
		t.Fatalf("SetAgentStatus(unknown) = %v, want ErrNotFound", err)
	}
}

func TestPostgresPruneKubernetesOutbox(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	// Start from only this agent's rows, all applied and old: the
	// fixture's creation upsert plus four status changes.
	for i := 0; i < 4; i++ {
		status := domain.AgentBusy
		if i%2 == 1 {
			status = domain.AgentIdle
		}
		if err := store.SetAgentStatus(ctx, f.agent.ID, status); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.pool.Exec(ctx, `
		UPDATE kubernetes_outbox
		SET status = 'applied',
		    updated_at = created_at - interval '48 hours'
		WHERE aggregate_type = 'agent' AND aggregate_id = $1
	`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	// One failed upsert and one applied delete, both old: never pruned.
	if _, err := store.pool.Exec(ctx, `
		INSERT INTO kubernetes_outbox (aggregate_type, aggregate_id, operation, status, created_at, updated_at)
		VALUES ('agent', $1, 'upsert_agent', 'failed', now() - interval '72 hours', now() - interval '72 hours'),
		       ('agent', $1, 'delete_agent', 'applied', now() - interval '72 hours', now() - interval '72 hours')
	`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	var newestID string
	if err := store.pool.QueryRow(ctx, `
		SELECT id::text FROM kubernetes_outbox
		WHERE aggregate_type = 'agent' AND aggregate_id = $1 AND operation = 'upsert_agent' AND status = 'applied'
		ORDER BY updated_at DESC LIMIT 1
	`, f.agent.ID).Scan(&newestID); err != nil {
		t.Fatal(err)
	}
	before := pgAgentEvents(t, store, f.agent.ID)

	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	deleted := 0
	for {
		n, err := store.PruneKubernetesOutbox(ctx, cutoff, 1000)
		if err != nil {
			t.Fatal(err)
		}
		deleted += n
		if n == 0 {
			break
		}
	}
	if deleted < 4 {
		t.Fatalf("pruned %d, want at least this agent's 4 superseded upserts", deleted)
	}
	if got := pgAgentEvents(t, store, f.agent.ID); got != before-4 {
		t.Fatalf("agent events = %d, want %d (newest applied upsert, failed and delete kept)", got, before-4)
	}
	var kept struct{ newest, failed, deletes int }
	if err := store.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE id::text = $2),
		       count(*) FILTER (WHERE status = 'failed'),
		       count(*) FILTER (WHERE operation = 'delete_agent')
		FROM kubernetes_outbox WHERE aggregate_type = 'agent' AND aggregate_id = $1
	`, f.agent.ID, newestID).Scan(&kept.newest, &kept.failed, &kept.deletes); err != nil {
		t.Fatal(err)
	}
	if kept.newest != 1 || kept.failed != 1 || kept.deletes != 1 {
		t.Fatalf("kept newest/failed/delete = %d/%d/%d, want 1/1/1", kept.newest, kept.failed, kept.deletes)
	}
	latest, err := store.LatestAppliedAgentUpsert(ctx, f.agent.ID)
	if err != nil || latest.ID != newestID {
		t.Fatalf("LatestAppliedAgentUpsert = %v (%v), want %s", latest, err, newestID)
	}
}
