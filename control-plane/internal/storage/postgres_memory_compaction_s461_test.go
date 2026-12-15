package storage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-461 on Postgres: one open plan per agent (partial unique index),
// batch idempotency per (plan, seq), guarded status changes, and apply in
// one transaction with revalidation, unticked ops and audits.
func TestPostgresMemoryCompactionPlanLifecycle(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)
	other := newPGFixture(t, store)

	var mems []*domain.AgentMemory
	for _, c := range []string{"alpha one", "beta two", "beta two again", "gamma"} {
		m, err := store.CreateAgentMemory(ctx, &domain.AgentMemory{AgentID: f.agent.ID, SquadID: f.squad.ID, Content: c})
		require.NoError(t, err)
		mems = append(mems, m)
		time.Sleep(time.Millisecond)
	}
	foreign, err := store.CreateAgentMemory(ctx, &domain.AgentMemory{AgentID: other.agent.ID, SquadID: other.squad.ID, Content: "theirs"})
	require.NoError(t, err)

	open := func(agentID, squadID string) (*domain.MemoryCompactionPlan, error) {
		return store.CreateMemoryCompactionPlan(WithPendingAudit(ctx,
			NewAuditEntry("user", f.user.ID, "memory.compact_start", "agent", agentID, squadID, nil)),
			&domain.MemoryCompactionPlan{AgentID: agentID, SquadID: squadID, RequestedBy: f.user.ID,
				ExpiresAt: time.Now().UTC().Add(time.Hour)})
	}
	plan, err := open(f.agent.ID, f.squad.ID)
	require.NoError(t, err)
	require.Equal(t, domain.CompactionPlanning, plan.Status)
	require.Empty(t, plan.Ops)
	_, err = open(f.agent.ID, f.squad.ID)
	require.ErrorIs(t, err, ErrConflict, "one open plan per agent")

	board, err := store.GetBoard(ctx, f.squad.ID)
	require.NoError(t, err)
	task, err := store.CreateTask(ctx, &domain.Task{BoardID: board.ID, SquadID: f.squad.ID, Title: "Tidy up memory",
		Status: domain.TaskTodo, AssigneeAgentID: f.agent.ID, CreatedByType: "user", CreatedByID: f.user.ID})
	require.NoError(t, err)
	require.NoError(t, store.SetMemoryCompactionPlanTask(ctx, plan.ID, task.ID))
	byTask, err := store.GetMemoryCompactionPlanByTask(ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, plan.ID, byTask.ID)

	page, err := store.PageAgentMemory(ctx, f.agent.ID, 1, 2)
	require.NoError(t, err)
	require.Equal(t, []string{mems[1].ID, mems[2].ID}, []string{page[0].ID, page[1].ID})
	got, err := store.GetAgentMemories(ctx, f.agent.ID, []string{mems[3].ID, foreign.ID})
	require.NoError(t, err)
	require.Len(t, got, 1)

	batch0 := MemoryCompactionBatch{Seq: 0, PayloadSHA: "a", MaxOps: 10, Ops: []domain.MemoryCompactionOp{
		{Kind: domain.CompactionOpDrop, IDs: []string{mems[0].ID}, Reason: "stale"},
		{Kind: domain.CompactionOpMerge, IDs: []string{mems[1].ID, mems[2].ID}, Content: "beta two"},
	}}
	plan, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, batch0)
	require.NoError(t, err)
	require.Equal(t, []string{"0-0", "0-1"}, []string{plan.Ops[0].ID, plan.Ops[1].ID})
	replay, err := store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, batch0)
	require.NoError(t, err)
	require.Len(t, replay.Ops, 2)
	batch0.PayloadSHA = "b"
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, batch0)
	require.ErrorIs(t, err, ErrConflict)

	var batchErr *CompactionBatchError
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, MemoryCompactionBatch{Seq: 1, PayloadSHA: "c",
		Ops: []domain.MemoryCompactionOp{{Kind: domain.CompactionOpDrop, IDs: []string{foreign.ID}}}})
	require.True(t, errors.As(err, &batchErr), "another agent's memory: %v", err)
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, MemoryCompactionBatch{Seq: 1, PayloadSHA: "c",
		Ops: []domain.MemoryCompactionOp{{Kind: domain.CompactionOpDrop, IDs: []string{mems[0].ID}}}})
	require.True(t, errors.As(err, &batchErr), "already in the plan: %v", err)
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, MemoryCompactionBatch{Seq: 1, PayloadSHA: "c", MaxOps: 2,
		Ops: []domain.MemoryCompactionOp{{Kind: domain.CompactionOpDrop, IDs: []string{mems[3].ID}}}})
	require.True(t, errors.As(err, &batchErr), "over the op cap: %v", err)
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, other.agent.ID, MemoryCompactionBatch{Seq: 1, PayloadSHA: "c"})
	require.ErrorIs(t, err, ErrNotFound)

	plan, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, MemoryCompactionBatch{Seq: 1, PayloadSHA: "d", Final: true,
		Ops: []domain.MemoryCompactionOp{{Kind: domain.CompactionOpDrop, IDs: []string{mems[3].ID}}}})
	require.NoError(t, err)
	require.Equal(t, domain.CompactionReady, plan.Status)
	// 9+8+14+5 = 36 chars before; after: 36 - 36 + 8 ("beta two") = 8.
	require.Equal(t, 9, plan.TokensBefore)
	require.Equal(t, 2, plan.TokensAfter)
	_, err = store.AppendMemoryCompactionBatch(ctx, plan.ID, f.agent.ID, MemoryCompactionBatch{Seq: 2, PayloadSHA: "e"})
	require.ErrorIs(t, err, ErrCompactionClosed)

	// gamma goes away before apply; the drop of alpha is unticked.
	require.NoError(t, store.DeleteAgentMemory(ctx, f.agent.ID, mems[3].ID))
	applied, err := store.ApplyMemoryCompactionPlan(ctx, MemoryCompactionApply{
		PlanID: plan.ID, AgentID: f.agent.ID, Skip: map[string]bool{"0-0": true}, Now: time.Now().UTC(),
		MergeEmbedding: map[string]EmbeddedText{},
		OpAudits: func(op domain.MemoryCompactionOp, removed []*domain.AgentMemory, merged *domain.AgentMemory) []*domain.AuditEntry {
			out := []*domain.AuditEntry{}
			for range removed {
				out = append(out, NewAuditEntry("user", f.user.ID, "memory.delete", "agent", f.agent.ID, f.squad.ID, nil))
			}
			return out
		},
		SummaryAudit: func(result CompactionApplyResult) *domain.AuditEntry {
			return NewAuditEntry("user", f.user.ID, "memory.compact", "agent", f.agent.ID, f.squad.ID, nil)
		},
	})
	require.NoError(t, err)
	require.Equal(t, domain.CompactionApplied, applied.Status)
	require.NotNil(t, applied.AppliedAt)
	var result CompactionApplyResult
	require.NoError(t, json.Unmarshal(applied.Result, &result))
	require.Equal(t, 1, result.AppliedOps)
	require.Equal(t, 2, result.RemovedEntries)
	require.Equal(t, 1, result.CreatedEntries)
	require.Equal(t, []string{"0-0"}, result.Unticked)
	require.Equal(t, []CompactionSkippedOp{{OpID: "1-0", Reason: compactionSkipGone}}, result.Skipped)

	left, err := store.PageAgentMemory(ctx, f.agent.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, left, 2)
	require.Equal(t, mems[0].ID, left[0].ID)
	require.Equal(t, domain.MemoryProvenanceCompact, left[1].Provenance)
	require.Equal(t, "approved", left[1].ReviewStatus)

	entries, err := store.ListAudit(ctx, f.squad.ID, 500)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.Action]++
	}
	require.Equal(t, 2, counts["memory.delete"])
	require.Equal(t, 1, counts["memory.compact"])
	require.Equal(t, 1, counts["memory.compact_start"])

	_, err = store.ApplyMemoryCompactionPlan(ctx, MemoryCompactionApply{PlanID: plan.ID, AgentID: f.agent.ID, Now: time.Now()})
	require.ErrorIs(t, err, ErrCompactionClosed)

	// Guarded ends: a closed plan cannot be discarded; a new plan can.
	_, err = store.EndMemoryCompactionPlan(ctx, plan.ID, []string{domain.CompactionPlanning, domain.CompactionReady}, domain.CompactionDiscarded, "")
	require.ErrorIs(t, err, ErrCompactionClosed)
	next, err := open(f.agent.ID, f.squad.ID)
	require.NoError(t, err)
	ended, err := store.EndMemoryCompactionPlan(ctx, next.ID, []string{domain.CompactionPlanning}, domain.CompactionFailed, "no plan")
	require.NoError(t, err)
	require.Equal(t, "no plan", ended.FailureReason)
	_, err = store.EndMemoryCompactionPlan(ctx, "00000000-0000-0000-0000-000000000000", []string{domain.CompactionPlanning}, domain.CompactionFailed, "")
	require.ErrorIs(t, err, ErrNotFound)

	plans, err := store.ListMemoryCompactionPlans(ctx, f.agent.ID, 10)
	require.NoError(t, err)
	require.Len(t, plans, 2)
	require.Equal(t, next.ID, plans[0].ID)
}
