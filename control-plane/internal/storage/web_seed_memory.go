package storage

// TG-3 (S-249): MemoryStore counterpart of migration
// 0046_web_seed.sql. Production seeding runs in SQL; this helper gives
// MemoryStore-based tests/dev the same idempotent state: the system
// `web` resource plus the system-web grants. Since S-390 (migration
// 0076) an agent holds system-web iff it holds the web_fetch built-in
// grant.

import (
	"context"
	"encoding/json"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// SystemWebUserID is the fixed system principal owning the seeded web
// resource and grants (mirrors migration 0046).
const SystemWebUserID = "736b7175-6164-4000-8000-000000000001"

// SystemWebResourceID is the fixed id of the system `web` resource
// (mirrors migration 0046).
const SystemWebResourceID = "736b7175-6164-4000-8000-000000000002"

// SystemWebCeiling mirrors the BT-6 defaults: 256 KiB cap, no rate
// limit, no private-network reach, empty denylists. timeout_seconds is
// seeded explicitly so admins can raise the per-fetch ceiling (up to
// 300) without grants exceeding it.
const SystemWebCeiling = `{"deny_domains": [], "deny_cidrs": [], "max_bytes": 262144, "timeout_seconds": 30, "allow_private_network": false}`

// SeedSystemWeb idempotently registers the system web resource (the
// fixed SystemWebResourceID: MemoryStore.CreateResource would assign a
// random id) and re-derives every agent's system-web grant from its
// web_fetch built-in grant (S-390, ADR-0023: system-web follows web_fetch,
// independent of the platform flag — the same rule as migration 0076).
func (m *MemoryStore) SeedSystemWeb(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.resources[SystemWebResourceID]; !ok {
		now := time.Now().UTC()
		m.resources[SystemWebResourceID] = &domain.RegistryResource{
			ID:             SystemWebResourceID,
			Type:           domain.ResWeb,
			Name:           "system-web",
			Description:    "Platform-wide governed web fetch (migration from built-in BT-6).",
			Manifest:       json.RawMessage(`{}`),
			Status:         domain.ResourceActive,
			RegisteredBy:   SystemWebUserID,
			CreatedAt:      now,
			EndpointConfig: json.RawMessage(SystemWebCeiling),
			PolicyCeiling:  json.RawMessage(SystemWebCeiling),
			RiskTier:       "medium",
			EgressClass:    "public",
		}
	}
	// Reads m.builtinGrants directly: calling a locking getter here would
	// self-deadlock (the pre-S-390 version called GetBuiltinTool).
	for agentID := range m.agents {
		_, holds := m.builtinGrants[agentID][domain.BuiltinToolWebFetch]
		m.syncSystemWebGrantLocked(agentID, holds)
	}
	return nil
}
