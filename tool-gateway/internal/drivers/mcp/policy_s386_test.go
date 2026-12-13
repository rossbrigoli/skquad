// S-386: the mcp driver's per_tool fold keeps requires_confirmation for
// tool names that contain a denylisted substring, given the exact bytes
// the control plane emits (see
// tool-gateway/internal/policy/confirmation_s386_test.go for how the
// shared fixture is produced and checked).
package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEffectivePolicyKeepsSecretLookingToolNamesFromCP(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "policy", "testdata", "s386_cp_policy_grant.json"))
	require.NoError(t, err)
	var g struct {
		Config      json.RawMessage `json:"config"`
		Ceiling     json.RawMessage `json:"ceiling"`
		Constraints json.RawMessage `json:"constraints"`
		EgressClass string          `json:"egress_class"`
	}
	require.NoError(t, json.Unmarshal(b, &g))
	p, err := EffectivePolicy(g.Config, g.Ceiling, g.Constraints, g.EgressClass)
	require.NoError(t, err)
	for _, tool := range []string{"rotate_token", "get_credentials", "refresh_api_key", "db_secret_fetch", "Authorization_check"} {
		require.True(t, p.PerTool[tool].RequiresConfirmation, tool)
	}
	require.False(t, p.PerTool["list_items"].RequiresConfirmation)
}

// The CP's "[redacted]" marker under a per_tool name is not a rule
// object: the fold fails and the driver denies (fail closed).
func TestEffectivePolicyDeniesRedactedPerToolEntry(t *testing.T) {
	_, err := EffectivePolicy(raw(`{"url":"https://mcp.example.com/mcp"}`), raw(`{"per_tool":{"api_key":"[redacted]"}}`), raw(`{}`), "")
	require.Error(t, err)
}

// A redacted per_tool map, or a redacted flag, fails the fold (deny).
// Redacted non-flag fields next to a boolean flag keep the rule.
func TestEffectivePolicyRedactedPerToolMapOrFlag(t *testing.T) {
	cfg := raw(`{"url":"https://mcp.example.com/mcp"}`)
	_, err := EffectivePolicy(cfg, raw(`{"tools_allow":["list_items"],"per_tool":"[redacted]"}`), raw(`{}`), "")
	require.Error(t, err)
	_, err = EffectivePolicy(cfg, raw(`{"tools_allow":["rotate_token"]}`), raw(`{"per_tool":{"rotate_token":{"requires_confirmation":"[redacted]"}}}`), "")
	require.Error(t, err)
	p, err := EffectivePolicy(cfg, raw(`{"tools_allow":["get_token"]}`), raw(`{"per_tool":{"get_token":{"requires_confirmation":true,"note":"[redacted]"}}}`), "")
	require.NoError(t, err)
	require.True(t, p.PerTool["get_token"].RequiresConfirmation)
}
