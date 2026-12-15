package storage

// S-461: memory-store mirror of postgres_memory_compaction.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func cloneCompactionPlan(p *domain.MemoryCompactionPlan) *domain.MemoryCompactionPlan {
	if p == nil {
		return nil
	}
	out := *p
	out.Ops = make([]domain.MemoryCompactionOp, len(p.Ops))
	for i, op := range p.Ops {
		op.IDs = append([]string(nil), op.IDs...)
		out.Ops[i] = op
	}
	out.Result = append(json.RawMessage(nil), p.Result...)
	if p.AppliedAt != nil {
		at := *p.AppliedAt
		out.AppliedAt = &at
	}
	return &out
}

func (m *MemoryStore) compactionMapsLocked() {
	if m.compactionPlans == nil {
		m.compactionPlans = map[string]*domain.MemoryCompactionPlan{}
	}
	if m.compactionBatches == nil {
		m.compactionBatches = map[string]string{}
	}
}

func (m *MemoryStore) CreateMemoryCompactionPlan(ctx context.Context, plan *domain.MemoryCompactionPlan) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactionMapsLocked()
	if _, ok := m.agents[plan.AgentID]; !ok {
		return nil, ErrNotFound
	}
	for _, existing := range m.compactionPlans {
		if existing.AgentID == plan.AgentID && domain.CompactionPlanOpen(existing.Status) {
			return nil, ErrConflict
		}
	}
	now := time.Now().UTC()
	created := &domain.MemoryCompactionPlan{
		ID: uuid.NewString(), AgentID: plan.AgentID, SquadID: plan.SquadID, RequestedBy: plan.RequestedBy,
		Status: domain.CompactionPlanning, Ops: []domain.MemoryCompactionOp{}, Result: json.RawMessage(`{}`),
		CreatedAt: now, UpdatedAt: now, ExpiresAt: plan.ExpiresAt,
	}
	m.compactionPlans[created.ID] = created
	m.drainPendingAuditsLocked(ctx, "")
	return cloneCompactionPlan(created), nil
}

func (m *MemoryStore) SetMemoryCompactionPlanTask(_ context.Context, planID, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	plan, ok := m.compactionPlans[planID]
	if !ok {
		return ErrNotFound
	}
	plan.TaskID = taskID
	plan.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryStore) GetMemoryCompactionPlan(_ context.Context, planID string) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	plan, ok := m.compactionPlans[planID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneCompactionPlan(plan), nil
}

func (m *MemoryStore) GetMemoryCompactionPlanByTask(_ context.Context, taskID string) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found *domain.MemoryCompactionPlan
	for _, plan := range m.compactionPlans {
		if plan.TaskID == taskID && taskID != "" && (found == nil || plan.CreatedAt.After(found.CreatedAt)) {
			found = plan
		}
	}
	if found == nil {
		return nil, ErrNotFound
	}
	return cloneCompactionPlan(found), nil
}

func (m *MemoryStore) ListMemoryCompactionPlans(_ context.Context, agentID string, limit int) ([]*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 10
	}
	var out []*domain.MemoryCompactionPlan
	for _, plan := range m.compactionPlans {
		if plan.AgentID == agentID {
			out = append(out, cloneCompactionPlan(plan))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) EndMemoryCompactionPlan(ctx context.Context, planID string, from []string, to, reason string) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	plan, ok := m.compactionPlans[planID]
	if !ok {
		return nil, ErrNotFound
	}
	allowed := false
	for _, s := range from {
		allowed = allowed || plan.Status == s
	}
	if !allowed {
		return nil, ErrCompactionClosed
	}
	plan.Status = to
	plan.FailureReason = reason
	plan.UpdatedAt = time.Now().UTC()
	m.drainPendingAuditsLocked(ctx, "")
	return cloneCompactionPlan(plan), nil
}

func (m *MemoryStore) AppendMemoryCompactionBatch(_ context.Context, planID, agentID string, batch MemoryCompactionBatch) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactionMapsLocked()
	plan, ok := m.compactionPlans[planID]
	if !ok || plan.AgentID != agentID {
		return nil, ErrNotFound
	}
	key := fmt.Sprintf("%s:%d", planID, batch.Seq)
	if sha, seen := m.compactionBatches[key]; seen {
		if sha == batch.PayloadSHA {
			return cloneCompactionPlan(plan), nil
		}
		return nil, ErrConflict
	}
	if plan.Status != domain.CompactionPlanning {
		return nil, ErrCompactionClosed
	}
	if err := checkCompactionBatch(plan, batch, m.ownedCompactionIDsLocked(agentID, batch.Ops)); err != nil {
		return nil, err
	}
	plan.Ops = append(plan.Ops, numberCompactionOps(batch.Seq, batch.Ops)...)
	if batch.Final {
		plan.TokensBefore, plan.TokensAfter = m.compactionTokensLocked(agentID, plan.Ops)
		plan.Status = domain.CompactionReady
	}
	m.compactionBatches[key] = batch.PayloadSHA
	plan.UpdatedAt = time.Now().UTC()
	return cloneCompactionPlan(plan), nil
}

func (m *MemoryStore) agentMemoriesSortedLocked(agentID string, keep func(*domain.AgentMemory) bool) []*domain.AgentMemory {
	var out []*domain.AgentMemory
	for _, mem := range m.agentMemory {
		if mem.AgentID == agentID && keep(mem) {
			out = append(out, mem)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *MemoryStore) PageAgentMemory(_ context.Context, agentID string, offset, limit int) ([]*domain.AgentMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = domain.CompactionBatchSize
	}
	all := m.agentMemoriesSortedLocked(agentID, func(*domain.AgentMemory) bool { return true })
	if offset >= len(all) {
		return nil, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	out := make([]*domain.AgentMemory, 0, end-offset)
	for _, mem := range all[offset:end] {
		out = append(out, cloneAgentMemory(mem))
	}
	return out, nil
}

func (m *MemoryStore) GetAgentMemories(_ context.Context, agentID string, ids []string) ([]*domain.AgentMemory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []*domain.AgentMemory
	for _, mem := range m.agentMemoriesSortedLocked(agentID, func(mem *domain.AgentMemory) bool { return want[mem.ID] }) {
		out = append(out, cloneAgentMemory(mem))
	}
	return out, nil
}

func (m *MemoryStore) ApplyMemoryCompactionPlan(ctx context.Context, apply MemoryCompactionApply) (*domain.MemoryCompactionPlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	plan, ok := m.compactionPlans[apply.PlanID]
	if !ok || plan.AgentID != apply.AgentID {
		return nil, ErrNotFound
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
		sources, merged := m.applyCompactionOpLocked(plan, op, apply)
		audits = append(audits, result.record(apply, op, sources, merged)...)
	}
	if apply.SummaryAudit != nil {
		audits = append(audits, apply.SummaryAudit(result))
	}
	m.drainPendingAuditsLocked(WithPendingAudit(ctx, audits...), "")
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	plan.Status = domain.CompactionApplied
	plan.Result = resultJSON
	at := apply.Now
	plan.AppliedAt = &at
	plan.UpdatedAt = time.Now().UTC()
	return cloneCompactionPlan(plan), nil
}

// applyCompactionOpLocked carries out one op when all its memories still
// exist: it deletes them and, for a merge, adds the merged entry. sources
// is nil when the op must be skipped.
func (m *MemoryStore) applyCompactionOpLocked(plan *domain.MemoryCompactionPlan, op domain.MemoryCompactionOp, apply MemoryCompactionApply) ([]*domain.AgentMemory, *domain.AgentMemory) {
	sources := make([]*domain.AgentMemory, 0, len(op.IDs))
	for _, id := range op.IDs {
		if mem, ok := m.agentMemory[id]; ok && mem.AgentID == apply.AgentID {
			sources = append(sources, cloneAgentMemory(mem))
		}
	}
	if len(sources) != len(op.IDs) {
		return nil, nil
	}
	for _, id := range op.IDs {
		delete(m.agentMemory, id)
	}
	if op.Kind != domain.CompactionOpMerge {
		return sources, nil
	}
	entry := compactionMergedMemory(plan, op, apply.MergeEmbedding[op.ID])
	entry.ID = uuid.NewString()
	entry.CreatedAt = apply.Now
	m.agentMemory[entry.ID] = entry
	return sources, cloneAgentMemory(entry)
}

// compactionTokensLocked estimates the agent's memory size before and
// after the plan.
func (m *MemoryStore) compactionTokensLocked(agentID string, ops []domain.MemoryCompactionOp) (int, int) {
	used := domain.CompactionOpIDs(ops)
	total, removed := 0, 0
	for _, mem := range m.agentMemory {
		if mem.AgentID != agentID {
			continue
		}
		n := utf8.RuneCountInString(mem.Content)
		total += n
		if used[mem.ID] {
			removed += n
		}
	}
	return compactionTokens(total, removed, ops)
}

// ownedCompactionIDsLocked: which ids the batch names are this agent's.
func (m *MemoryStore) ownedCompactionIDsLocked(agentID string, ops []domain.MemoryCompactionOp) map[string]bool {
	owned := map[string]bool{}
	for id := range domain.CompactionOpIDs(ops) {
		if mem, ok := m.agentMemory[id]; ok && mem.AgentID == agentID {
			owned[id] = true
		}
	}
	return owned
}
