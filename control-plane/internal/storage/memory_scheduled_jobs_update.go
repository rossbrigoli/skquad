package storage

// S-442: in-memory UpdateScheduledJob, mirroring the Postgres edit.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// UpdateScheduledJob mirrors the Postgres S-442 edit under the write
// lock: set fields change, enabled and created_by_* never do.
func (m *MemoryStore) UpdateScheduledJob(ctx context.Context, id string, upd ScheduledJobUpdate) (*domain.ScheduledJob, error) {
	if (upd.ScheduleKind == nil) != (upd.ScheduleSpec == nil) {
		return nil, fmt.Errorf("%w: schedule kind and spec change together", ErrInvalidInput)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.scheduledJobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	if upd.Title != nil {
		job.Title = *upd.Title
	}
	if upd.Message != nil {
		job.Message = *upd.Message
	}
	if upd.ScheduleKind != nil {
		job.ScheduleKind = *upd.ScheduleKind
		job.ScheduleSpec = append(json.RawMessage(nil), upd.ScheduleSpec...)
	}
	if !upd.NextRunAt.IsZero() {
		job.NextRunAt = upd.NextRunAt.UTC()
	}
	if upd.resetsFailures() {
		job.FailCount = 0
		job.DisabledReason = ""
	}
	m.drainPendingAuditsLocked(ctx, id)
	return cloneScheduledJob(job), nil
}
