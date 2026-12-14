package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-446: pending audits commit with the scheduled-job write on Postgres,
// and a write that fails (unknown id) leaves no audit row.
func TestPostgresScheduledJobWritesDrainPendingAudits(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)

	audit := func(action string) context.Context {
		return WithPendingAudit(ctx, &domain.AuditEntry{
			ActorType: "agent", ActorID: f.agent.ID, Action: action,
			ResourceType: "scheduled_job", SquadID: f.squad.ID,
		})
	}
	job, err := store.CreateScheduledJob(audit("scheduled_job.create"), &domain.ScheduledJob{
		AgentID: f.agent.ID, SquadID: f.squad.ID, Message: "tick",
		ScheduleKind: domain.ScheduleEvery, ScheduleSpec: []byte(`{"interval_seconds": 3600}`),
		Enabled: true, NextRunAt: time.Now().UTC().Add(time.Hour),
		CreatedByType: "agent", CreatedByID: f.agent.ID,
	})
	require.NoError(t, err)
	_, err = store.SetScheduledJobEnabled(audit("scheduled_job.pause"), job.ID, false, time.Time{})
	require.NoError(t, err)
	_, err = store.SetScheduledJobEnabled(audit("scheduled_job.resume"), job.ID, true, time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, store.DeleteScheduledJob(audit("scheduled_job.delete"), job.ID))
	require.ErrorIs(t, store.DeleteScheduledJob(audit("scheduled_job.delete-missing"), job.ID), ErrNotFound)
	_, err = store.SetScheduledJobEnabled(audit("scheduled_job.resume-missing"), job.ID, true, time.Time{})
	require.ErrorIs(t, err, ErrNotFound)

	entries, err := store.ListAudit(ctx, f.squad.ID, 100)
	require.NoError(t, err)
	actions := map[string]string{}
	for _, e := range entries {
		if e.ResourceType == "scheduled_job" {
			actions[e.Action] = e.ResourceID
		}
	}
	require.Equal(t, map[string]string{
		"scheduled_job.create": job.ID,
		"scheduled_job.pause":  job.ID,
		"scheduled_job.resume": job.ID,
		"scheduled_job.delete": job.ID,
	}, actions)
}
