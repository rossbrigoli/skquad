// Package confirmgate is the TG-8 owner-confirmation gate over a grant's
// config and ceiling JSON (docs/tg8-grant-approvals-spec.md §C). The
// tool gateway enforces it on every typed driver; the control plane
// reads it too, so both sides gate the same calls (S-387).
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
package confirmgate

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// confirmationFlagNames are the accepted spellings of the gate flag.
var confirmationFlagNames = []string{"require_confirmation", "requires_confirmation"}

// isJSONNull reports whether raw is absent or the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

// decodeObject decodes raw as a JSON object of raw members. null/absent
// yields (nil, true).
func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if isJSONNull(raw) {
		return nil, true
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}
	return obj, true
}

// flagsGated evaluates the gate flags in obj. malformed names the first
// flag that is present, non-null and not a boolean.
func flagsGated(obj map[string]json.RawMessage, where string) (gated bool, malformed string) {
	for _, name := range confirmationFlagNames {
		raw, ok := obj[name]
		if !ok || isJSONNull(raw) {
			continue
		}
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return true, fmt.Sprintf("%s%s is not a boolean", where, name)
		}
		if b {
			gated = true
		}
	}
	return gated, ""
}

// layerGated evaluates one layer for tool. A malformed layer gates
// (fail closed) and reports why.
func layerGated(raw json.RawMessage, tool string) (gated bool, malformed string) {
	obj, ok := decodeObject(raw)
	if !ok {
		return true, "layer is not a JSON object"
	}
	if g, bad := flagsGated(obj, ""); bad != "" || g {
		return true, bad
	}
	perToolRaw, ok := obj["per_tool"]
	if !ok || isJSONNull(perToolRaw) {
		return false, ""
	}
	perTool, ok := decodeObject(perToolRaw)
	if !ok {
		return true, "per_tool is not a JSON object"
	}
	entryRaw, ok := perTool[tool]
	if !ok || isJSONNull(entryRaw) {
		return false, ""
	}
	entry, ok := decodeObject(entryRaw)
	if !ok {
		return true, fmt.Sprintf("per_tool[%q] is not a JSON object", tool)
	}
	return flagsGated(entry, fmt.Sprintf("per_tool[%q].", tool))
}

// Requirement reports whether config and ceiling gate tool behind owner
// confirmation, sticky-true across the two layers. When a malformed layer
// forced the gate, malformed describes the problem for logs and audit
// ("" when the config was well-formed). Grant constraints are not a gate
// layer.
func Requirement(config, ceiling json.RawMessage, tool string) (required bool, malformed string) {
	for _, layer := range []struct {
		name string
		raw  json.RawMessage
	}{{"config", config}, {"ceiling", ceiling}} {
		if len(layer.raw) == 0 {
			continue
		}
		gated, bad := layerGated(layer.raw, tool)
		if bad != "" {
			return true, layer.name + ": " + bad
		}
		if gated {
			required = true
		}
	}
	return required, ""
}
