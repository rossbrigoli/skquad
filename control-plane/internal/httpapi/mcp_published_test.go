package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/shared/mcppolicy/paritytest"
)

// TestMCPParityFixture (S-387): for every case of the shared table, the
// control plane sends the gateway the fixture's wire bytes (drift-pending
// names folded into the ceiling's tools_deny) and publishes the fixture's
// mcp_tools to the agent. The shared fold and the gateway driver test the
// same table against the wire bytes.
func TestMCPParityFixture(t *testing.T) {
	f, err := paritytest.Load()
	require.NoError(t, err)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			fx := newS386Fixture(t)
			res := &domain.RegistryResource{
				Type:            domain.ResMCP,
				Name:            "parity-mcp",
				AuthRef:         "k8s://skquad/parity-mcp",
				EndpointConfig:  c.Config,
				PolicyCeiling:   c.StoredCeiling(),
				ToolsSnapshot:   paritySnapshot(t, c.Snapshot),
				MCPDriftPending: parityPending(t, c.DriftPending),
			}
			created := fx.seed(t, res, string(c.StoredConstraints()))

			snap, _, _ := fx.policy(t)
			var grant *policyGrant
			for i := range snap.Grants {
				if snap.Grants[i].ResourceID == created.ID {
					grant = &snap.Grants[i]
				}
			}
			require.NotNil(t, grant, "the grant reaches the gateway")
			require.JSONEq(t, string(c.Wire.Config), string(grant.Config), "config")
			require.JSONEq(t, string(c.Wire.Ceiling), string(grant.Ceiling), "ceiling")
			require.JSONEq(t, string(c.Wire.Constraints), string(grant.Constraints), "constraints")

			rec := doAgentRaw(t, fx.handler, fx.agentID, fx.token, http.MethodGet, "/api/v1/agents/me/resources")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var resources []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resources))
			var published json.RawMessage
			found := false
			for _, r := range resources {
				var id string
				require.NoError(t, json.Unmarshal(r["resource_id"], &id))
				if id == created.ID {
					found, published = true, r["mcp_tools"]
				}
			}
			require.True(t, found, "the resource is published to the agent")
			if c.Published == nil {
				require.Nil(t, published, "no mcp_tools for this resource")
				return
			}
			want, err := json.Marshal(c.Published)
			require.NoError(t, err)
			require.JSONEq(t, string(want), string(published))
		})
	}
}

func paritySnapshot(t *testing.T, names []string) json.RawMessage {
	t.Helper()
	if names == nil {
		return nil
	}
	tools := make([]map[string]any, 0, len(names))
	for _, n := range names {
		tools = append(tools, map[string]any{"name": n, "description": "d", "inputSchema": map[string]any{"type": "object"}})
	}
	out, err := json.Marshal(tools)
	require.NoError(t, err)
	return out
}

func parityPending(t *testing.T, names []string) json.RawMessage {
	t.Helper()
	if len(names) == 0 {
		return nil
	}
	out, err := json.Marshal(names)
	require.NoError(t, err)
	return out
}

// The stored ceiling never changes: only the bytes sent out carry the
// pending denial.
func TestEffectiveMCPCeilingLeavesOtherShapesAlone(t *testing.T) {
	pending := json.RawMessage(`["admin_reset"]`)
	cfg := json.RawMessage(`{"url":"https://mcp.example.test/mcp"}`)
	for name, tc := range map[string]struct {
		res  domain.RegistryResource
		want string
	}{
		"rest resource":       {domain.RegistryResource{Type: domain.ResRest, PolicyCeiling: json.RawMessage(`{"methods":["GET"]}`), MCPDriftPending: pending}, `{"methods":["GET"]}`},
		"browser":             {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: json.RawMessage(`{"driver":"browser"}`), PolicyCeiling: json.RawMessage(`{}`), MCPDriftPending: pending}, `{}`},
		"no pending":          {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: cfg, PolicyCeiling: json.RawMessage(`{"tools_allow":["*"]}`)}, `{"tools_allow":["*"]}`},
		"not an object":       {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: cfg, PolicyCeiling: json.RawMessage(`["x"]`), MCPDriftPending: pending}, `["x"]`},
		"tools_deny not list": {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: cfg, PolicyCeiling: json.RawMessage(`{"tools_deny":"x"}`), MCPDriftPending: pending}, `{"tools_deny":"x"}`},
		"empty ceiling":       {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: cfg, MCPDriftPending: pending}, `{"tools_deny":["admin_reset"]}`},
		"null tools_deny":     {domain.RegistryResource{Type: domain.ResMCP, EndpointConfig: cfg, PolicyCeiling: json.RawMessage(`{"tools_deny":null}`), MCPDriftPending: pending}, `{"tools_deny":["admin_reset"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := effectiveMCPCeiling(&tc.res)
			require.JSONEq(t, tc.want, string(got))
		})
	}
}
