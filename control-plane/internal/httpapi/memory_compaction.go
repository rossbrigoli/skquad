// S-461: memory maintenance ("Tidy up memory").
//
// Owner or platform admin (the memory delete rule):
//
//	POST /agents/{id}/memory/compactions                  start a tidy-up
//	GET  /agents/{id}/memory/compactions                  recent plans
//	GET  /agents/{id}/memory/compactions/{planID}         one plan, with its sources
//	POST /agents/{id}/memory/compactions/{planID}/apply   apply ({"skip": [op ids]})
//	POST /agents/{id}/memory/compactions/{planID}/discard
//
// Agent (task protocol; see below):
//
//	GET  /agents/me/memory/compactions/{planID}/entries?offset=&limit=
//	POST /agents/me/memory/compactions/{planID}/batches
//
// Starting opens a plan (one open plan per agent, enforced by a partial
// unique index) and gives the agent a task to make it. The agent reads its
// memories in batches and submits the plan in batches through its
// memory_plan tool. memory_plan is a task-protocol tool, not a grantable
// built-in (ADR-0023 does not apply, agreed with the reviewer): every call
// is authorized by plan -> task -> agent, so it can only add to the plan
// its own running task was given. The runtime learns the plan from the
// task context (memory_compaction).
//
// Nothing changes until the user applies the reviewed plan. Apply embeds
// merged text first, then one store transaction revalidates every op,
// deletes and inserts, and writes a memory.delete audit per removed memory
// (the S-447 metadata plus plan and op) and one memory.compact audit.
//
// Plans close lazily: whenever a plan is read, an open plan past its
// expiry becomes expired, and a planning plan whose task ended (done, in
// review, blocked, deleted) without a final batch becomes failed. So a
// crashed tidy-up never blocks the next one. The owner can also discard a
// plan at any time while it is open.
//
// Support signal for the web: GET /agents/{id}/memory carries
// "compaction_supported": true from this version on.

package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	auditMemoryCompactStart   = "memory.compact_start"
	auditMemoryCompact        = "memory.compact"
	auditMemoryCompactDiscard = "memory.compact_discard"

	compactionTaskTitle = "Tidy up memory"
	// A plan with no task this long after it opened lost its task to a
	// failed start.
	compactionTaskGrace = 10 * time.Minute
)

// compactionPlanView is a plan as the owner's UI reads it.
type compactionPlanView struct {
	*domain.MemoryCompactionPlan
	// Sources are the memories the ops name that still exist, by id.
	Sources map[string]compactionSource `json:"sources,omitempty"`
}

type compactionSource struct {
	Content    string    `json:"content"`
	Provenance string    `json:"provenance"`
	CreatedAt  time.Time `json:"created_at"`
}

func compactionLimits() map[string]int {
	return map[string]int{
		"max_ops":           domain.CompactionMaxOps,
		"batch_size":        domain.CompactionBatchSize,
		"max_merge_sources": domain.CompactionMaxMergeSources,
		"ttl_hours":         int(domain.CompactionPlanTTL / time.Hour),
	}
}

// --- owner routes ----------------------------------------------------------

func (s *Server) startMemoryCompaction(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	user := currentUser(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "a signed-in user is required")
		return
	}
	// Close any open plan whose task ended, so it does not block this one.
	if _, err := s.reconcileAgentCompactions(r, agent.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	some, err := s.store.PageAgentMemory(r.Context(), agent.ID, 0, 2)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if len(some) < 2 {
		writeError(w, http.StatusBadRequest, "nothing_to_tidy", "the agent needs at least two memories to tidy up")
		return
	}
	board, err := s.store.GetBoard(r.Context(), agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	ctx := s.pendingUserAuditCtx(r, auditMemoryCompactStart, "agent", agent.ID, agent.SquadID, nil)
	plan, err := s.store.CreateMemoryCompactionPlan(ctx, &domain.MemoryCompactionPlan{
		AgentID: agent.ID, SquadID: agent.SquadID, RequestedBy: user.ID,
		ExpiresAt: time.Now().UTC().Add(domain.CompactionPlanTTL),
	})
	if errors.Is(err, storage.ErrConflict) {
		writeError(w, http.StatusConflict, "compaction_open",
			"a tidy-up is already open for this agent: apply or discard it first")
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}

	task, err := s.store.CreateTask(r.Context(), &domain.Task{
		BoardID:         board.ID,
		SquadID:         agent.SquadID,
		Title:           compactionTaskTitle,
		Description:     compactionTaskDescription(plan),
		Status:          domain.TaskTodo,
		AssigneeAgentID: agent.ID,
		CreatedByType:   "user",
		CreatedByID:     user.ID,
	})
	if err != nil {
		s.failCompaction(r, plan.ID, "the tidy-up task could not be created")
		writeStorageError(w, err)
		return
	}
	if err := s.store.SetMemoryCompactionPlanTask(r.Context(), plan.ID, task.ID); err != nil {
		s.failCompaction(r, plan.ID, "the tidy-up task could not be linked")
		writeStorageError(w, err)
		return
	}
	plan.TaskID = task.ID
	// The busy mirror wakes the agent, as for a fired routine.
	if err := s.store.SetAgentStatus(r.Context(), agent.ID, domain.AgentBusy); err != nil {
		slog.Warn("memory compaction: mirror agent busy", "agent", agent.ID, "error", err)
	}
	writeJSON(w, http.StatusCreated, compactionPlanView{MemoryCompactionPlan: plan})
}

func (s *Server) listMemoryCompactions(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	plans, err := s.reconcileAgentCompactions(r, agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if plans == nil {
		plans = []*domain.MemoryCompactionPlan{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans, "limits": compactionLimits()})
}

func (s *Server) getMemoryCompaction(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	plan, ok := s.loadAgentCompaction(w, r, agent.ID)
	if !ok {
		return
	}
	view, err := s.compactionView(r, plan)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type applyCompactionRequest struct {
	Skip []string `json:"skip"`
}

func (s *Server) applyMemoryCompaction(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	var req applyCompactionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	plan, ok := s.loadAgentCompaction(w, r, agent.ID)
	if !ok {
		return
	}
	if plan.Status != domain.CompactionReady {
		writeError(w, http.StatusConflict, "compaction_not_ready", compactionNotReadyMessage(plan))
		return
	}
	skip := map[string]bool{}
	for _, id := range req.Skip {
		skip[id] = true
	}
	apply := s.compactionApplyAudits(r, agent, plan)
	apply.PlanID = plan.ID
	apply.AgentID = agent.ID
	apply.Skip = skip
	// Embed merged text before the transaction opens: no HTTP call
	// while rows are locked.
	apply.MergeEmbedding = s.embedCompactionMerges(r.Context(), plan, skip)
	apply.Now = time.Now().UTC()
	applied, err := s.store.ApplyMemoryCompactionPlan(r.Context(), apply)
	if errors.Is(err, storage.ErrCompactionClosed) {
		writeError(w, http.StatusConflict, "compaction_not_ready", "this tidy-up is no longer waiting to be applied")
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, compactionPlanView{MemoryCompactionPlan: applied})
}

// embedCompactionMerges embeds the text of every merge the owner kept.
func (s *Server) embedCompactionMerges(ctx context.Context, plan *domain.MemoryCompactionPlan, skip map[string]bool) map[string]storage.EmbeddedText {
	embeddings := map[string]storage.EmbeddedText{}
	for _, op := range plan.Ops {
		if op.Kind == domain.CompactionOpMerge && !skip[op.ID] {
			vec, model := s.embedMemoryText(ctx, op.Content)
			embeddings[op.ID] = storage.EmbeddedText{Embedding: vec, Model: model}
		}
	}
	return embeddings
}

// compactionApplyAudits builds the apply's audit callbacks: one
// memory.delete per removed memory (with the op and its reason) and one
// memory.compact summary.
func (s *Server) compactionApplyAudits(r *http.Request, agent *domain.Agent, plan *domain.MemoryCompactionPlan) storage.MemoryCompactionApply {
	return storage.MemoryCompactionApply{
		OpAudits: func(op domain.MemoryCompactionOp, removed []*domain.AgentMemory, merged *domain.AgentMemory) []*domain.AuditEntry {
			extra := map[string]any{"plan_id": plan.ID, "op_id": op.ID, "op_kind": op.Kind}
			if op.Reason != "" {
				extra["reason"] = op.Reason
			}
			if merged != nil {
				extra["merged_into"] = merged.ID
			}
			out := make([]*domain.AuditEntry, 0, len(removed))
			for _, memory := range removed {
				out = append(out, s.userAuditEntry(r, auditMemoryDelete, "agent", agent.ID, agent.SquadID,
					memoryDeleteAuditMetadata(memory, extra)))
			}
			return out
		},
		SummaryAudit: func(result storage.CompactionApplyResult) *domain.AuditEntry {
			metadata, _ := json.Marshal(map[string]any{
				"plan_id":         plan.ID,
				"applied_ops":     result.AppliedOps,
				"removed_entries": result.RemovedEntries,
				"created_entries": result.CreatedEntries,
				"unticked_ops":    len(result.Unticked),
				"skipped_ops":     len(result.Skipped),
				"tokens_before":   plan.TokensBefore,
				"tokens_after":    plan.TokensAfter,
			})
			return s.userAuditEntry(r, auditMemoryCompact, "agent", agent.ID, agent.SquadID, metadata)
		},
	}
}

func (s *Server) discardMemoryCompaction(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	plan, ok := s.loadAgentCompaction(w, r, agent.ID)
	if !ok {
		return
	}
	metadata, _ := json.Marshal(map[string]any{"plan_id": plan.ID, "status_was": plan.Status})
	ctx := s.pendingUserAuditCtx(r, auditMemoryCompactDiscard, "agent", agent.ID, agent.SquadID, metadata)
	ended, err := s.store.EndMemoryCompactionPlan(ctx, plan.ID,
		[]string{domain.CompactionPlanning, domain.CompactionReady}, domain.CompactionDiscarded, "")
	if errors.Is(err, storage.ErrCompactionClosed) {
		writeError(w, http.StatusConflict, "compaction_closed", "this tidy-up is already closed")
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, compactionPlanView{MemoryCompactionPlan: ended})
}

// --- agent routes (task protocol) -----------------------------------------

// authorizeCompactionAgent loads the plan for the calling agent: it must
// be this agent's planning plan, and the task it was given must be this
// agent's and in progress.
func (s *Server) authorizeCompactionAgent(w http.ResponseWriter, r *http.Request) (*domain.MemoryCompactionPlan, bool) {
	principal := currentAgent(r.Context())
	plan, err := s.store.GetMemoryCompactionPlan(r.Context(), chi.URLParam(r, "planID"))
	if err != nil || plan.AgentID != principal.Agent.ID {
		writeError(w, http.StatusNotFound, "not_found", "no such tidy-up plan for this agent")
		return nil, false
	}
	if plan.Status != domain.CompactionPlanning {
		writeError(w, http.StatusConflict, "compaction_closed", "this tidy-up plan is no longer taking changes ("+plan.Status+")")
		return nil, false
	}
	task, err := s.store.GetTask(r.Context(), plan.TaskID)
	if err != nil || task.AssigneeAgentID != principal.Agent.ID || task.Status != domain.TaskInProgress {
		writeError(w, http.StatusConflict, "compaction_task_not_running", "the tidy-up task for this plan is not in progress")
		return nil, false
	}
	return plan, true
}

type compactionEntry struct {
	ID         string    `json:"id"`
	Content    string    `json:"content"`
	Provenance string    `json:"provenance"`
	CreatedAt  time.Time `json:"created_at"`
	Tags       []string  `json:"tags,omitempty"`
}

func (s *Server) listMyCompactionEntries(w http.ResponseWriter, r *http.Request) {
	plan, ok := s.authorizeCompactionAgent(w, r)
	if !ok {
		return
	}
	offset := boundedIntQuery(r, "offset", 0, 1<<30)
	limit := boundedIntQuery(r, "limit", domain.CompactionBatchSize, domain.CompactionBatchSize)
	memories, err := s.store.PageAgentMemory(r.Context(), plan.AgentID, offset, limit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	entries := make([]compactionEntry, 0, len(memories))
	for _, m := range memories {
		entries = append(entries, compactionEntry{
			ID: m.ID, Content: m.Content, Provenance: m.Provenance, CreatedAt: m.CreatedAt, Tags: memoryTags(m),
		})
	}
	resp := map[string]any{"plan_id": plan.ID, "offset": offset, "entries": entries}
	if len(memories) == limit {
		resp["next_offset"] = offset + limit
	}
	writeJSON(w, http.StatusOK, resp)
}

type compactionBatchRequest struct {
	Seq   int                      `json:"seq"`
	Final bool                     `json:"final"`
	Drop  []compactionDropRequest  `json:"drop"`
	Merge []compactionMergeRequest `json:"merge"`
}

type compactionDropRequest struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type compactionMergeRequest struct {
	IDs     []string `json:"ids"`
	Content string   `json:"content"`
	Reason  string   `json:"reason"`
}

func (s *Server) submitMyCompactionBatch(w http.ResponseWriter, r *http.Request) {
	plan, ok := s.authorizeCompactionAgent(w, r)
	if !ok {
		return
	}
	var req compactionBatchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Seq < 0 {
		writeError(w, http.StatusBadRequest, "invalid_plan", "seq must be 0 or more")
		return
	}
	ops := make([]domain.MemoryCompactionOp, 0, len(req.Drop)+len(req.Merge))
	for _, d := range req.Drop {
		ops = append(ops, domain.MemoryCompactionOp{Kind: domain.CompactionOpDrop, IDs: []string{d.ID}, Reason: strings.TrimSpace(d.Reason)})
	}
	for _, m := range req.Merge {
		ops = append(ops, domain.MemoryCompactionOp{
			Kind: domain.CompactionOpMerge, IDs: m.IDs, Content: strings.TrimSpace(m.Content), Reason: strings.TrimSpace(m.Reason),
		})
	}
	if err := domain.ValidateCompactionOps(ops, nil, maxAgentMemoryContentChars); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_plan", err.Error())
		return
	}
	canonical, _ := json.Marshal(req)
	sum := sha256.Sum256(canonical)
	updated, err := s.store.AppendMemoryCompactionBatch(r.Context(), plan.ID, plan.AgentID, storage.MemoryCompactionBatch{
		Seq: req.Seq, PayloadSHA: hex.EncodeToString(sum[:]), Final: req.Final, Ops: ops, MaxOps: domain.CompactionMaxOps,
	})
	var batchErr *storage.CompactionBatchError
	switch {
	case errors.As(err, &batchErr):
		writeError(w, http.StatusBadRequest, "invalid_plan", batchErr.Message)
		return
	case errors.Is(err, storage.ErrCompactionClosed):
		writeError(w, http.StatusConflict, "compaction_closed", "this tidy-up plan is no longer taking changes")
		return
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, "batch_conflict", fmt.Sprintf("batch %d was already sent with different content", req.Seq))
		return
	case err != nil:
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plan_id":       updated.ID,
		"status":        updated.Status,
		"ops":           len(updated.Ops),
		"max_ops":       domain.CompactionMaxOps,
		"tokens_before": updated.TokensBefore,
		"tokens_after":  updated.TokensAfter,
	})
}

// taskMemoryCompaction is the task context's memory_compaction block: the
// runtime offers memory_plan only when it is present.
type taskMemoryCompaction struct {
	PlanID          string `json:"plan_id"`
	BatchSize       int    `json:"batch_size"`
	MaxOps          int    `json:"max_ops"`
	MaxMergeSources int    `json:"max_merge_sources"`
}

func (s *Server) taskCompactionContext(r *http.Request, task *domain.Task) *taskMemoryCompaction {
	plan, err := s.store.GetMemoryCompactionPlanByTask(r.Context(), task.ID)
	if err != nil || plan.Status != domain.CompactionPlanning {
		return nil
	}
	return &taskMemoryCompaction{
		PlanID: plan.ID, BatchSize: domain.CompactionBatchSize,
		MaxOps: domain.CompactionMaxOps, MaxMergeSources: domain.CompactionMaxMergeSources,
	}
}

// --- helpers -----------------------------------------------------------------

func (s *Server) loadAgentCompaction(w http.ResponseWriter, r *http.Request, agentID string) (*domain.MemoryCompactionPlan, bool) {
	plan, err := s.store.GetMemoryCompactionPlan(r.Context(), chi.URLParam(r, "planID"))
	if err != nil || plan.AgentID != agentID {
		writeError(w, http.StatusNotFound, "not_found", "no such tidy-up plan for this agent")
		return nil, false
	}
	plan, err = s.reconcileCompaction(r, plan)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	return plan, true
}

// reconcileAgentCompactions lists the agent's recent plans, closing the
// open ones that expired or lost their task.
func (s *Server) reconcileAgentCompactions(r *http.Request, agentID string) ([]*domain.MemoryCompactionPlan, error) {
	plans, err := s.store.ListMemoryCompactionPlans(r.Context(), agentID, 10)
	if err != nil {
		return nil, err
	}
	for i, plan := range plans {
		if plans[i], err = s.reconcileCompaction(r, plan); err != nil {
			return nil, err
		}
	}
	return plans, nil
}

// reconcileCompaction closes an open plan that expired, or a planning
// plan whose task ended without a final batch. A plan that changed state
// meanwhile is re-read.
func (s *Server) reconcileCompaction(r *http.Request, plan *domain.MemoryCompactionPlan) (*domain.MemoryCompactionPlan, error) {
	if !domain.CompactionPlanOpen(plan.Status) {
		return plan, nil
	}
	now := time.Now().UTC()
	to, reason := "", ""
	switch {
	case now.After(plan.ExpiresAt):
		to, reason = domain.CompactionExpired, "not applied within 7 days"
	case plan.Status == domain.CompactionPlanning:
		reason = s.compactionTaskEnded(r, plan, now)
		if reason != "" {
			to = domain.CompactionFailed
		}
	}
	if to == "" {
		return plan, nil
	}
	ended, err := s.store.EndMemoryCompactionPlan(r.Context(), plan.ID, []string{plan.Status}, to, reason)
	if errors.Is(err, storage.ErrCompactionClosed) {
		return s.store.GetMemoryCompactionPlan(r.Context(), plan.ID)
	}
	return ended, err
}

// compactionTaskEnded says why a planning plan's task can no longer
// finish it, or "" while it still can.
func (s *Server) compactionTaskEnded(r *http.Request, plan *domain.MemoryCompactionPlan, now time.Time) string {
	if plan.TaskID == "" {
		if now.Sub(plan.CreatedAt) > compactionTaskGrace {
			return "the tidy-up task was never created"
		}
		return ""
	}
	task, err := s.store.GetTask(r.Context(), plan.TaskID)
	if errors.Is(err, storage.ErrNotFound) {
		return "the tidy-up task was deleted"
	}
	if err != nil {
		return ""
	}
	switch task.Status {
	case domain.TaskTodo, domain.TaskInProgress, domain.TaskBacklog:
		return ""
	case domain.TaskBlocked:
		return "the tidy-up task was blocked before the plan was finished"
	default:
		return "the tidy-up task ended before the plan was finished"
	}
}

func (s *Server) failCompaction(r *http.Request, planID, reason string) {
	if _, err := s.store.EndMemoryCompactionPlan(r.Context(), planID,
		[]string{domain.CompactionPlanning}, domain.CompactionFailed, reason); err != nil {
		slog.Warn("memory compaction: could not mark the plan failed", "plan", planID, "error", err)
	}
}

func compactionNotReadyMessage(plan *domain.MemoryCompactionPlan) string {
	switch plan.Status {
	case domain.CompactionPlanning:
		return "the agent is still making this plan"
	case domain.CompactionApplied:
		return "this tidy-up was already applied"
	default:
		return "this tidy-up is " + plan.Status
	}
}

// compactionView adds the plan's sources that still exist.
func (s *Server) compactionView(r *http.Request, plan *domain.MemoryCompactionPlan) (compactionPlanView, error) {
	view := compactionPlanView{MemoryCompactionPlan: plan}
	ids := make([]string, 0)
	for id := range domain.CompactionOpIDs(plan.Ops) {
		ids = append(ids, id)
	}
	if len(ids) == 0 || plan.Status == domain.CompactionApplied {
		return view, nil
	}
	memories, err := s.store.GetAgentMemories(r.Context(), plan.AgentID, ids)
	if err != nil {
		return view, err
	}
	view.Sources = make(map[string]compactionSource, len(memories))
	for _, m := range memories {
		view.Sources[m.ID] = compactionSource{Content: m.Content, Provenance: m.Provenance, CreatedAt: m.CreatedAt}
	}
	return view, nil
}

func memoryTags(m *domain.AgentMemory) []string {
	var meta struct {
		Tags []string `json:"tags"`
	}
	if len(m.Metadata) == 0 || json.Unmarshal(m.Metadata, &meta) != nil {
		return nil
	}
	return meta.Tags
}

func compactionTaskDescription(plan *domain.MemoryCompactionPlan) string {
	return fmt.Sprintf(`Tidy up your long-term memory. The squad owner asked for this.

Use the memory_plan tool. First read your memories, batch by batch (action "read"), until there are no more. Then submit a plan (action "submit") made of:

- drop: memories that are noise, exact or near duplicates, or out of date. Give a short reason for each.
- merge: groups of two or more memories about the same thing, replaced by one shorter entry. The merged text must keep every fact worth keeping and must not add anything new. Give a short reason.

Keep any memory you are unsure about: leave it out of the plan. A plan holds at most %d changes; if you have more, pick the ones that save the most.

Send the plan in one or more batches: seq starts at 0 and goes up by one, and exactly one batch, the last, has final set to true. Batches already sent are kept. If you are running short of context or steps, send what you have now with final set to true: a partial plan is better than none, because a plan without a final batch fails. Then complete this task with a one-line summary, for example "Proposed 12 removals and 4 merges".

Nothing changes until the owner reviews and applies the plan.

---
Memory tidy-up plan %s`, domain.CompactionMaxOps, plan.ID)
}
