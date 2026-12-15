package httpapi

// S-442 tests: the owner creates and edits routines from the agent
// page. Create follows the agent-facing create (kill switch, cap,
// validation); edit changes title, message or schedule only, never
// enabled, and keeps the creator and run history.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func (f *s348Fixture) jobsPath(agentID string) string {
	return pathAgentsPrefix + agentID + pathScheduledJobsSuffix
}

func (f *s348Fixture) auditActions(t *testing.T) []string {
	t.Helper()
	entries, err := f.store.ListAudit(context.Background(), f.squadID, 100)
	require.NoError(t, err)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Action)
	}
	return out
}

// s442Request sends one user request and returns the recorder, for the
// error-path checks doJSONAuth cannot make.
func s442Request(t *testing.T, handler http.Handler, authorization, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set(headerContentType, jsonContentType)
	}
	req.Header.Set("Authorization", authorization)
	setTestGatewayToken(req)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func everySchedule(seconds int) map[string]any {
	return map[string]any{"kind": "every", "interval_seconds": seconds}
}

func TestS442OwnerCreatesRoutine(t *testing.T) {
	f := newS348Fixture(t)
	var created domain.ScheduledJob
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"title":    "  Morning summary  ",
		"message":  "  Summarise yesterday's tasks.  ",
		"schedule": map[string]any{"kind": "cron", "expression": "0 9 * * 1-5", "timezone": "Australia/Adelaide"},
	}, http.StatusCreated, &created)

	require.NotEmpty(t, created.ID)
	require.Equal(t, f.agentID, created.AgentID)
	require.Equal(t, f.squadID, created.SquadID)
	require.Equal(t, "Morning summary", created.Title)
	require.Equal(t, "Summarise yesterday's tasks.", created.Message)
	require.Equal(t, domain.ScheduleCron, created.ScheduleKind)
	require.True(t, created.Enabled)
	require.True(t, created.NextRunAt.After(time.Now().UTC()))
	require.Equal(t, "user", created.CreatedByType)
	require.NotEmpty(t, created.CreatedByID)

	jobs := f.list(t, authOwner, f.agentID)
	require.Len(t, jobs, 1)
	require.Contains(t, f.auditActions(t), auditScheduledJobCreated)
}

func TestS442AdminCreatesRoutine(t *testing.T) {
	f := newS348Fixture(t)
	doJSONAuth(t, f.handler, authAdmin, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"message":  "check the queue",
		"schedule": everySchedule(1800),
	}, http.StatusCreated, &domain.ScheduledJob{})
}

func TestS442StrangerCannotCreateOrEdit(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	rec := s442Request(t, f.handler, authAlice, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"message": "x", "schedule": everySchedule(3600),
	})
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, rec.Code, rec.Body.String())
	rec = s442Request(t, f.handler, authAlice, http.MethodPatch, f.jobsPath(f.agentID)+"/"+job.ID, map[string]any{"message": "x"})
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, rec.Code, rec.Body.String())
}

func TestS442CreateValidation(t *testing.T) {
	f := newS348Fixture(t)
	cases := []struct {
		name string
		body map[string]any
		code string
	}{
		{"empty message", map[string]any{"message": "   ", "schedule": everySchedule(3600)}, "bad_request"},
		{"long message", map[string]any{"message": string(make([]byte, domain.MaxScheduledMessageChars+1)), "schedule": everySchedule(3600)}, "bad_request"},
		{"bad kind", map[string]any{"message": "x", "schedule": map[string]any{"kind": "weekly"}}, "invalid_schedule"},
		{"bad cron", map[string]any{"message": "x", "schedule": map[string]any{"kind": "cron", "expression": "every day"}}, "invalid_schedule"},
		{"past at", map[string]any{"message": "x", "schedule": map[string]any{"kind": "at", "at": "2020-01-01T00:00:00Z"}}, "invalid_schedule"},
		{"enabled field", map[string]any{"message": "x", "schedule": everySchedule(3600), "enabled": false}, "bad_request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := s442Request(t, f.handler, authOwner, http.MethodPost, f.jobsPath(f.agentID), tc.body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.code)
		})
	}
	require.Empty(t, f.list(t, authOwner, f.agentID))
}

func TestS442CreateRespectsKillSwitchAndCap(t *testing.T) {
	f := newS348Fixture(t)
	ctx := context.Background()
	_, err := f.store.UpdateBuiltinTool(ctx, domain.BuiltinToolCron, nil, json.RawMessage(`{"maxActiveJobs": 1}`), "admin")
	require.NoError(t, err)
	f.addJob(t, f.agentID)

	rec := s442Request(t, f.handler, authOwner, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"message": "one too many", "schedule": everySchedule(3600),
	})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "too_many_active_jobs")

	off := false
	_, err = f.store.UpdateBuiltinTool(ctx, domain.BuiltinToolCron, &off, nil, "admin")
	require.NoError(t, err)
	rec = s442Request(t, f.handler, authOwner, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"message": "while off", "schedule": everySchedule(3600),
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "cron_disabled")
}

func TestS442ResumeRespectsKillSwitch(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	base := f.jobsPath(f.agentID) + "/" + job.ID
	f.post(t, authOwner, base+"/pause", http.StatusOK)

	off := false
	_, err := f.store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolCron, &off, nil, "admin")
	require.NoError(t, err)
	rec := s442Request(t, f.handler, authOwner, http.MethodPost, base+"/resume", nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "cron_disabled")

	stored, err := f.store.GetScheduledJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.False(t, stored.Enabled)
}

func TestS442AgentResumeRespectsKillSwitch(t *testing.T) {
	handler, store, _, agent, credential := cronAPISetup(t, "cron-resume-off")
	var created domain.ScheduledJob
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathCronJobs, map[string]any{
		"message": "tick", "schedule": everySchedule(3600),
	}, http.StatusCreated, &created)
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathCronJobs+"/"+created.ID+"/pause", nil, http.StatusOK, &domain.ScheduledJob{})

	off := false
	_, err := store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolCron, &off, nil, "admin")
	require.NoError(t, err)
	rec := doAgentRequest(t, handler, agent.ID, credential, http.MethodPost, pathCronJobs+"/"+created.ID+"/resume", nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	// The agent-facing cron routes sit behind the built-in tool gate
	// (S-390), which answers tool_disabled for a platform-disabled
	// tool before the route's own check runs. Same refusal, earlier.
	require.Contains(t, rec.Body.String(), "tool_disabled")
}

func TestS442EditMessageKeepsNextRunAndClearsFailures(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	ctx := context.Background()
	require.NoError(t, f.store.FailScheduledJobRun(ctx, job.ID, time.Now().UTC(), 1, "auto-disabled after 1 consecutive failures: boom"))
	failed, err := f.store.GetScheduledJob(ctx, job.ID)
	require.NoError(t, err)
	require.False(t, failed.Enabled)
	require.Equal(t, 1, failed.FailCount)

	var updated domain.ScheduledJob
	doJSONAuth(t, f.handler, authOwner, http.MethodPatch, f.jobsPath(f.agentID)+"/"+job.ID, map[string]any{
		"message": "run the fixed report",
	}, http.StatusOK, &updated)

	require.Equal(t, "run the fixed report", updated.Message)
	require.Equal(t, "nightly report", updated.Title)
	require.False(t, updated.Enabled, "an edit never resumes a job")
	require.Zero(t, updated.FailCount)
	require.Empty(t, updated.DisabledReason)
	require.True(t, updated.NextRunAt.Equal(failed.NextRunAt), "a message edit keeps next_run_at")
	require.Equal(t, "agent", updated.CreatedByType)
	require.Equal(t, f.agentID, updated.CreatedByID)
	require.Contains(t, f.auditActions(t), auditScheduledJobUpdated)
}

func TestS442EditScheduleMovesNextRunOnlyWhenEnabled(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID) // every hour, next run in ~1h
	path := f.jobsPath(f.agentID) + "/" + job.ID

	var updated domain.ScheduledJob
	doJSONAuth(t, f.handler, authOwner, http.MethodPatch, path, map[string]any{
		"schedule": everySchedule(60),
	}, http.StatusOK, &updated)
	require.Equal(t, domain.ScheduleEvery, updated.ScheduleKind)
	require.JSONEq(t, `{"interval_seconds":60}`, string(updated.ScheduleSpec))
	require.True(t, updated.Enabled)
	require.True(t, updated.NextRunAt.Before(time.Now().UTC().Add(2*time.Minute)), "an enabled job moves to the new schedule")

	paused := f.post(t, authOwner, path+"/pause", http.StatusOK)
	doJSONAuth(t, f.handler, authOwner, http.MethodPatch, path, map[string]any{
		"schedule": map[string]any{"kind": "cron", "expression": "0 3 * * *", "timezone": "UTC"},
	}, http.StatusOK, &updated)
	require.Equal(t, domain.ScheduleCron, updated.ScheduleKind)
	require.False(t, updated.Enabled)
	require.True(t, updated.NextRunAt.Equal(paused.NextRunAt), "a paused job keeps next_run_at; resume recomputes it")
}

func TestS442EditRejectsEnabledAndBadInput(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	path := f.jobsPath(f.agentID) + "/" + job.ID

	for name, body := range map[string]map[string]any{
		"enabled":      {"enabled": false},
		"empty":        {"message": "  "},
		"bad schedule": {"schedule": map[string]any{"kind": "every", "interval_seconds": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			rec := s442Request(t, f.handler, authOwner, http.MethodPatch, path, body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		})
	}
	stored, err := f.store.GetScheduledJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.True(t, stored.Enabled)
	require.Equal(t, "run the nightly report", stored.Message)
}

func TestS442EditNoChangeWritesNothing(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	before := len(f.auditActions(t))
	var same domain.ScheduledJob
	doJSONAuth(t, f.handler, authOwner, http.MethodPatch, f.jobsPath(f.agentID)+"/"+job.ID, map[string]any{
		"title":    "nightly report",
		"message":  "run the nightly report",
		"schedule": everySchedule(3600),
	}, http.StatusOK, &same)
	require.Equal(t, job.ID, same.ID)
	require.True(t, same.NextRunAt.Equal(job.NextRunAt))
	require.Len(t, f.auditActions(t), before)
}

func TestS442EditCrossAgentIs404(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.otherID)
	rec := s442Request(t, f.handler, authOwner, http.MethodPatch, f.jobsPath(f.agentID)+"/"+job.ID, map[string]any{"message": "x"})
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}

// Review follow-up: the audits commit with the change, so each
// user action leaves exactly one audit with the user as actor.
func TestS442UserActionsAuditOnceWithTheChange(t *testing.T) {
	f := newS348Fixture(t)
	var created domain.ScheduledJob
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, f.jobsPath(f.agentID), map[string]any{
		"message": "tick", "schedule": everySchedule(3600),
	}, http.StatusCreated, &created)
	path := f.jobsPath(f.agentID) + "/" + created.ID
	doJSONAuth(t, f.handler, authOwner, http.MethodPatch, path, map[string]any{"message": "tock"}, http.StatusOK, &domain.ScheduledJob{})
	f.post(t, authOwner, path+"/pause", http.StatusOK)
	f.post(t, authOwner, path+"/resume", http.StatusOK)
	f.delete(t, authOwner, path, http.StatusNoContent)

	entries, err := f.store.ListAudit(context.Background(), f.squadID, 100)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, e := range entries {
		if e.ResourceType != "scheduled_job" {
			continue
		}
		counts[e.Action]++
		require.Equal(t, "user", e.ActorType, e.Action)
		require.Equal(t, created.ID, e.ResourceID, e.Action)
	}
	require.Equal(t, map[string]int{
		auditScheduledJobCreated: 1,
		auditScheduledJobUpdated: 1,
		auditScheduledJobPaused:  1,
		auditScheduledJobResumed: 1,
		auditScheduledJobDeleted: 1,
	}, counts)
}
