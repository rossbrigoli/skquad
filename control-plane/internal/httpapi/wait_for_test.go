package httpapi

// S-330 tests: the wait_for poller (match/expiry/failure/re-arm,
// canonical wake path) and the agent-scoped REST surface (CRUD, authz,
// validation, maxActiveWaits).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func waitStoreSetup(t *testing.T) (*storage.MemoryStore, *domain.Squad, *domain.Agent) {
	t.Helper()
	ctx := context.Background()
	store := storage.NewMemoryStore()
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "wait-squad"})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "waiter", Status: domain.AgentIdle})
	require.NoError(t, err)
	return store, squad, agent
}

func newTestWait(t *testing.T, agent *domain.Agent, doneWhen map[string]any) *domain.Wait {
	t.Helper()
	spec, err := json.Marshal(doneWhen)
	require.NoError(t, err)
	now := time.Now().UTC()
	return &domain.Wait{
		AgentID:         agent.ID,
		SquadID:         agent.SquadID,
		Title:           "ci green",
		URL:             "https://checks.example/api/status",
		IntervalSeconds: 600,
		Deadline:        now.Add(time.Hour),
		DoneWhen:        spec,
		Enabled:         true,
		NextCheckAt:     now.Add(-time.Minute),
		CreatedByType:   "agent",
		CreatedByID:     agent.ID,
	}
}

func staticFetcher(status int, body string) waitFetcher {
	return func(context.Context, string, string) (int, []byte, error) {
		return status, []byte(body), nil
	}
}

func TestWaitTickMatchFiresWake(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	w, err := store.CreateWait(ctx, newTestWait(t, agent, map[string]any{"json_field": "status", "equals": "success"}))
	require.NoError(t, err)

	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(200, `{"status":"success","n":3}`))
	require.NoError(t, err)
	require.Equal(t, 1, fired)

	// Canonical wake path: task materialized + busy mirror.
	tasks, err := store.ListAgentTasks(ctx, agent.ID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Contains(t, tasks[0].Title, "Wait resolved")
	require.Contains(t, tasks[0].Description, "Condition matched")
	agentNow, err := store.GetAgent(ctx, agent.ID)
	require.NoError(t, err)
	require.Equal(t, domain.AgentBusy, agentNow.Status)

	// The wait is disabled with the outcome recorded.
	stored, err := store.GetWait(ctx, w.ID)
	require.NoError(t, err)
	require.False(t, stored.Enabled)
	require.Equal(t, domain.WaitStatusMatched, stored.LastCheckStatus)
	require.Contains(t, stored.ResultSnippet, "success")

	// A second tick fires nothing.
	fired, err = TickWaitsOnce(ctx, store, now, staticFetcher(200, `{"status":"success"}`))
	require.NoError(t, err)
	require.Equal(t, 0, fired)
}

func TestWaitTickNoMatchReArms(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	w, err := store.CreateWait(ctx, newTestWait(t, agent, map[string]any{"json_field": "status", "equals": "success"}))
	require.NoError(t, err)

	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(200, `{"status":"in_progress"}`))
	require.NoError(t, err)
	require.Equal(t, 0, fired)

	stored, err := store.GetWait(ctx, w.ID)
	require.NoError(t, err)
	require.True(t, stored.Enabled)
	require.Equal(t, domain.WaitStatusPending, stored.LastCheckStatus)
	require.True(t, stored.NextCheckAt.After(now))
	tasks, err := store.ListAgentTasks(ctx, agent.ID)
	require.NoError(t, err)
	require.Empty(t, tasks)
}

func TestWaitTickContainsMatch(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	_, err := store.CreateWait(ctx, newTestWait(t, agent, map[string]any{"contains": "BUILD SUCCESS"}))
	require.NoError(t, err)
	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(200, "log line\nBUILD SUCCESS in 42s\n"))
	require.NoError(t, err)
	require.Equal(t, 1, fired)
}

func TestWaitTickNon2xxIsNotMatch(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	_, err := store.CreateWait(ctx, newTestWait(t, agent, map[string]any{"contains": "error"}))
	require.NoError(t, err)
	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(500, "error: boom"))
	require.NoError(t, err)
	require.Equal(t, 0, fired)
}

func TestWaitTickExpiryFiresWake(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	w := newTestWait(t, agent, map[string]any{"json_field": "status", "equals": "success"})
	w.Deadline = now.Add(-time.Minute) // already past due
	_, err := store.CreateWait(ctx, w)
	require.NoError(t, err)

	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(200, `{"status":"in_progress"}`))
	require.NoError(t, err)
	require.Equal(t, 1, fired)

	tasks, err := store.ListAgentTasks(ctx, agent.ID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Contains(t, tasks[0].Title, "Wait expired")
}

func TestWaitTickFailureCapDisables(t *testing.T) {
	store, _, agent := waitStoreSetup(t)
	ctx := context.Background()
	_, err := store.CreateWait(ctx, newTestWait(t, agent, map[string]any{"json_field": "status", "equals": "success"}))
	require.NoError(t, err)

	boom := func(context.Context, string, string) (int, []byte, error) {
		return 0, nil, errors.New("dial: no route to host")
	}
	base := time.Now().UTC().Add(-time.Minute)
	for i := 0; i < maxWaitFailures; i++ {
		// Each failed claim pushes next_check_at to now+safetyNet; step
		// past it so the wait is due again next iteration.
		now := base.Add(time.Duration(i) * (waitClaimSafetyNet + time.Minute))
		fired, err := TickWaitsOnce(ctx, store, now, boom)
		require.NoError(t, err)
		require.Equal(t, 0, fired)
	}
	listed, err := store.ListWaits(ctx, agent.ID)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.False(t, listed[0].Enabled)
	require.Contains(t, listed[0].DisabledReason, "consecutive failures")
}

func TestWaitFireLinksTaskThreadNote(t *testing.T) {
	store, squad, agent := waitStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	board, err := store.GetBoard(ctx, squad.ID)
	require.NoError(t, err)
	task, err := store.CreateTask(ctx, &domain.Task{
		BoardID: board.ID, SquadID: squad.ID, Title: "parent task",
		Status: domain.TaskTodo, AssigneeAgentID: agent.ID,
	})
	require.NoError(t, err)

	w := newTestWait(t, agent, map[string]any{"json_field": "ok", "equals": "true"})
	w.TaskID = task.ID
	_, err = store.CreateWait(ctx, w)
	require.NoError(t, err)

	fired, err := TickWaitsOnce(ctx, store, now, staticFetcher(200, `{"ok":true}`))
	require.NoError(t, err)
	require.Equal(t, 1, fired)

	msgs, err := store.ListAgentMessageHistory(ctx, agent.ID)
	require.NoError(t, err)
	var noted bool
	for _, m := range msgs {
		if m.Type == domain.MessageReply && m.Status == domain.MessageDelivered {
			var payload map[string]string
			require.NoError(t, json.Unmarshal(m.Payload, &payload))
			if payload["task_id"] == task.ID {
				noted = true
			}
		}
	}
	require.True(t, noted, "linked task must receive a thread note")
}

// --- REST API ------------------------------------------------------------

const pathWaits = "/api/v1/agents/me/waits"

func waitAPISetup(t *testing.T, squadName string) (http.Handler, *storage.MemoryStore, domain.Squad, domain.Agent, string) {
	t.Helper()
	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": squadName}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "waiter"}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, credential)
	return handler, store, squad, agent, credential
}

func waitBody(over map[string]any) map[string]any {
	body := map[string]any{
		"title":            "ci green",
		"url":              "https://checks.example/api/status",
		"interval_seconds": 600,
		"deadline":         time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
		"done_when":        map[string]any{"json_field": "status", "equals": "success"},
	}
	for k, v := range over {
		body[k] = v
	}
	return body
}

func TestWaitAPILifecycle(t *testing.T) {
	handler, _, _, agent, credential := waitAPISetup(t, "wait-api")
	var created domain.Wait
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathWaits, waitBody(nil), http.StatusCreated, &created)
	require.NotEmpty(t, created.ID)
	require.True(t, created.Enabled)

	var listed struct {
		Waits []domain.Wait `json:"waits"`
	}
	doAgentJSON(t, handler, agent.ID, credential, http.MethodGet, pathWaits, nil, http.StatusOK, &listed)
	require.Len(t, listed.Waits, 1)

	rec := doAgentRequest(t, handler, agent.ID, credential, http.MethodDelete, pathWaits+"/"+created.ID, nil)
	require.Equal(t, http.StatusNoContent, rec.Code)
}

func TestWaitAPIBearerNeverEchoed(t *testing.T) {
	handler, _, _, agent, credential := waitAPISetup(t, "wait-bearer")
	body := waitBody(map[string]any{"bearer": "ghp_secrettoken"})
	var created domain.Wait
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathWaits, body, http.StatusCreated, &created)
	require.NotContains(t, created.URL, "ghp_secrettoken")
	raw, err := json.Marshal(created)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "ghp_secrettoken")
}

func TestWaitAPIValidation(t *testing.T) {
	handler, _, _, agent, credential := waitAPISetup(t, "wait-valid")
	post := func(body map[string]any) int {
		return doAgentRequest(t, handler, agent.ID, credential, http.MethodPost, pathWaits, body).Code
	}
	// http:// not allowed.
	require.Equal(t, http.StatusBadRequest, post(waitBody(map[string]any{"url": "http://checks.example/x"})))
	// Interval below the 10-minute floor (Ross policy: short waits stay agent-side).
	require.Equal(t, http.StatusBadRequest, post(waitBody(map[string]any{"interval_seconds": 300})))
	// Deadline beyond 30 days.
	require.Equal(t, http.StatusBadRequest, post(waitBody(map[string]any{
		"deadline": time.Now().UTC().Add(40 * 24 * time.Hour).Format(time.RFC3339),
	})))
	// done_when without a condition clause.
	require.Equal(t, http.StatusBadRequest, post(waitBody(map[string]any{"done_when": map[string]any{}})))
	// json_field without equals.
	require.Equal(t, http.StatusBadRequest, post(waitBody(map[string]any{
		"done_when": map[string]any{"json_field": "status"},
	})))
	// Valid body passes.
	require.Equal(t, http.StatusCreated, post(waitBody(nil)))
}

func TestWaitAPIMaxActiveWaits(t *testing.T) {
	handler, _, _, agent, credential := waitAPISetup(t, "wait-cap")
	// Default cap (maxActiveWaits omitted from the memory-store seed
	// policy) is defaultMaxActiveWaits; fill it, then expect rejection.
	for i := 0; i < defaultMaxActiveWaits; i++ {
		rec := doAgentRequest(t, handler, agent.ID, credential, http.MethodPost, pathWaits, waitBody(nil))
		require.Equal(t, http.StatusCreated, rec.Code)
	}
	rec := doAgentRequest(t, handler, agent.ID, credential, http.MethodPost, pathWaits, waitBody(nil))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "too_many_active_waits")
}

func TestWaitAPIAuthzCrossAgentDenied(t *testing.T) {
	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := NewWithCRWriter(testConfig(), store, crWriter)
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "wait-authz"}, http.StatusCreated, &squad)
	mkAgent := func(name string) (domain.Agent, string) {
		var a domain.Agent
		doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": name}, http.StatusCreated, &a)
		var id domain.AgentIdentity
		doJSON(t, handler, http.MethodPost, pathAgentsPrefix+a.ID+pathIdentity, nil, http.StatusCreated, &id)
		return a, crWriter.credentialTokens[id.CredentialRef]
	}
	agentA, credA := mkAgent("owner")
	agentB, credB := mkAgent("looper")

	var created domain.Wait
	doAgentJSON(t, handler, agentA.ID, credA, http.MethodPost, pathWaits, waitBody(nil), http.StatusCreated, &created)

	rec := doAgentRequest(t, handler, agentB.ID, credB, http.MethodDelete, pathWaits+"/"+created.ID, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = doAgentRequest(t, handler, agentB.ID, credB, http.MethodGet, pathWaits+"/"+created.ID, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

func TestWaitAPIInvalidTaskLinkRejected(t *testing.T) {
	handler, _, _, agent, credential := waitAPISetup(t, "wait-task")
	rec := doAgentRequest(t, handler, agent.ID, credential, http.MethodPost, pathWaits,
		waitBody(map[string]any{"task_id": "11111111-1111-4111-8111-111111111111"}))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid_task")
}
