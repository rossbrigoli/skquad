package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// TG-8 slice C: confirmation gates + standing grants
// (docs/tg8-grant-approvals-spec.md §C). Kept out of the
// already-gigantic postgres.go, following the inbox/grant-requests split.

const pendingConfirmationColumns = `id::text, resource_id::text, agent_id::text, tool, args_hash,
	state, coalesce(inbox_message_id, ''), requested_by::text, denied_reason,
	approved_at, consumed_at, created_at, updated_at, coalesce(display, ''), coalesce(exec_argv::text, ''),
	coalesce(decided_by::text, ''), coalesce(decided_at, approved_at)`

func scanPendingConfirmation(row pgx.Row) (*domain.PendingConfirmation, error) {
	var c domain.PendingConfirmation
	var argv string
	err := row.Scan(&c.ID, &c.ResourceID, &c.AgentID, &c.Tool, &c.ArgsHash,
		&c.State, &c.InboxMessageID, &c.RequestedBy, &c.DeniedReason,
		&c.ApprovedAt, &c.ConsumedAt, &c.CreatedAt, &c.UpdatedAt, &c.Display, &argv,
		&c.DecidedBy, &c.DecidedAt)
	if err != nil {
		return nil, mapPgErr(err)
	}
	if argv != "" {
		if err := json.Unmarshal([]byte(argv), &c.ExecArgv); err != nil {
			return nil, fmt.Errorf("pending confirmation %s: exec_argv: %w", c.ID, err)
		}
	}
	return &c, nil
}

func (p *PostgresStore) CreatePendingConfirmation(ctx context.Context, c *domain.PendingConfirmation) (*domain.PendingConfirmation, error) {
	state := c.State
	if state == "" {
		state = domain.ConfirmationPending
	}
	var inboxArg any
	if c.InboxMessageID != "" {
		inboxArg = c.InboxMessageID
	}
	row := p.pool.QueryRow(ctx, insertPendingConfirmationSQL,
		c.ResourceID, c.AgentID, c.Tool, c.ArgsHash, string(state), inboxArg, c.RequestedBy, displayArg(c.Display), execArgvArg(c.ExecArgv))
	return scanPendingConfirmation(row)
}

const insertPendingConfirmationSQL = `
	INSERT INTO pending_confirmations
		(resource_id, agent_id, tool, args_hash, state, inbox_message_id, requested_by, display, exec_argv)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)
	RETURNING ` + pendingConfirmationColumns

// execArgvArg stores a nil argv as NULL, any other as its JSON text.
func execArgvArg(argv []string) any {
	if argv == nil {
		return nil
	}
	body, _ := json.Marshal(argv)
	return string(body)
}

// displayArg stores an empty display as NULL.
func displayArg(display string) any {
	if display == "" {
		return nil
	}
	return display
}

// CreateOrReusePendingConfirmation runs the dedup lookup, the re-send
// claim and the insert in one transaction under an advisory lock on the
// call key, so concurrent checks for the same call share one row and at
// most one of them is told to send the owner's inbox message.
func (p *PostgresStore) CreateOrReusePendingConfirmation(ctx context.Context, c *domain.PendingConfirmation, freshSince, renotifyBefore time.Time) (*domain.PendingConfirmation, ConfirmationDedup, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, 0, mapPgErr(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	key := "pending_confirmation|" + c.ResourceID + "|" + c.AgentID + "|" + c.ArgsHash + "|" + c.Tool
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return nil, 0, mapPgErr(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE pending_confirmations SET state = 'expired', updated_at = now()
		WHERE resource_id = $1 AND agent_id = $2 AND tool = $3 AND args_hash = $4
		  AND state = 'pending' AND created_at < $5`,
		c.ResourceID, c.AgentID, c.Tool, c.ArgsHash, freshSince); err != nil {
		return nil, 0, mapPgErr(err)
	}
	existing, err := scanPendingConfirmation(tx.QueryRow(ctx, `
		SELECT `+pendingConfirmationColumns+` FROM pending_confirmations
		WHERE resource_id = $1 AND agent_id = $2 AND tool = $3 AND args_hash = $4
		  AND state = 'pending' AND requested_by = $5
		ORDER BY created_at DESC, id DESC
		LIMIT 1`,
		c.ResourceID, c.AgentID, c.Tool, c.ArgsHash, c.RequestedBy))
	switch {
	case err == nil:
		outcome := ConfirmationReused
		if existing.InboxMessageID == "" && existing.UpdatedAt.Before(renotifyBefore) {
			claimed, err := scanPendingConfirmation(tx.QueryRow(ctx, `
				UPDATE pending_confirmations SET updated_at = now()
				WHERE id = $1 AND state = 'pending' AND inbox_message_id IS NULL AND updated_at < $2
				RETURNING `+pendingConfirmationColumns,
				existing.ID, renotifyBefore))
			switch {
			case err == nil:
				existing, outcome = claimed, ConfirmationReclaimed
			case !errors.Is(err, ErrNotFound):
				return nil, 0, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, 0, mapPgErr(err)
		}
		return existing, outcome, nil
	case !errors.Is(err, ErrNotFound):
		return nil, 0, err
	}
	created, err := scanPendingConfirmation(tx.QueryRow(ctx, insertPendingConfirmationSQL,
		c.ResourceID, c.AgentID, c.Tool, c.ArgsHash, string(domain.ConfirmationPending), nil, c.RequestedBy, displayArg(c.Display), execArgvArg(c.ExecArgv)))
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, mapPgErr(err)
	}
	return created, ConfirmationCreated, nil
}

func (p *PostgresStore) GetPendingConfirmation(ctx context.Context, id string) (*domain.PendingConfirmation, error) {
	row := p.pool.QueryRow(ctx, `SELECT `+pendingConfirmationColumns+` FROM pending_confirmations WHERE id = $1`, id)
	return scanPendingConfirmation(row)
}

func (p *PostgresStore) ListPendingConfirmations(ctx context.Context, f ConfirmationFilter) ([]*domain.PendingConfirmation, error) {
	sql := `SELECT ` + pendingConfirmationColumns + ` FROM pending_confirmations pc`
	where := " WHERE true"
	args := []any{}
	n := 0
	if f.State != "" {
		n++
		where += ` AND pc.state = $` + strconv.Itoa(n)
		args = append(args, f.State)
	}
	if f.RequestedBy != "" {
		n++
		where += ` AND pc.requested_by = $` + strconv.Itoa(n)
		args = append(args, f.RequestedBy)
	}
	if f.ResourceID != "" {
		n++
		where += ` AND pc.resource_id = $` + strconv.Itoa(n)
		args = append(args, f.ResourceID)
	}
	if f.AgentID != "" {
		n++
		where += ` AND pc.agent_id = $` + strconv.Itoa(n)
		args = append(args, f.AgentID)
	}
	if f.ArgsHash != "" {
		n++
		where += ` AND pc.args_hash = $` + strconv.Itoa(n)
		args = append(args, f.ArgsHash)
	}
	if f.InboxMessageID != "" {
		n++
		where += ` AND pc.inbox_message_id = $` + strconv.Itoa(n)
		args = append(args, f.InboxMessageID)
	}
	if f.CreatedAfter != nil {
		n++
		where += ` AND pc.created_at > $` + strconv.Itoa(n)
		args = append(args, *f.CreatedAfter)
	}
	sql += where + " ORDER BY pc.created_at DESC, pc.id DESC"
	if f.Limit > 0 {
		sql += " LIMIT " + strconv.Itoa(f.Limit)
	}
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.PendingConfirmation{}
	for rows.Next() {
		c, err := scanPendingConfirmation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, mapPgErr(rows.Err())
}

// errConfirmationNotMoved rolls back a state change whose expected state did
// not match; UpdateConfirmationState turns it into ErrNotFound or ErrConflict.
var errConfirmationNotMoved = errors.New("confirmation state did not move")

func (p *PostgresStore) UpdateConfirmationState(ctx context.Context, id string, expectedFrom domain.ConfirmationState, up ConfirmationUpdate) (*domain.PendingConfirmation, error) {
	err := p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		return updateConfirmationStateTx(ctx, tx, id, expectedFrom, up)
	})
	if err != nil {
		return nil, p.confirmationMoveErr(ctx, id, err)
	}
	return p.GetPendingConfirmation(ctx, id)
}

// updateConfirmationStateTx applies the guarded transition in tx and
// returns the confirmation's resource id, or errConfirmationNotMoved.
func updateConfirmationStateTx(ctx context.Context, tx pgx.Tx, id string, expectedFrom domain.ConfirmationState, up ConfirmationUpdate) (string, error) {
	var resourceID string
	err := tx.QueryRow(ctx, `
		UPDATE pending_confirmations SET
			state = $3,
			inbox_message_id = COALESCE($4, inbox_message_id),
			approved_at = COALESCE($5, approved_at),
			consumed_at = COALESCE($6, consumed_at),
			denied_reason = CASE WHEN $7::text = '' THEN denied_reason ELSE $7::text END,
			decided_by = COALESCE($8::uuid, decided_by),
			decided_at = COALESCE($9, decided_at),
			updated_at = now()
		WHERE id = $1 AND state = $2
		RETURNING resource_id::text`,
		id, string(expectedFrom), string(up.State),
		up.InboxMessageID, timeArg(up.ApprovedAt), timeArg(up.ConsumedAt), up.DeniedReason,
		uuidArg(up.DecidedBy), timeArg(up.DecidedAt)).Scan(&resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Nothing moved: the transaction rolls back, no audit is written.
		return "", errConfirmationNotMoved
	}
	if err != nil {
		return "", mapPgErr(err)
	}
	return resourceID, nil
}

// confirmationMoveErr turns errConfirmationNotMoved into ErrNotFound (no
// such row) or ErrConflict (the row moved under us).
func (p *PostgresStore) confirmationMoveErr(ctx context.Context, id string, err error) error {
	if !errors.Is(err, errConfirmationNotMoved) {
		return err
	}
	if _, getErr := p.GetPendingConfirmation(ctx, id); getErr != nil {
		return getErr
	}
	return ErrConflict
}

func (p *PostgresStore) ApproveConfirmationStanding(ctx context.Context, id string, approvedAt time.Time, g *domain.StandingGrant) (*domain.PendingConfirmation, *domain.StandingGrant, error) {
	var grant *domain.StandingGrant
	err := p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		resourceID, err := updateConfirmationStateTx(ctx, tx, id, domain.ConfirmationPending, ConfirmationUpdate{
			State: domain.ConfirmationApprovedStanding, ApprovedAt: &approvedAt,
			DecidedBy: g.CreatedBy, DecidedAt: &approvedAt,
		})
		if err != nil {
			return "", err
		}
		grant, err = upsertStandingGrantTx(ctx, tx, g)
		if err != nil {
			return "", err
		}
		annotatePendingAudits(ctx, "standing_grant_id", grant.ID)
		return resourceID, nil
	})
	if err != nil {
		return nil, nil, p.confirmationMoveErr(ctx, id, err)
	}
	conf, err := p.GetPendingConfirmation(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return conf, grant, nil
}

const standingGrantColumns = `id::text, resource_id::text, agent_id, tool,
	expires_at, created_by, created_at, revoked_at`

func scanStandingGrant(row pgx.Row) (*domain.StandingGrant, error) {
	var g domain.StandingGrant
	err := row.Scan(&g.ID, &g.ResourceID, &g.AgentID, &g.Tool,
		&g.ExpiresAt, &g.CreatedBy, &g.CreatedAt, &g.RevokedAt)
	if err != nil {
		return nil, mapPgErr(err)
	}
	return &g, nil
}

func (p *PostgresStore) FindLiveStandingGrant(ctx context.Context, resourceID, agentID, tool string, now time.Time) (*domain.StandingGrant, error) {
	row := p.pool.QueryRow(ctx, `
		SELECT `+standingGrantColumns+` FROM standing_grants
		WHERE resource_id = $1 AND agent_id = $2 AND tool = $3
		  AND revoked_at IS NULL AND expires_at > $4`,
		resourceID, agentID, tool, now)
	return scanStandingGrant(row)
}

func (p *PostgresStore) UpsertStandingGrant(ctx context.Context, g *domain.StandingGrant) (*domain.StandingGrant, error) {
	var out *domain.StandingGrant
	err := p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		var err error
		out, err = upsertStandingGrantTx(ctx, tx, g)
		if err != nil {
			return "", err
		}
		// The handler cannot know the id of an upserted row in advance.
		annotatePendingAudits(ctx, "standing_grant_id", out.ID)
		return out.ResourceID, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func upsertStandingGrantTx(ctx context.Context, tx pgx.Tx, g *domain.StandingGrant) (*domain.StandingGrant, error) {
	row := tx.QueryRow(ctx, `
		INSERT INTO standing_grants (resource_id, agent_id, tool, expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (resource_id, agent_id, tool) WHERE revoked_at IS NULL
		DO UPDATE SET expires_at = EXCLUDED.expires_at, created_by = EXCLUDED.created_by
		RETURNING `+standingGrantColumns,
		g.ResourceID, g.AgentID, g.Tool, g.ExpiresAt, g.CreatedBy)
	return scanStandingGrant(row)
}

func (p *PostgresStore) GetStandingGrant(ctx context.Context, id string) (*domain.StandingGrant, error) {
	row := p.pool.QueryRow(ctx, `SELECT `+standingGrantColumns+` FROM standing_grants WHERE id = $1`, id)
	return scanStandingGrant(row)
}

func (p *PostgresStore) ListStandingGrants(ctx context.Context, f StandingGrantFilter) ([]*domain.StandingGrant, error) {
	sql := `SELECT ` + standingGrantColumns + ` FROM standing_grants sg`
	where := " WHERE true"
	args := []any{}
	n := 0
	if !f.IncludeRevoked {
		where += ` AND sg.revoked_at IS NULL`
	}
	if f.OwnerUserID != "" {
		n++
		// A system-exec grant (ADR-0028 D3) belongs to the owner of the
		// agent's squad; every other grant to its resource's owner.
		where += ` AND (EXISTS (SELECT 1 FROM registry_resources rr
			                 WHERE rr.id = sg.resource_id AND rr.owner_user_id = $` + strconv.Itoa(n) + `)
			OR (sg.resource_id = '` + SystemExecResourceID + `' AND EXISTS (
			     SELECT 1 FROM agents a JOIN squads s ON s.id = a.squad_id
			     WHERE a.id::text = sg.agent_id AND s.owner_id = $` + strconv.Itoa(n) + `)))`
		args = append(args, f.OwnerUserID)
	}
	sql += where + " ORDER BY sg.created_at DESC, sg.id DESC"
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	out := []*domain.StandingGrant{}
	for rows.Next() {
		g, err := scanStandingGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, mapPgErr(rows.Err())
}

func (p *PostgresStore) RevokeStandingGrant(ctx context.Context, id string, at time.Time) (*domain.StandingGrant, error) {
	var out *domain.StandingGrant
	err := p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		row := tx.QueryRow(ctx, `
			UPDATE standing_grants SET revoked_at = $2
			WHERE id = $1 AND revoked_at IS NULL
			RETURNING `+standingGrantColumns, id, at)
		var err error
		// scanStandingGrant maps pgx.ErrNoRows (already revoked or missing) to ErrNotFound.
		out, err = scanStandingGrant(row)
		if err != nil {
			return "", err
		}
		return out.ResourceID, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// uuidArg stores an empty id as NULL.
func uuidArg(id string) any {
	if id == "" {
		return nil
	}
	return id
}
