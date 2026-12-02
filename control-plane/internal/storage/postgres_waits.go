package storage

// S-330: Postgres WaitStore (waits, migration 0074).
//
// Same claim contract as postgres_scheduled_jobs.go: a CTE picks due
// rows under FOR UPDATE SKIP LOCKED and the outer UPDATE marks them in
// one statement, so concurrent pollers (API replicas) never check the
// same wait twice. The claim pushes next_check_at to now+safetyNet for
// crash retry; Finish/Fail pin the real outcome right after.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const waitColumns = `id, agent_id, squad_id, title, url, bearer, task_id,
	interval_seconds, deadline, done_when, enabled, next_check_at,
	last_check_at, last_check_status, fail_count, disabled_reason,
	result_snippet, created_by_type, created_by_id, created_at`

func scanWait(scan func(dest ...any) error) (*domain.Wait, error) {
	var w domain.Wait
	var spec []byte
	var taskID, snippet, bearer *string
	var lastCheckAt *time.Time
	if err := scan(
		&w.ID, &w.AgentID, &w.SquadID, &w.Title, &w.URL, &bearer, &taskID,
		&w.IntervalSeconds, &w.Deadline, &spec, &w.Enabled, &w.NextCheckAt,
		&lastCheckAt, &w.LastCheckStatus, &w.FailCount, &w.DisabledReason,
		&snippet, &w.CreatedByType, &w.CreatedByID, &w.CreatedAt,
	); err != nil {
		return nil, mapPgErr(err)
	}
	w.DoneWhen = json.RawMessage(spec)
	if bearer != nil {
		w.Bearer = *bearer
	}
	if taskID != nil {
		w.TaskID = *taskID
	}
	if snippet != nil {
		w.ResultSnippet = *snippet
	}
	if lastCheckAt != nil {
		w.LastCheckAt = *lastCheckAt
	}
	return &w, nil
}

func (p *PostgresStore) CreateWait(ctx context.Context, w *domain.Wait) (*domain.Wait, error) {
	id := w.ID
	if id == "" {
		id = uuid.NewString()
	}
	createdByType := w.CreatedByType
	if createdByType == "" {
		createdByType = "agent"
	}
	var taskID any
	if w.TaskID != "" {
		taskID = w.TaskID
	}
	row := p.pool.QueryRow(ctx, `
		INSERT INTO waits
			(id, agent_id, squad_id, title, url, bearer, task_id,
			 interval_seconds, deadline, done_when, enabled, next_check_at,
			 created_by_type, created_by_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12, $13, $14)
		RETURNING `+waitColumns,
		id, w.AgentID, w.SquadID, w.Title, w.URL, w.Bearer, taskID,
		w.IntervalSeconds, w.Deadline, string(w.DoneWhen), w.Enabled, w.NextCheckAt,
		createdByType, w.CreatedByID,
	)
	return scanWait(row.Scan)
}

func (p *PostgresStore) GetWait(ctx context.Context, id string) (*domain.Wait, error) {
	row := p.pool.QueryRow(ctx, `SELECT `+waitColumns+` FROM waits WHERE id = $1`, id)
	return scanWait(row.Scan)
}

func (p *PostgresStore) ListWaits(ctx context.Context, agentID string) ([]*domain.Wait, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT `+waitColumns+`
		FROM waits
		WHERE agent_id = $1
		ORDER BY created_at, id
	`, agentID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := make([]*domain.Wait, 0, 4)
	for rows.Next() {
		w, err := scanWait(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, mapPgErr(rows.Err())
}

func (p *PostgresStore) DeleteWait(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM waits WHERE id = $1`, id)
	if err != nil {
		return mapPgErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) ClaimDueWaits(ctx context.Context, now time.Time, limit int, claimSafetyNet time.Duration) ([]*domain.Wait, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := p.pool.Query(ctx, `
		WITH picked AS (
			SELECT id
			FROM waits
			WHERE enabled AND next_check_at <= $1
			ORDER BY next_check_at, id
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE waits w
		SET last_check_at = $1,
		    last_check_status = 'checking',
		    next_check_at = $1 + ($3 * interval '1 microsecond')
		FROM picked
		WHERE w.id = picked.id
		RETURNING `+qualifyWaitColumns("w"),
		now, limit, claimSafetyNet.Microseconds(),
	)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	claimed := make([]*domain.Wait, 0, limit)
	for rows.Next() {
		w, err := scanWait(rows.Scan)
		if err != nil {
			return nil, err
		}
		claimed = append(claimed, w)
	}
	return claimed, mapPgErr(rows.Err())
}

func qualifyWaitColumns(alias string) string {
	parts := strings.Split(waitColumns, ",")
	for i, p := range parts {
		parts[i] = alias + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

func (p *PostgresStore) FinishWaitCheck(ctx context.Context, id string, checkedAt time.Time, status string, nextCheckAt time.Time, enabled bool, snippet, reason string) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE waits
		SET last_check_at = $2,
		    last_check_status = $3,
		    fail_count = 0,
		    next_check_at = $4,
		    enabled = $5,
		    disabled_reason = CASE WHEN $5 THEN '' ELSE $6 END,
		    result_snippet = $7
		WHERE id = $1
	`, id, checkedAt, status, nextCheckAt, enabled, reason, snippet)
	return mapPgErr(err)
}

func (p *PostgresStore) FailWaitCheck(ctx context.Context, id string, checkedAt time.Time, maxFailures int, reason string) error {
	var disableExpr, reasonExpr string
	if maxFailures > 0 {
		disableExpr = `AND fail_count + 1 < $4`
		reasonExpr = `CASE WHEN fail_count + 1 >= $4 THEN $5 ELSE disabled_reason END`
	} else {
		disableExpr = ``
		reasonExpr = `disabled_reason`
	}
	query := `
		UPDATE waits
		SET last_check_at = $2,
		    last_check_status = 'failed',
		    fail_count = fail_count + 1,
		    enabled = enabled ` + disableExpr + `,
		    disabled_reason = ` + reasonExpr + `
		WHERE id = $1`
	var args []any
	args = append(args, id, checkedAt)
	if maxFailures > 0 {
		args = append(args, maxFailures, reason)
	}
	_, err := p.pool.Exec(ctx, query, args...)
	return mapPgErr(err)
}
