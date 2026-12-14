package httpapi

// ADR-0024: in-pod tool calls reach the audit trail.
//
// POST /api/v1/agents/me/tasks/{taskID}/tool-events (agent credential)
// stores the runtime's tool-call events for one task execution;
// GET /api/v1/squads/{squadID}/tasks/{taskID}/tool-events (squad owner or
// platform admin) reads them back with the gap check's verdict. Every
// event is a claim by the agent pod; nothing here verifies it.

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	toolEventsMaxBody  = 256 << 10
	toolEventsMaxBatch = 200
	toolEventsReadMax  = 500
	toolEventsReadDef  = 100

	toolEventsExecFailClosed = "fail_closed"
	toolEventsExecFailOpen   = "fail_open"

	msgToolEventsTaskNotFound  = "task not found"
	msgToolEventsExecNotFound  = "task execution not found"
	codeToolEventsExecNotFound = "execution_not_found"
)

// toolEventsReadTimeout bounds reading one ingest body (a var so tests
// can drip-feed a body without waiting 10 s).
var toolEventsReadTimeout = 10 * time.Second

func (s *Server) toolEventsEnabled() bool {
	return s.cfg != nil && s.cfg.ToolEventsEnabled
}

func (s *Server) toolEventsExecMode() string {
	if s.cfg != nil && s.cfg.ToolEventsExecFailClosed {
		return toolEventsExecFailClosed
	}
	return toolEventsExecFailOpen
}

// toolEventsEnvelope is the ingest body. The decoder is lenient on this
// route only (no DisallowUnknownFields): a newer runtime may add keys.
type toolEventsEnvelope struct {
	V            int               `json:"v"`
	ExecutionID  string            `json:"execution_id"`
	FencingToken string            `json:"fencing_token"`
	Events       []json.RawMessage `json:"events"`
}

type toolEventsIngestResponse struct {
	Stored     []int  `json:"stored"`
	Duplicates []int  `json:"duplicates"`
	Invalid    int    `json:"invalid"`
	Capped     int    `json:"capped"`
	ExecMode   string `json:"exec_mode"`
}

// ingestToolEvents is POST /agents/me/tasks/{taskID}/tool-events
// (ADR-0024 D5). Answers: 404 tool_events_disabled (kill switch, before
// the body is read), 413 body_too_large / batch_too_large, 408 on a slow
// body, 400 for envelope errors, 422 for v != 1, 404 execution_not_found,
// 409 fence_mismatch, 410 tool_events_closed, 503 on a store error, and
// 200 with the seqs stored and already present.
func (s *Server) ingestToolEvents(w http.ResponseWriter, r *http.Request) {
	if !s.toolEventsEnabled() {
		writeError(w, http.StatusNotFound, "tool_events_disabled", "tool event recording is disabled")
		return
	}
	principal := currentAgent(r.Context())
	body, ok := readToolEventsBody(w, r)
	if !ok {
		return
	}
	var env toolEventsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if env.V != 1 {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_version", "tool events version must be 1")
		return
	}
	if len(env.Events) > toolEventsMaxBatch {
		writeError(w, http.StatusRequestEntityTooLarge, "batch_too_large", "at most 200 events per request")
		return
	}
	executionID, ok := canonicalUUID(env.ExecutionID)
	if !ok {
		writeError(w, http.StatusNotFound, codeToolEventsExecNotFound, msgToolEventsExecNotFound)
		return
	}
	events, invalid := normaliseToolEvents(env.Events)
	res, err := s.store.RecordToolEvents(r.Context(), storage.ToolEventBatch{
		ExecutionID:  executionID,
		TaskID:       chi.URLParam(r, "taskID"),
		AgentID:      principal.Agent.ID,
		FencingToken: env.FencingToken,
		Events:       events,
	})
	switch {
	case err == nil:
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, codeToolEventsExecNotFound, msgToolEventsExecNotFound)
		return
	case errors.Is(err, storage.ErrToolEventsFence):
		writeError(w, http.StatusConflict, "fence_mismatch", "fencing token does not match the execution")
		return
	case errors.Is(err, storage.ErrToolEventsClosed):
		writeError(w, http.StatusGone, "tool_events_closed", "the execution's tool events were already checked")
		return
	default:
		slog.Error("record tool events", "error", err, "execution_id", executionID)
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "tool events could not be stored")
		return
	}
	metrics.ToolEventsIngested.Add(float64(len(res.Stored)))
	writeJSON(w, http.StatusOK, toolEventsIngestResponse{
		Stored:     res.Stored,
		Duplicates: res.Duplicates,
		Invalid:    invalid + res.Invalid,
		Capped:     res.Capped,
		ExecMode:   s.toolEventsExecMode(),
	})
}

// readToolEventsBody reads the ingest body under a 256 KiB cap and a
// read deadline. On failure it has written the answer.
func readToolEventsBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	defer r.Body.Close()
	rc := http.NewResponseController(w)
	// Unsupported only under test recorders; the cap still applies.
	_ = rc.SetReadDeadline(time.Now().Add(toolEventsReadTimeout))
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, toolEventsMaxBody))
	if err == nil {
		return body, true
	}
	var tooLarge *http.MaxBytesError
	var netErr net.Error
	switch {
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds 256 KiB")
	case errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		writeError(w, http.StatusRequestTimeout, "request_timeout", "request body was not received in time")
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "could not read request body")
	}
	return nil, false
}

// toolEventsExecutionView is one execution in the read route's answer.
type toolEventsExecutionView struct {
	domain.ToolEventsExecution
	// Status shadows the stored column: "pending" while it is empty.
	Status string `json:"status"`
}

type toolEventsReadResponse struct {
	ExecutionID   string                    `json:"execution_id,omitempty"`
	Executions    []toolEventsExecutionView `json:"executions"`
	Status        string                    `json:"status"`
	Reasons       []string                  `json:"reasons"`
	MissingRanges []domain.SeqRange         `json:"missing_ranges"`
	Received      int                       `json:"received"`
	Calls         int                       `json:"calls"`
	Abandoned     int                       `json:"abandoned"`
	Invalid       int                       `json:"invalid"`
	Events        []*domain.ToolEvent       `json:"events"`
	NextAfterSeq  *int                      `json:"next_after_seq,omitempty"`
}

func toolEventsStatusView(stored string) string {
	if stored == domain.ToolEventsPending {
		return "pending"
	}
	return stored
}

// listTaskToolEvents is GET /squads/{squadID}/tasks/{taskID}/tool-events
// (ADR-0024 D7): squad owner or platform admin; 404 unless the task is in
// that squad and any execution_id is one of the task's executions
// (default: the latest). Shared-read users get 403.
func (s *Server) listTaskToolEvents(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}
	task, ok := s.loadSquadTask(w, r, squad.ID)
	if !ok {
		return
	}
	q := r.URL.Query()
	afterSeq, limit, ok := toolEventsPaging(w, q.Get("after_seq"), q.Get("limit"))
	if !ok {
		return
	}
	execs, err := s.store.ListToolEventStatuses(r.Context(), task.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	resp := toolEventsReadResponse{
		Executions:    make([]toolEventsExecutionView, 0, len(execs)),
		Status:        domain.ToolEventsNotReported,
		Reasons:       []string{},
		MissingRanges: []domain.SeqRange{},
		Events:        []*domain.ToolEvent{},
	}
	wanted, wantedOK := "", true
	if raw := q.Get("execution_id"); raw != "" {
		wanted, wantedOK = canonicalUUID(raw)
	}
	if !wantedOK {
		writeError(w, http.StatusNotFound, "not_found", msgToolEventsExecNotFound)
		return
	}
	for i := range execs {
		resp.Executions = append(resp.Executions, toolEventsExecutionView{ToolEventsExecution: execs[i], Status: toolEventsStatusView(execs[i].Status)})
	}
	selected, ok := s.selectToolEventsExecution(w, r, task.ID, wanted, execs)
	if !ok {
		return
	}
	if selected == nil {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if !s.fillToolEventsRead(w, r, &resp, selected, afterSeq, limit) {
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// loadSquadTask reads the route's taskID: 404 unless it is a task of the
// squad squadID.
func (s *Server) loadSquadTask(w http.ResponseWriter, r *http.Request, squadID string) (*domain.Task, bool) {
	taskID, ok := canonicalUUID(chi.URLParam(r, "taskID"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", msgToolEventsTaskNotFound)
		return nil, false
	}
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		writeStorageError(w, err)
		return nil, false
	}
	if err != nil || task.SquadID != squadID {
		writeError(w, http.StatusNotFound, "not_found", msgToolEventsTaskNotFound)
		return nil, false
	}
	return task, true
}

// selectToolEventsExecution picks the execution to read: the first of
// execs (the latest) when wanted is empty, else the one with that id,
// looked up directly when it is older than the executions execs holds so
// every execution of the task stays readable. nil with ok when the task
// has no executions; 404 when wanted is not one of the task's.
func (s *Server) selectToolEventsExecution(w http.ResponseWriter, r *http.Request, taskID, wanted string, execs []domain.ToolEventsExecution) (*domain.ToolEventsExecution, bool) {
	for i := range execs {
		if wanted == "" || execs[i].ExecutionID == wanted {
			return &execs[i], true
		}
	}
	if wanted == "" {
		return nil, true
	}
	x, err := s.store.GetToolEventStatus(r.Context(), taskID, wanted)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", msgToolEventsExecNotFound)
		return nil, false
	}
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	return x, true
}

func (s *Server) fillToolEventsRead(w http.ResponseWriter, r *http.Request, resp *toolEventsReadResponse, x *domain.ToolEventsExecution, afterSeq, limit int) bool {
	resp.ExecutionID = x.ExecutionID
	resp.Status = toolEventsStatusView(x.Status)
	marks, err := s.store.ListToolEventMarks(r.Context(), x.ExecutionID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if len(marks) > 0 {
		v := domain.ClassifyToolEvents(true, x.ExecutionStatus, marks)
		resp.Received, resp.Calls, resp.Abandoned, resp.Invalid = v.Received, v.Calls, v.Abandoned, v.Invalid
		// Reasons belong to the stored verdict; a pending execution has
		// none yet.
		if x.Status == domain.ToolEventsGap {
			resp.Reasons, resp.MissingRanges = v.Reasons, v.MissingRanges
		}
	}
	events, err := s.store.ListToolEvents(r.Context(), x.ExecutionID, afterSeq, limit)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	resp.Events = events
	if len(events) == limit {
		next := events[len(events)-1].Seq
		resp.NextAfterSeq = &next
	}
	return true
}

// canonicalUUID accepts only the 36-character hyphenated form and returns
// it in lower case. uuid.Parse also takes urn:uuid:, braced and 32-hex
// forms, which Postgres rejects or the memory store would not find, so
// the two stores would answer differently (and Postgres with a 5xx).
func canonicalUUID(raw string) (string, bool) {
	if !isUUID(raw) {
		return "", false
	}
	return strings.ToLower(raw), true
}

// toolEventsPaging parses after_seq (default -1: from the open; at most
// the int32 seq column's maximum) and limit (default 100, at most 500).
func toolEventsPaging(w http.ResponseWriter, afterRaw, limitRaw string) (int, int, bool) {
	afterSeq, limit := -1, toolEventsReadDef
	if afterRaw != "" {
		n, err := strconv.Atoi(afterRaw)
		if err != nil || n < -1 || n > math.MaxInt32 {
			writeError(w, http.StatusBadRequest, "bad_request", "after_seq must be an integer from -1 to 2147483647")
			return 0, 0, false
		}
		afterSeq = n
	}
	if limitRaw != "" {
		n, err := strconv.Atoi(limitRaw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return 0, 0, false
		}
		limit = min(n, toolEventsReadMax)
	}
	return afterSeq, limit, true
}
