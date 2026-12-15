package storage

// S-461: Postgres memory compaction plans. See memory_compaction.go for
// the contract.

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const compactionPlanColumns = `id::text, agent_id::text, coalesce(squad_id::text, ''),
	coalesce(task_id::text, ''), coalesce(requested_by::text, ''), status, ops,
	tokens_before, tokens_after, failure_reason, result, created_at, updated_at,
	expires_at, applied_at`

const agentMemoryColumns = `id::text, agent_id::text, coalesce(squad_id::text, ''), content,
	raw_content, trust_level, provenance, review_status,
	coalesce(embedding::text, ''), embedding_model,
	coalesce(source_task_id::text, ''), metadata, created_at`

func scanCompactionPlan(row scanner) (*domain.MemoryCompactionPlan, error) {
	var plan domain.MemoryCompactionPlan
	var ops []byte
	var appliedAt *time.Time
	if err := row.Scan(
		&plan.ID, &plan.AgentID, &plan.SquadID, &plan.TaskID, &plan.RequestedBy,
		&plan.Status, &ops, &plan.TokensBefore, &plan.TokensAfter, &plan.FailureReason,
		&plan.Result, &plan.CreatedAt, &plan.UpdatedAt, &plan.ExpiresAt, &appliedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	if err := json.Unmarshal(ops, &plan.Ops); err != nil {
		return nil, err
	}
	if plan.Ops == nil {
		plan.Ops = []domain.MemoryCompactionOp{}
	}
	plan.AppliedAt = appliedAt
	return &plan, nil
}

func (p *PostgresStore) CreateMemoryCompactionPlan(ctx context.Context, plan *domain.MemoryCompactionPlan) (*domain.MemoryCompactionPlan, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	created, err := scanCompactionPlan(tx.QueryRow(ctx, `
		INSERT INTO memory_compaction_plans (agent_id, squad_id, requested_by, status, expires_at)
		VALUES ($1, nullif($2, '')::uuid, nullif($3, '')::uuid, 'planning', $4)
		RETURNING `+compactionPlanColumns,
		plan.AgentID, plan.SquadID, plan.RequestedBy, plan.ExpiresAt))
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, ""); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return created, nil
}

func (p *PostgresStore) SetMemoryCompactionPlanTask(ctx context.Context, planID, taskID string) error {
	if !isCanonicalUUID(planID) {
		return ErrNotFound
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE memory_compaction_plans SET task_id = $2::uuid, updated_at = now() WHERE id = $1
	`, planID, taskID)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) GetMemoryCompactionPlan(ctx context.Context, planID string) (*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(planID) {
		return nil, ErrNotFound
	}
	return scanCompactionPlan(p.pool.QueryRow(ctx,
		`SELECT `+compactionPlanColumns+` FROM memory_compaction_plans WHERE id = $1`, planID))
}

func (p *PostgresStore) GetMemoryCompactionPlanByTask(ctx context.Context, taskID string) (*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(taskID) {
		return nil, ErrNotFound
	}
	return scanCompactionPlan(p.pool.QueryRow(ctx,
		`SELECT `+compactionPlanColumns+` FROM memory_compaction_plans WHERE task_id = $1
		 ORDER BY created_at DESC LIMIT 1`, taskID))
}

func (p *PostgresStore) ListMemoryCompactionPlans(ctx context.Context, agentID string, limit int) ([]*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(agentID) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	rows, err := p.pool.Query(ctx,
		`SELECT `+compactionPlanColumns+` FROM memory_compaction_plans WHERE agent_id = $1
		 ORDER BY created_at DESC, id LIMIT $2`, agentID, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	var out []*domain.MemoryCompactionPlan
	for rows.Next() {
		plan, err := scanCompactionPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, plan)
	}
	return out, mapPgErr(rows.Err())
}

func (p *PostgresStore) EndMemoryCompactionPlan(ctx context.Context, planID string, from []string, to, reason string) (*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(planID) {
		return nil, ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	plan, err := scanCompactionPlan(tx.QueryRow(ctx, `
		UPDATE memory_compaction_plans
		SET status = $2, failure_reason = $3, updated_at = now()
		WHERE id = $1 AND status = ANY($4)
		RETURNING `+compactionPlanColumns, planID, to, reason, from))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := p.GetMemoryCompactionPlan(ctx, planID); gerr != nil {
			return nil, gerr
		}
		return nil, ErrCompactionClosed
	}
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, ""); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return plan, nil
}

func (p *PostgresStore) AppendMemoryCompactionBatch(ctx context.Context, planID, agentID string, batch MemoryCompactionBatch) (*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(planID) || !isCanonicalUUID(agentID) {
		return nil, ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	plan, err := scanCompactionPlan(tx.QueryRow(ctx,
		`SELECT `+compactionPlanColumns+` FROM memory_compaction_plans WHERE id = $1 AND agent_id = $2 FOR UPDATE`,
		planID, agentID))
	if err != nil {
		return nil, err
	}
	var storedSHA string
	err = tx.QueryRow(ctx, `SELECT payload_sha FROM memory_compaction_batches WHERE plan_id = $1 AND seq = $2`,
		planID, batch.Seq).Scan(&storedSHA)
	switch {
	case err == nil && storedSHA == batch.PayloadSHA:
		return plan, nil // replay
	case err == nil:
		return nil, ErrConflict
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, mapPgErr(err)
	}
	if plan.Status != domain.CompactionPlanning {
		return nil, ErrCompactionClosed
	}

	owned, err := p.ownedMemoryIDsTx(ctx, tx, agentID, domain.CompactionOpIDs(batch.Ops))
	if err != nil {
		return nil, err
	}
	if err := checkCompactionBatch(plan, batch, owned); err != nil {
		return nil, err
	}
	ops := append(plan.Ops, numberCompactionOps(batch.Seq, batch.Ops)...)
	opsJSON, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	status := domain.CompactionPlanning
	before, after := plan.TokensBefore, plan.TokensAfter
	if batch.Final {
		status = domain.CompactionReady
		var total, removed int
		if err := tx.QueryRow(ctx, `
			SELECT coalesce(sum(char_length(content)), 0),
			       coalesce(sum(char_length(content)) FILTER (WHERE id::text = ANY($2)), 0)
			FROM agent_memory WHERE agent_id = $1
		`, agentID, idList(domain.CompactionOpIDs(ops))).Scan(&total, &removed); err != nil {
			return nil, mapPgErr(err)
		}
		before, after = compactionTokens(total, removed, ops)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO memory_compaction_batches (plan_id, seq, payload_sha, final) VALUES ($1, $2, $3, $4)
	`, planID, batch.Seq, batch.PayloadSHA, batch.Final); err != nil {
		return nil, mapPgErr(err)
	}
	updated, err := scanCompactionPlan(tx.QueryRow(ctx, `
		UPDATE memory_compaction_plans
		SET ops = $2, status = $3, tokens_before = $4, tokens_after = $5, updated_at = now()
		WHERE id = $1
		RETURNING `+compactionPlanColumns, planID, opsJSON, status, before, after))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

func idList(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	return out
}

func (p *PostgresStore) ownedMemoryIDsTx(ctx context.Context, tx pgx.Tx, agentID string, ids map[string]bool) (map[string]bool, error) {
	owned := map[string]bool{}
	if len(ids) == 0 {
		return owned, nil
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM agent_memory WHERE agent_id = $1 AND id::text = ANY($2)`,
		agentID, idList(ids))
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, mapPgErr(err)
		}
		owned[id] = true
	}
	return owned, mapPgErr(rows.Err())
}

func (p *PostgresStore) PageAgentMemory(ctx context.Context, agentID string, offset, limit int) ([]*domain.AgentMemory, error) {
	if !isCanonicalUUID(agentID) {
		return nil, nil
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = domain.CompactionBatchSize
	}
	rows, err := p.pool.Query(ctx, `SELECT `+agentMemoryColumns+` FROM agent_memory WHERE agent_id = $1
		ORDER BY created_at, id OFFSET $2 LIMIT $3`, agentID, offset, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	return collectAgentMemories(rows)
}

func (p *PostgresStore) GetAgentMemories(ctx context.Context, agentID string, ids []string) ([]*domain.AgentMemory, error) {
	if !isCanonicalUUID(agentID) || len(ids) == 0 {
		return nil, nil
	}
	rows, err := p.pool.Query(ctx, `SELECT `+agentMemoryColumns+` FROM agent_memory
		WHERE agent_id = $1 AND id::text = ANY($2) ORDER BY created_at, id`, agentID, ids)
	if err != nil {
		return nil, mapPgErr(err)
	}
	return collectAgentMemories(rows)
}

func collectAgentMemories(rows pgx.Rows) ([]*domain.AgentMemory, error) {
	defer rows.Close()
	var out []*domain.AgentMemory
	for rows.Next() {
		memory, err := scanAgentMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, memory)
	}
	return out, mapPgErr(rows.Err())
}

func (p *PostgresStore) ApplyMemoryCompactionPlan(ctx context.Context, apply MemoryCompactionApply) (*domain.MemoryCompactionPlan, error) {
	if !isCanonicalUUID(apply.PlanID) || !isCanonicalUUID(apply.AgentID) {
		return nil, ErrNotFound
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	plan, err := scanCompactionPlan(tx.QueryRow(ctx,
		`SELECT `+compactionPlanColumns+` FROM memory_compaction_plans WHERE id = $1 AND agent_id = $2 FOR UPDATE`,
		apply.PlanID, apply.AgentID))
	if err != nil {
		return nil, err
	}
	if plan.Status != domain.CompactionReady {
		return nil, ErrCompactionClosed
	}

	result := CompactionApplyResult{}
	var audits []*domain.AuditEntry
	for _, op := range plan.Ops {
		if apply.Skip[op.ID] {
			result.Unticked = append(result.Unticked, op.ID)
			continue
		}
		rows, err := tx.Query(ctx, `SELECT `+agentMemoryColumns+` FROM agent_memory
			WHERE agent_id = $1 AND id::text = ANY($2) ORDER BY created_at, id FOR UPDATE`, apply.AgentID, op.IDs)
		if err != nil {
			return nil, mapPgErr(err)
		}
		sources, err := collectAgentMemories(rows)
		if err != nil {
			return nil, err
		}
		if len(sources) != len(op.IDs) {
			result.Skipped = append(result.Skipped, CompactionSkippedOp{OpID: op.ID, Reason: compactionSkipGone})
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM agent_memory WHERE agent_id = $1 AND id::text = ANY($2)`,
			apply.AgentID, op.IDs); err != nil {
			return nil, mapPgErr(err)
		}
		var merged *domain.AgentMemory
		if op.Kind == domain.CompactionOpMerge {
			entry := compactionMergedMemory(plan, op, apply.MergeEmbedding[op.ID])
			merged, err = scanAgentMemory(tx.QueryRow(ctx, `
				INSERT INTO agent_memory (
					agent_id, squad_id, content, raw_content, trust_level, provenance,
					review_status, embedding, embedding_model, source_task_id, metadata
				)
				VALUES ($1, nullif($2, '')::uuid, $3, $4, $5, $6, $7, nullif($8, '')::vector, $9, NULL, $10)
				RETURNING `+agentMemoryColumns,
				entry.AgentID, entry.SquadID, entry.Content, entry.RawContent, entry.TrustLevel,
				entry.Provenance, entry.ReviewStatus, vectorLiteral(entry.Embedding), entry.EmbeddingModel,
				defaultJSON(entry.Metadata, "{}")))
			if err != nil {
				return nil, err
			}
			result.CreatedEntries++
		}
		result.AppliedOps++
		result.RemovedEntries += len(sources)
		if apply.OpAudits != nil {
			audits = append(audits, apply.OpAudits(op, sources, merged)...)
		}
	}
	if apply.SummaryAudit != nil {
		audits = append(audits, apply.SummaryAudit(result))
	}
	if err := p.writePendingAuditsTx(WithPendingAudit(ctx, audits...), tx, ""); err != nil {
		return nil, err
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	updated, err := scanCompactionPlan(tx.QueryRow(ctx, `
		UPDATE memory_compaction_plans
		SET status = 'applied', result = $2, applied_at = $3, updated_at = now()
		WHERE id = $1
		RETURNING `+compactionPlanColumns, apply.PlanID, resultJSON, apply.Now))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}
