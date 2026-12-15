package storage

// ADR-0028 D3 (S-457): MemoryStore counterpart of migration
// 0090_system_exec.sql: the system-exec resource that exec confirmations
// and standing grants hang off.

import (
	"context"
	"encoding/json"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// SystemExecResourceID is the fixed id of the system-exec resource
// (mirrors migration 0090).
const SystemExecResourceID = "736b7175-6164-4000-8000-000000000003"

// SystemExecResourceName is its name.
const SystemExecResourceName = "system-exec"

// SeedSystemExec idempotently registers the system-exec resource with
// the fixed SystemExecResourceID.
func (m *MemoryStore) SeedSystemExec(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.resources[SystemExecResourceID]; ok {
		return nil
	}
	m.resources[SystemExecResourceID] = &domain.RegistryResource{
		ID:             SystemExecResourceID,
		Type:           domain.ResExec,
		Name:           SystemExecResourceName,
		Description:    "Owner approvals for exec commands of agents at exec tier high (ADR-0028). Not grantable.",
		Manifest:       json.RawMessage(`{}`),
		Status:         domain.ResourceActive,
		RegisteredBy:   SystemWebUserID,
		CreatedAt:      time.Now().UTC(),
		EndpointConfig: json.RawMessage(`{}`),
		PolicyCeiling:  json.RawMessage(`{}`),
		RiskTier:       "high",
		EgressClass:    "internal",
	}
	return nil
}
