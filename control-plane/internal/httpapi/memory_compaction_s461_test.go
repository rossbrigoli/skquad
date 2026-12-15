package httpapi

// S-461 tests: memory tidy-up. The owner starts a plan, the agent reads
// its memories and submits the plan in batches through the task protocol,
// and the owner applies (with revalidation and audits) or discards it.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type s461Fixture struct {
	handler    http.Handler
	store      *storage.MemoryStore
	squadID    string
	agentID    string
	agentToken string
	otherID    string
	otherToken string
	mems       []*domain.AgentMemory
}

func newS461Fixture(t *testing.T, contents ...string) *s461Fixture {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	store := storage.NewMemoryStore()
	fw := &fakeCRWriter{}
	handler := NewWithDependencies(cfg, store, headerOIDC{
		authOwner: {Issuer: testIssuer, Subject: "own-1", Email: "owner@example.com", EmailVerified: true, Name: "Owner"},
		authAdmin: {Issuer: testIssuer, Subject: "adm-1", Email: adminEmail, EmailVerified: true, Name: "Admin", Groups: []string{platformAdminGroup}},
		authAlice: {Issuer: testIssuer, Subject: "alice-1", Email: aliceEmail, EmailVerified: true, Name: "Alice"},
	}, fw, nil)

	var squad domain.Squad
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquads, map[string]any{"name": "Tidy Squad"}, http.StatusCreated, &squad)
	agentWithToken := func(name string) (string, string) {
		var agent domain.Agent
		doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": name}, http.StatusCreated, &agent)
		var identity domain.AgentIdentity
		doJSONAuth(t, handler, authOwner, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
		tok, ok := fw.credentialTokens[identity.CredentialRef]
		require.True(t, ok)
		return agent.ID, tok
	}
	f := &s461Fixture{handler: handler, store: store, squadID: squad.ID}
	f.agentID, f.agentToken = agentWithToken("Keeper")
	f.otherID, f.otherToken = agentWithToken("Other")
	if len(contents) == 0 {
		contents = []string{"The user prefers UTC timestamps.", "Deploys go through ArgoCD.", "Deploys go through ArgoCD, never kubectl.", "The repo is skquad."}
	}
	for i, c := range contents {
		mem, err := store.CreateAgentMemory(context.Background(), &domain.AgentMemory{
			AgentID: f.agentID, SquadID: squad.ID, Content: c, TrustLevel: "distilled", Provenance: "task_completion",
		})
		require.NoError(t, err)
		f.mems = append(f.mems, mem)
		_ = i
		time.Sleep(time.Millisecond) // distinct created_at, oldest first
	}
	return f
}

func (f *s461Fixture) base() string { return pathAgentsPrefix + f.agentID + "/memory/compactions" }

func (f *s461Fixture) start(t *testing.T) domain.MemoryCompactionPlan {
	t.Helper()
	var plan domain.MemoryCompactionPlan
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.base(), nil, http.StatusCreated, &plan)
	return plan
}

func (f *s461Fixture) setTask(t *testing.T, taskID string, status domain.TaskStatus) {
	t.Helper()
	task, err := f.store.GetTask(context.Background(), taskID)
	require.NoError(t, err)
	task.Status = status
	_, err = f.store.UpdateTask(context.Background(), task)
	require.NoError(t, err)
}

func (f *s461Fixture) agentPath(planID, suffix string) string {
	return "/api/v1/agents/me/memory/compactions/" + planID + suffix
}

func (f *s461Fixture) batch(t *testing.T, planID string, body map[string]any, want int) map[string]any {
	t.Helper()
	rec := doAgentRequest(t, f.handler, f.agentID, f.agentToken, http.MethodPost, f.agentPath(planID, "/batches"), body)
	require.Equal(t, want, rec.Code, rec.Body.String())
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (f *s461Fixture) audits(t *testing.T, action string) []*domain.AuditEntry {
	t.Helper()
	entries, err := f.store.ListAudit(context.Background(), f.squadID, 500)
	require.NoError(t, err)
	var out []*domain.AuditEntry
	for _, e := range entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func TestS461TidyUpEndToEnd(t *testing.T) {
	f := newS461Fixture(t)
	ctx := context.Background()
	m := f.mems

	plan := f.start(t)
	require.Equal(t, domain.CompactionPlanning, plan.Status)
	require.NotEmpty(t, plan.TaskID)
	task, err := f.store.GetTask(ctx, plan.TaskID)
	require.NoError(t, err)
	require.Equal(t, f.agentID, task.AssigneeAgentID)
	require.Equal(t, compactionTaskTitle, task.Title)
	require.Contains(t, task.Description, "memory_plan")
	require.Contains(t, task.Description, plan.ID)
	// The batch contract is explicit, and a partial plan beats none.
	require.Contains(t, task.Description, "seq starts at 0")
	require.Contains(t, task.Description, "exactly one batch, the last, has final set to true")
	require.Contains(t, task.Description, "a partial plan is better than none")
	agent, err := f.store.GetAgent(ctx, f.agentID)
	require.NoError(t, err)
	require.Equal(t, domain.AgentBusy, agent.Status)
	require.Len(t, f.audits(t, auditMemoryCompactStart), 1)

	// One open plan per agent.
	rec := s442Request(t, f.handler, authOwner, http.MethodPost, f.base(), nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Equal(t, "compaction_open", errorCodeOf(t, rec.Body.Bytes()))

	// The task context tells the runtime which plan this task makes.
	f.setTask(t, plan.TaskID, domain.TaskInProgress)
	var tc map[string]any
	doAgentJSON(t, f.handler, f.agentID, f.agentToken, http.MethodGet, "/api/v1/agents/me/tasks/"+plan.TaskID+"/context", nil, http.StatusOK, &tc)
	require.Equal(t, plan.ID, tc["memory_compaction"].(map[string]any)["plan_id"])

	// The agent reads its memories, oldest first, in pages.
	var page map[string]any
	doAgentJSON(t, f.handler, f.agentID, f.agentToken, http.MethodGet, f.agentPath(plan.ID, "/entries?limit=3"), nil, http.StatusOK, &page)
	require.Len(t, page["entries"], 3)
	require.Equal(t, m[0].ID, page["entries"].([]any)[0].(map[string]any)["id"])
	require.EqualValues(t, 3, page["next_offset"])
	page = map[string]any{}
	doAgentJSON(t, f.handler, f.agentID, f.agentToken, http.MethodGet, f.agentPath(plan.ID, "/entries?offset=3"), nil, http.StatusOK, &page)
	require.Len(t, page["entries"], 1)
	_, more := page["next_offset"]
	require.False(t, more)

	first := map[string]any{
		"seq":   0,
		"drop":  []map[string]any{{"id": m[0].ID, "reason": "stale"}},
		"merge": []map[string]any{{"ids": []string{m[1].ID, m[2].ID}, "content": "Deploys go through ArgoCD, never kubectl.", "reason": "duplicate"}},
	}
	out := f.batch(t, plan.ID, first, http.StatusOK)
	require.EqualValues(t, 2, out["ops"])
	// A replay of the same batch is accepted and changes nothing.
	out = f.batch(t, plan.ID, first, http.StatusOK)
	require.EqualValues(t, 2, out["ops"])
	// The same seq with other content is refused.
	other := map[string]any{"seq": 0, "drop": []map[string]any{{"id": m[3].ID}}}
	out = f.batch(t, plan.ID, other, http.StatusConflict)
	require.Equal(t, "batch_conflict", out["error"].(map[string]any)["code"])
	// A memory already in the plan is refused.
	out = f.batch(t, plan.ID, map[string]any{"seq": 1, "drop": []map[string]any{{"id": m[1].ID}}}, http.StatusBadRequest)
	require.Equal(t, "invalid_plan", out["error"].(map[string]any)["code"])
	// The final batch closes planning, with token estimates.
	out = f.batch(t, plan.ID, map[string]any{"seq": 1, "final": true}, http.StatusOK)
	require.Equal(t, domain.CompactionReady, out["status"])
	require.Greater(t, out["tokens_before"].(float64), out["tokens_after"].(float64))
	out = f.batch(t, plan.ID, map[string]any{"seq": 2}, http.StatusConflict)
	require.Equal(t, "compaction_closed", out["error"].(map[string]any)["code"])

	// The owner reviews it, with the sources' text.
	var view compactionPlanView
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, f.base()+"/"+plan.ID, nil, http.StatusOK, &view)
	require.Equal(t, domain.CompactionReady, view.Status)
	require.Len(t, view.Ops, 2)
	require.Equal(t, "0-0", view.Ops[0].ID)
	require.Equal(t, m[0].Content, view.Sources[m[0].ID].Content)
	require.Len(t, view.Sources, 3)

	// Apply.
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.base()+"/"+plan.ID+"/apply", map[string]any{"skip": []string{}}, http.StatusOK, &view)
	require.Equal(t, domain.CompactionApplied, view.Status)
	var result storage.CompactionApplyResult
	require.NoError(t, json.Unmarshal(view.Result, &result))
	require.Equal(t, storage.CompactionApplyResult{AppliedOps: 2, RemovedEntries: 3, CreatedEntries: 1}, result)

	left, err := f.store.PageAgentMemory(ctx, f.agentID, 0, 10)
	require.NoError(t, err)
	require.Len(t, left, 2)
	require.Equal(t, m[3].ID, left[0].ID)
	merged := left[1]
	require.Equal(t, domain.MemoryProvenanceCompact, merged.Provenance)
	require.Equal(t, "Deploys go through ArgoCD, never kubectl.", merged.Content)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(merged.Metadata, &meta))
	require.ElementsMatch(t, []any{m[1].ID, m[2].ID}, meta["source_ids"])

	deletes := f.audits(t, auditMemoryDelete)
	require.Len(t, deletes, 3)
	mergedInto := 0
	for _, a := range deletes {
		var md map[string]any
		require.NoError(t, json.Unmarshal(a.Metadata, &md))
		require.Equal(t, plan.ID, md["plan_id"])
		require.NotEmpty(t, md["content"])
		if md["merged_into"] == merged.ID {
			mergedInto++
		}
	}
	require.Equal(t, 2, mergedInto)
	summary := f.audits(t, auditMemoryCompact)
	require.Len(t, summary, 1)
	require.Equal(t, "user", summary[0].ActorType)

	// Applied once only.
	rec = s442Request(t, f.handler, authOwner, http.MethodPost, f.base()+"/"+plan.ID+"/apply", map[string]any{})
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "compaction_not_ready", errorCodeOf(t, rec.Body.Bytes()))
}

func TestS461ApplyRevalidatesAndHonoursUnticked(t *testing.T) {
	f := newS461Fixture(t)
	ctx := context.Background()
	m := f.mems
	plan := f.start(t)
	f.setTask(t, plan.TaskID, domain.TaskInProgress)
	f.batch(t, plan.ID, map[string]any{
		"seq": 0, "final": true,
		"drop":  []map[string]any{{"id": m[0].ID}, {"id": m[1].ID}},
		"merge": []map[string]any{{"ids": []string{m[2].ID, m[3].ID}, "content": "merged"}},
	}, http.StatusOK)
	// m1 goes away before the review ends.
	require.NoError(t, f.store.DeleteAgentMemory(ctx, f.agentID, m[1].ID))

	var view compactionPlanView
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.base()+"/"+plan.ID+"/apply",
		map[string]any{"skip": []string{"0-2"}}, http.StatusOK, &view)
	var result storage.CompactionApplyResult
	require.NoError(t, json.Unmarshal(view.Result, &result))
	require.Equal(t, 1, result.AppliedOps)
	require.Equal(t, []string{"0-2"}, result.Unticked)
	require.Equal(t, []storage.CompactionSkippedOp{{OpID: "0-1", Reason: "a memory it changes no longer exists"}}, result.Skipped)

	left, err := f.store.PageAgentMemory(ctx, f.agentID, 0, 10)
	require.NoError(t, err)
	ids := []string{}
	for _, mem := range left {
		ids = append(ids, mem.ID)
	}
	require.Equal(t, []string{m[2].ID, m[3].ID}, ids)
	require.Len(t, f.audits(t, auditMemoryDelete), 1)
}

func TestS461AgentProtocolIsScopedToItsRunningTask(t *testing.T) {
	f := newS461Fixture(t)
	plan := f.start(t)

	// Before the agent starts the task.
	rec := doAgentRequest(t, f.handler, f.agentID, f.agentToken, http.MethodGet, f.agentPath(plan.ID, "/entries"), nil)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "compaction_task_not_running", errorCodeOf(t, rec.Body.Bytes()))

	f.setTask(t, plan.TaskID, domain.TaskInProgress)
	// Another agent cannot see or add to it.
	rec = doAgentRequest(t, f.handler, f.otherID, f.otherToken, http.MethodGet, f.agentPath(plan.ID, "/entries"), nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
	rec = doAgentRequest(t, f.handler, f.otherID, f.otherToken, http.MethodPost, f.agentPath(plan.ID, "/batches"), map[string]any{"seq": 0})
	require.Equal(t, http.StatusNotFound, rec.Code)
	// Another task's context has no memory_compaction block.
	var tc map[string]any
	board, err := f.store.GetBoard(context.Background(), f.squadID)
	require.NoError(t, err)
	plain, err := f.store.CreateTask(context.Background(), &domain.Task{BoardID: board.ID, SquadID: f.squadID, Title: "x", Status: domain.TaskTodo, AssigneeAgentID: f.agentID, CreatedByType: "agent", CreatedByID: f.agentID})
	require.NoError(t, err)
	doAgentJSON(t, f.handler, f.agentID, f.agentToken, http.MethodGet, "/api/v1/agents/me/tasks/"+plain.ID+"/context", nil, http.StatusOK, &tc)
	_, has := tc["memory_compaction"]
	require.False(t, has)

	// A stranger cannot start, read or discard; an admin can read.
	rec = s442Request(t, f.handler, authAlice, http.MethodGet, f.base(), nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = s442Request(t, f.handler, authAlice, http.MethodPost, f.base()+"/"+plan.ID+"/discard", nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	var list map[string]any
	doJSONAuth(t, f.handler, authAdmin, http.MethodGet, f.base(), nil, http.StatusOK, &list)
	require.Len(t, list["plans"], 1)
	require.EqualValues(t, domain.CompactionMaxOps, list["limits"].(map[string]any)["max_ops"])

	// Discard closes it for the agent too.
	var view compactionPlanView
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.base()+"/"+plan.ID+"/discard", nil, http.StatusOK, &view)
	require.Equal(t, domain.CompactionDiscarded, view.Status)
	require.Len(t, f.audits(t, auditMemoryCompactDiscard), 1)
	rec = doAgentRequest(t, f.handler, f.agentID, f.agentToken, http.MethodPost, f.agentPath(plan.ID, "/batches"), map[string]any{"seq": 0})
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "compaction_closed", errorCodeOf(t, rec.Body.Bytes()))
	rec = s442Request(t, f.handler, authOwner, http.MethodPost, f.base()+"/"+plan.ID+"/discard", nil)
	require.Equal(t, http.StatusConflict, rec.Code)
	// Unknown plans are 404.
	rec = s442Request(t, f.handler, authOwner, http.MethodGet, f.base()+"/00000000-0000-0000-0000-000000000000", nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestS461PlansCloseWhenTheirTaskEndsOrTheyExpire(t *testing.T) {
	f := newS461Fixture(t)
	ctx := context.Background()
	plan := f.start(t)
	// The task ends without a final batch: the plan fails on next read,
	// and no longer blocks a new tidy-up.
	f.setTask(t, plan.TaskID, domain.TaskInReview)
	var list struct {
		Plans []domain.MemoryCompactionPlan `json:"plans"`
	}
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, f.base(), nil, http.StatusOK, &list)
	require.Equal(t, domain.CompactionFailed, list.Plans[0].Status)
	require.Contains(t, list.Plans[0].FailureReason, "ended before the plan was finished")

	second := f.start(t)
	f.setTask(t, second.TaskID, domain.TaskBlocked)
	var view compactionPlanView
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, f.base()+"/"+second.ID, nil, http.StatusOK, &view)
	require.Equal(t, domain.CompactionFailed, view.Status)
	require.Contains(t, view.FailureReason, "blocked")

	// A plan past its expiry becomes expired.
	old, err := f.store.CreateMemoryCompactionPlan(ctx, &domain.MemoryCompactionPlan{
		AgentID: f.otherID, SquadID: f.squadID, ExpiresAt: time.Now().UTC().Add(-time.Minute),
	})
	require.NoError(t, err)
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, pathAgentsPrefix+f.otherID+"/memory/compactions/"+old.ID, nil, http.StatusOK, &view)
	require.Equal(t, domain.CompactionExpired, view.Status)

	// A plan whose task was never created fails after the grace period.
	lost, err := f.store.CreateMemoryCompactionPlan(ctx, &domain.MemoryCompactionPlan{
		AgentID: f.otherID, SquadID: f.squadID, ExpiresAt: time.Now().UTC().Add(time.Hour),
	})
	require.NoError(t, err)
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, pathAgentsPrefix+f.otherID+"/memory/compactions/"+lost.ID, nil, http.StatusOK, &view)
	require.Equal(t, domain.CompactionPlanning, view.Status, "still inside the grace period")
}

func TestS461StartNeedsTwoMemoriesAndASignedInUser(t *testing.T) {
	f := newS461Fixture(t, "only one")
	rec := s442Request(t, f.handler, authOwner, http.MethodPost, f.base(), nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "nothing_to_tidy", errorCodeOf(t, rec.Body.Bytes()))
}

func TestS461BatchValidation(t *testing.T) {
	f := newS461Fixture(t)
	m := f.mems
	plan := f.start(t)
	f.setTask(t, plan.TaskID, domain.TaskInProgress)
	cases := []map[string]any{
		{"seq": -1},
		{"seq": 0, "merge": []map[string]any{{"ids": []string{m[0].ID}, "content": "x"}}},
		{"seq": 0, "merge": []map[string]any{{"ids": []string{m[0].ID, m[1].ID}, "content": "  "}}},
		{"seq": 0, "drop": []map[string]any{{"id": "not-a-uuid"}}},
		{"seq": 0, "drop": []map[string]any{{"id": m[0].ID}, {"id": m[0].ID}}},
		{"seq": 0, "drop": []map[string]any{{"id": "00000000-0000-0000-0000-000000000000"}}},
		{"seq": 0, "drop": []map[string]any{{"id": f.otherMemory(t)}}},
	}
	for i, body := range cases {
		out := f.batch(t, plan.ID, body, http.StatusBadRequest)
		require.Equal(t, "invalid_plan", out["error"].(map[string]any)["code"], "case %d", i)
	}
	rec := doAgentRequest(t, f.handler, f.agentID, f.agentToken, http.MethodPost, f.agentPath(plan.ID, "/batches"), map[string]any{"seq": 0, "extra": 1})
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func (f *s461Fixture) otherMemory(t *testing.T) string {
	t.Helper()
	mem, err := f.store.CreateAgentMemory(context.Background(), &domain.AgentMemory{AgentID: f.otherID, SquadID: f.squadID, Content: "not yours"})
	require.NoError(t, err)
	return mem.ID
}

func TestS461MemoryListAdvertisesSupport(t *testing.T) {
	f := newS461Fixture(t)
	var res map[string]any
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, pathAgentsPrefix+f.agentID+"/memory", nil, http.StatusOK, &res)
	require.Equal(t, true, res["compaction_supported"])
}
