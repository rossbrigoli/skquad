// S-328 (PARITY-P3) tests: the CI feedback hook — agent-auth branch
// linkage (guards, replace semantics) and the bearer-guarded CI result
// surface (auth, silent skip for unlinked branches, task-thread
// comments for failures and green runs).
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const ciHookTestToken = "ci-hook-test-token"

// ciHookSetup is agentRuntimeSetup with the CI hook token configured.
func ciHookSetup(t *testing.T) (http.Handler, *storage.MemoryStore, domain.Squad, domain.Agent, string) {
	t.Helper()
	store := storage.NewMemoryStore()
	crWriter := &fakeCRWriter{}
	cfg := testConfig()
	cfg.CIHookToken = ciHookTestToken
	handler := NewWithCRWriter(cfg, store, crWriter)

	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "CI Hook Squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "worker"}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	credential := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, credential)
	return handler, store, squad, agent, credential
}

func ciHookNewTask(t *testing.T, handler http.Handler, squad domain.Squad, assigneeID string) domain.Task {
	t.Helper()
	var task domain.Task
	body := map[string]any{"title": "CI hook task"}
	if assigneeID != "" {
		body["assignee_agent_id"] = assigneeID
	}
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, body, http.StatusCreated, &task)
	return task
}

func ciHookPost(t *testing.T, handler http.Handler, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	return doRaw(t, handler, http.MethodPost, "/api/v1/ci/results", string(payload), "Bearer "+token)
}

// ciHookThreadTexts returns the CI-hook message texts for an agent
// (payloads carrying ci_status — task lifecycle events are ignored).
func ciHookThreadTexts(t *testing.T, store *storage.MemoryStore, agentID string) []string {
	t.Helper()
	msgs, err := store.ListAgentMessageHistory(context.Background(), agentID)
	require.NoError(t, err)
	texts := []string{}
	for _, m := range msgs {
		var p map[string]string
		if err := json.Unmarshal(m.Payload, &p); err != nil {
			continue
		}
		if p["ci_status"] != "" && p["message"] != "" {
			texts = append(texts, p["message"])
		}
	}
	return texts
}

func TestCILinkGuardsAndReplace(t *testing.T) {
	t.Parallel()
	handler, _, squad, agent, credential := ciHookSetup(t)

	// Unknown task → 404.
	var body map[string]map[string]string
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+"does-not-exist/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad", "branch": "feat/x"}, http.StatusNotFound, &body)
	require.Equal(t, "not_found", body["error"]["code"])

	// Unassigned task → 403 (assignee-only, like the other transitions).
	unassigned := ciHookNewTask(t, handler, squad, "")
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+unassigned.ID+"/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad", "branch": "feat/x"}, http.StatusForbidden, &body)
	require.Equal(t, "forbidden", body["error"]["code"])

	task := ciHookNewTask(t, handler, squad, agent.ID)

	// Missing branch → 400.
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+task.ID+"/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad"}, http.StatusBadRequest, &body)
	require.Equal(t, "bad_request", body["error"]["code"])

	// Valid link; repo is normalized to lowercase.
	var link domain.TaskCILink
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+task.ID+"/ci-link",
		map[string]any{"repo": "RossBrigoli/SKQuad", "branch": "Feat/X"}, http.StatusOK, &link)
	require.Equal(t, task.ID, link.TaskID)
	require.Equal(t, "rossbrigoli/skquad", link.Repo)
	require.Equal(t, "Feat/X", link.Branch)
	require.Equal(t, agent.ID, link.AgentID)

	// A second task cannot steal the same branch.
	other := ciHookNewTask(t, handler, squad, agent.ID)
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+other.ID+"/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad", "branch": "Feat/X"}, http.StatusConflict, &body)
	require.Equal(t, "branch_already_linked", body["error"]["code"])

	// Re-link replaces: the old branch stops resolving, the new one works.
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+task.ID+"/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad", "branch": "feat/y"}, http.StatusOK, &link)

	unlinked := ciHookPost(t, handler, ciHookTestToken, map[string]any{
		"repo": "rossbrigoli/skquad", "branch": "Feat/X", "status": "success",
	})
	require.Equal(t, http.StatusOK, unlinked.Code)
	require.Contains(t, unlinked.Body.String(), `"linked":false`)

	linked := ciHookPost(t, handler, ciHookTestToken, map[string]any{
		"repo": "rossbrigoli/skquad", "branch": "feat/y", "status": "success", "run_url": "https://example.test/run/1",
	})
	require.Equal(t, http.StatusOK, linked.Code)
	require.Contains(t, linked.Body.String(), task.ID)
}

func TestCIHookAuthAndValidation(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := ciHookSetup(t)

	good := map[string]any{"repo": "rossbrigoli/skquad", "branch": "feat/x", "status": "success"}

	rec := ciHookPost(t, handler, "", good)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = ciHookPost(t, handler, "wrong-token", good)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "unauthorized", errorEnvelope(t, rec)["code"])

	rec = ciHookPost(t, handler, ciHookTestToken, map[string]any{"repo": "r", "branch": "b", "status": "green"})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "bad_request", errorEnvelope(t, rec)["code"])

	// Unlinked branch is a silent skip, not an error.
	rec = ciHookPost(t, handler, ciHookTestToken, good)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"linked":false`)
}

func TestCIHookCommentsOnLinkedTask(t *testing.T) {
	t.Parallel()
	handler, store, squad, agent, credential := ciHookSetup(t)
	task := ciHookNewTask(t, handler, squad, agent.ID)
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPut, pathMyTasksPrefix+task.ID+"/ci-link",
		map[string]any{"repo": "rossbrigoli/skquad", "branch": "feat/ci-hook"}, http.StatusOK, &domain.TaskCILink{})

	// Failing run: comment names the failing jobs and the run URL.
	rec := ciHookPost(t, handler, ciHookTestToken, map[string]any{
		"repo": "rossbrigoli/skquad", "branch": "feat/ci-hook", "status": "failure",
		"run_url":      "https://github.com/rossbrigoli/skquad/actions/runs/42",
		"failing_jobs": []string{"Control plane", "Web"},
	})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), task.ID)

	texts := ciHookThreadTexts(t, store, agent.ID)
	require.Len(t, texts, 1)
	require.Contains(t, texts[0], "CI failed")
	require.Contains(t, texts[0], "Control plane, Web")
	require.Contains(t, texts[0], "https://github.com/rossbrigoli/skquad/actions/runs/42")
	require.Contains(t, texts[0], "feat/ci-hook")

	// Green run: short green note.
	rec = ciHookPost(t, handler, ciHookTestToken, map[string]any{
		"repo": "rossbrigoli/skquad", "branch": "feat/ci-hook", "status": "success",
		"run_url": "https://github.com/rossbrigoli/skquad/actions/runs/43",
	})
	require.Equal(t, http.StatusOK, rec.Code)

	texts = ciHookThreadTexts(t, store, agent.ID)
	require.Len(t, texts, 2)
	require.Contains(t, texts[1], "CI green")
	require.Contains(t, texts[1], "runs/43")

	// Thread-only: DELIVERED messages never enter the pending inbox.
	msgs, err := store.ListAgentMessageHistory(context.Background(), agent.ID)
	require.NoError(t, err)
	for _, m := range msgs {
		if !strings.Contains(string(m.Payload), "ci_status") {
			continue
		}
		require.Equal(t, domain.MessageDelivered, m.Status)
		require.Contains(t, string(m.Payload), task.ID)
	}
	// The failure comment carries no secrets: only the fields CI sent.
	require.False(t, strings.Contains(strings.Join(texts, "\n"), ciHookTestToken))
}
