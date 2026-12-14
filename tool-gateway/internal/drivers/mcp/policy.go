package mcp

// Effective policy folding for the TG-5 slice A mcp driver
// (docs/tool-gateway.md §6.3). The fold lives in shared/mcppolicy (S-387)
// so the control plane publishes exactly what this driver enforces.

import (
	"encoding/json"

	"github.com/rossbrigoli/skquad/shared/mcppolicy"
)

// DefaultMaxArgsBytes is applied when no policy layer sets a cap.
const DefaultMaxArgsBytes = mcppolicy.DefaultMaxArgsBytes

// AuthBearer is the only auth kind the v1 mcp driver supports.
const AuthBearer = mcppolicy.AuthBearer

// Policy is the effective mcp policy: config ∧ ceiling ∧ constraints.
type Policy = mcppolicy.ToolPolicy

// EffectivePolicy folds the three policy layers (mcppolicy.Resolve).
func EffectivePolicy(configRaw, ceilingRaw, constraintsRaw json.RawMessage, grantEgressClass string) (*Policy, error) {
	return mcppolicy.Resolve(configRaw, ceilingRaw, constraintsRaw, grantEgressClass)
}
