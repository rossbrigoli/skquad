package storage

// S-442: Postgres UpdateScheduledJob (the owner's routine edit).

import (
	"context"
	"fmt"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// UpdateScheduledJob applies an S-442 edit in one statement, in a
// transaction with any pending audit. A NULL
// argument keeps the column (COALESCE), the same pattern as
// SetScheduledJobEnabled; enabled is never written here.
func (p *PostgresStore) UpdateScheduledJob(ctx context.Context, id string, upd ScheduledJobUpdate) (*domain.ScheduledJob, error) {
	if (upd.ScheduleKind == nil) != (upd.ScheduleSpec == nil) {
		return nil, fmt.Errorf("%w: schedule kind and spec change together", ErrInvalidInput)
	}
	var kindArg, specArg, nextArg any
	if upd.ScheduleKind != nil {
		kindArg = string(*upd.ScheduleKind)
		specArg = string(upd.ScheduleSpec)
	}
	if !upd.NextRunAt.IsZero() {
		nextArg = upd.NextRunAt.UTC()
	}
	// The edit and any pending audit (scheduled_job.update) commit
	// together, as in the S-446 store writes.
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)
	row := tx.QueryRow(ctx, `
		UPDATE scheduled_jobs
		SET title = COALESCE($2::text, title),
		    message = COALESCE($3::text, message),
		    schedule_kind = COALESCE($4::text, schedule_kind),
		    schedule_spec = COALESCE($5::jsonb, schedule_spec),
		    next_run_at = COALESCE($6::timestamptz, next_run_at),
		    fail_count = CASE WHEN $7 THEN 0 ELSE fail_count END,
		    disabled_reason = CASE WHEN $7 THEN '' ELSE disabled_reason END
		WHERE id = $1
		RETURNING `+scheduledJobColumns,
		id, upd.Title, upd.Message, kindArg, specArg, nextArg, upd.resetsFailures(),
	)
	updated, err := scanScheduledJob(row.Scan)
	if err != nil {
		return nil, err
	}
	if err := p.writePendingAuditsTx(ctx, tx, updated.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return updated, nil
}
