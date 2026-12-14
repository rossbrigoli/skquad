package httpapi

// GET /api/v1/agents/{agentID}/tools — owner-facing, read-only view of the
// tools one agent's runtime actually gets, so the agent page can list them
// without the admin-only GET /admin/tools.
//
// Source of truth (keep in step when any of these change):
//   - Built-ins: the builtin_tools_config rows (store.ListBuiltinTools)
//     narrowed by the agent's built-in grants (agent_builtin_grants,
//     S-390/ADR-0023) — the same pair GET /agents/me/tools
//     (builtin_tools_handlers.go) folds into "enabled" for the runtime,
//     which builds every enabled tool (agent-runtime builtin_tools.py
//     build_builtin_tools). Listed in domain.BuiltinToolNames order; a
//     name with no row is disabled.
//   - Per-agent gates on built-ins, in precedence order:
//     disabled_by_platform  the platform flag is off;
//     not_granted           the agent does not hold the tool's built-in
//                           grant (every tool but browser);
//     then the tool's own gates:
//     browser   needs an mcp grant on an ACTIVE resource whose
//     endpoint_config.driver is "browser" plus a tool gateway
//     (runtime.py browser_resource_id, builtin_tools.py preflight;
//     same rule as kube.deriveHasBrowser). browser is in no grant group.
//     web_fetch needs an active `web` grant (system-web) when the CP
//     routes web_fetch through the gateway (the gateway answers 403
//     no_web_grant otherwise, tool-gateway httpapi/server.go). Since
//     S-390 system-web follows the web_fetch grant, so an ungranted
//     web_fetch reports not_granted; needs_web_grant remains only for a
//     granted web_fetch whose system-web resource is missing or inactive.
//     board.*   leader capabilities from the squad board policy, the
//     same checks validateAssignOtherAgent / validateLeaderApproval /
//     createMyTask run server-side.
//   - Grant-derived tools: the wake resource surface (agentRuntimeResource,
//     served to the runtime as GET /agents/me/resources) and the
//     runtime's synthetic_tools.py builders (rest_call, mcp_list/mcp_call,
//     ssh_exec).
//
// Some gates live in the agent pod's env and are invisible here
// (SKQUAD_BUILTIN_TOOLS_ENABLED, SKQUAD_SUBAGENT_ENABLED, the
// operator-injected SKQUAD_TOOL_GATEWAY_URL); the CP's own
// cfg.ToolGatewayURL stands in for the last one. The view is "per platform
// policy and grants", not a promise of the pod's exact tool list.
//
// No policy bodies are returned (owners do not need exec deny patterns
// and the like); there are no secrets in this view.

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// Reasons a tool is not available to the agent. The codes are a public
// contract (web AgentToolsSection renders them): add new ones, never
// rename. reason_kind groups them coarsely for newer clients.
const (
	toolReasonDisabledByPlatform       = "disabled_by_platform"
	toolReasonNotGranted               = "not_granted"
	toolReasonNeedsBrowserGrant        = "needs_browser_grant"
	toolReasonNeedsWebGrant            = "needs_web_grant"
	toolReasonGatewayNotConfigured     = "gateway_not_configured"
	toolReasonRequiresLeaderCapability = "requires_leader_capability"
	toolReasonLeaderApprovalDisabled   = "leader_approval_disabled"
)

// Reason kinds (S-390): the coarse class of a reason.
const (
	toolReasonKindNotGranted         = "not_granted"
	toolReasonKindDisabledByPlatform = "disabled_by_platform"
	toolReasonKindGatedByOtherGrant  = "gated_by_other_grant"
	toolReasonKindGatewayMissing     = "gateway_not_configured"
	toolReasonKindSquadPolicy        = "squad_policy"
)

// reasonKindOf maps a reason code to its reason_kind ("" for none).
func reasonKindOf(reason string) string {
	switch reason {
	case "":
		return ""
	case toolReasonDisabledByPlatform:
		return toolReasonKindDisabledByPlatform
	case toolReasonNotGranted:
		return toolReasonKindNotGranted
	case toolReasonNeedsBrowserGrant, toolReasonNeedsWebGrant:
		return toolReasonKindGatedByOtherGrant
	case toolReasonGatewayNotConfigured:
		return toolReasonKindGatewayMissing
	case toolReasonRequiresLeaderCapability, toolReasonLeaderApprovalDisabled:
		return toolReasonKindSquadPolicy
	}
	return ""
}

// Notes on tools that are available but limited.
const (
	toolNoteAssignOthersNeedsLeader = "assigning to others requires the can_assign_others leader capability"
	toolNoteTodoNeedsPrioritize     = "creating straight into TO DO requires the can_prioritize leader capability"
	toolNoteEmbeddingsDisabled      = "semantic recall is off on this platform (embeddings disabled)"
	// Known gap: the runtime's mcp_list renders only the grant's own
	// constraints.tools_allow (synthetic_tools.py
	// _mcp_allowed_tool_names); the wake surface does not fold in the
	// ceiling (agentRuntimeResource), while the gateway does
	// (tool-gateway drivers/mcp EffectivePolicy).
	toolNoteMcpGrantWithoutToolsAllow = "a granted MCP server's grant has no tools_allow, so mcp_list shows no tools for it; the gateway still allows the server's approved tools"
)

type agentBuiltinToolView struct {
	Name string `json:"name"`
	// Group is the tool's built-in grant group (domain.BuiltinToolGroups);
	// empty for browser, which is in no group.
	Group string `json:"group,omitempty"`
	// Enabled is the platform-wide flag (builtin_tools_config.enabled).
	Enabled bool `json:"enabled"`
	// Granted is whether the agent holds the tool's built-in grant (S-390).
	// Absent for browser: it has no built-in grant (its Web Browser
	// resource grant gates it, reason needs_browser_grant).
	Granted *bool `json:"granted,omitempty"`
	// Available is Enabled narrowed by this agent's grants and squad policy.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// ReasonKind classifies Reason: not_granted | disabled_by_platform |
	// gated_by_other_grant | gateway_not_configured | squad_policy.
	ReasonKind        string `json:"reason_kind,omitempty"`
	Note              string `json:"note,omitempty"`
	RequiresGrantType string `json:"requires_grant_type,omitempty"`
}

type agentGrantToolView struct {
	Name         string `json:"name"`
	ResourceType string `json:"resource_type"`
	Available    bool   `json:"available"`
	Reason       string `json:"reason,omitempty"`
	ReasonKind   string `json:"reason_kind,omitempty"`
	Note         string `json:"note,omitempty"`
}

type agentToolsView struct {
	AgentID    string                 `json:"agent_id"`
	Builtin    []agentBuiltinToolView `json:"builtin"`
	GrantTools []agentGrantToolView   `json:"grant_tools"`
}

// agentGrantFacts is what the agent's active grants unlock.
type agentGrantFacts struct {
	browser bool // mcp grant on an active driver=browser resource
	web     bool // active web grant
	mcp     bool // active mcp grant that is not a browser (S-387)
	// mcpUnlisted: an active non-browser mcp grant whose own constraints
	// carry no tools_allow entries; mcp_list shows nothing for it.
	mcpUnlisted bool
	restCall    bool // active rest grant that publishes the rest_call schema
	sshExec     bool // active ssh grant that publishes ssh_exec
}

// GET /api/v1/agents/{agentID}/tools — squad owner only, like
// GET /agents/{agentID}/permissions.
func (s *Server) listAgentEffectiveTools(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	tc, err := s.builtinToolContextFor(r, agent)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	builtin := make([]agentBuiltinToolView, 0, len(domain.BuiltinToolNames))
	for _, name := range domain.BuiltinToolNames {
		builtin = append(builtin, tc.view(name))
	}
	writeJSON(w, http.StatusOK, agentToolsView{
		AgentID:    agent.ID,
		Builtin:    builtin,
		GrantTools: grantToolsFor(tc.facts, tc.gateway),
	})
}

// builtinToolContext holds what decides each built-in tool's availability
// for one agent.
type builtinToolContext struct {
	agentID       string
	squad         *domain.Squad
	facts         agentGrantFacts
	granted       map[string]bool
	enabled       map[string]bool
	gateway       bool
	webViaGateway bool
	embeddings    bool
}

func (s *Server) builtinToolContextFor(r *http.Request, agent *domain.Agent) (builtinToolContext, error) {
	ctx := r.Context()
	tc := builtinToolContext{agentID: agent.ID}
	var err error
	if tc.facts, err = s.agentGrantFacts(r, agent.ID); err != nil {
		return tc, err
	}
	tools, err := s.store.ListBuiltinTools(ctx)
	if err != nil {
		return tc, err
	}
	if tc.squad, err = s.store.GetSquad(ctx, agent.SquadID); err != nil {
		return tc, err
	}
	grantedSet, err := s.agentCanonicalBuiltinGrants(r, agent.ID)
	if err != nil {
		return tc, err
	}
	tc.granted = make(map[string]bool, len(grantedSet))
	for _, n := range grantedSet {
		tc.granted[n] = true
	}
	tc.enabled = make(map[string]bool, len(tools))
	for _, t := range tools {
		tc.enabled[t.Name] = t.Enabled
	}
	tc.gateway = s.cfg != nil && s.cfg.ToolGatewayURL != ""
	tc.webViaGateway = tc.gateway && s.cfg.WebFetchViaGateway
	tc.embeddings = s.cfg != nil && s.cfg.MemoryEmbeddingsEnabled
	return tc, nil
}

// view is one built-in tool's row: enabled by the platform, granted to
// the agent (grouped tools), then the tool's own prerequisites.
func (tc builtinToolContext) view(name string) agentBuiltinToolView {
	v := agentBuiltinToolView{Name: name, Enabled: tc.enabled[name]}
	if group, ok := domain.BuiltinToolGroupOf(name); ok {
		held := tc.granted[name]
		v.Group, v.Granted = group, &held
	}
	v.Available = v.Enabled
	v.RequiresGrantType = tc.requiredGrantType(name)
	if !v.Enabled {
		v.Reason, v.ReasonKind = toolReasonDisabledByPlatform, toolReasonKindDisabledByPlatform
		return v
	}
	if v.Granted != nil && !*v.Granted {
		v.Available = false
		v.Reason, v.ReasonKind = toolReasonNotGranted, toolReasonKindNotGranted
		return v
	}
	if reason := tc.blockedReason(name); reason != "" {
		v.Available, v.Reason = false, reason
	}
	v.Note = tc.note(name)
	v.ReasonKind = reasonKindOf(v.Reason)
	return v
}

// requiredGrantType is the resource grant a tool needs, if any.
func (tc builtinToolContext) requiredGrantType(name string) string {
	switch name {
	case domain.BuiltinToolBrowser:
		return string(domain.ResMCP)
	case domain.BuiltinToolWebFetch:
		if tc.webViaGateway {
			return string(domain.ResWeb)
		}
	}
	return ""
}

// blockedReason is why an enabled, granted tool still cannot run ("" when
// it can).
func (tc builtinToolContext) blockedReason(name string) string {
	switch name {
	case domain.BuiltinToolBrowser:
		if !tc.facts.browser {
			return toolReasonNeedsBrowserGrant
		}
		if !tc.gateway {
			return toolReasonGatewayNotConfigured
		}
	case domain.BuiltinToolWebFetch:
		if tc.webViaGateway && !tc.facts.web {
			return toolReasonNeedsWebGrant
		}
	case domain.BuiltinToolBoardApprove:
		if !tc.squad.BoardPolicy.IsLeader(tc.agentID) {
			return toolReasonRequiresLeaderCapability
		}
		if !domain.EffectiveLeaderApproval(tc.squad) {
			return toolReasonLeaderApprovalDisabled
		}
	}
	return ""
}

// note is a caveat on a usable tool.
func (tc builtinToolContext) note(name string) string {
	switch name {
	case domain.BuiltinToolBoardAssign:
		// Self-assign is always allowed; assigning others is gated.
		if !tc.squad.BoardPolicy.CanAssignOthers(tc.agentID) {
			return toolNoteAssignOthersNeedsLeader
		}
	case domain.BuiltinToolBoardCreateTask:
		if !tc.squad.BoardPolicy.CanPrioritize(tc.agentID) {
			return toolNoteTodoNeedsPrioritize
		}
	case domain.BuiltinToolMemorySearch:
		if !tc.embeddings {
			return toolNoteEmbeddingsDisabled
		}
	}
	return ""
}

// grantToolsFor mirrors agent-runtime synthetic_tools.py: each tool needs
// its grant AND the tool gateway (fail-closed without it). Only tools whose
// grant is present are listed.
func grantToolsFor(facts agentGrantFacts, gateway bool) []agentGrantToolView {
	out := []agentGrantToolView{}
	add := func(name string, typ domain.ResourceType) {
		v := agentGrantToolView{Name: name, ResourceType: string(typ), Available: gateway}
		if !gateway {
			v.Reason, v.ReasonKind = toolReasonGatewayNotConfigured, toolReasonKindGatewayMissing
		}
		out = append(out, v)
	}
	if facts.restCall {
		add("rest_call", domain.ResRest)
	}
	if facts.mcp {
		add("mcp_list", domain.ResMCP)
		add("mcp_call", domain.ResMCP)
		if facts.mcpUnlisted {
			for i := range out {
				if out[i].Name == "mcp_list" || out[i].Name == "mcp_call" {
					out[i].Note = toolNoteMcpGrantWithoutToolsAllow
				}
			}
		}
	}
	if facts.sshExec {
		add("ssh_exec", domain.ResSSH)
	}
	return out
}

// agentGrantFacts walks the agent's grants through the same wake surface
// the runtime reads (agentRuntimeResource drops non-active resources). A
// grant whose resource is gone is skipped rather than failing the view.
func (s *Server) agentGrantFacts(r *http.Request, agentID string) (agentGrantFacts, error) {
	var facts agentGrantFacts
	perms, err := s.store.ListAgentPermissions(r.Context(), agentID)
	if err != nil {
		return facts, err
	}
	for _, perm := range perms {
		if !isGrantToolType(perm.ResourceType) {
			continue
		}
		rt, ok, err := s.agentRuntimeResource(r.Context(), perm)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return facts, err
		}
		if ok {
			facts.absorb(rt)
		}
	}
	return facts, nil
}

// isGrantToolType: the grant types that publish grant tools.
func isGrantToolType(t domain.ResourceType) bool {
	switch domain.CanonicalResourceType(t) {
	case domain.ResMCP, domain.ResWeb, domain.ResRest, domain.ResSSH:
		return true
	}
	return false
}

// absorb records what one active grant contributes.
func (f *agentGrantFacts) absorb(rt agentRuntimeResource) {
	switch domain.CanonicalResourceType(rt.ResourceType) {
	case domain.ResMCP:
		// S-387: the browser built-in serves a browser grant; the runtime
		// offers mcp_list/mcp_call only for the other mcp grants.
		if egresspolicy.IsBrowserConfig(rt.EndpointConfig) {
			f.browser = true
			break
		}
		f.mcp = true
		if !grantListsMcpTools(rt.Constraints) {
			f.mcpUnlisted = true
		}
	case domain.ResWeb:
		f.web = true
	case domain.ResRest:
		if publishedToolNames(rt.Tools) != nil {
			f.restCall = true
		}
	case domain.ResSSH:
		if slices.Contains(publishedToolNames(rt.Tools), "ssh_exec") {
			f.sshExec = true
		}
	}
}

// grantListsMcpTools mirrors synthetic_tools.py _mcp_allowed_tool_names:
// the runtime lists an mcp grant's tools only from a non-empty
// constraints.tools_allow array on the grant itself.
func grantListsMcpTools(constraints json.RawMessage) bool {
	if len(constraints) == 0 {
		return false
	}
	var c struct {
		ToolsAllow []any `json:"tools_allow"`
	}
	if err := json.Unmarshal(constraints, &c); err != nil {
		return false
	}
	for _, v := range c.ToolsAllow {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// publishedToolNames returns the names in a published tools array, or nil
// when the array is absent or empty (the runtime then registers nothing).
func publishedToolNames(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var tools []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil || len(tools) == 0 {
		return nil
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}
