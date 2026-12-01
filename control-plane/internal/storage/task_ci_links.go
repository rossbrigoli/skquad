// S-328 (PARITY-P3): task CI branch links — Postgres implementation.
//
// A task's assignee declares the git branch its work lands on
// (PUT /agents/me/tasks/{id}/ci-link); the CI feedback hook
// (POST /api/v1/ci/results) resolves (repo, branch) back to the task so
// PR results can be commented onto the owning task's thread.
//
// Semantics (mirrors migration 0072): one link per task — re-linking
// replaces the previous branch; one task per (repo, branch) — linking a
// branch another task already holds is ErrConflict.
package storage

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const taskCILinkColumns = `task_id::text, repo, branch, agent_id::text`

func scanTaskCILink(row interface{ Scan(dest ...any) error }) (*domain.TaskCILink, error) {
	var link domain.TaskCILink
	if err := row.Scan(&link.TaskID, &link.Repo, &link.Branch, &link.AgentID); err != nil {
		return nil, mapPgErr(err)
	}
	return &link, nil
}

// UpsertTaskCILink records (or replaces) the branch link for taskID.
// ErrInvalidInput on empty fields, ErrNotFound for an unknown task,
// ErrConflict when another task already holds (repo, branch).
func (p *PostgresStore) UpsertTaskCILink(ctx context.Context, taskID string, repo string, branch string, agentID string) (*domain.TaskCILink, error) {
	if taskID == "" || repo == "" || branch == "" || agentID == "" {
		return nil, ErrInvalidInput
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// The task must exist (the FK would also catch it, but the explicit
	// check gives ErrNotFound instead of a generic FK conflict).
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id = $1)`, taskID).Scan(&exists); err != nil {
		return nil, mapPgErr(err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	// Re-link replaces: drop any prior branch held by this task.
	if _, err := tx.Exec(ctx, `DELETE FROM task_ci_links WHERE task_id = $1`, taskID); err != nil {
		return nil, mapPgErr(err)
	}
	// Another task already holding this branch is a conflict, not a
	// replace. The unique index still guards the race; this check only
	// produces the precise error.
	var holder string
	err = tx.QueryRow(ctx, `SELECT task_id::text FROM task_ci_links WHERE repo = $1 AND branch = $2`, repo, branch).Scan(&holder)
	if err == nil && holder != taskID {
		return nil, ErrConflict
	}
	if err != nil && err != pgx.ErrNoRows {
		return nil, mapPgErr(err)
	}
	link, err := scanTaskCILink(tx.QueryRow(ctx, `
		INSERT INTO task_ci_links (task_id, repo, branch, agent_id)
		VALUES ($1, $2, $3, $4)
		RETURNING `+taskCILinkColumns,
		taskID, repo, branch, agentID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPgErr(err)
	}
	return link, nil
}

// GetTaskByCILink resolves (repo, branch) to its link; ErrNotFound when
// the branch carries no link.
func (p *PostgresStore) GetTaskByCILink(ctx context.Context, repo string, branch string) (*domain.TaskCILink, error) {
	return scanTaskCILink(p.pool.QueryRow(ctx, `
		SELECT `+taskCILinkColumns+` FROM task_ci_links WHERE repo = $1 AND branch = $2`,
		repo, branch))
}
