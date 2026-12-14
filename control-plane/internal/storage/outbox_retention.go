package storage

// S-432: bounded kubernetes_outbox.
//
// Every agent heartbeat (every 40 s per running agent) used to enqueue a
// full upsert_agent event, even when nothing changed, and nothing ever
// deleted applied events: the test cluster reached 4.4M rows / 14 GB.
// Two changes keep the table small:
//
//  1. SetAgentStatus enqueues when the status changes, and otherwise at
//     most once per AgentStatusReassertInterval. The periodic re-assert
//     keeps what the per-heartbeat upsert gave for free: a running agent
//     picks up worker-side spec changes (image, flavor resources) within
//     minutes. RemirrorAgent always enqueues, for callers that must
//     re-apply the CR now (the budget block/resume fan-out).
//  2. PruneKubernetesOutbox deletes applied upserts that the code no
//     longer reads. It keeps pending and failed events, every delete_*
//     event (S-377: MarkKubernetesOutboxFailed revives an event when the
//     aggregate has a delete) and the newest applied upsert per aggregate
//     (LatestAppliedAgentUpsert, wake latency attribution).

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// AgentStatusReassertInterval is the most often SetAgentStatus enqueues
// an upsert_agent for an agent whose status did not change.
const AgentStatusReassertInterval = 10 * time.Minute

// PruneKubernetesOutbox deletes up to limit applied upsert events last
// updated before cutoff that are not the newest applied upsert of their
// aggregate. It returns the number of rows deleted.
func (p *PostgresStore) PruneKubernetesOutbox(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 1000
	}
	tag, err := p.pool.Exec(ctx, `
		DELETE FROM kubernetes_outbox
		WHERE id IN (
			SELECT o.id
			FROM kubernetes_outbox o
			WHERE o.status = 'applied'
			  AND o.operation IN ('upsert_agent', 'upsert_squad')
			  AND o.updated_at < $1
			  AND EXISTS (SELECT 1 FROM kubernetes_outbox n
			              WHERE n.aggregate_type = o.aggregate_type
			                AND n.aggregate_id = o.aggregate_id
			                AND n.operation = o.operation
			                AND n.status = 'applied'
			                AND n.updated_at > o.updated_at)
			LIMIT $2
		)
	`, cutoff, limit)
	if err != nil {
		return 0, mapPgErr(err)
	}
	return int(tag.RowsAffected()), nil
}

// RemirrorAgent enqueues an upsert_agent for the agent's current state,
// whatever its status. ErrNotFound when the agent does not exist.
func (p *PostgresStore) RemirrorAgent(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	agent, err := getAgentTx(ctx, tx, id)
	if err != nil {
		return mapPgErr(err)
	}
	if err := p.enqueueAgentOutboxTx(ctx, tx, domain.KubernetesOpUpsertAgent, agent); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

// agentOutboxRecentTx reports whether the agent has an outbox event
// created within the re-assert interval.
func agentOutboxRecentTx(ctx context.Context, tx pgx.Tx, agentID string) (bool, error) {
	var recent bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM kubernetes_outbox
		               WHERE aggregate_type = 'agent' AND aggregate_id = $1
		                 AND created_at > now() - $2::interval)
	`, agentID, fmt.Sprintf(secondsFormat, int(AgentStatusReassertInterval/time.Second))).Scan(&recent)
	return recent, mapPgErr(err)
}

// outboxUpsertKey groups applied upserts per aggregate and operation.
type outboxUpsertKey struct{ typ, id, op string }

func prunableAppliedUpsert(e *domain.KubernetesOutboxEvent) bool {
	return e.Status == domain.KubernetesOutboxApplied && isUpsertOp(e.Operation)
}

// newestAppliedUpsertsLocked maps each aggregate's upsert operation to the
// updated_at of its newest applied event.
func (m *MemoryStore) newestAppliedUpsertsLocked() map[outboxUpsertKey]time.Time {
	newest := map[outboxUpsertKey]time.Time{}
	for _, e := range m.k8sOutbox {
		if !prunableAppliedUpsert(e) {
			continue
		}
		k := outboxUpsertKey{e.AggregateType, e.AggregateID, e.Operation}
		if t, ok := newest[k]; !ok || e.UpdatedAt.After(t) {
			newest[k] = e.UpdatedAt
		}
	}
	return newest
}

// PruneKubernetesOutbox is the memory twin of the Postgres prune.
func (m *MemoryStore) PruneKubernetesOutbox(_ context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 1000
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	newest := m.newestAppliedUpsertsLocked()
	deleted := 0
	for id, e := range m.k8sOutbox {
		if deleted >= limit {
			break
		}
		if !prunableAppliedUpsert(e) || !e.UpdatedAt.Before(cutoff) {
			continue
		}
		if newest[outboxUpsertKey{e.AggregateType, e.AggregateID, e.Operation}].After(e.UpdatedAt) {
			delete(m.k8sOutbox, id)
			deleted++
		}
	}
	return deleted, nil
}

// RemirrorAgent is the memory twin of the Postgres re-mirror.
func (m *MemoryStore) RemirrorAgent(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, a)
	return nil
}

// agentOutboxRecentLocked is the memory twin of agentOutboxRecentTx.
func (m *MemoryStore) agentOutboxRecentLocked(agentID string, now time.Time) bool {
	for _, e := range m.k8sOutbox {
		if e.AggregateType == domain.KubernetesAggregateAgent && e.AggregateID == agentID &&
			e.CreatedAt.After(now.Add(-AgentStatusReassertInterval)) {
			return true
		}
	}
	return false
}

func isUpsertOp(op string) bool {
	return op == domain.KubernetesOpUpsertAgent || op == domain.KubernetesOpUpsertSquad
}
