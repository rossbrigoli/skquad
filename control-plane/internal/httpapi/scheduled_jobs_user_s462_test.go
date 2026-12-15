package httpapi

// S-462: applyScheduleEdit, split out of buildScheduledJobUpdate (Sonar
// S3776). It keeps the same rules: an unchanged schedule sets nothing, a
// changed one sets kind and spec, and next_run_at moves only while the
// job is enabled; an invalid schedule writes a 400.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func s462Job(t *testing.T, enabled bool) *domain.ScheduledJob {
	t.Helper()
	spec, err := domain.BuildScheduleSpec(domain.ScheduleEvery, "", 3600, "", "")
	require.NoError(t, err)
	return &domain.ScheduledJob{ScheduleKind: domain.ScheduleEvery, ScheduleSpec: spec, Enabled: enabled}
}

func TestApplyScheduleEditUnchanged(t *testing.T) {
	t.Parallel()
	job := s462Job(t, true)
	// Same schedule, different key order and spacing from jsonb: no change.
	job.ScheduleSpec = json.RawMessage(" { \"interval_seconds\" : 3600 } ")
	var upd storage.ScheduledJobUpdate
	rec := httptest.NewRecorder()
	changed, ok := applyScheduleEdit(rec, job, scheduledJobScheduleRequest{Kind: "every", IntervalSeconds: 3600}, &upd)
	require.True(t, ok)
	require.False(t, changed)
	require.Nil(t, upd.ScheduleKind)
	require.Nil(t, upd.ScheduleSpec)
	require.True(t, upd.NextRunAt.IsZero())
}

func TestApplyScheduleEditChangedEnabledMovesNextRun(t *testing.T) {
	t.Parallel()
	var upd storage.ScheduledJobUpdate
	changed, ok := applyScheduleEdit(httptest.NewRecorder(), s462Job(t, true),
		scheduledJobScheduleRequest{Kind: "cron", Expression: "0 9 * * 1-5", Timezone: "UTC"}, &upd)
	require.True(t, ok)
	require.True(t, changed)
	require.NotNil(t, upd.ScheduleKind)
	require.Equal(t, domain.ScheduleCron, *upd.ScheduleKind)
	require.NotEmpty(t, upd.ScheduleSpec)
	require.False(t, upd.NextRunAt.IsZero())
}

func TestApplyScheduleEditChangedPausedKeepsNextRun(t *testing.T) {
	t.Parallel()
	var upd storage.ScheduledJobUpdate
	changed, ok := applyScheduleEdit(httptest.NewRecorder(), s462Job(t, false),
		scheduledJobScheduleRequest{Kind: "every", IntervalSeconds: 7200}, &upd)
	require.True(t, ok)
	require.True(t, changed)
	require.Equal(t, domain.ScheduleEvery, *upd.ScheduleKind)
	require.True(t, upd.NextRunAt.IsZero())
}

func TestApplyScheduleEditInvalidWrites400(t *testing.T) {
	t.Parallel()
	var upd storage.ScheduledJobUpdate
	rec := httptest.NewRecorder()
	changed, ok := applyScheduleEdit(rec, s462Job(t, true), scheduledJobScheduleRequest{Kind: "moonphase"}, &upd)
	require.False(t, ok)
	require.False(t, changed)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Nil(t, upd.ScheduleKind)
}
