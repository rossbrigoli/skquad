package storage

import (
	"context"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// AdvanceDueScheduledJobs: see the ScheduledJobStore contract (S-460).
func (p *PostgresStore) AdvanceDueScheduledJobs(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id::text, schedule_kind, schedule_spec
		FROM scheduled_jobs
		WHERE enabled AND next_run_at <= $1
		ORDER BY next_run_at, id
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, now, limit)
	if err != nil {
		return 0, mapPgErr(err)
	}
	type due struct {
		id   string
		kind domain.ScheduleKind
		spec []byte
	}
	var jobs []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.kind, &d.spec); err != nil {
			rows.Close()
			return 0, mapPgErr(err)
		}
		jobs = append(jobs, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, mapPgErr(err)
	}

	for _, d := range jobs {
		next, enabled, reason := advancedSchedule(d.kind, d.spec, now)
		if enabled {
			_, err = tx.Exec(ctx, `UPDATE scheduled_jobs SET next_run_at = $2 WHERE id = $1`, d.id, next)
		} else {
			_, err = tx.Exec(ctx, `UPDATE scheduled_jobs SET enabled = false, disabled_reason = $2 WHERE id = $1`, d.id, reason)
		}
		if err != nil {
			return 0, mapPgErr(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, mapPgErr(err)
	}
	return len(jobs), nil
}
