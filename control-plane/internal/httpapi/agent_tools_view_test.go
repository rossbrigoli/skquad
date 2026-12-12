package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const authToolsOther = "Bearer tools-other"

type toolsViewEnv struct {
	handler http.Handler
	store   *storage.MemoryStore
	squadID string
	agentID string
}

// newToolsViewEnv seeds a squad + agent owned by authUser in OIDC mode so
// the owner / other-user / unauthenticated paths are all real.
func newToolsViewEnv(t *testing.T, gatewayURL string) toolsViewEnv {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	cfg.ToolGatewayURL = gatewayURL
	cfg.WebFetchViaGateway = true
	cfg.OIDCAdminGroups = []string{platformAdminGroup}
	store := storage.NewMemoryStore()
	handler := NewWithOIDCAuthenticator(cfg, store, headerOIDC{
		authUser:       {Email: "owner@example.com", Name: "Owner"},
		authToolsOther: {Email: "other@example.com", Name: "Other"},
		authAdmin:      {Email: adminEmail, Name: "Admin", Groups: []string{platformAdminGroup}},
	})
	var squad domain.Squad
	doJSONAuth(t, handler, authUser, http.MethodPost, pathSquads, map[string]any{"name": "Tools Squad"}, http.StatusCreated, &squad)
	var agent domain.Agent
	doJSONAuth(t, handler, authUser, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name": "Surfer", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &agent)
	return toolsViewEnv{handler: handler, store: store, squadID: squad.ID, agentID: agent.ID}
}

func (e toolsViewEnv) view(t *testing.T) agentToolsView {
	t.Helper()
	var v agentToolsView
	doJSONAuth(t, e.handler, authUser, http.MethodGet, pathAgentsPrefix+e.agentID+"/tools", nil, http.StatusOK, &v)
	return v
}

func (e toolsViewEnv) grant(t *testing.T, perms ...domain.AgentPermission) {
	t.Helper()
	require.NoError(t, e.store.SetAgentPermissions(context.Background(), e.agentID, perms))
}

func (e toolsViewEnv) browserResource(t *testing.T, name string) *domain.RegistryResource {
	t.Helper()
	res, err := e.store.CreateResource(context.Background(), &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           name,
		Manifest:       json.RawMessage(`{}`),
		EndpointConfig: json.RawMessage(`{"url":"http://browser.svc:8090/mcp","driver":"browser"}`),
	})
	require.NoError(t, err)
	return res
}

func builtinByName(v agentToolsView, name string) agentBuiltinToolView {
	for _, b := range v.Builtin {
		if b.Name == name {
			return b
		}
	}
	return agentBuiltinToolView{}
}

func grantToolNames(v agentToolsView) []string {
	names := []string{}
	for _, g := range v.GrantTools {
		names = append(names, g.Name)
	}
	return names
}

func TestAgentToolsViewAuth(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	path := pathAgentsPrefix + e.agentID + "/tools"

	rec := rawCall(t, e.handler, http.MethodGet, path, "", "", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

	var denied map[string]map[string]string
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	require.Equal(t, "forbidden", denied["error"]["code"])

	// A platform admin who does not own the squad is refused, exactly like
	// GET /permissions (loadOwnedAgent: squad owner only, no admin override).
	permsPath := pathAgentsPrefix + e.agentID + "/permissions"
	doJSONAuth(t, e.handler, authAdmin, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	doJSONAuth(t, e.handler, authAdmin, http.MethodGet, permsPath, nil, http.StatusForbidden, &denied)

	// Cross-tenant: the owner of another squad can read their own agent's
	// tools but not this one's.
	var otherSquad domain.Squad
	doJSONAuth(t, e.handler, authToolsOther, http.MethodPost, pathSquads, map[string]any{"name": "Other Squad"}, http.StatusCreated, &otherSquad)
	var otherAgent domain.Agent
	doJSONAuth(t, e.handler, authToolsOther, http.MethodPost, pathSquadsPrefix+otherSquad.ID+pathAgents, map[string]any{
		"name": "Other", "role": "worker", "system_prompt": "hi",
	}, http.StatusCreated, &otherAgent)
	var own agentToolsView
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, pathAgentsPrefix+otherAgent.ID+"/tools", nil, http.StatusOK, &own)
	require.Equal(t, otherAgent.ID, own.AgentID)
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, path, nil, http.StatusForbidden, &denied)
	doJSONAuth(t, e.handler, authToolsOther, http.MethodGet, permsPath, nil, http.StatusForbidden, &denied)

	var missing map[string]map[string]string
	doJSONAuth(t, e.handler, authUser, http.MethodGet, pathAgentsPrefix+"00000000-0000-4000-8000-000000000000/tools", nil, http.StatusNotFound, &missing)

	v := e.view(t)
	require.Equal(t, e.agentID, v.AgentID)
	require.Len(t, v.Builtin, len(domain.BuiltinToolNames), "every built-in is listed, in canonical order")
	for i, name := range domain.BuiltinToolNames {
		require.Equal(t, name, v.Builtin[i].Name)
	}
	require.Empty(t, v.GrantTools)

	// No policy bodies leak into the owner view.
	rec = rawCall(t, e.handler, http.MethodGet, path, "", authUser, "")
	require.NotContains(t, rec.Body.String(), "policy")
}

func TestAgentToolsViewDefaults(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	v := e.view(t)

	for _, name := range []string{domain.BuiltinToolExec, domain.BuiltinToolWebFetch, domain.BuiltinToolWebSearch} {
		b := builtinByName(v, name)
		require.False(t, b.Enabled, name)
		require.False(t, b.Available, name)
		require.Equal(t, toolReasonDisabledByPlatform, b.Reason, name)
	}
	read := builtinByName(v, domain.BuiltinToolRead)
	require.True(t, read.Enabled)
	require.True(t, read.Available)
	require.Empty(t, read.Reason)

	approve := builtinByName(v, domain.BuiltinToolBoardApprove)
	require.True(t, approve.Enabled)
	require.False(t, approve.Available)
	require.Equal(t, toolReasonRequiresLeaderCapability, approve.Reason)

	assign := builtinByName(v, domain.BuiltinToolBoardAssign)
	require.True(t, assign.Available, "self-assign never needs a leader grant")
	require.Equal(t, toolNoteAssignOthersNeedsLeader, assign.Note)
	require.Equal(t, toolNoteTodoNeedsPrioritize, builtinByName(v, domain.BuiltinToolBoardCreateTask).Note)
	require.Equal(t, toolNoteEmbeddingsDisabled, builtinByName(v, domain.BuiltinToolMemorySearch).Note)
}

func TestAgentToolsViewBrowserGate(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")

	b := builtinByName(e.view(t), domain.BuiltinToolBrowser)
	require.True(t, b.Enabled)
	require.False(t, b.Available)
	require.Equal(t, toolReasonNeedsBrowserGrant, b.Reason)
	require.Equal(t, "mcp", b.RequiresGrantType)

	res := e.browserResource(t, "platform-browser")
	e.grant(t, domain.AgentPermission{ResourceType: domain.ResMCP, ResourceID: res.ID})
	v := e.view(t)
	b = builtinByName(v, domain.BuiltinToolBrowser)
	require.True(t, b.Available)
	require.Empty(t, b.Reason)
	// A browser grant is an mcp grant: the runtime also registers mcp_list/mcp_call.
	require.Equal(t, []string{"mcp_list", "mcp_call"}, grantToolNames(v))
	require.True(t, v.GrantTools[0].Available)
	require.Empty(t, v.GrantTools[0].Note, "the browser's surface is the browser tool, not mcp_list")

	// A deprecated browser resource drops off the wake surface.
	require.NoError(t, e.store.DeprecateResource(context.Background(), domain.ResMCP, res.ID))
	v = e.view(t)
	require.Equal(t, toolReasonNeedsBrowserGrant, builtinByName(v, domain.BuiltinToolBrowser).Reason)
	require.Empty(t, v.GrantTools)
}

func TestAgentToolsViewPlainMCPGrantIsNotABrowser(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	res, err := e.store.CreateResource(context.Background(), &domain.RegistryResource{
		Type: domain.ResMCP, Name: "k8s-mcp", Manifest: json.RawMessage(`{}`),
		EndpointConfig: json.RawMessage(`{"url":"http://k8s-mcp:8080/mcp","driver":"mcp"}`),
	})
	require.NoError(t, err)
	e.grant(t, domain.AgentPermission{ResourceType: domain.ResMCP, ResourceID: res.ID})
	v := e.view(t)
	require.Equal(t, toolReasonNeedsBrowserGrant, builtinByName(v, domain.BuiltinToolBrowser).Reason)
	require.Equal(t, []string{"mcp_list", "mcp_call"}, grantToolNames(v))
	// No tools_allow on the grant: the runtime's mcp_list lists nothing for
	// it (synthetic_tools.py), so the view says so instead of promising tools.
	for _, g := range v.GrantTools {
		require.True(t, g.Available)
		require.Equal(t, toolNoteMcpGrantWithoutToolsAllow, g.Note, g.Name)
	}

	// A grant that lists its tools carries no note.
	e.grant(t, domain.AgentPermission{
		ResourceType: domain.ResMCP, ResourceID: res.ID,
		Constraints: json.RawMessage(`{"tools_allow":["get_pods"]}`),
	})
	for _, g := range e.view(t).GrantTools {
		require.Empty(t, g.Note, g.Name)
	}
	// An empty list is the same as none.
	e.grant(t, domain.AgentPermission{
		ResourceType: domain.ResMCP, ResourceID: res.ID,
		Constraints: json.RawMessage(`{"tools_allow":[]}`),
	})
	require.Equal(t, toolNoteMcpGrantWithoutToolsAllow, e.view(t).GrantTools[0].Note)
}

func TestGrantListsMcpTools(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		``:                             false,
		`{}`:                           false,
		`{"tools_allow":null}`:         false,
		`{"tools_allow":[]}`:           false,
		`{"tools_allow":[" "]}`:        false,
		`{"tools_allow":"get_pods"}`:   false,
		`{"tools_allow":["get_pods"]}`: true,
		`{"tools_allow":["*"]}`:        true,
	} {
		require.Equal(t, want, grantListsMcpTools(json.RawMessage(raw)), raw)
	}
}

func TestAgentToolsViewWithoutGateway(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "")
	res := e.browserResource(t, "platform-browser")
	e.grant(t, domain.AgentPermission{ResourceType: domain.ResMCP, ResourceID: res.ID})
	v := e.view(t)
	b := builtinByName(v, domain.BuiltinToolBrowser)
	require.False(t, b.Available)
	require.Equal(t, toolReasonGatewayNotConfigured, b.Reason)
	require.Len(t, v.GrantTools, 2)
	for _, g := range v.GrantTools {
		require.False(t, g.Available)
		require.Equal(t, toolReasonGatewayNotConfigured, g.Reason)
	}
}

func TestAgentToolsViewWebFetchNeedsWebGrant(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	enabled := true
	_, err := e.store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolWebFetch, &enabled, nil, "test")
	require.NoError(t, err)

	e.grant(t) // no system-web grant
	wf := builtinByName(e.view(t), domain.BuiltinToolWebFetch)
	require.True(t, wf.Enabled)
	require.False(t, wf.Available)
	require.Equal(t, toolReasonNeedsWebGrant, wf.Reason)
	require.Equal(t, "web", wf.RequiresGrantType)

	// MemoryStore.SeedSystemWeb self-deadlocks (Lock then GetBuiltinTool's
	// RLock), so the system-web stand-in is registered directly.
	web, err := e.store.CreateResource(context.Background(), &domain.RegistryResource{
		Type: domain.ResWeb, Name: "system-web", Manifest: json.RawMessage(`{}`),
	})
	require.NoError(t, err)
	e.grant(t, domain.AgentPermission{ResourceType: domain.ResWeb, ResourceID: web.ID})
	wf = builtinByName(e.view(t), domain.BuiltinToolWebFetch)
	require.True(t, wf.Available)
	require.Empty(t, wf.Reason)
}

func TestAgentToolsViewLeaderGates(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	ctx := context.Background()

	_, err := e.store.UpdateBoardPolicy(ctx, e.squadID, domain.BoardPolicy{
		LeaderGrants: map[string]domain.LeaderGrant{e.agentID: {CanAssignOthers: true, CanPrioritize: true}},
	})
	require.NoError(t, err)
	v := e.view(t)
	approve := builtinByName(v, domain.BuiltinToolBoardApprove)
	require.False(t, approve.Available)
	require.Equal(t, toolReasonLeaderApprovalDisabled, approve.Reason)
	require.Empty(t, builtinByName(v, domain.BuiltinToolBoardAssign).Note)
	require.Empty(t, builtinByName(v, domain.BuiltinToolBoardCreateTask).Note)

	allowed := true
	_, err = e.store.UpdateBoardPolicy(ctx, e.squadID, domain.BoardPolicy{
		LeaderApprovalAllowed: &allowed,
		LeaderGrants:          map[string]domain.LeaderGrant{e.agentID: {CanAssignOthers: true}},
	})
	require.NoError(t, err)
	approve = builtinByName(e.view(t), domain.BuiltinToolBoardApprove)
	require.True(t, approve.Available)
	require.Empty(t, approve.Reason)
}

func TestAgentToolsViewSkipsMissingResources(t *testing.T) {
	t.Parallel()
	e := newToolsViewEnv(t, "http://gw")
	e.grant(t, domain.AgentPermission{ResourceType: domain.ResMCP, ResourceID: "00000000-0000-4000-8000-0000000000ff"})
	v := e.view(t)
	require.Equal(t, toolReasonNeedsBrowserGrant, builtinByName(v, domain.BuiltinToolBrowser).Reason)
	require.Empty(t, v.GrantTools)
}
