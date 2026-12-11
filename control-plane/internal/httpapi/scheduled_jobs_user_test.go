package httpapi

// S-348 (UI-1) tests: the user-facing scheduled-jobs surface
// (list / pause / resume / delete under the S-174 owner-or-admin rule),
// including cross-agent 404 masking and the untouched agent-token
// scoping.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const pathScheduledJobsSuffix = "/scheduled-jobs"

type s348Fixture struct {
	handler http.Handler
	store   *storage.MemoryStore
	squadID string
	agentID string
	otherID string // second agent in the same squad (cross-agent 404 checks)
}

func newS348Fixture(t *testing.T) *s348Fixture {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	store := storage.NewMemoryStore()
	handler := NewWithDependencies(cfg, store, headerOIDC{
		authOwner: {Issuer: testIssuer, Subject: "own-1", Email: "owner@example.com", EmailVerified: true, Name: "Owner"},
		authAdmin: {Issuer: testIssuer, Subject: "adm-1", Email: adminEmail, EmailVerified: true, Name: "Admin", Groups: []string{platformAdminGroup}},
		authAlice: {Issuer: testIssuer, Subject: "alice-1", Email: aliceEmail, EmailVerified: true, Name: "Alice"},
	}, &fakeCRWriter{}, nil)

	var squad domain.Squad
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquads, map[string]any{"name": "Cron Squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "Ticker"}, http.StatusCreated, &agent)
	var other domain.Agent
	doJSONAuth(t, handler, authOwner, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "Other"}, http.StatusCreated, &other)

	return &s348Fixture{handler: handler, store: store, squadID: squad.ID, agentID: agent.ID, otherID: other.ID}
}

// addJob stores one 'every' job on the fixture's primary agent.
func (f *s348Fixture) addJob(t *testing.T, agentID string) *domain.ScheduledJob {
	t.Helper()
	spec, err := domain.BuildScheduleSpec(domain.ScheduleEvery, "", 3600, "", "")
	require.NoError(t, err)
	job, err := f.store.CreateScheduledJob(context.Background(), &domain.ScheduledJob{
		AgentID:       agentID,
		SquadID:       f.squadID,
		Title:         "nightly report",
		Message:       "run the nightly report",
		ScheduleKind:  domain.ScheduleEvery,
		ScheduleSpec:  spec,
		Enabled:       true,
		NextRunAt:     time.Now().UTC().Add(time.Hour),
		CreatedByType: "agent",
		CreatedByID:   agentID,
	})
	require.NoError(t, err)
	return job
}

func (f *s348Fixture) list(t *testing.T, bearer, agentID string) []domain.ScheduledJob {
	t.Helper()
	var out struct {
		Jobs []domain.ScheduledJob `json:"jobs"`
	}
	doJSONAuth(t, f.handler, bearer, http.MethodGet, pathAgentsPrefix+agentID+pathScheduledJobsSuffix, nil, http.StatusOK, &out)
	return out.Jobs
}

func (f *s348Fixture) post(t *testing.T, bearer, path string, want int) domain.ScheduledJob {
	t.Helper()
	var job domain.ScheduledJob
	doJSONAuth(t, f.handler, bearer, http.MethodPost, path, nil, want, &job)
	return job
}

func (f *s348Fixture) delete(t *testing.T, bearer, path string, want int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.Header.Set("Authorization", bearer)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	require.Equal(t, want, rec.Code, rec.Body.String())
}

func TestS348OwnerListPauseResumeDelete(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	base := pathAgentsPrefix + f.agentID + pathScheduledJobsSuffix

	jobs := f.list(t, authOwner, f.agentID)
	require.Len(t, jobs, 1)
	require.Equal(t, job.ID, jobs[0].ID)
	require.True(t, jobs[0].Enabled)
	require.Equal(t, "nightly report", jobs[0].Title)

	// Pause: disabled, no next run scheduled.
	paused := f.post(t, authOwner, base+"/"+job.ID+"/pause", http.StatusOK)
	require.False(t, paused.Enabled)

	// Resume: re-enabled with next_run_at recomputed from now (future).
	resumed := f.post(t, authOwner, base+"/"+job.ID+"/resume", http.StatusOK)
	require.True(t, resumed.Enabled)
	require.True(t, resumed.NextRunAt.After(time.Now().UTC().Add(-time.Second)))

	// Delete: 204, then gone from the list.
	f.delete(t, authOwner, base+"/"+job.ID, http.StatusNoContent)
	require.Empty(t, f.list(t, authOwner, f.agentID))
}

func TestS348AdminManagesJobs(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.agentID)
	base := pathAgentsPrefix + f.agentID + pathScheduledJobsSuffix

	require.Len(t, f.list(t, authAdmin, f.agentID), 1)
	paused := f.post(t, authAdmin, base+"/"+job.ID+"/pause", http.StatusOK)
	require.False(t, paused.Enabled)
}

func TestS348StrangerForbidden(t *testing.T) {
	f := newS348Fixture(t)
	f.addJob(t, f.agentID)
	base := pathAgentsPrefix + f.agentID + pathScheduledJobsSuffix

	var stranger struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	doJSONAuth(t, f.handler, authAlice, http.MethodGet, base, nil, http.StatusForbidden, &stranger)
	require.Equal(t, "forbidden", stranger.Error.Code)
	// Pause/delete are gated by the same rule.
	doJSONAuth(t, f.handler, authAlice, http.MethodPost, base+"/x/pause", nil, http.StatusForbidden, &map[string]any{})
	f.delete(t, authAlice, base+"/x", http.StatusForbidden)
}

func TestS348CrossAgentJobNotFound(t *testing.T) {
	f := newS348Fixture(t)
	job := f.addJob(t, f.otherID) // job belongs to the OTHER agent
	base := pathAgentsPrefix + f.agentID + pathScheduledJobsSuffix

	// Same squad, wrong agent: the job id must look nonexistent (404),
	// never forbidden-with-info (403 on the job itself).
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, base+"/"+job.ID+"/pause", nil, http.StatusNotFound, &out)
	doJSONAuth(t, f.handler, authOwner, http.MethodPost, base+"/"+job.ID+"/resume", nil, http.StatusNotFound, &out)
	f.delete(t, authOwner, base+"/"+job.ID, http.StatusNotFound)

	// The owning agent's path still sees it.
	require.Len(t, f.list(t, authOwner, f.otherID), 1)
}

func TestS348ResumeRespectsActiveCap(t *testing.T) {
	f := newS348Fixture(t)
	ctx := context.Background()
	// Fill the agent to the default cap (10) with active jobs, then a
	// paused 11th: resuming it must conflict, same as the agent route.
	var pausedID string
	for i := 0; i < defaultMaxActiveJobs; i++ {
		f.addJob(t, f.agentID)
	}
	spec, err := domain.BuildScheduleSpec(domain.ScheduleEvery, "", 3600, "", "")
	require.NoError(t, err)
	job, err := f.store.CreateScheduledJob(ctx, &domain.ScheduledJob{
		AgentID: f.agentID, SquadID: f.squadID, Message: "over cap",
		ScheduleKind: domain.ScheduleEvery, ScheduleSpec: spec,
		Enabled: false, NextRunAt: time.Now().UTC(),
		CreatedByType: "agent", CreatedByID: f.agentID,
	})
	require.NoError(t, err)
	pausedID = job.ID

	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	doJSONAuth(t, f.handler, authOwner, http.MethodPost,
		pathAgentsPrefix+f.agentID+pathScheduledJobsSuffix+"/"+pausedID+"/resume",
		nil, http.StatusConflict, &out)
	require.Equal(t, "too_many_active_jobs", out.Error.Code)

	// The pause path is unaffected by the cap.
	f.post(t, authOwner, pathAgentsPrefix+f.agentID+pathScheduledJobsSuffix+"/"+pausedID+"/pause", http.StatusOK)
}

func TestS348AgentTokenSurfaceUnchanged(t *testing.T) {
	// The S-281 agent routes keep their own-token scoping: an agent
	// listing its jobs sees only its own, and the user routes do not
	// accept agent credentials (user auth middleware rejects them).
	f := newS348Fixture(t)
	f.addJob(t, f.agentID)
	f.addJob(t, f.otherID)

	// Direct store check that both jobs exist and are distinct; the
	// agent-token list handler itself is covered in scheduled_jobs_test.go.
	jobsA, err := f.store.ListScheduledJobs(context.Background(), f.agentID)
	require.NoError(t, err)
	require.Len(t, jobsA, 1)
	jobsB, err := f.store.ListScheduledJobs(context.Background(), f.otherID)
	require.NoError(t, err)
	require.Len(t, jobsB, 1)

	// A request to the user route with no auth header is rejected.
	doJSONAuth(t, f.handler, "", http.MethodGet, pathAgentsPrefix+f.agentID+pathScheduledJobsSuffix, nil, http.StatusUnauthorized, &map[string]any{})
}
