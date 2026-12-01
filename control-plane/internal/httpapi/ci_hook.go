// S-328 (PARITY-P3): CI-to-agent feedback hook.
//
// Two surfaces:
//
//   - PUT /api/v1/agents/me/tasks/{taskID}/ci-link (agent-auth): the
//     assignee declares the git branch its work lands on, so external CI
//     results can be routed back to the task. Assignee-only, like the
//     other task transition endpoints.
//
//   - POST /api/v1/ci/results (static bearer SKQUAD_CI_HOOK_TOKEN, same
//     constant-time pattern as the drift ingest guard): CI posts a PR
//     run's outcome. If the head branch is linked to a task, a thread
//     comment lands on the task — failing job names + run log URL for
//     failures, a short green note for success. Unlinked branches answer
//     200 {"linked": false} so a normal PR never fails CI (the workflow
//     step is fail-open anyway).
//
// Agent wake/notify on CI results is deliberately out of scope (future
// work): this writes thread comments only.
package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// requireCIHookToken guards the CI feedback surface with the dedicated
// CI bearer token. Constant-time compare; never log the token, never
// echo it back. Unconfigured token = 503 (fail closed).
func (s *Server) requireCIHookToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configured := ""
		if s.cfg != nil {
			configured = s.cfg.CIHookToken
		}
		if configured == "" {
			writeError(w, http.StatusServiceUnavailable, "ci_hook_unconfigured", "CI feedback hook has no token configured")
			return
		}
		provided := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(configured)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid CI hook token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// linkCurrentAgentTaskBranch handles PUT /agents/me/tasks/{taskID}/ci-link.
// The assignee declares {repo, branch} for its task; re-linking replaces
// the previous branch. A branch already held by another task is 409.
func (s *Server) linkCurrentAgentTaskBranch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgTaskNotAssigned)
		return
	}
	repo := strings.ToLower(strings.TrimSpace(req.Repo))
	branch := strings.TrimSpace(req.Branch)
	if repo == "" || branch == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "repo and branch are required")
		return
	}
	if len(repo) > 255 || len(branch) > 255 || strings.ContainsAny(branch, " \n\t") {
		writeError(w, http.StatusBadRequest, "bad_request", "repo/branch malformed")
		return
	}
	meta, _ := json.Marshal(map[string]string{"repo": repo, "branch": branch})
	link, err := s.store.UpsertTaskCILink(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.ci_link", "task", taskID, task.SquadID, meta), taskID, repo, branch, principal.Agent.ID)
	if err != nil {
		if errors.Is(err, storage.ErrConflict) {
			writeError(w, http.StatusConflict, "branch_already_linked", "another task already holds this repo/branch link")
			return
		}
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, link)
}

// ciResultRequest is the wire shape POSTed by CI on PR completion.
// repo/branch identify the linked work; status is "success" or
// "failure"; failing_jobs names the failed CI jobs (best-effort —
// empty on failure still yields a usable comment via run_url).
type ciResultRequest struct {
	Repo        string   `json:"repo"`
	Branch      string   `json:"branch"`
	Status      string   `json:"status"`
	RunURL      string   `json:"run_url"`
	RunID       int64    `json:"run_id"`
	Workflow    string   `json:"workflow"`
	FailingJobs []string `json:"failing_jobs"`
}

const (
	ciStatusSuccess = "success"
	ciStatusFailure = "failure"
)

// handleCIResult handles POST /ci/results (guarded by requireCIHookToken).
// Unlinked branches are a silent skip: 200 {"linked": false}. A linked
// task receives a thread-only DELIVERED message (same shape as
// appendTaskThreadEvent) so the task page shows the CI outcome without
// entering the agent's pending inbox.
func (s *Server) handleCIResult(w http.ResponseWriter, r *http.Request) {
	var req ciResultRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	repo := strings.ToLower(strings.TrimSpace(req.Repo))
	branch := strings.TrimSpace(req.Branch)
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if repo == "" || branch == "" || (status != ciStatusSuccess && status != ciStatusFailure) {
		writeError(w, http.StatusBadRequest, "bad_request", `repo and branch are required; status must be "success" or "failure"`)
		return
	}
	link, err := s.store.GetTaskByCILink(r.Context(), repo, branch)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"linked": false})
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	task, err := s.store.GetTask(r.Context(), link.TaskID)
	if err != nil {
		// Link outlived its task (should cascade; be honest anyway).
		writeJSON(w, http.StatusOK, map[string]any{"linked": false})
		return
	}

	text := ciResultComment(repo, branch, status, req)
	// Thread-only, DELIVERED — never the pending inbox. Addressed to the
	// current assignee, falling back to the agent that declared the link
	// (the task may have been unassigned since).
	toAgent := task.AssigneeAgentID
	if toAgent == "" {
		toAgent = link.AgentID
	}
	payload, _ := json.Marshal(map[string]string{"message": text, "task_id": task.ID, "ci_status": status})
	if _, err := s.store.CreateMessage(r.Context(), &domain.Message{
		FromType:  "agent",
		FromID:    link.AgentID,
		ToAgentID: toAgent,
		SquadID:   task.SquadID,
		Type:      domain.MessageReply,
		Payload:   payload,
		Status:    domain.MessageDelivered,
	}); err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"linked": true, "task_id": task.ID})
}

// ciResultComment renders the task-thread line for one CI outcome.
func ciResultComment(repo, branch, status string, req ciResultRequest) string {
	runLabel := strings.TrimSpace(req.RunURL)
	if runLabel == "" && req.RunID > 0 {
		runLabel = fmt.Sprintf("run %d", req.RunID)
	}
	if status == ciStatusSuccess {
		return fmt.Sprintf("✅ CI green on `%s` (%s). Run: %s", branch, repo, runLabel)
	}
	jobs := make([]string, 0, len(req.FailingJobs))
	for _, j := range req.FailingJobs {
		if j = strings.TrimSpace(j); j != "" {
			jobs = append(jobs, j)
		}
	}
	if len(jobs) == 0 {
		return fmt.Sprintf("❌ CI failed on `%s` (%s). Run: %s", branch, repo, runLabel)
	}
	return fmt.Sprintf("❌ CI failed on `%s` (%s) — failing jobs: %s. Run: %s", branch, repo, strings.Join(jobs, ", "), runLabel)
}
