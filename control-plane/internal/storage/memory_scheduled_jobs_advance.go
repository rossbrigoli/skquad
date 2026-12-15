package storage

import (
	"context"
	"sort"
	"time"
)

// AdvanceDueScheduledJobs mirrors the Postgres version (S-460).
func (m *MemoryStore) AdvanceDueScheduledJobs(_ context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0)
	for _, id := range m.scheduledJobOrder {
		job, ok := m.scheduledJobs[id]
		if ok && job.Enabled && !job.NextRunAt.After(now) {
			ids = append(ids, id)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool {
		a, b := m.scheduledJobs[ids[i]], m.scheduledJobs[ids[j]]
		if !a.NextRunAt.Equal(b.NextRunAt) {
			return a.NextRunAt.Before(b.NextRunAt)
		}
		return a.ID < b.ID
	})
	if len(ids) > limit {
		ids = ids[:limit]
	}
	for _, id := range ids {
		job := m.scheduledJobs[id]
		next, enabled, reason := advancedSchedule(job.ScheduleKind, job.ScheduleSpec, now)
		if enabled {
			job.NextRunAt = next
		} else {
			job.Enabled = false
			job.DisabledReason = reason
		}
	}
	return len(ids), nil
}
