package storage

import (
	"context"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-447: delete one agent memory from the Memory tab. Memory content is
// never rewritten after insert (the backfill only sets the embedding),
// so the handler reads the entry for its audit snapshot, then deletes it
// here with the audit in the same transaction.

func (p *PostgresStore) GetAgentMemory(ctx context.Context, agentID, memoryID string) (*domain.AgentMemory, error) {
	if !isCanonicalUUID(agentID) || !isCanonicalUUID(memoryID) {
		return nil, ErrNotFound
	}
	row := p.pool.QueryRow(ctx, `
		SELECT id::text, agent_id::text, coalesce(squad_id::text, ''), content,
		       raw_content, trust_level, provenance, review_status,
		       coalesce(embedding::text, ''), embedding_model,
		       coalesce(source_task_id::text, ''), metadata, created_at
		FROM agent_memory
		WHERE id = $1 AND agent_id = $2
	`, memoryID, agentID)
	return scanAgentMemory(row)
}

func (p *PostgresStore) DeleteAgentMemory(ctx context.Context, agentID, memoryID string) error {
	if !isCanonicalUUID(agentID) || !isCanonicalUUID(memoryID) {
		return ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `DELETE FROM agent_memory WHERE id = $1 AND agent_id = $2`, memoryID, agentID)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := p.writePendingAuditsTx(ctx, tx, memoryID); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}
