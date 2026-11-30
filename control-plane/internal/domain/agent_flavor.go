// Agent flavors (S-294): selectable container toolchain profiles.
//
// A flavor is a NAME, never an image: the name→image mapping lives in the
// control-plane config (SKQUAD_AGENT_FLAVORS JSON, sourced from the Helm
// chart's agentFlavors values) so only the platform admin introduces
// images, and each entry is expected to be pinned by digest. The agent
// surface only ever carries the flavor name; the control plane resolves
// the image when it writes the Agent CR (spec.image).
//
// Precedence (highest first):
//  1. An explicit admin edit of the Agent CR's spec.image (free-form,
//     admin-only, registry-allowlisted by convention) — wins until the
//     next control-plane upsert re-resolves the flavor.
//  2. The agent's flavor resolved through the configured flavor map.
//  3. The platform default agent image (SKQUAD_AGENT_IMAGE), which is
//     also what the "base" flavor resolves to when the map has no entry.
//
// Flavor is a CAPABILITY knob (which binaries ship in the pod), not an
// authorization one: the tool-gateway remains the egress/authorization
// layer and agent pods still carry no secrets and no direct egress.

package domain

import "strings"

// DefaultAgentFlavor is the implicit flavor of every agent: "base" maps
// to the platform default agent image (python-slim + git). Agents
// created before S-294 keep flavor = "" and resolve to base.
const DefaultAgentFlavor = "base"

// NormalizeAgentFlavor trims/lowercases a requested flavor and maps the
// empty value to the default. It does NOT validate membership in the
// configured flavor map — that is the API layer's job (the valid set is
// deployment configuration, not domain data).
func NormalizeAgentFlavor(raw string) string {
	f := strings.ToLower(strings.TrimSpace(raw))
	if f == "" {
		return DefaultAgentFlavor
	}
	return f
}

// IsValidAgentFlavorName enforces the DNS-label-ish shape shared by the
// config parser and the API validation (also a K8s-safe slug).
func IsValidAgentFlavorName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for i, r := range name {
		if r == '-' {
			// hyphens allowed only between alphanumerics (no leading/trailing/double).
			if i == 0 || i == len(name)-1 || name[i-1] == '-' {
				return false
			}
			continue
		}
		isAlpha := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9' && i > 0)
		if !isAlpha {
			return false
		}
	}
	return true
}
