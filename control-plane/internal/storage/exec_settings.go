package storage

// S-457 (ADR-0028): per-agent exec tier and command allowlist (migration
// 0089 agent_exec_settings). No row reads as domain.DefaultExecSettings
// (tier low, no list). Settings are independent of the exec grant row,
// so they survive a revoke and re-grant of exec.

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// ExecSettingsStore persists per-agent exec settings.
type ExecSettingsStore interface {
	// GetAgentExecSettings returns the agent's canonical settings
	// (DefaultExecSettings when none are stored). ErrNotFound when the
	// agent does not exist.
	GetAgentExecSettings(ctx context.Context, agentID string) (domain.ExecSettings, error)
	// SetAgentExecSettings replaces the agent's settings when the stored
	// canonical settings still hash to expectedETag
	// (domain.ExecSettingsETag); ErrPreconditionFailed otherwise. The
	// caller validates. Pending audits on ctx are written in the same
	// transaction (S-86).
	SetAgentExecSettings(ctx context.Context, agentID string, s domain.ExecSettings, expectedETag, updatedBy string) error
}

// --- Postgres --------------------------------------------------------------

func (p *PostgresStore) GetAgentExecSettings(ctx context.Context, agentID string) (domain.ExecSettings, error) {
	var exists bool
	if err := p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE id = $1)`, agentID).Scan(&exists); err != nil {
		return domain.ExecSettings{}, mapPgErr(err)
	}
	if !exists {
		return domain.ExecSettings{}, ErrNotFound
	}
	return getExecSettingsQ(ctx, p.pool, agentID)
}

type pgRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func getExecSettingsQ(ctx context.Context, q pgRowQuerier, agentID string) (domain.ExecSettings, error) {
	var s domain.ExecSettings
	err := q.QueryRow(ctx, `SELECT tier, allowed_commands FROM agent_exec_settings WHERE agent_id = $1`, agentID).
		Scan(&s.Tier, &s.AllowedCommands)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DefaultExecSettings(), nil
	}
	if err != nil {
		return domain.ExecSettings{}, mapPgErr(err)
	}
	return domain.CanonicalExecSettings(s), nil
}

func (p *PostgresStore) SetAgentExecSettings(ctx context.Context, agentID string, s domain.ExecSettings, expectedETag, updatedBy string) error {
	next := domain.CanonicalExecSettings(s)
	return p.auditedTx(ctx, func(tx pgx.Tx) (string, error) {
		if err := lockAgentTx(ctx, tx, agentID); err != nil {
			return "", err
		}
		current, err := getExecSettingsQ(ctx, tx, agentID)
		if err != nil {
			return "", err
		}
		if domain.ExecSettingsETag(current) != expectedETag {
			return "", ErrPreconditionFailed
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO agent_exec_settings (agent_id, tier, allowed_commands, updated_by, updated_at)
			VALUES ($1, $2, $3, nullif($4, '')::uuid, now())
			ON CONFLICT (agent_id) DO UPDATE
			SET tier = EXCLUDED.tier, allowed_commands = EXCLUDED.allowed_commands,
			    updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
			agentID, next.Tier, next.AllowedCommands, updatedBy)
		return agentID, mapPgErr(err)
	})
}

// --- MemoryStore -----------------------------------------------------------

func (m *MemoryStore) GetAgentExecSettings(_ context.Context, agentID string) (domain.ExecSettings, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.agents[agentID]; !ok {
		return domain.ExecSettings{}, ErrNotFound
	}
	return m.execSettingsLocked(agentID), nil
}

func (m *MemoryStore) execSettingsLocked(agentID string) domain.ExecSettings {
	s, ok := m.execSettings[agentID]
	if !ok {
		return domain.DefaultExecSettings()
	}
	return domain.CanonicalExecSettings(s)
}

// SetAgentExecSettings does not keep updatedBy: nothing reads it back (the
// audit entry carries the actor), unlike the Postgres row's updated_by.
func (m *MemoryStore) SetAgentExecSettings(ctx context.Context, agentID string, s domain.ExecSettings, expectedETag, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agents[agentID]; !ok {
		return ErrNotFound
	}
	if domain.ExecSettingsETag(m.execSettingsLocked(agentID)) != expectedETag {
		return ErrPreconditionFailed
	}
	next := domain.CanonicalExecSettings(s)
	m.execSettings[agentID] = domain.ExecSettings{Tier: next.Tier, AllowedCommands: append([]string{}, next.AllowedCommands...)}
	m.drainPendingAuditsLocked(ctx, agentID)
	return nil
}
