// S-332 tests: workspace file API. A fake exec client records every
// argv and replays canned stdout, so the tests lock the command shapes
// (argv, no shell), the /workspace jail, error mapping (asleep 409,
// missing 404), authority (squad owner only) and streaming upload.

package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type wsCall struct {
	cmd   []string
	stdin string
}

type fakeWsExec struct {
	calls   []wsCall
	out     map[string]string // stdout keyed by argv[0]
	err     error
	errOnce error
	stdinCh string
}

func (f *fakeWsExec) ExecInAgentPod(_ context.Context, _ string, cmd []string, stdin io.Reader, stdout, _ io.Writer) error {
	rec := wsCall{cmd: cmd}
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		rec.stdin = string(b)
	}
	f.calls = append(f.calls, rec)
	if f.errOnce != nil {
		err := f.errOnce
		f.errOnce = nil
		return err
	}
	if f.err != nil {
		return f.err
	}
	if stdout != nil && f.out != nil {
		if s, ok := f.out[cmd[0]]; ok {
			_, _ = io.WriteString(stdout, s)
		}
	}
	return nil
}

func wsHarness(t *testing.T, exec AgentWorkspaceExec) (http.Handler, string, string) {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	handler := NewWithWorkspaceExec(cfg, store, headerOIDC{
		authAdmin: {Email: "admin@example.com", Name: "Admin"},
		authAlice: {Email: aliceEmail, Name: "Alice"},
		authBob:   {Email: "bob@example.com", Name: "Bob"},
	}, exec)
	promoteAdmin(t, store, handler, authAdmin)
	var squad domain.Squad
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquads, map[string]any{"name": "ws-squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "ws-agent"}, http.StatusCreated, &agent)
	return handler, agent.ID, squad.ID
}

func wsPath(agentID string, query string) string {
	return "/api/v1/agents/" + agentID + "/workspace" + query
}

func wsRawAuth(t *testing.T, handler http.Handler, authz, method, path string, body string, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", authz)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	t.Logf("%s %s -> %d", method, path, rr.Code)
	return rr
}

func TestWorkspaceListParsesAndSorts(t *testing.T) {
	fake := &fakeWsExec{out: map[string]string{
		"find": "/workspace|0|1700000000|workspace\x00f|12|1700000001|beta.txt\x00d|0|1700000002|notes\x00",
	}}
	handler, agentID, _ := wsHarness(t, fake)
	var res struct {
		Path    string           `json:"path"`
		Entries []workspaceEntry `json:"entries"`
	}
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, "?path=notes/.."), nil, http.StatusOK, &res)
	require.Equal(t, "/", res.Path)
	require.Len(t, fake.calls, 1)
	require.Equal(t, "find", fake.calls[0].cmd[0])
	require.Equal(t, "/workspace", fake.calls[0].cmd[1])
	// The -printf format must carry find's own \0 escape (backslash +
	// zero), never a raw NUL byte: argv elements cannot contain NUL, and
	// a raw one makes the runtime exec fail with exit 255 (live bug: the
	// UI's first call — the listing — failed for every agent).
	require.NotContains(t, fake.calls[0].cmd[5], "\x00")
	require.Contains(t, fake.calls[0].cmd[5], "\\0")
	// dirs first, then name order; self record dropped
	require.Equal(t, []string{"notes", "beta.txt"}, []string{res.Entries[0].Name, res.Entries[1].Name})
	require.Equal(t, "dir", res.Entries[0].Type)
	require.Equal(t, int64(12), res.Entries[1].Size)
}

func TestWorkspacePathJail(t *testing.T) {
	fake := &fakeWsExec{out: map[string]string{"find": "/workspace/etc|0|1|etc\x00"}}
	handler, agentID, _ := wsHarness(t, fake)
	var jailRes map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, "?path=../../../../etc"), nil, http.StatusOK, &jailRes)
	require.Equal(t, "/workspace/etc", fake.calls[0].cmd[1])
}

func TestWorkspaceDownload(t *testing.T) {
	fake := &fakeWsExec{out: map[string]string{"stat": "5\n", "cat": "hello"}}
	handler, agentID, _ := wsHarness(t, fake)
	rr := wsRawAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, "/content?path=notes/a.txt"), "", http.StatusOK)
	require.Equal(t, "hello", rr.Body.String())
	require.Contains(t, rr.Header().Get("Content-Disposition"), "a.txt")
	require.Equal(t, "5", rr.Header().Get("Content-Length"))
	require.Equal(t, []string{"stat", "-c", "%s", "--", "/workspace/notes/a.txt"}, fake.calls[0].cmd)
	require.Equal(t, []string{"cat", "--", "/workspace/notes/a.txt"}, fake.calls[1].cmd)
}

func TestWorkspaceUploadCreatesParentsAndStreams(t *testing.T) {
	fake := &fakeWsExec{}
	handler, agentID, _ := wsHarness(t, fake)
	rr := wsRawAuth(t, handler, authAlice, http.MethodPut, wsPath(agentID, "/content?path=out/deep/report.csv"), "a,b\n1,2\n", http.StatusCreated)
	require.Contains(t, rr.Body.String(), "out/deep/report.csv")
	require.Equal(t, []string{"mkdir", "-p", "--", "/workspace/out/deep"}, fake.calls[0].cmd)
	require.Equal(t, []string{"tee", "--", "/workspace/out/deep/report.csv"}, fake.calls[1].cmd)
	require.Equal(t, "a,b\n1,2\n", fake.calls[1].stdin)
}

func TestWorkspaceMutations(t *testing.T) {
	fake := &fakeWsExec{}
	handler, agentID, _ := wsHarness(t, fake)
	var mutRes map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodPost, wsPath(agentID, "/mkdir"), map[string]any{"path": "new/dir"}, http.StatusCreated, &mutRes)
	require.Equal(t, []string{"mkdir", "-p", "--", "/workspace/new/dir"}, fake.calls[0].cmd)

	doJSONAuth(t, handler, authAlice, http.MethodPost, wsPath(agentID, "/move"), map[string]any{"from": "a.txt", "to": "b.txt"}, http.StatusOK, &mutRes)
	require.Equal(t, []string{"mv", "--", "/workspace/a.txt", "/workspace/b.txt"}, fake.calls[1].cmd)

	doJSONAuth(t, handler, authAlice, http.MethodPost, wsPath(agentID, "/copy"), map[string]any{"from": "a.txt", "to": "c.txt"}, http.StatusOK, &mutRes)
	require.Equal(t, []string{"cp", "-r", "--", "/workspace/a.txt", "/workspace/c.txt"}, fake.calls[2].cmd)

	var delRes map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodDelete, wsPath(agentID, "?path=old"), nil, http.StatusOK, &delRes)
	require.Equal(t, []string{"rm", "-rf", "--", "/workspace/old"}, fake.calls[3].cmd)
}

func TestWorkspaceDeleteRootRefused(t *testing.T) {
	fake := &fakeWsExec{}
	handler, agentID, _ := wsHarness(t, fake)
	var out map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodDelete, wsPath(agentID, "?path=/"), nil, http.StatusBadRequest, &out)
	require.Empty(t, fake.calls)
}

func TestWorkspaceAsleepAgent(t *testing.T) {
	// WS-LEASE: asleep is no longer a 409 dead end — the CP force-stamps
	// the browse lease (operator wakes the pod) and answers 202 waking.
	fake := &wsLeaseFake{fakeWsExec: &fakeWsExec{err: kube.ErrNoRunningPod}}
	handler, agentID, _ := wsHarness(t, fake)
	var out map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, ""), nil, http.StatusAccepted, &out)
	require.Equal(t, "waking", out["status"])
	require.Equal(t, "agent_waking", out["code"])
	require.NotEmpty(t, fake.patched, "wake path must stamp the lease")
	require.True(t, fake.patched[0].After(time.Now()), "lease must be in the future")
}

func TestWorkspaceLeaseTouchedAndThrottled(t *testing.T) {
	fake := &wsLeaseFake{fakeWsExec: &fakeWsExec{out: map[string]string{"find": ""}}}
	handler, agentID, _ := wsHarness(t, fake)
	var out map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, ""), nil, http.StatusOK, &out)
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, ""), nil, http.StatusOK, &out)
	require.Len(t, fake.patched, 1, "throttled: two rapid browses patch the lease once")
}

// wsLeaseFake wraps fakeWsExec and records browse-lease patches.
type wsLeaseFake struct {
	*fakeWsExec
	patched []time.Time
}

func (f *wsLeaseFake) PatchWorkspaceLease(_ context.Context, _ string, until time.Time) error {
	f.patched = append(f.patched, until)
	return nil
}

func TestWorkspaceMissingPathMaps404(t *testing.T) {
	fake := &fakeWsExec{errOnce: &wsErr{msg: "stat: cannot statx '/workspace/x': No such file or directory"}}
	handler, agentID, _ := wsHarness(t, fake)
	var out map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, "/content?path=x"), nil, http.StatusNotFound, &out)
}

// wsErr is a plain error type whose message mimics in-pod tooling.
type wsErr struct{ msg string }

func (e *wsErr) Error() string { return e.msg }

func TestWorkspaceNonOwnerForbidden(t *testing.T) {
	fake := &fakeWsExec{}
	handler, agentID, _ := wsHarness(t, fake)
	var forbRes map[string]any
	doJSONAuth(t, handler, authBob, http.MethodGet, wsPath(agentID, ""), nil, http.StatusForbidden, &forbRes)
	require.Empty(t, fake.calls)
}

func TestWorkspaceExecUnconfigured(t *testing.T) {
	// nil exec: handlers must 503, not panic.
	handler, agentID, _ := wsHarness(t, nil)
	var unconfRes map[string]any
	doJSONAuth(t, handler, authAlice, http.MethodGet, wsPath(agentID, ""), nil, http.StatusServiceUnavailable, &unconfRes)
}
