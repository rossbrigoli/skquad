package storage

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// ADR-0024: Postgres side of the tool-event store (migration 0078).

const insertToolEventSQL = `
	INSERT INTO task_tool_events (
		execution_id, seq, kind, tool, call_id, origin, parent_seq, start_seq,
		started_at, duration_ms, ok, error_class, args_bytes, result_bytes, fields
	)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	ON CONFLICT DO NOTHING`

// RecordToolEvents implements ToolEventStore.
func (p *PostgresStore) RecordToolEvents(ctx context.Context, b ToolEventBatch) (*ToolEventsRecorded, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// FOR KEY SHARE: heartbeats and complete (no-key updates) still run,
	// but the gap check's FOR UPDATE waits for this transaction, and this
	// one waits for a running check and then sees its verdict.
	var taskID, agentID, fence, status, teStatus string
	err = tx.QueryRow(ctx, `
		SELECT task_id::text, agent_id::text, fencing_token, status, tool_events_status
		FROM task_executions
		WHERE id = $1
		FOR KEY SHARE
	`, b.ExecutionID).Scan(&taskID, &agentID, &fence, &status, &teStatus)
	if err != nil {
		return nil, mapPgErr(err)
	}
	if err := checkToolEventExecution(b, taskID, agentID, fence, domain.TaskExecutionStatus(status), teStatus); err != nil {
		return nil, err
	}

	ordered, invalid, capped := storableToolEvents(b.Events)
	res := &ToolEventsRecorded{Stored: []int{}, Duplicates: []int{}, Invalid: invalid, Capped: capped}
	if err := insertToolEvents(ctx, tx, b.ExecutionID, ordered, res); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return res, nil
}

// insertToolEvents inserts the events in one batch and sorts their seqs
// into res.Stored and, for a row already there, res.Duplicates.
func insertToolEvents(ctx context.Context, tx pgx.Tx, executionID string, ordered []*domain.ToolEvent, res *ToolEventsRecorded) error {
	if len(ordered) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, e := range ordered {
		batch.Queue(insertToolEventSQL,
			executionID, e.Seq, e.Kind, e.Tool, e.CallID, e.Origin, e.ParentSeq, e.StartSeq,
			e.StartedAt, e.DurationMS, e.OK, e.ErrorClass, e.ArgsBytes, e.ResultBytes,
			defaultJSON(e.Fields, "{}"))
	}
	br := tx.SendBatch(ctx, batch)
	for _, e := range ordered {
		tag, err := br.Exec()
		if err != nil {
			_ = br.Close()
			return mapPgErr(err)
		}
		if tag.RowsAffected() == 1 {
			res.Stored = append(res.Stored, e.Seq)
		} else {
			res.Duplicates = append(res.Duplicates, e.Seq)
		}
	}
	if err := br.Close(); err != nil {
		return mapPgErr(err)
	}
	return nil
}

// checkToolEventExecution applies the ADR-0024 D5 step 4 rules to the
// locked execution row. Shared by both stores.
func checkToolEventExecution(b ToolEventBatch, taskID, agentID, fence string, status domain.TaskExecutionStatus, teStatus string) error {
	if taskID != b.TaskID || agentID != b.AgentID {
		return ErrNotFound
	}
	if subtle.ConstantTimeCompare([]byte(fence), []byte(b.FencingToken)) != 1 {
		return ErrToolEventsFence
	}
	if status != domain.TaskExecutionActive && teStatus != domain.ToolEventsPending {
		return ErrToolEventsClosed
	}
	return nil
}

// ListToolEvents implements ToolEventStore.
func (p *PostgresStore) ListToolEvents(ctx context.Context, executionID string, afterSeq int, limit int) ([]*domain.ToolEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
		SELECT execution_id::text, seq, kind, tool, call_id, origin, parent_seq, start_seq,
		       started_at, duration_ms, ok, error_class, args_bytes, result_bytes, fields, received_at
		FROM task_tool_events
		WHERE execution_id = $1 AND seq > $2
		ORDER BY seq
		LIMIT $3
	`, executionID, afterSeq, limit)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.ToolEvent{}
	for rows.Next() {
		e := &domain.ToolEvent{}
		if err := rows.Scan(&e.ExecutionID, &e.Seq, &e.Kind, &e.Tool, &e.CallID, &e.Origin,
			&e.ParentSeq, &e.StartSeq, &e.StartedAt, &e.DurationMS, &e.OK, &e.ErrorClass,
			&e.ArgsBytes, &e.ResultBytes, &e.Fields, &e.ReceivedAt); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, e)
	}
	return out, mapPgErr(rows.Err())
}

// ListToolEventMarks implements ToolEventStore.
func (p *PostgresStore) ListToolEventMarks(ctx context.Context, executionID string) ([]domain.ToolEventMark, error) {
	return listToolEventMarks(ctx, p.pool, executionID)
}

// toolEventQuerier is the read surface shared by the pool and a tx.
type toolEventQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listToolEventMarks(ctx context.Context, q toolEventQuerier, executionID string) ([]domain.ToolEventMark, error) {
	rows, err := q.Query(ctx, `
		SELECT seq, kind, start_seq, received_at
		FROM task_tool_events
		WHERE execution_id = $1
		ORDER BY seq
	`, executionID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []domain.ToolEventMark{}
	for rows.Next() {
		var m domain.ToolEventMark
		if err := rows.Scan(&m.Seq, &m.Kind, &m.StartSeq, &m.ReceivedAt); err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, m)
	}
	return out, mapPgErr(rows.Err())
}

// ListToolEventStatuses implements ToolEventStore.
func (p *PostgresStore) ListToolEventStatuses(ctx context.Context, taskID string) ([]domain.ToolEventsExecution, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id::text, agent_id::text, status, started_at, completed_at,
		       tool_events_status, tool_events_last_seq, tool_events_checked_at
		FROM task_executions
		WHERE task_id = $1
		ORDER BY started_at DESC, id
		LIMIT $2
	`, taskID, maxToolEventStatuses)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []domain.ToolEventsExecution{}
	for rows.Next() {
		x, err := scanToolEventsExecution(rows)
		if err != nil {
			return nil, mapPgErr(err)
		}
		out = append(out, *x)
	}
	return out, mapPgErr(rows.Err())
}

// GetToolEventStatus implements ToolEventStore.
func (p *PostgresStore) GetToolEventStatus(ctx context.Context, taskID, executionID string) (*domain.ToolEventsExecution, error) {
	x, err := scanToolEventsExecution(p.pool.QueryRow(ctx, `
		SELECT id::text, agent_id::text, status, started_at, completed_at,
		       tool_events_status, tool_events_last_seq, tool_events_checked_at
		FROM task_executions
		WHERE id = $1 AND task_id = $2
	`, executionID, taskID))
	if err != nil {
		return nil, mapPgErr(err)
	}
	return x, nil
}

func scanToolEventsExecution(row pgx.Row) (*domain.ToolEventsExecution, error) {
	var x domain.ToolEventsExecution
	var status string
	if err := row.Scan(&x.ExecutionID, &x.AgentID, &status, &x.StartedAt, &x.CompletedAt,
		&x.Status, &x.LastSeq, &x.CheckedAt); err != nil {
		return nil, err
	}
	x.ExecutionStatus = domain.TaskExecutionStatus(status)
	return &x, nil
}

// CheckEndedToolEvents implements ToolEventStore.
func (p *PostgresStore) CheckEndedToolEvents(ctx context.Context, cutoff time.Time, limit int, enabled bool) ([]domain.ToolEventsCheck, error) {
	out := []domain.ToolEventsCheck{}
	for len(out) < limit {
		check, found, err := p.checkOneEndedToolEvents(ctx, cutoff, enabled)
		if err != nil {
			return out, err
		}
		if !found {
			break
		}
		out = append(out, check)
	}
	return out, nil
}

// checkOneEndedToolEvents locks, classifies and settles one execution in
// its own transaction. found=false means nothing is pending.
func (p *PostgresStore) checkOneEndedToolEvents(ctx context.Context, cutoff time.Time, enabled bool) (domain.ToolEventsCheck, bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.ToolEventsCheck{}, false, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	var execID, taskID, agentID, status, squadID string
	err = tx.QueryRow(ctx, `
		SELECT e.id::text, e.task_id::text, e.agent_id::text, e.status, t.squad_id::text
		FROM task_executions e
		JOIN tasks t ON t.id = e.task_id
		WHERE e.status <> 'active'
		  AND e.tool_events_status = ''
		  AND e.completed_at < $1
		ORDER BY e.completed_at
		LIMIT 1
		FOR UPDATE OF e SKIP LOCKED
	`, cutoff).Scan(&execID, &taskID, &agentID, &status, &squadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ToolEventsCheck{}, false, nil
	}
	if err != nil {
		return domain.ToolEventsCheck{}, false, mapPgErr(err)
	}

	var marks []domain.ToolEventMark
	if enabled {
		if marks, err = listToolEventMarks(ctx, tx, execID); err != nil {
			return domain.ToolEventsCheck{}, false, err
		}
	}
	execStatus := domain.TaskExecutionStatus(status)
	v := domain.ClassifyToolEvents(enabled, execStatus, marks)
	if _, err := tx.Exec(ctx, `
		UPDATE task_executions
		SET tool_events_status = $2,
		    tool_events_last_seq = $3,
		    tool_events_checked_at = now()
		WHERE id = $1
	`, execID, v.Status, v.LastSeq); err != nil {
		return domain.ToolEventsCheck{}, false, mapPgErr(err)
	}
	if v.Status == domain.ToolEventsGap {
		entry, err := toolEventsGapAudit(execID, taskID, agentID, squadID, execStatus, v)
		if err != nil {
			return domain.ToolEventsCheck{}, false, err
		}
		ctx = WithPendingAudit(ctx, entry)
		if err := p.writePendingAuditsTx(ctx, tx, taskID); err != nil {
			return domain.ToolEventsCheck{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ToolEventsCheck{}, false, mapPgErr(err)
	}
	return domain.ToolEventsCheck{ExecutionID: execID, TaskID: taskID, Status: v.Status, Reasons: v.Reasons}, true, nil
}
