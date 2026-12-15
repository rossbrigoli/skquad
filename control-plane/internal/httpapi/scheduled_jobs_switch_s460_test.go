package httpapi

// S-460 tests: the platform cron switch gates firing. While it is off
// the tick fires nothing and skips due runs (recurring jobs move to their
// next time, one-shot jobs are marked missed) without touching run
// history, the failure count or each routine's own enabled flag. When it
// is back on, the routines that were active run again at their next time
// and paused ones stay paused.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func setCronSwitch(t *testing.T, store *storage.MemoryStore, on bool) {
	t.Helper()
	_, err := store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolCron, &on, nil, "admin")
	require.NoError(t, err)
}

func TestS460SwitchOffSkipsDueRunsAndOnResumes(t *testing.T) {
	store, _, agent := cronStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	hourly, err := domain.BuildScheduleSpec(domain.ScheduleEvery, "", 3600, "", "")
	require.NoError(t, err)
	recurring, err := store.CreateScheduledJob(ctx, newTestScheduledJob(agent, domain.ScheduleEvery, hourly, now.Add(-time.Minute)))
	require.NoError(t, err)
	// Give the recurring job some history: a failure that must survive the skip.
	require.NoError(t, store.FailScheduledJobRun(ctx, recurring.ID, now.Add(-2*time.Hour), maxJobFailures, "boom"))
	_, err = store.SetScheduledJobEnabled(ctx, recurring.ID, true, now.Add(-time.Minute))
	require.NoError(t, err)
	before, err := store.GetScheduledJob(ctx, recurring.ID)
	require.NoError(t, err)

	atSpec, err := domain.BuildScheduleSpec(domain.ScheduleAt, now.Add(-30*time.Second).Format(time.RFC3339), 0, "", "")
	require.NoError(t, err)
	oneShot, err := store.CreateScheduledJob(ctx, newTestScheduledJob(agent, domain.ScheduleAt, atSpec, now.Add(-30*time.Second)))
	require.NoError(t, err)

	paused, err := store.CreateScheduledJob(ctx, newTestScheduledJob(agent, domain.ScheduleEvery, hourly, now.Add(-time.Minute)))
	require.NoError(t, err)
	_, err = store.SetScheduledJobEnabled(ctx, paused.ID, false, time.Time{})
	require.NoError(t, err)

	setCronSwitch(t, store, false)
	fired, err := TickScheduledJobsOnce(ctx, store, now)
	require.NoError(t, err)
	require.Equal(t, 0, fired)
	tasks, err := store.ListAgentTasks(ctx, agent.ID)
	require.NoError(t, err)
	require.Empty(t, tasks, "nothing fires while scheduling is off")

	got, err := store.GetScheduledJob(ctx, recurring.ID)
	require.NoError(t, err)
	require.True(t, got.Enabled, "the routine's own flag is untouched")
	require.True(t, got.NextRunAt.After(now), "an enabled job always has a future next run")
	require.Equal(t, before.FailCount, got.FailCount, "a skip never counts as a failure")
	require.Equal(t, before.LastRunStatus, got.LastRunStatus)
	require.True(t, before.LastRunAt.Equal(got.LastRunAt), "run history is untouched")

	gotOnce, err := store.GetScheduledJob(ctx, oneShot.ID)
	require.NoError(t, err)
	require.False(t, gotOnce.Enabled)
	require.Equal(t, storage.ScheduledJobMissedReason, gotOnce.DisabledReason)

	gotPaused, err := store.GetScheduledJob(ctx, paused.ID)
	require.NoError(t, err)
	require.False(t, gotPaused.Enabled)
	require.True(t, gotPaused.NextRunAt.Before(now), "paused jobs are not advanced")

	// A second tick while off changes nothing more.
	fired, err = TickScheduledJobsOnce(ctx, store, now.Add(time.Second))
	require.NoError(t, err)
	require.Equal(t, 0, fired)
	again, err := store.GetScheduledJob(ctx, recurring.ID)
	require.NoError(t, err)
	require.True(t, again.NextRunAt.Equal(got.NextRunAt))

	// Back on: no burst of late runs; the routine fires at its next time,
	// and the paused one stays paused.
	setCronSwitch(t, store, true)
	fired, err = TickScheduledJobsOnce(ctx, store, now.Add(2*time.Second))
	require.NoError(t, err)
	require.Equal(t, 0, fired)
	fired, err = TickScheduledJobsOnce(ctx, store, got.NextRunAt)
	require.NoError(t, err)
	require.Equal(t, 1, fired)
	tasks, err = store.ListAgentTasks(ctx, agent.ID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	gotPaused, err = store.GetScheduledJob(ctx, paused.ID)
	require.NoError(t, err)
	require.False(t, gotPaused.Enabled)
}

func TestS460SkipsOnlyABatchPerTick(t *testing.T) {
	store, _, agent := cronStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hourly, err := domain.BuildScheduleSpec(domain.ScheduleEvery, "", 3600, "", "")
	require.NoError(t, err)
	for i := 0; i < scheduledJobBatch+3; i++ {
		_, err := store.CreateScheduledJob(ctx, newTestScheduledJob(agent, domain.ScheduleEvery, hourly, now.Add(-time.Duration(i+1)*time.Second)))
		require.NoError(t, err)
	}
	setCronSwitch(t, store, false)
	n, err := store.AdvanceDueScheduledJobs(ctx, now, scheduledJobBatch)
	require.NoError(t, err)
	require.Equal(t, scheduledJobBatch, n)
	n, err = store.AdvanceDueScheduledJobs(ctx, now, scheduledJobBatch)
	require.NoError(t, err)
	require.Equal(t, 3, n)
	n, err = store.AdvanceDueScheduledJobs(ctx, now, 0)
	require.NoError(t, err)
	require.Equal(t, 0, n)
}

func TestS460AnUnparseableScheduleIsDisabledNotSkippedForever(t *testing.T) {
	store, _, agent := cronStoreSetup(t)
	ctx := context.Background()
	now := time.Now().UTC()
	job, err := store.CreateScheduledJob(ctx, newTestScheduledJob(agent, domain.ScheduleCron, []byte(`{"expr":"not a cron"}`), now.Add(-time.Minute)))
	require.NoError(t, err)
	setCronSwitch(t, store, false)
	_, err = TickScheduledJobsOnce(ctx, store, now)
	require.NoError(t, err)
	got, err := store.GetScheduledJob(ctx, job.ID)
	require.NoError(t, err)
	require.False(t, got.Enabled)
	require.Contains(t, got.DisabledReason, "schedule could not be computed")
}

func TestS460ListSaysWhetherSchedulingIsOn(t *testing.T) {
	f := newS348Fixture(t)
	var res struct {
		Jobs              []map[string]any `json:"jobs"`
		SchedulingEnabled *bool            `json:"scheduling_enabled"`
	}
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, f.jobsPath(f.agentID), nil, http.StatusOK, &res)
	require.NotNil(t, res.SchedulingEnabled)
	require.True(t, *res.SchedulingEnabled)

	off := false
	_, err := f.store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolCron, &off, nil, "admin")
	require.NoError(t, err)
	res.SchedulingEnabled = nil
	doJSONAuth(t, f.handler, authOwner, http.MethodGet, f.jobsPath(f.agentID), nil, http.StatusOK, &res)
	require.NotNil(t, res.SchedulingEnabled)
	require.False(t, *res.SchedulingEnabled)
}
