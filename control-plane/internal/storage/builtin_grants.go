package storage

// S-390 (ADR-0023): per-agent built-in tool grants (migration 0076
// agent_builtin_grants), plus the system-web invariant: an agent holds the
// system `web` resource grant (SystemWebResourceID) iff it holds the
// web_fetch built-in grant. This file is the single derivation of that
// grant (both directions: SetAgentPermissions flips web_fetch when an owner
// explicitly adds or drops system-web); migration 0076 retired the 0071
// AFTER INSERT trigger. Whether the grant is LIVE also depends on the
// platform web_fetch flag: the control plane leaves system-web out of the
// gateway policy snapshot while the flag is off (httpapi/egress.go).
//
// Reads return the raw stored names. Callers canonicalise with
// domain.CanonicalBuiltinGrants, which ignores names this control plane
// does not know (a row written by a newer release survives a rollback
// without breaking any read). Writes keep such rows: SetAgentBuiltinGrants
// only deletes names it knows to be grantable.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// BuiltinGrantStore persists per-agent built-in tool grants.
type BuiltinGrantStore interface {
	// ListAgentBuiltinGrants returns the agent's stored tool names (raw,
	// unknown names included, sorted). ErrNotFound when the agent does not
	// exist.
	ListAgentBuiltinGrants(ctx context.Context, agentID string) ([]string, error)
	// SetAgentBuiltinGrants replaces the agent's granted set with tools
	// (every name must be grantable; ErrInvalidInput otherwise) when the
	// stored canonical set still hashes to expectedETag
	// (domain.BuiltinGrantsETag); ErrPreconditionFailed otherwise. Rows
	// that stay granted keep their granted_by/created_at; stored unknown
	// names are kept. The system-web grant follows web_fetch, and pending
	// audits on ctx are written in the same transaction (S-86).
	SetAgentBuiltinGrants(ctx context.Context, agentID string, tools []string, expectedETag, grantedBy string) error
	// AgentHoldsBuiltinGrant reports whether the agent holds one tool.
	AgentHoldsBuiltinGrant(ctx context.Context, agentID, tool string) (bool, error)
	// ParkedSystemWebConstraints returns the constraints the agent's
	// system-web grant had when web_fetch was last revoked (restored on
	// re-grant), or nil when none are parked.
	ParkedSystemWebConstraints(ctx context.Context, agentID string) (json.RawMessage, error)
}

// validateGrantableTools rejects any name that may not be stored as a
// built-in grant (unknown names, browser).
func validateGrantableTools(tools []string) error {
	for _, t := range tools {
		if !domain.IsGrantableBuiltinTool(t) {
			return ErrInvalidInput
		}
	}
	return nil
}

// builtinGrantsToRemove returns the grantable names in current that are
// not in next. Unknown stored names are never returned (kept on write).
func builtinGrantsToRemove(current, next []string) []string {
	out := []string{}
	for _, n := range current {
		if domain.IsGrantableBuiltinTool(n) && !slices.Contains(next, n) {
			out = append(out, n)
		}
	}
	return out
}

// --- Postgres --------------------------------------------------------------

func (p *PostgresStore) ListAgentBuiltinGrants(ctx context.Context, agentID string) ([]string, error) {
	var exists bool
	if err := p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE id = $1)`, agentID).Scan(&exists); err != nil {
		return nil, mapPgErr(err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	return listBuiltinGrantsQ(ctx, p.pool, agentID)
}

type pgQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listBuiltinGrantsQ(ctx context.Context, q pgQuerier, agentID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT tool_name FROM agent_builtin_grants WHERE agent_id = $1 ORDER BY tool_name`, agentID)
	if err != nil {
		return nil, mapPgErr(err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, mapPgErr(err)
		}
		names = append(names, n)
	}
	return names, mapPgErr(rows.Err())
}

func (p *PostgresStore) SetAgentBuiltinGrants(ctx context.Context, agentID string, tools []string, expectedETag, grantedBy string) error {
	if err := validateGrantableTools(tools); err != nil {
		return err
	}
	next := domain.CanonicalBuiltinGrants(tools)
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return mapPgErr(err)
	}
	defer tx.Rollback(ctx)

	// The agent row lock serialises every writer of this agent's grant
	// set and of its system-web row (SetAgentPermissions takes it too).
	if err := lockAgentTx(ctx, tx, agentID); err != nil {
		return err
	}
	current, err := listBuiltinGrantsQ(ctx, tx, agentID)
	if err != nil {
		return err
	}
	if domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(current)) != expectedETag {
		return ErrPreconditionFailed
	}
	if remove := builtinGrantsToRemove(current, next); len(remove) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = ANY($2)`, agentID, remove); err != nil {
			return mapPgErr(err)
		}
	}
	if err := insertBuiltinGrantsTx(ctx, tx, agentID, next, grantedBy); err != nil {
		return err
	}
	changed, err := syncSystemWebGrantTx(ctx, tx, agentID, slices.Contains(next, domain.BuiltinToolWebFetch))
	if err != nil {
		return err
	}
	if changed {
		if err := p.enqueueAgentUpsertByIDTx(ctx, tx, agentID); err != nil {
			return err
		}
	}
	if err := p.writePendingAuditsTx(ctx, tx, agentID); err != nil {
		return err
	}
	return mapPgErr(tx.Commit(ctx))
}

func (p *PostgresStore) AgentHoldsBuiltinGrant(ctx context.Context, agentID, tool string) (bool, error) {
	var held bool
	err := p.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = $2)
	`, agentID, tool).Scan(&held)
	return held, mapPgErr(err)
}

// lockAgentTx takes the agent row lock; ErrNotFound when it is gone.
// FOR NO KEY UPDATE, not FOR UPDATE: it still conflicts with itself (so
// SetAgentBuiltinGrants and SetAgentPermissions serialise per agent) but
// not with the FOR KEY SHARE lock every FK insert referencing the agent
// takes — FOR UPDATE would deadlock against a concurrent
// GrantAgentPermission on the same (agent, resource) and block every
// message/task/metering insert for the agent for the whole transaction.
func lockAgentTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM agents WHERE id = $1 FOR NO KEY UPDATE`, agentID).Scan(&id)
	return mapPgErr(err)
}

// insertBuiltinGrantsTx inserts grants, keeping existing rows untouched
// (their granted_by/created_at survive). grantedBy "" stores NULL: a
// platform-applied grant (new-agent defaults, backfill).
func insertBuiltinGrantsTx(ctx context.Context, tx pgx.Tx, agentID string, tools []string, grantedBy string) error {
	if len(tools) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO agent_builtin_grants (agent_id, tool_name, granted_by)
		SELECT $1, t, nullif($3, '')::uuid FROM unnest($2::text[]) AS t
		ON CONFLICT (agent_id, tool_name) DO NOTHING
	`, agentID, tools, grantedBy)
	return mapPgErr(err)
}

// syncSystemWebGrantTx makes the system-web grant follow web_fetch:
// present (granted by the system principal) when the agent holds
// web_fetch, absent otherwise. An existing row keeps its constraints.
// Owner-narrowed constraints survive a revoke/re-grant: a removed row with
// non-empty constraints is parked (agent_system_web_parked) and a re-added
// row takes the parked constraints back instead of '{}' (which would
// silently widen the grant to the resource ceiling). Reports whether a row
// was added or removed.
func syncSystemWebGrantTx(ctx context.Context, tx pgx.Tx, agentID string, holdsWebFetch bool) (bool, error) {
	if holdsWebFetch {
		tag, err := tx.Exec(ctx, `
			INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
			SELECT $1, $2, $3, $4,
			       coalesce((SELECT constraints FROM agent_system_web_parked WHERE agent_id = $1), '{}'::jsonb)
			ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING`,
			agentID, string(domain.ResWeb), SystemWebResourceID, SystemWebUserID)
		if err != nil {
			return false, mapPgErr(err)
		}
		// The row is present now: a parked copy has nothing left to restore.
		if err := clearParkedSystemWebTx(ctx, tx, agentID); err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}
	var removed []byte
	err := tx.QueryRow(ctx, `
		DELETE FROM agent_permissions
		WHERE agent_id = $1 AND resource_type = $2 AND resource_id = $3
		RETURNING coalesce(constraints, '{}'::jsonb)`,
		agentID, string(domain.ResWeb), SystemWebResourceID).Scan(&removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, mapPgErr(err)
	}
	return true, parkSystemWebConstraintsTx(ctx, tx, agentID, removed)
}

// parkSystemWebConstraintsTx keeps the constraints of a removed system-web
// row for the next re-grant. Empty constraints park nothing (the re-grant
// default '{}' is the same thing).
func parkSystemWebConstraintsTx(ctx context.Context, tx pgx.Tx, agentID string, constraints []byte) error {
	if !hasGrantConstraints(constraints) {
		return clearParkedSystemWebTx(ctx, tx, agentID)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO agent_system_web_parked (agent_id, constraints)
		VALUES ($1, $2)
		ON CONFLICT (agent_id) DO UPDATE SET constraints = EXCLUDED.constraints, parked_at = now()`,
		agentID, constraints)
	return mapPgErr(err)
}

func clearParkedSystemWebTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM agent_system_web_parked WHERE agent_id = $1`, agentID)
	return mapPgErr(err)
}

// storedSystemWebTx returns the agent's system-web row constraints and
// whether the row exists (read before SetAgentPermissions rewrites it).
func storedSystemWebTx(ctx context.Context, tx pgx.Tx, agentID string) ([]byte, bool, error) {
	var constraints []byte
	err := tx.QueryRow(ctx, `
		SELECT coalesce(constraints, '{}'::jsonb) FROM agent_permissions
		WHERE agent_id = $1 AND resource_type = $2 AND resource_id = $3`,
		agentID, string(domain.ResWeb), SystemWebResourceID).Scan(&constraints)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, mapPgErr(err)
	}
	return constraints, true, nil
}

// setWebFetchGrantTx grants (grantedBy "" stores NULL) or revokes the
// web_fetch built-in grant: the reverse direction of the invariant, used
// when PUT /permissions explicitly adds or drops system-web.
func setWebFetchGrantTx(ctx context.Context, tx pgx.Tx, agentID string, grant bool, grantedBy string) error {
	if grant {
		return insertBuiltinGrantsTx(ctx, tx, agentID, []string{domain.BuiltinToolWebFetch}, grantedBy)
	}
	_, err := tx.Exec(ctx, `DELETE FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = $2`, agentID, domain.BuiltinToolWebFetch)
	return mapPgErr(err)
}

func grantedByOf(p *domain.AgentPermission) string {
	if p == nil {
		return ""
	}
	return p.GrantedBy
}

// hasGrantConstraints reports whether raw narrows the grant (a non-empty
// JSON object). Unparsable bytes count as constraints (kept, never lost).
func hasGrantConstraints(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return true
	}
	return len(obj) > 0
}

// SystemWebRequested reports whether perms contains the system-web grant
// and returns that entry.
func SystemWebRequested(perms []domain.AgentPermission) (*domain.AgentPermission, bool) {
	for i := range perms {
		if domain.CanonicalResourceType(perms[i].ResourceType) == domain.ResWeb && perms[i].ResourceID == SystemWebResourceID {
			return &perms[i], true
		}
	}
	return nil, false
}

func (p *PostgresStore) ParkedSystemWebConstraints(ctx context.Context, agentID string) (json.RawMessage, error) {
	var constraints []byte
	err := p.pool.QueryRow(ctx, `SELECT constraints FROM agent_system_web_parked WHERE agent_id = $1`, agentID).Scan(&constraints)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPgErr(err)
	}
	return json.RawMessage(constraints), nil
}

// holdsBuiltinGrantTx reads one grant inside a transaction.
func holdsBuiltinGrantTx(ctx context.Context, tx pgx.Tx, agentID, tool string) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM agent_builtin_grants WHERE agent_id = $1 AND tool_name = $2)
	`, agentID, tool).Scan(&held)
	return held, mapPgErr(err)
}

// --- MemoryStore -----------------------------------------------------------

// memBuiltinGrant is one agent_builtin_grants row.
type memBuiltinGrant struct {
	grantedBy string
	createdAt time.Time
}

func (m *MemoryStore) ListAgentBuiltinGrants(_ context.Context, agentID string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return nil, ErrNotFound
	}
	return m.builtinGrantNamesLocked(agentID), nil
}

func (m *MemoryStore) builtinGrantNamesLocked(agentID string) []string {
	names := make([]string, 0, len(m.builtinGrants[agentID]))
	for n := range m.builtinGrants[agentID] {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (m *MemoryStore) SetAgentBuiltinGrants(ctx context.Context, agentID string, tools []string, expectedETag, grantedBy string) error {
	if err := validateGrantableTools(tools); err != nil {
		return err
	}
	next := domain.CanonicalBuiltinGrants(tools)
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[agentID]
	if !ok {
		return ErrNotFound
	}
	current := m.builtinGrantNamesLocked(agentID)
	if domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(current)) != expectedETag {
		return ErrPreconditionFailed
	}
	for _, n := range builtinGrantsToRemove(current, next) {
		delete(m.builtinGrants[agentID], n)
	}
	m.insertBuiltinGrantsLocked(agentID, next, grantedBy)
	if m.syncSystemWebGrantLocked(agentID, slices.Contains(next, domain.BuiltinToolWebFetch)) {
		m.enqueueAgentOutboxLocked(domain.KubernetesOpUpsertAgent, agent)
	}
	m.drainPendingAuditsLocked(ctx, agentID)
	return nil
}

func (m *MemoryStore) AgentHoldsBuiltinGrant(_ context.Context, agentID, tool string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.builtinGrants[agentID][tool]
	return ok, nil
}

// InjectRawBuiltinGrant stores a grant row WITHOUT validation, the way a
// newer control plane could have written it (test seam for the
// read-tolerance contract; never called by production code).
func (m *MemoryStore) InjectRawBuiltinGrant(agentID, tool string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.insertBuiltinGrantsLocked(agentID, []string{tool}, "")
}

func (m *MemoryStore) insertBuiltinGrantsLocked(agentID string, tools []string, grantedBy string) {
	if len(tools) == 0 {
		return
	}
	rows, ok := m.builtinGrants[agentID]
	if !ok {
		rows = map[string]*memBuiltinGrant{}
		m.builtinGrants[agentID] = rows
	}
	now := time.Now().UTC()
	for _, t := range tools {
		if _, exists := rows[t]; !exists {
			rows[t] = &memBuiltinGrant{grantedBy: grantedBy, createdAt: now}
		}
	}
}

// syncSystemWebGrantLocked is the MemoryStore twin of
// syncSystemWebGrantTx (constraint parking included). Callers hold m.mu.
func (m *MemoryStore) syncSystemWebGrantLocked(agentID string, holdsWebFetch bool) bool {
	key := permissionKey(agentID, domain.ResWeb, SystemWebResourceID)
	perm, present := m.permissions[key]
	switch {
	case holdsWebFetch && !present:
		constraints := json.RawMessage(`{}`)
		if parked, ok := m.parkedSystemWeb[agentID]; ok {
			constraints = slices.Clone(parked)
		}
		m.permissions[key] = &domain.AgentPermission{
			ID:           uuid.NewString(),
			AgentID:      agentID,
			ResourceType: domain.ResWeb,
			ResourceID:   SystemWebResourceID,
			GrantedBy:    SystemWebUserID,
			CreatedAt:    time.Now().UTC(),
			Constraints:  constraints,
		}
		delete(m.parkedSystemWeb, agentID)
		return true
	case holdsWebFetch && present:
		delete(m.parkedSystemWeb, agentID)
	case !holdsWebFetch && present:
		m.parkSystemWebConstraintsLocked(agentID, perm.Constraints)
		delete(m.permissions, key)
		return true
	}
	return false
}

func (m *MemoryStore) parkSystemWebConstraintsLocked(agentID string, constraints json.RawMessage) {
	if !hasGrantConstraints(constraints) {
		delete(m.parkedSystemWeb, agentID)
		return
	}
	m.parkedSystemWeb[agentID] = slices.Clone(constraints)
}

// setWebFetchGrantLocked is the MemoryStore twin of setWebFetchGrantTx.
func (m *MemoryStore) setWebFetchGrantLocked(agentID string, grant bool, grantedBy string) {
	if grant {
		m.insertBuiltinGrantsLocked(agentID, []string{domain.BuiltinToolWebFetch}, grantedBy)
		return
	}
	delete(m.builtinGrants[agentID], domain.BuiltinToolWebFetch)
}

func (m *MemoryStore) ParkedSystemWebConstraints(_ context.Context, agentID string) (json.RawMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if parked, ok := m.parkedSystemWeb[agentID]; ok {
		return slices.Clone(parked), nil
	}
	return nil, nil
}
