package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-442: UpdateScheduledJob on Postgres. Set fields change, the rest
// hold (COALESCE), enabled and created_by_* never move, and a new
// message or schedule clears the failure state.
func TestPostgresUpdateScheduledJob(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)

	next := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	job := pgDueJob(t, store, f.agent.ID, f.squad.ID, f.user.ID, "nightly", next)
	// A job the scheduler auto-disabled (set directly, so this test does
	// not depend on FailScheduledJobRun).
	_, err := store.pool.Exec(ctx, `UPDATE scheduled_jobs SET enabled = false, fail_count = 1, disabled_reason = 'auto-disabled: boom' WHERE id = $1`, job.ID)
	require.NoError(t, err)

	// Title only: failures stay, nothing else moves.
	title := "Nightly report"
	got, err := store.UpdateScheduledJob(ctx, job.ID, ScheduledJobUpdate{Title: &title})
	require.NoError(t, err)
	require.Equal(t, title, got.Title)
	require.Equal(t, job.Message, got.Message)
	require.Equal(t, 1, got.FailCount)
	require.Equal(t, "auto-disabled: boom", got.DisabledReason)
	require.False(t, got.Enabled)

	// Schedule and next run: failures cleared, enabled untouched.
	kind := domain.ScheduleCron
	newNext := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Microsecond)
	got, err = store.UpdateScheduledJob(ctx, job.ID, ScheduledJobUpdate{
		ScheduleKind: &kind,
		ScheduleSpec: []byte(`{"expression":"0 3 * * *","timezone":"UTC"}`),
		NextRunAt:    newNext,
	})
	require.NoError(t, err)
	require.Equal(t, domain.ScheduleCron, got.ScheduleKind)
	require.JSONEq(t, `{"expression":"0 3 * * *","timezone":"UTC"}`, string(got.ScheduleSpec))
	require.True(t, got.NextRunAt.Equal(newNext))
	require.Zero(t, got.FailCount)
	require.Empty(t, got.DisabledReason)
	require.False(t, got.Enabled)
	require.Equal(t, "user", got.CreatedByType)
	require.Equal(t, f.user.ID, got.CreatedByID)
	require.Equal(t, title, got.Title)

	// Message only: next_run_at holds.
	msg := "new prompt"
	got, err = store.UpdateScheduledJob(ctx, job.ID, ScheduledJobUpdate{Message: &msg})
	require.NoError(t, err)
	require.Equal(t, msg, got.Message)
	require.True(t, got.NextRunAt.Equal(newNext))

	// Kind without spec is refused; an unknown id is not found.
	_, err = store.UpdateScheduledJob(ctx, job.ID, ScheduledJobUpdate{ScheduleKind: &kind})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = store.UpdateScheduledJob(ctx, "00000000-0000-0000-0000-000000000000", ScheduledJobUpdate{Message: &msg})
	require.ErrorIs(t, err, ErrNotFound)
}

// The edit commits its pending audit with the row; an edit of an
// unknown id commits none.
func TestPostgresUpdateScheduledJobDrainsPendingAudit(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)
	job := pgDueJob(t, store, f.agent.ID, f.squad.ID, f.user.ID, "audited", time.Now().UTC().Add(time.Hour))
	audit := func(action string) context.Context {
		return WithPendingAudit(ctx, &domain.AuditEntry{
			ActorType: "user", ActorID: f.user.ID, Action: action,
			ResourceType: "scheduled_job", SquadID: f.squad.ID,
		})
	}
	msg := "new"
	_, err := store.UpdateScheduledJob(audit("scheduled_job.update"), job.ID, ScheduledJobUpdate{Message: &msg})
	require.NoError(t, err)
	_, err = store.UpdateScheduledJob(audit("scheduled_job.update-missing"), "00000000-0000-0000-0000-000000000000", ScheduledJobUpdate{Message: &msg})
	require.ErrorIs(t, err, ErrNotFound)

	entries, err := store.ListAudit(ctx, f.squad.ID, 100)
	require.NoError(t, err)
	got := map[string]string{}
	for _, e := range entries {
		if e.ResourceType == "scheduled_job" {
			got[e.Action] = e.ResourceID
		}
	}
	require.Equal(t, map[string]string{"scheduled_job.update": job.ID}, got)
}
