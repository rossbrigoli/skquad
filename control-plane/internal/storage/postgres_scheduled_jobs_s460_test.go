package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-460: on Postgres, skipping due runs while the cron switch is off
// moves recurring jobs to a future time, marks one-shot jobs missed, and
// leaves run history, the failure count and paused jobs alone.
func TestPostgresAdvanceDueScheduledJobs(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)
	now := time.Now().UTC().Truncate(time.Microsecond)

	mk := func(kind domain.ScheduleKind, spec string, next time.Time, enabled bool) *domain.ScheduledJob {
		job, err := store.CreateScheduledJob(ctx, &domain.ScheduledJob{
			AgentID: f.agent.ID, SquadID: f.squad.ID, Message: "tick",
			ScheduleKind: kind, ScheduleSpec: []byte(spec),
			Enabled: enabled, NextRunAt: next,
			CreatedByType: "agent", CreatedByID: f.agent.ID,
		})
		require.NoError(t, err)
		return job
	}
	recurring := mk(domain.ScheduleEvery, `{"interval_seconds": 3600}`, now.Add(-time.Minute), true)
	_, err := store.pool.Exec(ctx, `UPDATE scheduled_jobs SET fail_count = 2, last_run_status = 'failed', last_run_at = $2 WHERE id = $1`, recurring.ID, now.Add(-2*time.Hour))
	require.NoError(t, err)
	oneShot := mk(domain.ScheduleAt, `{"at": "`+now.Add(-30*time.Second).Format(time.RFC3339)+`"}`, now.Add(-30*time.Second), true)
	paused := mk(domain.ScheduleEvery, `{"interval_seconds": 3600}`, now.Add(-time.Minute), false)
	future := mk(domain.ScheduleEvery, `{"interval_seconds": 3600}`, now.Add(time.Hour), true)

	n, err := store.AdvanceDueScheduledJobs(ctx, now, 50)
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, 2) // other tests' rows may share the table

	got, err := store.GetScheduledJob(ctx, recurring.ID)
	require.NoError(t, err)
	require.True(t, got.Enabled)
	require.True(t, got.NextRunAt.After(now))
	require.Equal(t, 2, got.FailCount)
	require.Equal(t, "failed", got.LastRunStatus)
	require.WithinDuration(t, now.Add(-2*time.Hour), got.LastRunAt, time.Millisecond)

	got, err = store.GetScheduledJob(ctx, oneShot.ID)
	require.NoError(t, err)
	require.False(t, got.Enabled)
	require.Equal(t, ScheduledJobMissedReason, got.DisabledReason)

	got, err = store.GetScheduledJob(ctx, paused.ID)
	require.NoError(t, err)
	require.False(t, got.Enabled)
	require.True(t, got.NextRunAt.Before(now))

	got, err = store.GetScheduledJob(ctx, future.ID)
	require.NoError(t, err)
	require.WithinDuration(t, now.Add(time.Hour), got.NextRunAt, time.Millisecond)

	n, err = store.AdvanceDueScheduledJobs(ctx, now, 0)
	require.NoError(t, err)
	require.Equal(t, 0, n)
}
