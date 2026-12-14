// S-386: the policy/runtime secret strip is schema-aware. Keys that are
// NAMES (mcp per_tool tool names, ssh host_groups group names, JSON
// Schema parameter names in an mcp tools_snapshot) survive; secret
// FIELDS at every other position, including inside a name entry, are
// still stripped.
package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// s386ToolNames are tool names that contain a denylisted substring.
// Before S-386 the strip dropped their per_tool rules in transit, so
// the gateway's confirmation gate never saw them.
var s386ToolNames = []string{"rotate_token", "get_credentials", "refresh_api_key", "db_secret_fetch", "Authorization_check"}

const (
	s386MCPConfig = `{"url":"https://mcp.example.com/mcp","auth_kind":"bearer","api_key":"CFG-LEAK","per_tool":{"rotate_token":{"requires_confirmation":true}}}`
	// Ceiling: five secret-looking tool names, a real secret nested in a
	// per_tool entry, a scalar under a secret-looking name, a real
	// secret at top level and nested in a normal object, and a per_tool
	// key at a non-top-level position (no exemption there).
	s386MCPCeiling = `{
		"tools_allow":["rotate_token","get_credentials","refresh_api_key","db_secret_fetch","Authorization_check","list_items"],
		"per_tool":{
			"rotate_token":{"requires_confirmation":true,"api_key":"PT-LEAK"},
			"get_credentials":{"requires_confirmation":true},
			"refresh_api_key":{"requires_confirmation":true},
			"db_secret_fetch":{"requires_confirmation":true},
			"Authorization_check":{"requires_confirmation":true},
			"list_items":{"requires_confirmation":false},
			"client_secret":"SCALAR-LEAK"
		},
		"client_secret":"TOP-LEAK",
		"nested":{"password":"NEST-LEAK","safe":"ok","per_tool":{"token_tool":{"requires_confirmation":true}}},
		"max_args_bytes":1024
	}`
	s386MCPConstraints = `{
		"tools_allow":["rotate_token","get_credentials","refresh_api_key","db_secret_fetch","Authorization_check","list_items"],
		"per_tool":{
			"rotate_token":{"requires_confirmation":true,"auth":{"token":"CON-LEAK","kind":"x"}},
			"get_credentials":{"requires_confirmation":true},
			"api_key":"sk-live-CON-SCALAR"
		},
		"access_key":"CON-TOP-LEAK"
	}`
	s386MCPToolsSnapshot = `[
		{"name":"rotate_token","description":"rotate","api_token":"TOOL-LEAK","inputSchema":{
			"type":"object",
			"x-api-key":"VENDOR-LEAK",
			"required":["token"],
			"properties":{
				"token":{"type":"string","default":{"password":"DEFAULT-LEAK","note":"n"}},
				"properties":{"type":"object","properties":{"api_key":{"type":"string"}}},
				"secret_list":{"type":"array","items":{"type":"object","properties":{"secret_name":{"type":"string"}}}},
				"credential_flag":true
			},
			"$defs":{"credential_ref":{"type":"string","x-secret-hint":"VENDOR2-LEAK"}},
			"allOf":[{"properties":{"access_key":{"type":"string"}}}],
			"examples":[{"token":"EXAMPLE-LEAK"}]
		}}
	]`

	expectS386MCPConfig  = `{"url":"https://mcp.example.com/mcp","auth_kind":"bearer","per_tool":{}}`
	expectS386MCPCeiling = `{
		"tools_allow":["rotate_token","get_credentials","refresh_api_key","db_secret_fetch","Authorization_check","list_items"],
		"per_tool":{
			"rotate_token":{"requires_confirmation":true},
			"get_credentials":{"requires_confirmation":true},
			"refresh_api_key":{"requires_confirmation":true},
			"db_secret_fetch":{"requires_confirmation":true},
			"Authorization_check":{"requires_confirmation":true},
			"list_items":{"requires_confirmation":false},
			"client_secret":"[redacted]"
		},
		"nested":{"safe":"ok","per_tool":{}},
		"max_args_bytes":1024
	}`
	expectS386MCPConstraints = `{
		"tools_allow":["rotate_token","get_credentials","refresh_api_key","db_secret_fetch","Authorization_check","list_items"],
		"per_tool":{
			"rotate_token":{"requires_confirmation":true,"auth":{"kind":"[redacted]"}},
			"get_credentials":{"requires_confirmation":true},
			"api_key":"[redacted]"
		}
	}`
	expectS386MCPToolsSnapshot = `[
		{"name":"rotate_token","description":"rotate","inputSchema":{
			"type":"object",
			"required":["token"],
			"properties":{
				"token":{"type":"string","default":{"note":"[redacted]"}},
				"properties":{"type":"object","properties":{"api_key":{"type":"string"}}},
				"secret_list":{"type":"array","items":{"type":"object","properties":{"secret_name":{"type":"string"}}}},
				"credential_flag":true
			},
			"$defs":{"credential_ref":{"type":"string"}},
			"allOf":[{"properties":{"access_key":{"type":"string"}}}],
			"examples":[{}]
		}}
	]`
)

var s386Leaks = []string{
	"CFG-LEAK", "PT-LEAK", "SCALAR-LEAK", "TOP-LEAK", "NEST-LEAK", "CON-LEAK",
	"CON-SCALAR", "CON-TOP-LEAK", "TOOL-LEAK", "VENDOR-LEAK", "VENDOR2-LEAK",
	"DEFAULT-LEAK", "EXAMPLE-LEAK",
}

type s386Fixture struct {
	handler http.Handler
	store   *storage.MemoryStore
	agentID string
	token   string
}

func newS386Fixture(t *testing.T) s386Fixture {
	t.Helper()
	crWriter := &fakeCRWriter{}
	store := storage.NewMemoryStore()
	handler := newTestServer(testConfig(), store, serverDeps{crWriter: crWriter})
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "s386-squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{"name": "s386-agent"}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	token := crWriter.credentialTokens[identity.CredentialRef]
	require.NotEmpty(t, token)
	return s386Fixture{handler: handler, store: store, agentID: agent.ID, token: token}
}

// seed writes the resource and grant DIRECTLY to the store, bypassing
// schema validation, so planted secrets reach the strip.
func (f s386Fixture) seed(t *testing.T, res *domain.RegistryResource, constraints string) *domain.RegistryResource {
	t.Helper()
	res.Status = domain.ResourceActive
	res.RegisteredBy = "test"
	if res.Manifest == nil {
		res.Manifest = json.RawMessage(`{}`)
	}
	created, err := f.store.CreateResource(ctxBackground(), res)
	require.NoError(t, err)
	perm := &domain.AgentPermission{AgentID: f.agentID, ResourceType: created.Type, ResourceID: created.ID, GrantedBy: "test"}
	if constraints != "" {
		perm.Constraints = json.RawMessage(constraints)
	}
	// Planted constraints fail the ceiling check on purpose (S-389).
	require.NoError(t, f.store.GrantAgentPermission(storage.WithUncheckedGrantWrites(ctxBackground()), perm))
	return created
}

func (f s386Fixture) policy(t *testing.T) (policySnapshot, string, string) {
	t.Helper()
	rec := doRawNoAuth(t, f.handler, http.MethodGet, "/internal/v1/policy?agent="+f.agentID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var snap policySnapshot
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
	return snap, rec.Body.String(), rec.Header().Get("ETag")
}

func (f s386Fixture) seedMCP(t *testing.T) *domain.RegistryResource {
	t.Helper()
	return f.seed(t, &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           "s386-mcp",
		AuthRef:        "k8s://skquad/s386-secret",
		EndpointConfig: json.RawMessage(s386MCPConfig),
		PolicyCeiling:  json.RawMessage(s386MCPCeiling),
		ToolsSnapshot:  json.RawMessage(s386MCPToolsSnapshot),
		ToolsHash:      "sha256:s386",
		RiskTier:       "medium",
		EgressClass:    "public",
	}, s386MCPConstraints)
}

func TestPolicySnapshotKeepsPerToolNamesAndStripsSecrets(t *testing.T) {
	f := newS386Fixture(t)
	res := f.seedMCP(t)

	snap, body, etag := f.policy(t)
	require.Len(t, snap.Grants, 1)
	g := snap.Grants[0]
	require.Equal(t, res.ID, g.ResourceID)
	// endpoint_config is never name-keyed: full strip, even of a
	// per_tool key's secret-looking children.
	require.JSONEq(t, expectS386MCPConfig, string(g.Config))
	require.JSONEq(t, expectS386MCPCeiling, string(g.Ceiling))
	require.JSONEq(t, expectS386MCPConstraints, string(g.Constraints))
	require.JSONEq(t, expectS386MCPToolsSnapshot, string(g.ToolsSnapshot))
	require.Equal(t, "sha256:s386", g.ToolsHash)
	for _, leak := range s386Leaks {
		require.NotContains(t, body, leak)
	}
	require.NotContains(t, body, "s386-secret")

	// ETag is stable across fetches of an unchanged policy (the strip
	// output is deterministic), and 304s on a match.
	_, body2, etag2 := f.policy(t)
	require.Equal(t, etag, etag2)
	require.Equal(t, body, body2)
	rec := doRawWithHeader(t, f.handler, http.MethodGet, "/internal/v1/policy?agent="+f.agentID, etag)
	require.Equal(t, http.StatusNotModified, rec.Code)
}

func TestAgentResourcesKeepPerToolNamesAndStripSecrets(t *testing.T) {
	f := newS386Fixture(t)
	res := f.seedMCP(t)

	rec := doAgentRaw(t, f.handler, f.agentID, f.token, http.MethodGet, "/api/v1/agents/me/resources")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	for _, leak := range s386Leaks {
		require.NotContains(t, rec.Body.String(), leak)
	}
	var resources []struct {
		ResourceID     string          `json:"resource_id"`
		EndpointConfig json.RawMessage `json:"endpoint_config"`
		Constraints    json.RawMessage `json:"constraints"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resources))
	require.Len(t, resources, 1)
	require.Equal(t, res.ID, resources[0].ResourceID)
	require.JSONEq(t, expectS386MCPConfig, string(resources[0].EndpointConfig))
	require.JSONEq(t, expectS386MCPConstraints, string(resources[0].Constraints))
}

// The exemption is scoped by resource type and layer: ssh host_groups
// names are kept in an ssh ceiling (not in ssh constraints), while per_tool on ssh and every name map on untyped or
// legacy types get the full strip.
func TestPolicySnapshotNameMapsScopedByResourceType(t *testing.T) {
	f := newS386Fixture(t)
	sshRes := f.seed(t, &domain.RegistryResource{
		Type:           domain.ResSSH,
		Name:           "s386-ssh",
		EndpointConfig: json.RawMessage(`{}`),
		PolicyCeiling: json.RawMessage(`{
			"host_groups":{
				"secret-vault":{"hosts":["10.0.0.1"],"tier":"high","password":"SSH-LEAK"},
				"token_svc":{"hosts":["10.0.0.2"],"tier":"low","note":"SSH-NOTE-LEAK"}
			},
			"require_tip":{"high":true},
			"per_tool":{"rotate_token":{"requires_confirmation":true}}
		}`),
	}, `{"host_groups":{"credential-hosts":{"hosts":["10.0.0.3"]},"web":{"hosts":["10.0.0.4"]}},"host_groups_allow":["token_svc"]}`)
	skillRes := f.seed(t, &domain.RegistryResource{
		Type:           domain.ResSkill,
		Name:           "s386-skill",
		EndpointConfig: json.RawMessage(`{}`),
		PolicyCeiling:  json.RawMessage(`{}`),
	}, `{"per_tool":{"rotate_token":{"requires_confirmation":true},"list":{"x":1}},"host_groups":{"token_svc":{"hosts":["h"]}}}`)
	apiRes := f.seed(t, &domain.RegistryResource{
		Type:           domain.ResAPI,
		Name:           "s386-api",
		EndpointConfig: json.RawMessage(`{}`),
		PolicyCeiling:  json.RawMessage(`{}`),
		ToolsSnapshot:  json.RawMessage(`[{"name":"t","inputSchema":{"properties":{"token":{"type":"string"},"q":{}}}}]`),
	}, `{"per_tool":{"rotate_token":{"requires_confirmation":true}}}`)

	snap, body, _ := f.policy(t)
	require.NotContains(t, body, "SSH-LEAK")
	require.NotContains(t, body, "SSH-NOTE-LEAK")
	byID := map[string]policyGrant{}
	for _, g := range snap.Grants {
		byID[g.ResourceID] = g
	}
	require.Len(t, byID, 3)

	require.JSONEq(t, `{
		"host_groups":{
			"secret-vault":{"hosts":["10.0.0.1"],"tier":"high"},
			"token_svc":{"hosts":["10.0.0.2"],"tier":"low","note":"[redacted]"}
		},
		"require_tip":{"high":true},
		"per_tool":{}
	}`, string(byID[sshRes.ID].Ceiling))
	// Grant constraints carry host_groups_allow, never host_groups: no
	// reader uses constraints.host_groups, so it gets the generic strip.
	require.JSONEq(t, `{"host_groups":{"web":{"hosts":["10.0.0.4"]}},"host_groups_allow":["token_svc"]}`, string(byID[sshRes.ID].Constraints))

	require.JSONEq(t, `{"per_tool":{"list":{"x":1}},"host_groups":{}}`, string(byID[skillRes.ID].Constraints))

	require.JSONEq(t, `{"per_tool":{}}`, string(byID[apiRes.ID].Constraints))
	require.JSONEq(t, `[{"name":"t","inputSchema":{"properties":{"q":{}}}}]`, string(byID[apiRes.ID].ToolsSnapshot))
}

func TestSafeJSONWithShape(t *testing.T) {
	cases := map[string]struct {
		shape *stripShape
		in    string
		want  string
	}{
		"invalid json degrades to empty object": {
			shape: mcpPolicyLayerShape, in: `{"per_tool":`, want: `{}`,
		},
		"per_tool not an object gets the generic strip": {
			shape: mcpPolicyLayerShape,
			in:    `{"per_tool":[{"token":"L"},{"rotate_token":{"requires_confirmation":true}}]}`,
			want:  `{"per_tool":[{},{}]}`,
		},
		"per_tool scalars": {
			shape: mcpPolicyLayerShape,
			in:    `{"per_tool":{"api_key":12345,"plain":"v","plain_list":[{"password":"L","k":"v"}],"secret_flag":true,"token_null":null,"list_token":[{"password":"L"}],"db_password":[123456789],"api_token":["sk-live-ARRAY"]}}`,
			want:  `{"per_tool":{"api_key":"[redacted]","plain":"v","plain_list":[{"k":"v"}],"secret_flag":"[redacted]","token_null":null,"list_token":"[redacted]","db_password":"[redacted]","api_token":"[redacted]"}}`,
		},
		"per_tool entry under a secret-looking name keeps only booleans": {
			shape: mcpPolicyLayerShape,
			in: `{"per_tool":{
				"api_key":{"value":"sk-live-B"},
				"github_token":{"requires_confirmation":true,"require_confirmation":false,"note":"sk-live-C","n":5,"nested":{"x":"sk-live-D","b":true},"list":["sk-live-E",false],"password":"L"},
				"rotate_token":{"requires_confirmation":"yes"},
				"list_items":{"requires_confirmation":true,"note":"plain","n":5}
			}}`,
			want: `{"per_tool":{
				"api_key":{"value":"[redacted]"},
				"github_token":{"requires_confirmation":true,"require_confirmation":false,"note":"[redacted]","n":"[redacted]","nested":{"x":"[redacted]","b":true},"list":["[redacted]",false]},
				"rotate_token":{"requires_confirmation":"[redacted]"},
				"list_items":{"requires_confirmation":true,"note":"plain","n":5}
			}}`,
		},
		"secret-looking per_tool name outside the tool-name grammar redacts the map": {
			shape: mcpPolicyLayerShape,
			in:    `{"tools_allow":["a"],"per_tool":{"list_items":{"requires_confirmation":true},"token=sk-live-F":{"requires_confirmation":true}}}`,
			want:  `{"tools_allow":["a"],"per_tool":"[redacted]"}`,
		},
		"secret-looking per_tool scalar name outside the grammar redacts the map": {
			shape: mcpPolicyLayerShape,
			in:    `{"per_tool":{"password:sk-live-G":true}}`,
			want:  `{"per_tool":"[redacted]"}`,
		},
		"over-long secret-looking per_tool name redacts the map": {
			shape: mcpPolicyLayerShape,
			in:    `{"per_tool":{"token_` + strings.Repeat("a", 123) + `":{"requires_confirmation":true}}}`,
			want:  `{"per_tool":"[redacted]"}`,
		},
		"non-secret per_tool name outside the grammar is unchanged": {
			shape: mcpPolicyLayerShape,
			in:    `{"per_tool":{"ns/list items":{"requires_confirmation":true}}}`,
			want:  `{"per_tool":{"ns/list items":{"requires_confirmation":true}}}`,
		},
		"ssh ceiling host_groups under a secret-looking name keep hosts and tier only": {
			shape: sshCeilingShape,
			in: `{"host_groups":{
				"vault_token":{"hosts":["h1",{"a":"hvs.Z"}],"tier":"high","note":"hvs.OBJ","extra":{"k":"hvs.E"}},
				"secret":["hvs.ARRAY"],
				"Vault_Token":{"hosts":["h2"]},
				"token=hvs.K":{"hosts":["h3"]},
				"web":{"hosts":["h4"],"note":"plain"}
			}}`,
			want: `{"host_groups":{
				"vault_token":{"hosts":["h1",{"a":"[redacted]"}],"tier":"high","note":"[redacted]","extra":{"k":"[redacted]"}},
				"secret":"[redacted]",
				"web":{"hosts":["h4"],"note":"plain"}
			}}`,
		},
		"snapshot data under a secret-looking parameter name is sealed": {
			shape: mcpToolsSnapshotShape,
			in: `[{"inputSchema":{"properties":{
				"api_key":{"type":"string","default":"sk-S1","description":"sk-S2","enum":["sk-S3"],"const":"sk-S4","examples":["sk-S5"],"minLength":4,"pattern":"sk-S6","x-hint":"sk-S7","title":"sk-S11",
					"properties":{"inner":{"type":["string","null"],"default":"sk-S10"}}},
				"api_token":["sk-S9"],
				"q":{"type":"string","default":"plain","description":"d"}
			},
			"$defs":{"secret":{"const":"sk-S8","$ref":"#/$defs/x"}},
			"dependentRequired":{"token":["a",5],"secret":["a"]}}}]`,
			want: `[{"inputSchema":{"properties":{
				"api_key":{"type":"string","default":"[redacted]","description":"[redacted]","enum":["[redacted]"],"const":"[redacted]","examples":["[redacted]"],"minLength":4,"pattern":"[redacted]","x-hint":"[redacted]","title":"[redacted]",
					"properties":{"inner":{"type":["string","null"],"default":"[redacted]"}}},
				"api_token":"[redacted]",
				"q":{"type":"string","default":"plain","description":"d"}
			},
			"$defs":{"secret":{"const":"[redacted]","$ref":"#/$defs/x"}},
			"dependentRequired":{"token":"[redacted]","secret":["a"]}}}]`,
		},
		"secret-looking name map key itself is still a field": {
			shape: &stripShape{nameMaps: map[string]*nameMap{"api_key_map": {objectEntries: true}}},
			in:    `{"api_key_map":{"a":{"b":1}}}`,
			want:  `{}`,
		},
		"top-level per_tool only, not nested": {
			shape: mcpPolicyLayerShape,
			in:    `{"x":{"per_tool":{"rotate_token":{"requires_confirmation":true}}}}`,
			want:  `{"x":{"per_tool":{}}}`,
		},
		"snapshot not an array gets the generic strip": {
			shape: mcpToolsSnapshotShape,
			in:    `{"inputSchema":{"properties":{"token":{}}}}`,
			want:  `{"inputSchema":{"properties":{}}}`,
		},
		"inputSchema not an object": {
			shape: mcpToolsSnapshotShape,
			in:    `[{"name":"t","inputSchema":[{"properties":{"token":{}}}]},"str"]`,
			want:  `[{"name":"t","inputSchema":[{"properties":{}}]},"str"]`,
		},
		"properties only at schema positions": {
			shape: mcpToolsSnapshotShape,
			in: `[{"name":"t","properties":{"token":{}},"inputSchema":{
				"default":{"properties":{"token":"L"}},
				"const":{"secret":"L"},
				"enum":[{"password":"L"},"v"]
			}}]`,
			want: `[{"name":"t","properties":{},"inputSchema":{
				"default":{"properties":{}},
				"const":{},
				"enum":[{},"v"]
			}}]`,
		},
		"schema name maps and subschema positions": {
			shape: mcpToolsSnapshotShape,
			in: `[{"inputSchema":{
				"patternProperties":{"^token_":{"type":"string"}},
				"definitions":{"secret_def":{"properties":{"password":{"type":"string"}}}},
				"dependentSchemas":{"token":{"required":["auth"]}},
				"dependentRequired":{"api_key":["token"],"secret":"L"},
				"dependencies":{"token":["secret"],"passwd":{"properties":{"access_key":{}}}},
				"items":[{"properties":{"token":{}}},{"properties":{"secret":{}}}],
				"prefixItems":[{"properties":{"token":{}}}],
				"additionalProperties":{"properties":{"token":{}}},
				"not":{"properties":{"token":{}}},
				"if":{"properties":{"token":{}}},
				"then":{"properties":{"token":{}}},
				"else":{"properties":{"token":{}}},
				"anyOf":[{"properties":{"token":{}}}],
				"oneOf":[{"properties":{"token":{}}}],
				"contains":{"properties":{"token":{}}},
				"propertyNames":{"properties":{"token":{}}},
				"unevaluatedProperties":{"properties":{"token":{}}},
				"properties":{"p":{"x-token":"L","properties":{"token":{}}}}
			}}]`,
			want: `[{"inputSchema":{
				"patternProperties":{},
				"definitions":{"secret_def":{"properties":{"password":{"type":"string"}}}},
				"dependentSchemas":{"token":{"required":["auth"]}},
				"dependentRequired":{"api_key":["token"],"secret":"[redacted]"},
				"dependencies":{"token":["secret"],"passwd":{"properties":{"access_key":{}}}},
				"items":[{"properties":{"token":{}}},{"properties":{"secret":{}}}],
				"prefixItems":[{"properties":{"token":{}}}],
				"additionalProperties":{"properties":{"token":{}}},
				"not":{"properties":{"token":{}}},
				"if":{"properties":{"token":{}}},
				"then":{"properties":{"token":{}}},
				"else":{"properties":{"token":{}}},
				"anyOf":[{"properties":{"token":{}}}],
				"oneOf":[{"properties":{"token":{}}}],
				"contains":{"properties":{"token":{}}},
				"propertyNames":{"properties":{"token":{}}},
				"unevaluatedProperties":{"properties":{"token":{}}},
				"properties":{"p":{"properties":{"token":{}}}}
			}}]`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			require.JSONEq(t, tc.want, string(safeJSONWithShape(json.RawMessage(tc.in), tc.shape)))
		})
	}
	require.Nil(t, safeJSONWithShape(nil, mcpPolicyLayerShape))
	// The generic entry points keep the pre-S-386 full strip.
	require.JSONEq(t, `{"per_tool":{}}`, string(safeConfigJSON(json.RawMessage(`{"per_tool":{"rotate_token":{}}}`))))
	require.JSONEq(t, `{"per_tool":{}}`, string(safeCeilingJSON(domain.ResRest, json.RawMessage(`{"per_tool":{"rotate_token":{}}}`))))
	require.JSONEq(t, `{"per_tool":{}}`, string(safeConstraintsJSON(domain.ResRest, json.RawMessage(`{"per_tool":{"rotate_token":{}}}`))))
	require.JSONEq(t, `{"host_groups":{}}`, string(safeConstraintsJSON(domain.ResSSH, json.RawMessage(`{"host_groups":{"token":{"hosts":["h"]}}}`))))
	require.JSONEq(t, `[{"inputSchema":{"properties":{}}}]`, string(safeToolsSnapshotJSON(domain.ResSSH, json.RawMessage(`[{"inputSchema":{"properties":{"token":{}}}}]`))))
}

// s386ContractFixture is the CP -> tool-gateway contract fixture: the
// mcp grant (config, ceiling, constraints) exactly as the CP emits it
// in /internal/v1/policy. The tool-gateway tests run these bytes
// through the TG-8 confirmation gate and the mcp driver's policy fold
// (tool-gateway/internal/policy/confirmation_s386_test.go,
// tool-gateway/internal/drivers/mcp/policy_s386_test.go). Regenerate
// with SKQUAD_UPDATE_S386_FIXTURE=1.
var s386ContractFixture = filepath.Join("..", "..", "..", "tool-gateway", "internal", "policy", "testdata", "s386_cp_policy_grant.json")

func TestPolicySnapshotMatchesGatewayContractFixture(t *testing.T) {
	f := newS386Fixture(t)
	f.seed(t, &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           "s386-contract",
		EndpointConfig: json.RawMessage(`{"url":"https://mcp.example.com/mcp","auth_kind":"bearer"}`),
		PolicyCeiling: json.RawMessage(`{
			"tools_allow":["rotate_token","get_credentials","refresh_api_key","db_secret_fetch","Authorization_check","list_items"],
			"per_tool":{
				"rotate_token":{"requires_confirmation":true,"api_key":"PT-LEAK"},
				"get_credentials":{"requires_confirmation":true},
				"refresh_api_key":{"requires_confirmation":true},
				"db_secret_fetch":{"requires_confirmation":true},
				"Authorization_check":{"requires_confirmation":true}
			}
		}`),
	}, `{"tools_allow":["rotate_token","list_items"],"per_tool":{"rotate_token":{"requires_confirmation":true,"secret":"CON-LEAK"}}}`)

	snap, body, _ := f.policy(t)
	require.Len(t, snap.Grants, 1)
	require.NotContains(t, body, "LEAK")
	g := snap.Grants[0]
	emitted, err := json.MarshalIndent(map[string]any{
		"resource_type": g.ResourceType,
		"config":        g.Config,
		"ceiling":       g.Ceiling,
		"constraints":   g.Constraints,
		"egress_class":  g.EgressClass,
	}, "", "  ")
	require.NoError(t, err)
	if os.Getenv("SKQUAD_UPDATE_S386_FIXTURE") == "1" {
		require.NoError(t, os.WriteFile(s386ContractFixture, append(emitted, '\n'), 0o644))
	}
	want, err := os.ReadFile(s386ContractFixture)
	require.NoError(t, err, "gateway contract fixture missing; regenerate with SKQUAD_UPDATE_S386_FIXTURE=1")
	require.JSONEq(t, string(want), string(emitted))
}

func TestIsSecretKeyIgnoresCaseAndSeparators(t *testing.T) {
	for _, k := range []string{
		"api_key", "apikey", "apiKey", "API-KEY", "x-api-key", "X_Api_Key",
		"client_secret", "Authorization", "auth_ref", "auth-ref", "private-key",
		"privateKey", "access-key", "AccessKey", "passwd", "refresh_token", "credential",
	} {
		require.True(t, isSecretKey(k), k)
	}
	for _, k := range []string{
		"base_url", "auth_kind", "header_name", "per_tool", "tools_allow",
		"host_groups", "require_tip", "ssh_key", "known_hosts", "properties", "type",
	} {
		require.False(t, isSecretKey(k), k)
	}
}

// Review fix: payloads that ValidateGrant accepts (ssh constraints may
// carry host_groups, unchecked inside), and payloads only the
// unvalidated grant-request path can store (arrays, arbitrary fields or
// secret text in the key under secret-looking per_tool names), never
// reach the gateway or the agent runtime.
func TestSecretsUnderSecretLookingNamesNeverEmitted(t *testing.T) {
	f := newS386Fixture(t)
	sshCeiling := `{"hosts_allow":["*.example.com"],"host_groups":{"web":{"hosts":["web1.example.com"],"tier":"low"}}}`
	sshConstraints := `{"host_groups":{"token":{"hosts":["sk-live-SMUGGLED-1"]},"api_key":["sk-live-SMUGGLED-2"],"credentials":{"value":"sk-live-SMUGGLED-3"}}}`
	require.Empty(t, egresspolicy.ValidateGrant("ssh", json.RawMessage(sshConstraints), json.RawMessage(sshCeiling)))
	f.seed(t, &domain.RegistryResource{
		Type:           domain.ResSSH,
		Name:           "s386-ssh-smuggle",
		EndpointConfig: json.RawMessage(`{}`),
		PolicyCeiling:  json.RawMessage(sshCeiling),
	}, sshConstraints)
	f.seed(t, &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           "s386-mcp-smuggle",
		EndpointConfig: json.RawMessage(`{"url":"https://mcp.example.com/mcp"}`),
		PolicyCeiling:  json.RawMessage(`{"tools_allow":["get_token","list_items"]}`),
	}, `{"per_tool":{
		"api_key":["sk-live-SMUGGLED-4"],
		"get_token":{"requires_confirmation":true,"note":"sk-live-SMUGGLED-5"},
		"github_token":{"value":"sk-live-SMUGGLED-6"}
	}}`)
	f.seed(t, &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           "s386-mcp-smuggle-key",
		EndpointConfig: json.RawMessage(`{"url":"https://mcp.example.com/mcp"}`),
		PolicyCeiling:  json.RawMessage(`{"tools_allow":["list_items"]}`),
	}, `{"per_tool":{"token=sk-live-SMUGGLED-7":{"requires_confirmation":true}}}`)

	_, body, _ := f.policy(t)
	rec := doAgentRaw(t, f.handler, f.agentID, f.token, http.MethodGet, "/api/v1/agents/me/resources")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	for _, out := range []string{body, rec.Body.String()} {
		require.NotContains(t, out, "sk-live")
		require.NotContains(t, out, "SMUGGLED")
	}
	// The gate still sees the rule for get_token.
	require.Contains(t, body, `"get_token":{"note":"[redacted]","requires_confirmation":true}`)
}
