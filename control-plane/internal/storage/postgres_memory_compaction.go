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
	replay, err := compactionBatchReplayTx(ctx, tx, planID, batch)
	if err != nil {
		return nil, err
	}
	if replay {
		return plan, nil
	}
	if plan.Status != domain.CompactionPlanning {
		return nil, ErrCompactionClosed
	}

	updated, err := p.appendCompactionBatchTx(ctx, tx, plan, batch)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// appendCompactionBatchTx checks the batch against the plan and the
// agent's memories, stores it, and returns the updated plan: ready, with
// its size estimate, when the batch is final.
func (p *PostgresStore) appendCompactionBatchTx(ctx context.Context, tx pgx.Tx, plan *domain.MemoryCompactionPlan, batch MemoryCompactionBatch) (*domain.MemoryCompactionPlan, error) {
	owned, err := p.ownedMemoryIDsTx(ctx, tx, plan.AgentID, domain.CompactionOpIDs(batch.Ops))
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
		if before, after, err = compactionTokensTx(ctx, tx, plan.AgentID, ops); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO memory_compaction_batches (plan_id, seq, payload_sha, final) VALUES ($1, $2, $3, $4)
	`, plan.ID, batch.Seq, batch.PayloadSHA, batch.Final); err != nil {
		return nil, mapPgErr(err)
	}
	updated, err := scanCompactionPlan(tx.QueryRow(ctx, `
		UPDATE memory_compaction_plans
		SET ops = $2, status = $3, tokens_before = $4, tokens_after = $5, updated_at = now()
		WHERE id = $1
		RETURNING `+compactionPlanColumns, plan.ID, opsJSON, status, before, after))
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// compactionBatchReplayTx reports whether this batch was already stored:
// true for the same payload (a replay), ErrConflict for a different one
// under the same seq, false when the seq is new.
func compactionBatchReplayTx(ctx context.Context, tx pgx.Tx, planID string, batch MemoryCompactionBatch) (bool, error) {
	var storedSHA string
	err := tx.QueryRow(ctx, `SELECT payload_sha FROM memory_compaction_batches WHERE plan_id = $1 AND seq = $2`,
		planID, batch.Seq).Scan(&storedSHA)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, mapPgErr(err)
	case storedSHA != batch.PayloadSHA:
		return false, ErrConflict
	}
	return true, nil
}

// compactionTokensTx estimates the agent's memory size before and after
// the plan's ops.
func compactionTokensTx(ctx context.Context, tx pgx.Tx, agentID string, ops []domain.MemoryCompactionOp) (int, int, error) {
	var total, removed int
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(sum(char_length(content)), 0),
		       coalesce(sum(char_length(content)) FILTER (WHERE id::text = ANY($2)), 0)
		FROM agent_memory WHERE agent_id = $1
	`, agentID, idList(domain.CompactionOpIDs(ops))).Scan(&total, &removed); err != nil {
		return 0, 0, mapPgErr(err)
	}
	before, after := compactionTokens(total, removed, ops)
	return before, after, nil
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
		sources, merged, err := applyCompactionOpTx(ctx, tx, plan, op, apply.MergeEmbedding[op.ID])
		if err != nil {
			return nil, err
		}
		audits = append(audits, result.record(apply, op, sources, merged)...)
	}
	if apply.SummaryAudit != nil {
		audits = append(audits, apply.SummaryAudit(result))
	}
	if err := p.writePendingAuditsTx(WithPendingAudit(ctx, audits...), tx, ""); err != nil {
		return nil, err
	}
	updated, err := markCompactionAppliedTx(ctx, tx, apply, result)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}

// applyCompactionOpTx carries out one op: it locks the op's memories,
// and when all of them still exist deletes them and, for a merge, inserts
// the merged entry. sources is nil when the op must be skipped.
func applyCompactionOpTx(ctx context.Context, tx pgx.Tx, plan *domain.MemoryCompactionPlan, op domain.MemoryCompactionOp, embedded EmbeddedText) ([]*domain.AgentMemory, *domain.AgentMemory, error) {
	rows, err := tx.Query(ctx, `SELECT `+agentMemoryColumns+` FROM agent_memory
		WHERE agent_id = $1 AND id::text = ANY($2) ORDER BY created_at, id FOR UPDATE`, plan.AgentID, op.IDs)
	if err != nil {
		return nil, nil, mapPgErr(err)
	}
	sources, err := collectAgentMemories(rows)
	if err != nil {
		return nil, nil, err
	}
	if len(sources) != len(op.IDs) {
		return nil, nil, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM agent_memory WHERE agent_id = $1 AND id::text = ANY($2)`,
		plan.AgentID, op.IDs); err != nil {
		return nil, nil, mapPgErr(err)
	}
	if op.Kind != domain.CompactionOpMerge {
		return sources, nil, nil
	}
	entry := compactionMergedMemory(plan, op, embedded)
	merged, err := scanAgentMemory(tx.QueryRow(ctx, `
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
		return nil, nil, err
	}
	return sources, merged, nil
}

// markCompactionAppliedTx closes the plan as applied with its result.
func markCompactionAppliedTx(ctx context.Context, tx pgx.Tx, apply MemoryCompactionApply, result CompactionApplyResult) (*domain.MemoryCompactionPlan, error) {
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return scanCompactionPlan(tx.QueryRow(ctx, `
		UPDATE memory_compaction_plans
		SET status = 'applied', result = $2, applied_at = $3, updated_at = now()
		WHERE id = $1
		RETURNING `+compactionPlanColumns, apply.PlanID, resultJSON, apply.Now))
}
