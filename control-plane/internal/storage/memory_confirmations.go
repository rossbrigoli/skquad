package storage

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// TG-8 slice C: confirmation gates + standing grants, in-memory mirror
// of the Postgres implementation in postgres_confirmations.go. Same
// filter semantics and the same guarded-transition contract
// (expectedFrom mismatch ⇒ ErrConflict).

func clonePendingConfirmation(c *domain.PendingConfirmation) *domain.PendingConfirmation {
	out := *c
	if c.ExecArgv != nil {
		out.ExecArgv = append([]string{}, c.ExecArgv...)
	}
	// As Postgres reads it: COALESCE(decided_at, approved_at).
	if out.DecidedAt == nil {
		out.DecidedAt = c.ApprovedAt
	}
	return &out
}

func cloneStandingGrant(g *domain.StandingGrant) *domain.StandingGrant {
	out := *g
	return &out
}

func (m *MemoryStore) CreatePendingConfirmation(_ context.Context, c *domain.PendingConfirmation) (*domain.PendingConfirmation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	created := clonePendingConfirmation(c)
	created.ID = uuid.NewString()
	created.AgentName = ""
	if created.State == "" {
		created.State = domain.ConfirmationPending
	}
	now := time.Now().UTC()
	created.CreatedAt = now
	created.UpdatedAt = now
	m.pendingConfirms[created.ID] = created
	return clonePendingConfirmation(created), nil
}

func (m *MemoryStore) CreateOrReusePendingConfirmation(_ context.Context, c *domain.PendingConfirmation, freshSince, renotifyBefore time.Time) (*domain.PendingConfirmation, ConfirmationDedup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var newest *domain.PendingConfirmation
	for _, row := range m.pendingConfirms {
		if row.State != domain.ConfirmationPending || row.ResourceID != c.ResourceID || row.AgentID != c.AgentID ||
			row.Tool != c.Tool || row.ArgsHash != c.ArgsHash {
			continue
		}
		if row.CreatedAt.Before(freshSince) {
			row.State = domain.ConfirmationExpired
			row.UpdatedAt = time.Now().UTC()
			continue
		}
		if row.RequestedBy != c.RequestedBy {
			continue
		}
		if newest == nil || row.CreatedAt.After(newest.CreatedAt) {
			newest = row
		}
	}
	if newest != nil {
		if newest.InboxMessageID == "" && newest.UpdatedAt.Before(renotifyBefore) {
			newest.UpdatedAt = time.Now().UTC()
			return clonePendingConfirmation(newest), ConfirmationReclaimed, nil
		}
		return clonePendingConfirmation(newest), ConfirmationReused, nil
	}
	created := clonePendingConfirmation(c)
	created.ID = uuid.NewString()
	created.AgentName = ""
	created.State = domain.ConfirmationPending
	now := time.Now().UTC()
	created.CreatedAt = now
	created.UpdatedAt = now
	m.pendingConfirms[created.ID] = created
	return clonePendingConfirmation(created), ConfirmationCreated, nil
}

func (m *MemoryStore) GetPendingConfirmation(_ context.Context, id string) (*domain.PendingConfirmation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.pendingConfirms[id]
	if !ok {
		return nil, ErrNotFound
	}
	return clonePendingConfirmation(c), nil
}

func (m *MemoryStore) ListPendingConfirmations(_ context.Context, f ConfirmationFilter) ([]*domain.PendingConfirmation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.PendingConfirmation, 0, len(m.pendingConfirms))
	for _, c := range m.pendingConfirms {
		if !confirmationMatchesFilter(c, f) {
			continue
		}
		out = append(out, clonePendingConfirmation(c))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// confirmationMatchesFilter applies every set field of f.
func confirmationMatchesFilter(c *domain.PendingConfirmation, f ConfirmationFilter) bool {
	for _, pair := range [][2]string{
		{f.State, string(c.State)}, {f.RequestedBy, c.RequestedBy}, {f.ResourceID, c.ResourceID},
		{f.AgentID, c.AgentID}, {f.ArgsHash, c.ArgsHash}, {f.InboxMessageID, c.InboxMessageID},
	} {
		if pair[0] != "" && pair[0] != pair[1] {
			return false
		}
	}
	return f.CreatedAfter == nil || c.CreatedAt.After(*f.CreatedAfter)
}

func (m *MemoryStore) UpdateConfirmationState(ctx context.Context, id string, expectedFrom domain.ConfirmationState, up ConfirmationUpdate) (*domain.PendingConfirmation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.updateConfirmationStateLocked(id, expectedFrom, up)
	if err != nil {
		return nil, err
	}
	m.drainPendingAuditsLocked(ctx, c.ResourceID)
	return clonePendingConfirmation(c), nil
}

func (m *MemoryStore) updateConfirmationStateLocked(id string, expectedFrom domain.ConfirmationState, up ConfirmationUpdate) (*domain.PendingConfirmation, error) {
	c, ok := m.pendingConfirms[id]
	if !ok {
		return nil, ErrNotFound
	}
	if c.State != expectedFrom {
		return nil, ErrConflict
	}
	c.State = up.State
	if up.InboxMessageID != nil {
		c.InboxMessageID = *up.InboxMessageID
	}
	if up.ApprovedAt != nil {
		c.ApprovedAt = up.ApprovedAt
	}
	if up.ConsumedAt != nil {
		c.ConsumedAt = up.ConsumedAt
	}
	if up.DeniedReason != "" {
		c.DeniedReason = up.DeniedReason
	}
	if up.DecidedBy != "" {
		c.DecidedBy = up.DecidedBy
	}
	if up.DecidedAt != nil {
		c.DecidedAt = up.DecidedAt
	}
	c.UpdatedAt = time.Now().UTC()
	return c, nil
}

func (m *MemoryStore) ApproveConfirmationStanding(ctx context.Context, id string, approvedAt time.Time, g *domain.StandingGrant) (*domain.PendingConfirmation, *domain.StandingGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.updateConfirmationStateLocked(id, domain.ConfirmationPending, ConfirmationUpdate{
		State: domain.ConfirmationApprovedStanding, ApprovedAt: &approvedAt,
		DecidedBy: g.CreatedBy, DecidedAt: &approvedAt,
	})
	if err != nil {
		return nil, nil, err
	}
	grant := m.upsertStandingGrantLocked(g)
	annotatePendingAudits(ctx, "standing_grant_id", grant.ID)
	m.drainPendingAuditsLocked(ctx, c.ResourceID)
	return clonePendingConfirmation(c), cloneStandingGrant(grant), nil
}

func (m *MemoryStore) FindLiveStandingGrant(_ context.Context, resourceID, agentID, tool string, now time.Time) (*domain.StandingGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, g := range m.standingGrants {
		if g.RevokedAt != nil {
			continue
		}
		if g.ResourceID == resourceID && g.AgentID == agentID && g.Tool == tool && g.ExpiresAt.After(now) {
			return cloneStandingGrant(g), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpsertStandingGrant(ctx context.Context, g *domain.StandingGrant) (*domain.StandingGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	grant := m.upsertStandingGrantLocked(g)
	annotatePendingAudits(ctx, "standing_grant_id", grant.ID)
	m.drainPendingAuditsLocked(ctx, grant.ResourceID)
	return cloneStandingGrant(grant), nil
}

func (m *MemoryStore) upsertStandingGrantLocked(g *domain.StandingGrant) *domain.StandingGrant {
	for _, existing := range m.standingGrants {
		if existing.RevokedAt == nil && existing.ResourceID == g.ResourceID && existing.AgentID == g.AgentID && existing.Tool == g.Tool {
			existing.ExpiresAt = g.ExpiresAt
			existing.CreatedBy = g.CreatedBy
			return existing
		}
	}
	created := cloneStandingGrant(g)
	created.ID = uuid.NewString()
	created.CreatedAt = time.Now().UTC()
	m.standingGrants[created.ID] = created
	return created
}

func (m *MemoryStore) GetStandingGrant(_ context.Context, id string) (*domain.StandingGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	g, ok := m.standingGrants[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneStandingGrant(g), nil
}

func (m *MemoryStore) ListStandingGrants(_ context.Context, f StandingGrantFilter) ([]*domain.StandingGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.StandingGrant, 0, len(m.standingGrants))
	for _, g := range m.standingGrants {
		if g.RevokedAt != nil && !f.IncludeRevoked {
			continue
		}
		if f.OwnerUserID != "" && m.standingGrantOwnerLocked(g) != f.OwnerUserID {
			continue
		}
		out = append(out, cloneStandingGrant(g))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// standingGrantOwnerLocked is who owns g: for a system-exec grant the
// owner of the agent's squad (ADR-0028 D3), otherwise the resource owner.
func (m *MemoryStore) standingGrantOwnerLocked(g *domain.StandingGrant) string {
	if g.ResourceID == SystemExecResourceID {
		agent, ok := m.agents[g.AgentID]
		if !ok {
			return ""
		}
		if squad, ok := m.squads[agent.SquadID]; ok {
			return squad.OwnerID
		}
		return ""
	}
	if res, ok := m.resources[g.ResourceID]; ok {
		return res.OwnerUserID
	}
	return ""
}

func (m *MemoryStore) RevokeStandingGrant(ctx context.Context, id string, at time.Time) (*domain.StandingGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.standingGrants[id]
	if !ok || g.RevokedAt != nil {
		return nil, ErrNotFound
	}
	g.RevokedAt = &at
	m.drainPendingAuditsLocked(ctx, g.ResourceID)
	return cloneStandingGrant(g), nil
}
