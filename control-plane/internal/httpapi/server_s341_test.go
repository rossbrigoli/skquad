// S-341 (ADR-0016 D9): board.unblock — the assignee-scoped blocked → to-do
// recovery path (capped, audited, owner-notified) plus the platform-admin
// override on the human move/dependency endpoints.
package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

const pathUnblock = "/unblock"

// doAuthStatus fires an authenticated request expecting a bodiless status.
func doAuthStatus(t *testing.T, handler http.Handler, authorization, method, path string, wantStatus int) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", authorization)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
}

func (f *s290Fixture) unblock(t *testing.T, taskID string, reason string) *httptest.ResponseRecorder {
	t.Helper()
	return doAgentRequest(t, f.handler, f.agent.ID, f.credential, http.MethodPost,
		pathMyTasksPrefix+taskID+pathUnblock, map[string]any{"reason": reason})
}

// TestS341UnblockHappyPath: claim → block → unblock returns the task to
// TO DO with the terminal result fields cleared, and the same agent can
// re-claim it through the normal claim path.
func TestS341UnblockHappyPath(t *testing.T) {
	f := newS290Fixture(t, "s341-happy")
	f.newTask(t, "incident work", domain.TaskTodo)
	claimed := f.claim(t)
	f.block(t, claimed, "platform incident: prompt fetch returns 500")

	var out domain.Task
	doAgentJSON(t, f.handler, f.agent.ID, f.credential, http.MethodPost,
		pathMyTasksPrefix+claimed.ID+pathUnblock, map[string]any{"reason": "incident fixed, platform healthy"},
		http.StatusOK, &out)
	require.Equal(t, domain.TaskTodo, out.Status)
	require.Empty(t, out.Result)
	require.Empty(t, out.ResultStatus)

	// The assignee re-claims the unblocked task.
	reclaimed := f.claim(t)
	require.Equal(t, claimed.ID, reclaimed.ID)
}

// TestS341UnblockGuards: empty reason → 400, non-blocked status → 409,
// non-assignee agent → 403.
func TestS341UnblockGuards(t *testing.T) {
	f := newS290Fixture(t, "s341-guards")
	f.newTask(t, "guard work", domain.TaskTodo)
	claimed := f.claim(t)
	f.block(t, claimed, "waiting on credentials")

	rec := f.unblock(t, claimed.ID, "   ")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "unblock_reason_required", decodeErrCode(t, rec))

	rec = f.unblock(t, claimed.ID, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// A todo task is not unblockable.
	todo := f.newTask(t, "not-blocked", domain.TaskTodo)
	rec = f.unblock(t, todo.ID, "nothing was blocked")
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "unblock_wrong_status", decodeErrCode(t, rec))

	// A squad mate may not unblock another agent's task.
	mateID, mateCred := f.addSquadMate(t, "s341-mate")
	var forbidden map[string]any
	doAgentJSON(t, f.handler, mateID, mateCred, http.MethodPost,
		pathMyTasksPrefix+claimed.ID+pathUnblock, map[string]any{"reason": "not mine"},
		http.StatusForbidden, &forbidden)
}

// TestS341UnblockCap: unblock_cap_per_day=0 disables agent unblocks
// immediately (429), and the platform default of 3 breaks a flapping
// block/unblock cycle on the fourth unblock.
func TestS341UnblockCap(t *testing.T) {
	t.Run("zero disables", func(t *testing.T) {
		f := newS290Fixture(t, "s341-cap0")
		f.newTask(t, "cap work", domain.TaskTodo)
		f.setBoardPolicy(t, map[string]any{"unblock_cap_per_day": 0})
		claimed := f.claim(t)
		f.block(t, claimed, "blocked once")
		rec := f.unblock(t, claimed.ID, "resolved")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, "unblock_cap_exceeded", decodeErrCode(t, rec))
	})

	t.Run("default three then 429", func(t *testing.T) {
		f := newS290Fixture(t, "s341-cap3")
		f.newTask(t, "flap work", domain.TaskTodo)
		var taskID string
		for i := 0; i < 3; i++ {
			claimed := f.claim(t)
			taskID = claimed.ID
			f.block(t, claimed, "flap")
			rec := f.unblock(t, taskID, "looks resolved")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		}
		claimed := f.claim(t)
		require.Equal(t, taskID, claimed.ID)
		f.block(t, claimed, "flap again")
		rec := f.unblock(t, taskID, "fourth time")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, "unblock_cap_exceeded", decodeErrCode(t, rec))
	})
}

// TestS341BoardPolicyUnblockCapValidation: a negative unblock_cap_per_day
// is rejected by the board-policy PUT.
func TestS341BoardPolicyUnblockCapValidation(t *testing.T) {
	f := newS290Fixture(t, "s341-policy")
	var out map[string]any
	doJSONAuth(t, f.handler, "", http.MethodPut, pathSquadsPrefix+f.squad.ID+"/board-policy",
		map[string]any{"unblock_cap_per_day": -1}, http.StatusBadRequest, &out)
}

// TestS341PlatformAdminMoveAndDependencies: the platform admin may move
// tasks and edit dependencies on a squad they do not own (breakglass
// recovery); a plain non-owner user still gets 403.
func TestS341PlatformAdminMoveAndDependencies(t *testing.T) {
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	handler := NewWithGrantLinter(cfg, store, headerOIDC{
		authAdmin: {Email: "admin@example.com", Name: "Admin"},
		authAlice: {Email: aliceEmail, Name: "Alice"},
		authBob:   {Email: "bob@example.com", Name: "Bob"},
	}, nil)

	// Alice owns the squad and everything in it.
	var squad domain.Squad
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquads, map[string]any{"name": "s341-admin"}, http.StatusCreated, &squad)
	var task domain.Task
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks,
		map[string]any{"title": "incident residue"}, http.StatusCreated, &task)
	var dep domain.Task
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks,
		map[string]any{"title": "prerequisite"}, http.StatusCreated, &dep)

	// Bob (plain user, not the owner, not an admin): move and dependency
	// surgery stay forbidden.
	var discard map[string]any
	doJSONAuth(t, handler, authBob, http.MethodPost, pathTasksPrefix+task.ID+"/move",
		map[string]any{"status": "todo"}, http.StatusForbidden, &discard)
	doJSONAuth(t, handler, authBob, http.MethodPost, pathTasksPrefix+task.ID+"/dependencies",
		map[string]any{"depends_on": dep.ID}, http.StatusForbidden, &discard)

	// Promote Bob to platform admin — the same calls now succeed.
	promoteAdmin(t, store, handler, authBob)

	var moved domain.Task
	doJSONAuth(t, handler, authBob, http.MethodPost, pathTasksPrefix+task.ID+"/move",
		map[string]any{"status": "blocked"}, http.StatusOK, &moved)
	require.Equal(t, domain.TaskBlocked, moved.Status)

	doJSONAuth(t, handler, authBob, http.MethodPost, pathTasksPrefix+task.ID+"/dependencies",
		map[string]any{"depends_on": dep.ID}, http.StatusCreated, &discard)
	doAuthStatus(t, handler, authBob, http.MethodDelete, pathTasksPrefix+task.ID+"/dependencies/"+dep.ID, http.StatusNoContent)
}
