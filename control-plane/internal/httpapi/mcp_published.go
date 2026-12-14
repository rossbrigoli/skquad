package httpapi

// S-387: what the gateway enforces for an mcp grant and what the agent
// runtime is told it may call are computed from the same bytes, through
// the fold the gateway runs (shared/mcppolicy). The parity fixture in
// shared/mcppolicy/paritytest ties both to the gateway driver.

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
	"github.com/rossbrigoli/skquad/shared/mcppolicy"
)

// effectiveMCPCeiling is the ceiling the gateway enforces for an mcp
// resource: the stored ceiling with the drift-pending tool names added to
// tools_deny. A tool that appeared upstream then stays uncallable until an
// admin approves it, whichever allow entry (ceiling or grant, exact or
// wildcard) would admit it. The stored ceiling is unchanged; only the
// bytes sent to the gateway and used for the published list carry the
// denial.
//
// The stored ceiling is returned as is for a non-mcp or browser resource,
// with no pending names, or when it is not a JSON object or its tools_deny
// is not a list: the gateway's fold refuses such a layer whole.
func effectiveMCPCeiling(resource *domain.RegistryResource) json.RawMessage {
	ceiling := resource.PolicyCeiling
	if resource.Type != domain.ResMCP || egresspolicy.IsBrowserConfig(resource.EndpointConfig) {
		return ceiling
	}
	pending := decodeMCPDriftPending(resource.MCPDriftPending)
	if len(pending) == 0 {
		return ceiling
	}
	m, deny, ok := ceilingWithDenyList(ceiling)
	if !ok {
		return ceiling
	}
	pending = slices.Clone(pending)
	slices.Sort(pending)
	for _, name := range pending {
		if !slices.Contains(deny, name) {
			deny = append(deny, name)
		}
	}
	rawDeny, err := json.Marshal(deny)
	if err != nil {
		return ceiling
	}
	m["tools_deny"] = rawDeny
	out, err := json.Marshal(m)
	if err != nil {
		return ceiling
	}
	return out
}

func isJSONNullOrEmpty(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

// ceilingWithDenyList splits a ceiling into its keys and its tools_deny
// list. false when the ceiling is not a JSON object or tools_deny is not
// a list of strings.
func ceilingWithDenyList(ceiling json.RawMessage) (map[string]json.RawMessage, []string, bool) {
	m := map[string]json.RawMessage{}
	if !isJSONNullOrEmpty(ceiling) {
		if err := json.Unmarshal(ceiling, &m); err != nil || m == nil {
			return nil, nil, false
		}
	}
	var deny []string
	if raw, ok := m["tools_deny"]; ok && !isJSONNullOrEmpty(raw) {
		if err := json.Unmarshal(raw, &deny); err != nil {
			return nil, nil, false
		}
	}
	return m, deny, true
}

// publishedMCPTools is the mcp_tools field of an mcp grant on
// /agents/me/resources and the task context: the tool names mcp_call can
// actually call, computed from the bytes the gateway receives. nil for a
// browser resource (the browser built-in serves those).
func publishedMCPTools(resource *domain.RegistryResource, perm *domain.AgentPermission) *mcppolicy.Published {
	if resource.Type != domain.ResMCP || egresspolicy.IsBrowserConfig(resource.EndpointConfig) {
		return nil
	}
	var names []string
	if tools, ok := mcpSnapshotTools(resource.ToolsSnapshot); ok {
		names = make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
	}
	pub := mcppolicy.Publish(
		safeConfigJSON(resource.EndpointConfig),
		safeCeilingJSON(resource.Type, effectiveMCPCeiling(resource)),
		safeConstraintsJSON(resource.Type, perm.Constraints),
		resource.EgressClass,
		names,
	)
	return &pub
}
