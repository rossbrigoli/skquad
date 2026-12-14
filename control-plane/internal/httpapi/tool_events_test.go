package httpapi

// ADR-0024 D5/D7: the tool-event ingest and read routes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// teStore wraps the memory store so a test can make ingest fail.
type teStore struct {
	*storage.MemoryStore
	failRecord bool
}

func (s *teStore) RecordToolEvents(ctx context.Context, b storage.ToolEventBatch) (*storage.ToolEventsRecorded, error) {
	if s.failRecord {
		return nil, errors.New("database unavailable")
	}
	return s.MemoryStore.RecordToolEvents(ctx, b)
}

type teEnv struct {
	handler    http.Handler
	store      *teStore
	squad      domain.Squad
	agent      domain.Agent
	credential string
	task       domain.Task
	claimed    domain.Task
	crWriter   *fakeCRWriter
}

func newTEEnv(t *testing.T, mutate func(*config.Config)) *teEnv {
	t.Helper()
	cfg := testConfig()
	cfg.ToolEventsEnabled = true
	cfg.ToolEventsExecFailClosed = true
	if mutate != nil {
		mutate(cfg)
	}
	env := &teEnv{store: &teStore{MemoryStore: storage.NewMemoryStore()}, crWriter: &fakeCRWriter{}}
	env.handler = NewWithCRWriter(cfg, env.store, env.crWriter)
	h := env.handler
	doJSON(t, h, http.MethodPost, pathSquads, map[string]any{"name": "tool-events"}, http.StatusCreated, &env.squad)
	doJSON(t, h, http.MethodPost, pathSquadsPrefix+env.squad.ID+pathAgents, map[string]any{"name": "worker"}, http.StatusCreated, &env.agent)
	var identity domain.AgentIdentity
	doJSON(t, h, http.MethodPost, pathAgentsPrefix+env.agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	env.credential = env.crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, env.credential)
	doJSON(t, h, http.MethodPost, pathSquadsPrefix+env.squad.ID+pathBoardTasks, map[string]any{
		"title": "audited task", "assignee_agent_id": env.agent.ID,
	}, http.StatusCreated, &env.task)
	doAgentJSON(t, h, env.agent.ID, env.credential, http.MethodPost, "/api/v1/agents/me/tasks/claim", nil, http.StatusOK, &env.claimed)
	require.NotEmpty(t, env.claimed.ExecutionID)
	return env
}

func (e *teEnv) path() string { return pathMyTasksPrefix + e.task.ID + "/tool-events" }

func (e *teEnv) envelope(events ...any) map[string]any {
	return map[string]any{"v": 1, "execution_id": e.claimed.ExecutionID, "fencing_token": e.claimed.FencingToken, "events": events}
}

// post sends a raw body as the env's agent.
func (e *teEnv) post(t *testing.T, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set(headerContentType, jsonContentType)
	req.Header.Set("X-Skquad-Agent-ID", e.agent.ID)
	req.Header.Set("Authorization", "Bearer "+e.credential)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *teEnv) postJSON(t *testing.T, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return e.post(t, e.path(), raw)
}

type ingestAnswer struct {
	Stored     []int  `json:"stored"`
	Duplicates []int  `json:"duplicates"`
	Invalid    int    `json:"invalid"`
	Capped     int    `json:"capped"`
	ExecMode   string `json:"exec_mode"`
}

func decodeIngest(t *testing.T, rec *httptest.ResponseRecorder) ingestAnswer {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var a ingestAnswer
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &a))
	return a
}

func requireTEError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.Equal(t, code, errorEnvelope(t, rec)["code"])
}

func openEv() map[string]any {
	return map[string]any{"seq": 0, "kind": "open", "fields": map[string]any{"runtime_version": "0.1.9"}}
}

func callEv(seq int, tool string, fields map[string]any) map[string]any {
	return map[string]any{
		"seq": seq, "kind": "call", "tool": tool, "call_id": strings.Repeat("ab", 16), "origin": "task",
		"started_at": "2026-12-14T10:00:00Z", "duration_ms": 12, "ok": true, "error_class": "",
		"args_bytes": 40, "result_bytes": 100, "fields": fields,
	}
}

func closeEv(seq int) map[string]any {
	return map[string]any{"seq": seq, "kind": "close", "fields": map[string]any{"last_seq": seq - 1, "reason": "complete"}}
}

func TestToolEventsIngestRoundTrip(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	body := env.envelope(openEv(),
		callEv(1, "exec", map[string]any{"argv0": "git", "cmd_bytes": 12, "exit_code": 0, "command": "git push origin"}),
		closeEv(2))
	// Unknown fields are accepted on this route.
	body["runtime_extra"] = map[string]any{"x": 1}

	a := decodeIngest(t, env.postJSON(t, body))
	require.Equal(t, []int{0, 1, 2}, a.Stored)
	require.Empty(t, a.Duplicates)
	require.Equal(t, "fail_closed", a.ExecMode)

	// A resend is idempotent.
	a = decodeIngest(t, env.postJSON(t, body))
	require.Empty(t, a.Stored)
	require.Equal(t, []int{0, 1, 2}, a.Duplicates)

	events, err := env.store.ListToolEvents(context.Background(), env.claimed.ExecutionID, -1, 10)
	require.NoError(t, err)
	require.Len(t, events, 3)
	require.Contains(t, string(events[2].Fields), `"last_seq":1`)
	require.NotContains(t, string(events[1].Fields), "push")

	marks, err := env.store.ListToolEventMarks(context.Background(), env.claimed.ExecutionID)
	require.NoError(t, err)
	v := domain.ClassifyToolEvents(true, domain.TaskExecutionCompleted, marks)
	require.Equal(t, domain.ToolEventsComplete, v.Status)
	require.Equal(t, 1, v.Calls)
}

func TestToolEventsIngestFailOpenMode(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, func(c *config.Config) { c.ToolEventsExecFailClosed = false })
	a := decodeIngest(t, env.postJSON(t, env.envelope(openEv())))
	require.Equal(t, "fail_open", a.ExecMode)
}

func TestToolEventsIngestStartIsAcknowledged(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	start := map[string]any{"seq": 1, "kind": "start", "tool": "exec", "call_id": strings.Repeat("cd", 16),
		"fields": map[string]any{"argv0": "make", "background": false, "cmd_bytes": 4}}
	a := decodeIngest(t, env.postJSON(t, env.envelope(openEv(), start)))
	require.Equal(t, []int{0, 1}, a.Stored)
	call := callEv(2, "exec", map[string]any{"argv0": "make", "exit_code": 2})
	call["start_seq"] = 1
	// The flusher may race the synchronous send: the overlap is reported
	// as duplicates.
	a = decodeIngest(t, env.postJSON(t, env.envelope(start, call)))
	require.Equal(t, []int{2}, a.Stored)
	require.Equal(t, []int{1}, a.Duplicates)
}

func TestToolEventsIngestOneBadEventAmongGood(t *testing.T) {
	t.Parallel()
	bad := []any{
		map[string]any{"kind": "call", "tool": "exec"},                                     // missing seq
		map[string]any{"seq": -3, "kind": "call"},                                          // negative seq
		map[string]any{"seq": 1, "kind": "finish"},                                         // unknown kind
		map[string]any{"seq": 1, "kind": "open"},                                           // open not at 0
		map[string]any{"seq": 0, "kind": "call", "tool": "exec"},                           // other kind at 0
		map[string]any{"seq": 2, "kind": "close", "fields": map[string]any{"last_seq": 0}}, // last_seq != seq-1
		map[string]any{"seq": 2, "kind": "call", "tool": "exec", "start_seq": 2},           // start_seq not below
		map[string]any{"seq": int64(1) << 32, "kind": "call", "tool": "exec"},              // seq past int32
		"not an object",
	}
	for i, ev := range bad {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			env := newTEEnv(t, nil)
			a := decodeIngest(t, env.postJSON(t, env.envelope(openEv(), ev, callEv(3, "read", map[string]any{"path": "a.txt"}))))
			require.Equal(t, 1, a.Invalid)
			require.Equal(t, []int{0, 3}, a.Stored)
		})
	}
}

func TestToolEventsIngestCapped(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	a := decodeIngest(t, env.postJSON(t, env.envelope(callEv(domain.ToolEventsSeqCap, "read", nil), callEv(domain.ToolEventsSeqCap+1, "read", nil))))
	require.Equal(t, []int{domain.ToolEventsSeqCap}, a.Stored)
	require.Equal(t, 1, a.Capped)
}

// Past the cap a start is neither stored nor a duplicate, so a fail-closed
// runtime (D4a) refuses that exec or process call: every one after seq
// 20,000 of an execution is refused, by design, and the verdict shows
// seq_cap. Pinned here so a change to it is a deliberate one.
func TestToolEventsIngestCappedStartIsNotAcknowledged(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	start := map[string]any{"seq": domain.ToolEventsSeqCap + 1, "kind": "start", "tool": "exec", "call_id": strings.Repeat("cd", 16),
		"fields": map[string]any{"argv0": "make"}}
	a := decodeIngest(t, env.postJSON(t, env.envelope(start)))
	require.Empty(t, a.Stored)
	require.Empty(t, a.Duplicates)
	require.Equal(t, 1, a.Capped)
	require.Equal(t, "fail_closed", a.ExecMode)
	// Resending it changes nothing.
	a = decodeIngest(t, env.postJSON(t, env.envelope(start)))
	require.Empty(t, a.Stored)
	require.Empty(t, a.Duplicates)
	require.Equal(t, 1, a.Capped)
}

func TestToolEventsIngestEnvelopeErrors(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	for name, body := range map[string]string{
		"bad json":        `{"v":1,`,
		"events not list": `{"v":1,"execution_id":"` + env.claimed.ExecutionID + `","events":"x"}`,
		"v as string":     `{"v":"1","events":[]}`,
		"top-level array": `[1]`,
	} {
		requireTEError(t, env.post(t, env.path(), []byte(body)), http.StatusBadRequest, "bad_request")
		_ = name
	}
	requireTEError(t, env.post(t, env.path(), []byte(`{"v":2,"events":[]}`)), http.StatusUnprocessableEntity, "unsupported_version")
	requireTEError(t, env.post(t, env.path(), []byte(`{"events":[]}`)), http.StatusUnprocessableEntity, "unsupported_version")

	many := make([]any, toolEventsMaxBatch+1)
	for i := range many {
		many[i] = callEv(i+1, "read", nil)
	}
	requireTEError(t, env.postJSON(t, env.envelope(many...)), http.StatusRequestEntityTooLarge, "batch_too_large")

	huge := []byte(`{"v":1,"events":[],"pad":"` + strings.Repeat("x", toolEventsMaxBody) + `"}`)
	requireTEError(t, env.post(t, env.path(), huge), http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestToolEventsIngestExecutionChecks(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)

	body := env.envelope(openEv())
	body["execution_id"] = "not-a-uuid"
	requireTEError(t, env.postJSON(t, body), http.StatusNotFound, "execution_not_found")
	body["execution_id"] = uuid.NewString()
	requireTEError(t, env.postJSON(t, body), http.StatusNotFound, "execution_not_found")

	// Another task's URL.
	requireTEError(t, env.post(t, pathMyTasksPrefix+uuid.NewString()+"/tool-events", teJSON(t, env.envelope(openEv()))),
		http.StatusNotFound, "execution_not_found")

	// Another agent of the squad with its own valid credential.
	var other domain.Agent
	doJSON(t, env.handler, http.MethodPost, pathSquadsPrefix+env.squad.ID+pathAgents, map[string]any{"name": "other"}, http.StatusCreated, &other)
	var identity domain.AgentIdentity
	doJSON(t, env.handler, http.MethodPost, pathAgentsPrefix+other.ID+pathIdentity, nil, http.StatusCreated, &identity)
	rec := doAgentRequest(t, env.handler, other.ID, env.crWriter.credentialTokens[identity.CredentialRef], http.MethodPost, env.path(), env.envelope(openEv()))
	requireTEError(t, rec, http.StatusNotFound, "execution_not_found")

	body = env.envelope(openEv())
	body["fencing_token"] = "stale"
	requireTEError(t, env.postJSON(t, body), http.StatusConflict, "fence_mismatch")

	// No credential at all.
	req := httptest.NewRequest(http.MethodPost, env.path(), bytes.NewReader(teJSON(t, env.envelope(openEv()))))
	unauth := httptest.NewRecorder()
	env.handler.ServeHTTP(unauth, req)
	require.Equal(t, http.StatusUnauthorized, unauth.Code)
}

func teJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}

func TestToolEventsIngestAfterEndThenClosed(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	decodeIngest(t, env.postJSON(t, env.envelope(openEv(), callEv(1, "read", nil))))
	doAgentJSON(t, env.handler, env.agent.ID, env.credential, http.MethodPost, pathMyTasksPrefix+env.task.ID+"/complete", map[string]any{
		"status": string(domain.TaskInReview), "summary": "done",
		"execution_id": env.claimed.ExecutionID, "fencing_token": env.claimed.FencingToken,
	}, http.StatusOK, &domain.Task{})

	// Ended but unchecked: the final flush still lands.
	a := decodeIngest(t, env.postJSON(t, env.envelope(closeEv(2))))
	require.Equal(t, []int{2}, a.Stored)

	checks, err := env.store.CheckEndedToolEvents(context.Background(), time.Now().Add(time.Minute), 50, true)
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, domain.ToolEventsComplete, checks[0].Status)

	requireTEError(t, env.postJSON(t, env.envelope(callEv(3, "read", nil))), http.StatusGone, "tool_events_closed")
}

func TestToolEventsIngestStoreErrorIs503(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	env.store.failRecord = true
	requireTEError(t, env.postJSON(t, env.envelope(openEv())), http.StatusServiceUnavailable, "store_unavailable")
}

// failingBody fails the test if the handler reads it.
type failingBody struct{ t *testing.T }

func (b failingBody) Read([]byte) (int, error) {
	b.t.Error("body read while ingest is disabled")
	return 0, io.EOF
}

func TestToolEventsIngestDisabledBeforeBody(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, func(c *config.Config) { c.ToolEventsEnabled = false })
	req := httptest.NewRequest(http.MethodPost, env.path(), failingBody{t})
	req.Header.Set("X-Skquad-Agent-ID", env.agent.ID)
	req.Header.Set("Authorization", "Bearer "+env.credential)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	requireTEError(t, rec, http.StatusNotFound, "tool_events_disabled")
}

// TestToolEventsIngestSlowBody408 drip-feeds a body over a real
// connection: the read deadline answers 408. Not parallel: it shortens
// the package-level read timeout.
func TestToolEventsIngestSlowBody408(t *testing.T) {
	env := newTEEnv(t, nil)
	prev := toolEventsReadTimeout
	toolEventsReadTimeout = 150 * time.Millisecond
	t.Cleanup(func() { toolEventsReadTimeout = prev })

	srv := httptest.NewServer(env.handler)
	t.Cleanup(srv.Close)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		_, _ = pw.Write([]byte(`{"v":1,"events":[`))
		<-done
		_ = pw.Close()
	}()
	req, err := http.NewRequest(http.MethodPost, srv.URL+env.path(), pr)
	require.NoError(t, err)
	req.Header.Set("X-Skquad-Agent-ID", env.agent.ID)
	req.Header.Set("Authorization", "Bearer "+env.credential)
	resp, err := srv.Client().Do(req)
	close(done)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
}

// --- read route (D7) ------------------------------------------------------

type teReadEnv struct {
	handler http.Handler
	store   *storage.MemoryStore
	squad   domain.Squad
	task    domain.Task
	exec    *domain.Task
}

const authTEStranger = "Bearer te-stranger"

func newTEReadEnv(t *testing.T) *teReadEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.ToolEventsEnabled = true
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	store := storage.NewMemoryStore()
	handler := NewWithOIDCAuthenticator(cfg, store, headerOIDC{
		authOwner:      {Email: "owner@example.com", Name: "Owner"},
		authViewer:     {Email: "viewer@example.com", Name: "Viewer"},
		authTEStranger: {Email: "stranger@example.com", Name: "Stranger"},
		authAdmin:      {Email: adminEmail, Name: "Admin", Groups: []string{platformAdminGroup}},
	})
	env := &teReadEnv{handler: handler, store: store}
	env.squad, env.task, env.exec = seedTETask(t, handler, store, authOwner, "read-squad")
	return env
}

// seedTETask creates a squad, agent and task as auth, claims the task in
// the store and records open, two calls and a close.
func seedTETask(t *testing.T, handler http.Handler, store *storage.MemoryStore, auth, name string) (domain.Squad, domain.Task, *domain.Task) {
	t.Helper()
	var squad domain.Squad
	doJSONAuth(t, handler, auth, http.MethodPost, pathSquads, map[string]any{"name": name}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, auth, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "w-" + name}, http.StatusCreated, &agent)
	var task domain.Task
	doJSONAuth(t, handler, auth, http.MethodPost, pathSquadsPrefix+squad.ID+pathBoardTasks, map[string]any{
		"title": "t", "assignee_agent_id": agent.ID,
	}, http.StatusCreated, &task)
	ctx := context.Background()
	claimed, err := store.ClaimNextTask(ctx, agent.ID, "w1", time.Minute)
	require.NoError(t, err)
	var events []*domain.ToolEvent
	for _, raw := range []string{
		`{"seq":0,"kind":"open"}`,
		`{"seq":1,"kind":"call","tool":"read","call_id":"` + teCallID + `","fields":{"path":"a.txt"}}`,
		`{"seq":3,"kind":"call","tool":"read","call_id":"` + teCallID + `","fields":{"path":"b.txt"}}`,
		`{"seq":4,"kind":"close","fields":{"last_seq":3}}`,
	} {
		e, ok := normaliseToolEvent(json.RawMessage(raw))
		require.True(t, ok, raw)
		events = append(events, e)
	}
	_, err = store.RecordToolEvents(ctx, storage.ToolEventBatch{
		ExecutionID: claimed.ExecutionID, TaskID: task.ID, AgentID: agent.ID, FencingToken: claimed.FencingToken, Events: events,
	})
	require.NoError(t, err)
	return squad, task, claimed
}

type teReadAnswer struct {
	ExecutionID string `json:"execution_id"`
	Executions  []struct {
		ExecutionID string `json:"execution_id"`
		Status      string `json:"status"`
	} `json:"executions"`
	Status        string              `json:"status"`
	Reasons       []string            `json:"reasons"`
	MissingRanges []domain.SeqRange   `json:"missing_ranges"`
	Calls         int                 `json:"calls"`
	Events        []*domain.ToolEvent `json:"events"`
	NextAfterSeq  *int                `json:"next_after_seq"`
}

func (e *teReadEnv) url(squadID, taskID, query string) string {
	return pathSquadsPrefix + squadID + "/tasks/" + taskID + "/tool-events" + query
}

func TestToolEventsReadRoute(t *testing.T) {
	t.Parallel()
	env := newTEReadEnv(t)

	var a teReadAnswer
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, ""), nil, http.StatusOK, &a)
	require.Equal(t, env.exec.ExecutionID, a.ExecutionID)
	require.Equal(t, "pending", a.Status)
	require.Empty(t, a.Reasons)
	require.Equal(t, 2, a.Calls)
	require.Len(t, a.Events, 4)
	require.Len(t, a.Executions, 1)

	// Paging.
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?after_seq=0&limit=2"), nil, http.StatusOK, &a)
	require.Len(t, a.Events, 2)
	require.Equal(t, 1, a.Events[0].Seq)
	require.NotNil(t, a.NextAfterSeq)
	require.Equal(t, 3, *a.NextAfterSeq)
	var bad map[string]map[string]string
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?after_seq=x"), nil, http.StatusBadRequest, &bad)

	// After the check: a gap with its reasons (seq 2 is missing).
	_, err := env.store.CompleteTaskExecution(context.Background(), env.exec.AssigneeAgentID, env.task.ID, env.exec.ExecutionID,
		env.exec.FencingToken, domain.TaskInReview, "done")
	require.NoError(t, err)
	_, err = env.store.CheckEndedToolEvents(context.Background(), time.Now().Add(time.Minute), 50, true)
	require.NoError(t, err)
	doJSONAuth(t, env.handler, authAdmin, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?execution_id="+env.exec.ExecutionID), nil, http.StatusOK, &a)
	require.Equal(t, domain.ToolEventsGap, a.Status)
	require.Equal(t, []string{domain.ToolEventsReasonMissingSeq}, a.Reasons)
	require.Equal(t, []domain.SeqRange{{From: 2, To: 2}}, a.MissingRanges)
	require.Equal(t, domain.ToolEventsGap, a.Executions[0].Status)
}

func TestToolEventsReadRouteAccess(t *testing.T) {
	t.Parallel()
	env := newTEReadEnv(t)
	var errBody map[string]map[string]string

	// Not the owner: 403, also for a shared-read user.
	var viewer domain.User
	doJSONAuth(t, env.handler, authViewer, http.MethodGet, pathAuthMe, nil, http.StatusOK, &viewer)
	doJSONAuth(t, env.handler, authOwner, http.MethodPost, pathSquadsPrefix+env.squad.ID+pathAccessGrants, map[string]any{
		"grantee_type": "user", "grantee_id": viewer.ID, "permissions": "talk",
	}, http.StatusCreated, &domain.AccessGrant{})
	doJSONAuth(t, env.handler, authViewer, http.MethodGet, env.url(env.squad.ID, env.task.ID, ""), nil, http.StatusForbidden, &errBody)
	doJSONAuth(t, env.handler, authTEStranger, http.MethodGet, env.url(env.squad.ID, env.task.ID, ""), nil, http.StatusForbidden, &errBody)

	// A task of another squad under this squad's URL: 404.
	otherSquad, otherTask, otherExec := seedTETask(t, env.handler, env.store, authOwner, "other-squad")
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, otherTask.ID, ""), nil, http.StatusNotFound, &errBody)
	// Another task's execution id: 404.
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?execution_id="+otherExec.ExecutionID), nil, http.StatusNotFound, &errBody)
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, "not-a-uuid", ""), nil, http.StatusNotFound, &errBody)
	// The other squad's own URL works.
	var a teReadAnswer
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(otherSquad.ID, otherTask.ID, ""), nil, http.StatusOK, &a)
	require.Equal(t, otherExec.ExecutionID, a.ExecutionID)
}

func TestToolEventsReadRouteNoExecutions(t *testing.T) {
	t.Parallel()
	env := newTEReadEnv(t)
	var task domain.Task
	doJSONAuth(t, env.handler, authOwner, http.MethodPost, pathSquadsPrefix+env.squad.ID+pathBoardTasks, map[string]any{"title": "idle"}, http.StatusCreated, &task)
	var a teReadAnswer
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, task.ID, ""), nil, http.StatusOK, &a)
	require.Equal(t, domain.ToolEventsNotReported, a.Status)
	require.Empty(t, a.Executions)
	require.Empty(t, a.Events)
}

// Only the canonical 36-character form names an execution or a task:
// uuid.Parse also takes urn:uuid:, braced and 32-hex forms, which Postgres
// rejects (a 5xx the runtime would retry) or the memory store would not
// find. Upper case is canonicalised, so both stores find it.
func TestToolEventsIngestCanonicalExecutionID(t *testing.T) {
	t.Parallel()
	env := newTEEnv(t, nil)
	id := env.claimed.ExecutionID
	for _, form := range []string{"urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", ""), " " + id} {
		body := env.envelope(openEv())
		body["execution_id"] = form
		requireTEError(t, env.postJSON(t, body), http.StatusNotFound, "execution_not_found")
	}
	body := env.envelope(openEv())
	body["execution_id"] = strings.ToUpper(id)
	require.Equal(t, []int{0}, decodeIngest(t, env.postJSON(t, body)).Stored)
}

func TestToolEventsReadRouteIDsAndPaging(t *testing.T) {
	t.Parallel()
	env := newTEReadEnv(t)
	var errBody map[string]map[string]string
	for _, form := range []string{"urn:uuid:" + env.task.ID, "{" + env.task.ID + "}", strings.ReplaceAll(env.task.ID, "-", "")} {
		doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, url.PathEscape(form), ""), nil, http.StatusNotFound, &errBody)
	}
	doJSONAuth(t, env.handler, authOwner, http.MethodGet,
		env.url(env.squad.ID, env.task.ID, "?execution_id=urn:uuid:"+env.exec.ExecutionID), nil, http.StatusNotFound, &errBody)
	var a teReadAnswer
	doJSONAuth(t, env.handler, authOwner, http.MethodGet,
		env.url(env.squad.ID, strings.ToUpper(env.task.ID), "?execution_id="+strings.ToUpper(env.exec.ExecutionID)), nil, http.StatusOK, &a)
	require.Equal(t, env.exec.ExecutionID, a.ExecutionID)
	require.Len(t, a.Events, 4)

	// after_seq binds to an int4 column: above its range is a 400, not a
	// Postgres encode error.
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?after_seq=2147483648"), nil, http.StatusBadRequest, &errBody)
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?after_seq=-2"), nil, http.StatusBadRequest, &errBody)
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?after_seq=2147483647"), nil, http.StatusOK, &a)
	require.Empty(t, a.Events)
}

// An execution older than the newest 20 the list carries stays readable
// by its id (D7: an expired first attempt stays visible after re-queues).
func TestToolEventsReadRouteOldExecution(t *testing.T) {
	t.Parallel()
	env := newTEReadEnv(t)
	ctx := context.Background()
	for range 21 {
		_, err := env.store.ReapExpiredTaskExecutions(ctx, time.Now().Add(2*time.Minute))
		require.NoError(t, err)
		_, err = env.store.ClaimNextTask(ctx, env.exec.AssigneeAgentID, "w1", time.Minute)
		require.NoError(t, err)
	}
	var a teReadAnswer
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, ""), nil, http.StatusOK, &a)
	require.Len(t, a.Executions, 20)
	require.NotEqual(t, env.exec.ExecutionID, a.ExecutionID)
	for _, x := range a.Executions {
		require.NotEqual(t, env.exec.ExecutionID, x.ExecutionID)
	}
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?execution_id="+env.exec.ExecutionID), nil, http.StatusOK, &a)
	require.Equal(t, env.exec.ExecutionID, a.ExecutionID)
	require.Equal(t, "pending", a.Status)
	require.Len(t, a.Events, 4)
	require.Equal(t, 2, a.Calls)
	var errBody map[string]map[string]string
	doJSONAuth(t, env.handler, authOwner, http.MethodGet, env.url(env.squad.ID, env.task.ID, "?execution_id="+uuid.NewString()), nil, http.StatusNotFound, &errBody)
}
