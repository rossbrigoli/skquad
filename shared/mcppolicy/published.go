package mcppolicy

import (
	"encoding/json"
	"sort"
	"strings"
)

// Published is the MCP tool list the control plane publishes to an agent
// runtime for one grant (S-387): the names mcp_call can actually call
// through the gateway. The runtime renders it; it never folds policy.
//
// Tools is authoritative even when empty. Patterns is set only when the
// resource has no usable tools snapshot: then the effective allow entries
// that contain '*' are all the control plane can say.
type Published struct {
	Tools    []string `json:"tools"`
	Patterns []string `json:"patterns,omitempty"`
}

// Callable reports whether a call to tool reaches upstream through the
// gateway's fold, given that the TG-8 owner-confirmation gate is
// satisfied whenever it fires: allowed, and not hard-blocked by a grant
// per_tool rule the gate never sees. config and ceiling are the bytes the
// gateway receives.
func (p *ToolPolicy) Callable(config, ceiling json.RawMessage, tool string) bool {
	return p.Allowed(tool) && !p.HardBlocked(config, ceiling, tool)
}

// Publish computes the published list from the bytes the gateway receives
// (config, ceiling with drift-pending names already in tools_deny, and
// constraints, all secret-stripped). snapshot holds the resource's tool
// names; nil means it has no usable snapshot.
//
// A name is listed when it is Callable and the grant's own per_tool does
// not ask for confirmation: the runtime's mcp_call refuses those locally,
// so listing them would promise a call that never runs (S-387 decision 4,
// option ii). A policy the gateway cannot resolve, or an auth kind it does
// not serve, lists nothing.
func Publish(config, ceiling, constraints json.RawMessage, egressClass string, snapshot []string) Published {
	out := Published{Tools: []string{}}
	p, err := Resolve(config, ceiling, constraints, egressClass)
	if err != nil || p.AuthKind != AuthBearer {
		return out
	}
	grantConfirms := grantConfirmationTools(constraints)
	listed := func(name string) bool {
		return p.Callable(config, ceiling, name) && !grantConfirms[name]
	}
	names := snapshot
	if snapshot == nil {
		for _, entry := range p.ToolsAllow {
			if strings.Contains(entry, "*") {
				out.Patterns = append(out.Patterns, entry)
				continue
			}
			names = append(names, entry)
		}
		out.Patterns = sortedUnique(out.Patterns)
	}
	for _, name := range names {
		if listed(name) {
			out.Tools = append(out.Tools, name)
		}
	}
	out.Tools = sortedUnique(out.Tools)
	if out.Tools == nil {
		out.Tools = []string{}
	}
	return out
}

// grantConfirmationTools is the set of tools the grant's own per_tool
// marks requires_confirmation. A layer that does not parse yields none
// (Resolve has already refused it).
func grantConfirmationTools(constraints json.RawMessage) map[string]bool {
	var con layerShape
	if err := parseObject(constraints, &con); err != nil {
		return nil
	}
	out := map[string]bool{}
	for name, rule := range con.PerTool {
		if rule.RequiresConfirmation {
			out[name] = true
		}
	}
	return out
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return in
	}
	sort.Strings(in)
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}
