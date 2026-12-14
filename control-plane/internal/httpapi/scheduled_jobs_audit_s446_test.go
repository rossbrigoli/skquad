package httpapi

// S-446: the agent's own cron tool calls reach the audit log. The
// handlers queued scheduled_job.create/resume/delete as pending audits,
// but the scheduled-job store never drained them, so none was written;
// pause had no audit at all.

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func TestS446AgentCronCallsAreAudited(t *testing.T) {
	handler, store, squad, agent, credential := cronAPISetup(t, "cron-audit")

	var created domain.ScheduledJob
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, pathCronJobs, map[string]any{
		"message":  "tick",
		"schedule": map[string]any{"kind": "every", "interval_seconds": 3600},
	}, http.StatusCreated, &created)
	jobPath := pathCronJobs + "/" + created.ID
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, jobPath+"/pause", nil, http.StatusOK, &domain.ScheduledJob{})
	doAgentJSON(t, handler, agent.ID, credential, http.MethodPost, jobPath+"/resume", nil, http.StatusOK, &domain.ScheduledJob{})
	doAgentJSONNoBody(t, handler, agent.ID, credential, http.MethodDelete, jobPath, nil, http.StatusNoContent)

	entries, err := store.ListAudit(context.Background(), squad.ID, 100)
	require.NoError(t, err)
	got := map[string]*domain.AuditEntry{}
	for _, e := range entries {
		if e.ResourceType == "scheduled_job" {
			got[e.Action] = e
		}
	}
	for _, action := range []string{"scheduled_job.create", "scheduled_job.pause", "scheduled_job.resume", "scheduled_job.delete"} {
		e, ok := got[action]
		require.Truef(t, ok, "missing audit %s", action)
		require.Equal(t, "agent", e.ActorType, action)
		require.Equal(t, agent.ID, e.ActorID, action)
		require.Equal(t, created.ID, e.ResourceID, action)
		require.Equal(t, squad.ID, e.SquadID, action)
	}
}
