package storage

// S-461: memory maintenance store contract. See migration 0088 and
// domain/memory_compaction.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// MemoryCompactionStore persists tidy-up plans and applies them.
type MemoryCompactionStore interface {
	// CreateMemoryCompactionPlan opens a plan (status planning) and
	// writes the context's pending audit with it. ErrConflict when the
	// agent already has an open plan (the partial unique index).
	CreateMemoryCompactionPlan(ctx context.Context, plan *domain.MemoryCompactionPlan) (*domain.MemoryCompactionPlan, error)
	// SetMemoryCompactionPlanTask links the plan to the task that runs it.
	SetMemoryCompactionPlanTask(ctx context.Context, planID, taskID string) error
	GetMemoryCompactionPlan(ctx context.Context, planID string) (*domain.MemoryCompactionPlan, error)
	// GetMemoryCompactionPlanByTask returns the plan a task runs, or
	// ErrNotFound for any other task.
	GetMemoryCompactionPlanByTask(ctx context.Context, taskID string) (*domain.MemoryCompactionPlan, error)
	// ListMemoryCompactionPlans returns the agent's plans, newest first.
	ListMemoryCompactionPlans(ctx context.Context, agentID string, limit int) ([]*domain.MemoryCompactionPlan, error)
	// EndMemoryCompactionPlan moves a plan to `to` (discarded, expired or
	// failed) only when its status is one of `from`, and writes the
	// context's pending audit with it. ErrConflict when no row changed.
	EndMemoryCompactionPlan(ctx context.Context, planID string, from []string, to, reason string) (*domain.MemoryCompactionPlan, error)
	// AppendMemoryCompactionBatch adds one submitted batch of ops to the
	// agent's planning plan, in one transaction (see the batch type).
	AppendMemoryCompactionBatch(ctx context.Context, planID, agentID string, batch MemoryCompactionBatch) (*domain.MemoryCompactionPlan, error)
	// PageAgentMemory returns the agent's memories oldest first, for the
	// agent to read while it plans.
	PageAgentMemory(ctx context.Context, agentID string, offset, limit int) ([]*domain.AgentMemory, error)
	// GetAgentMemories returns those of the given ids that are the
	// agent's memories (missing ids are simply absent).
	GetAgentMemories(ctx context.Context, agentID string, ids []string) ([]*domain.AgentMemory, error)
	// ApplyMemoryCompactionPlan applies a ready plan in one transaction
	// (see the apply type).
	ApplyMemoryCompactionPlan(ctx context.Context, apply MemoryCompactionApply) (*domain.MemoryCompactionPlan, error)
}

// MemoryCompactionBatch is one batch the agent submits. The store, under
// the plan's row lock: returns the stored plan for a replay (same seq and
// PayloadSHA); refuses a different payload under an existing seq
// (ErrConflict), a plan that is not planning (ErrCompactionClosed), ids
// that are not the agent's memories or already in the plan, and a plan
// that would pass MaxOps (CompactionBatchError). It numbers the ops
// "<seq>-<n>", appends them, and on Final moves the plan to ready with its
// token estimates.
type MemoryCompactionBatch struct {
	Seq        int
	PayloadSHA string
	Final      bool
	Ops        []domain.MemoryCompactionOp
	MaxOps     int
}

// MemoryCompactionApply is one apply of a ready plan. The store, under
// the plan's row lock, for each op not in Skip: locks its memories; skips
// the op (reported in the result) when any is gone; otherwise deletes
// them, inserts the merged entry for a merge (with MergeEmbedding), and
// writes OpAudits. Then it writes SummaryAudit, sets the plan applied
// with the result, and commits. ErrCompactionClosed when the plan is not
// ready. The callbacks only build audit entries.
type MemoryCompactionApply struct {
	PlanID         string
	AgentID        string
	Skip           map[string]bool
	MergeEmbedding map[string]EmbeddedText
	Now            time.Time
	OpAudits       func(op domain.MemoryCompactionOp, removed []*domain.AgentMemory, merged *domain.AgentMemory) []*domain.AuditEntry
	SummaryAudit   func(result CompactionApplyResult) *domain.AuditEntry
}

// EmbeddedText is a merged entry's embedding, computed before the apply
// transaction opens.
type EmbeddedText struct {
	Embedding []float64
	Model     string
}

// CompactionApplyResult is stored on the applied plan.
type CompactionApplyResult struct {
	AppliedOps     int                   `json:"applied_ops"`
	RemovedEntries int                   `json:"removed_entries"`
	CreatedEntries int                   `json:"created_entries"`
	Unticked       []string              `json:"unticked,omitempty"`
	Skipped        []CompactionSkippedOp `json:"skipped,omitempty"`
}

// CompactionSkippedOp is an op apply could not carry out.
type CompactionSkippedOp struct {
	OpID   string `json:"op_id"`
	Reason string `json:"reason"`
}

// ErrCompactionClosed: the plan is not in the state the call needs.
var ErrCompactionClosed = fmt.Errorf("%w: memory compaction plan is closed", ErrConflict)

// CompactionBatchError is a batch the store refuses on its content.
type CompactionBatchError struct{ Message string }

func (e *CompactionBatchError) Error() string { return e.Message }

const compactionSkipGone = "a memory it changes no longer exists"

// compactionMergedMemory is the entry a merge op writes.
func compactionMergedMemory(plan *domain.MemoryCompactionPlan, op domain.MemoryCompactionOp, emb EmbeddedText) *domain.AgentMemory {
	metadata, _ := json.Marshal(map[string]any{
		"source_ids": op.IDs,
		"plan_id":    plan.ID,
		"op_id":      op.ID,
	})
	return &domain.AgentMemory{
		AgentID: plan.AgentID,
		SquadID: plan.SquadID,
		Content: op.Content,
		// Model-authored, owner-reviewed text: distilled, approved
		// (S-447: a memory is a memory; no review state in the UI).
		RawContent:     op.Content,
		TrustLevel:     "distilled",
		Provenance:     domain.MemoryProvenanceCompact,
		ReviewStatus:   "approved",
		Embedding:      emb.Embedding,
		EmbeddingModel: emb.Model,
		Metadata:       metadata,
	}
}

// compactionTokens estimates tokens before and after a plan, from the
// agent's total memory characters, the characters of the memories the
// ops remove and the characters of the merged text.
func compactionTokens(totalChars, removedChars int, ops []domain.MemoryCompactionOp) (before, after int) {
	added := 0
	for _, op := range ops {
		if op.Kind == domain.CompactionOpMerge {
			added += len([]rune(op.Content))
		}
	}
	return domain.EstimateTokens(totalChars), domain.EstimateTokens(totalChars - removedChars + added)
}

// numberCompactionOps gives each op of batch seq its id.
func numberCompactionOps(seq int, ops []domain.MemoryCompactionOp) []domain.MemoryCompactionOp {
	out := make([]domain.MemoryCompactionOp, len(ops))
	for i, op := range ops {
		op.ID = fmt.Sprintf("%d-%d", seq, i)
		out[i] = op
	}
	return out
}

// checkCompactionBatch is the store-side content check, shared by both
// stores: every id is one of the agent's memories (owned), none is in
// the plan already, and the plan stays under maxOps.
func checkCompactionBatch(plan *domain.MemoryCompactionPlan, batch MemoryCompactionBatch, owned map[string]bool) error {
	used := domain.CompactionOpIDs(plan.Ops)
	for _, op := range batch.Ops {
		for _, id := range op.IDs {
			if !owned[id] {
				return &CompactionBatchError{Message: fmt.Sprintf("memory %s is not one of this agent's memories", id)}
			}
			if used[id] {
				return &CompactionBatchError{Message: fmt.Sprintf("memory %s is already in this plan", id)}
			}
		}
	}
	if batch.MaxOps > 0 && len(plan.Ops)+len(batch.Ops) > batch.MaxOps {
		return &CompactionBatchError{Message: fmt.Sprintf("a plan may hold at most %d ops", batch.MaxOps)}
	}
	return nil
}

// record adds one op's outcome to the result and returns its audits.
// sources nil means the op was skipped: a memory it names is gone.
func (r *CompactionApplyResult) record(apply MemoryCompactionApply, op domain.MemoryCompactionOp, sources []*domain.AgentMemory, merged *domain.AgentMemory) []*domain.AuditEntry {
	if sources == nil {
		r.Skipped = append(r.Skipped, CompactionSkippedOp{OpID: op.ID, Reason: compactionSkipGone})
		return nil
	}
	r.AppliedOps++
	r.RemovedEntries += len(sources)
	if merged != nil {
		r.CreatedEntries++
	}
	if apply.OpAudits == nil {
		return nil
	}
	return apply.OpAudits(op, sources, merged)
}
