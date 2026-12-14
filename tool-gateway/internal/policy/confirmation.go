// TG-8 slice C2: typed confirmation-gate accessor over the grant's
// folded config/ceiling JSON (docs/tg8-grant-approvals-spec.md §C).
//
// The gate flag is `require_confirmation` (spec name). The pre-existing
// MCP per-tool shape `requires_confirmation` is reused as an alias —
// including the per-tool map — so existing ceiling shapes flow through
// the new gate unchanged. Evaluation is sticky-true across layers
// (config ∧ ceiling): either layer setting the flag true gates the
// call; nothing can loosen it below the grant floor. Default: false
// (ungated).
//
// Recognized shapes (in each of Config and Ceiling):
//
//	{"require_confirmation": true}
//	{"requires_confirmation": true}
//	{"per_tool": {"<tool>": {"require_confirmation": true}}}
//	{"per_tool": {"<tool>": {"requires_confirmation": true}}}
//
// Malformed gating config FAILS CLOSED (S-365): a layer that is not a
// JSON object, a flag that is not a boolean, a per_tool that is not an
// object, or an entry for the dispatched tool that is not an object all
// gate the call (owner confirmation required). Before S-365 a type error
// anywhere in a layer dropped the whole layer, so one bad field silently
// un-gated a valid per-tool `true` next to it. Each field is now decoded
// on its own, so one bad field can never hide another. `null` means
// absent.
package policy

import "github.com/rossbrigoli/skquad/shared/confirmgate"

// ConfirmationRequired reports whether the grant gates the dispatched
// tool/operation behind owner confirmation (TG-8 §C). Checks Config
// then Ceiling, sticky-true; malformed gating config gates (S-365).
func ConfirmationRequired(g *Grant, tool string) bool {
	required, _ := ConfirmationRequirement(g, tool)
	return required
}

// ConfirmationRequirement is ConfirmationRequired plus, when a malformed
// layer forced the gate, a description of the problem for logs/audit
// ("" when the config was well-formed). The rules live in
// shared/confirmgate (S-387), so the control plane applies the same ones.
func ConfirmationRequirement(g *Grant, tool string) (required bool, malformed string) {
	if g == nil {
		return false, ""
	}
	return confirmgate.Requirement(g.Config, g.Ceiling, tool)
}
