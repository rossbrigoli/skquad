package storage

import (
	"fmt"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// ScheduledJobMissedReason is the disabled_reason of a one-shot job
// whose time passed while the platform cron switch was off (S-460).
const ScheduledJobMissedReason = "missed while scheduling was off"

// advancedSchedule decides what a due job becomes when its run is
// skipped at `now`: still enabled with a new next run, or disabled with
// a reason. Shared by both stores.
func advancedSchedule(kind domain.ScheduleKind, spec []byte, now time.Time) (next time.Time, enabled bool, reason string) {
	if kind == domain.ScheduleAt {
		return time.Time{}, false, ScheduledJobMissedReason
	}
	next, err := domain.ComputeNextRun(kind, spec, now)
	if err != nil {
		return time.Time{}, false, fmt.Sprintf("schedule could not be computed: %v", err)
	}
	return next, true, ""
}
