package egresspolicy

import "encoding/json"

// GrantViolations checks one grant's constraints against its resource's
// policy_ceiling (TG-2 no-escalation invariant). Empty constraints (""
// or {}) inherit the ceiling and always pass. Browser-driver resources
// (TG-6 slice D) validate against the flat browser ceiling; every other
// resource uses the per-type subset rules.
//
// The control plane runs this when a grant is written and, under the
// resource row lock, in the store (S-389), so a ceiling change and a
// grant write cannot both pass against each other's old state.
func GrantViolations(resourceType string, endpointConfig, ceiling, constraints json.RawMessage) Violations {
	if len(constraints) == 0 || string(constraints) == "{}" {
		return nil
	}
	if IsBrowserConfig(endpointConfig) {
		return ValidateBrowserGrant(constraints, ceiling)
	}
	return ValidateGrant(resourceType, constraints, ceiling)
}
