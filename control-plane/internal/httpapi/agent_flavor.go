// S-294: agent flavors — the tenant-facing flavor surface.
//
// Flavors are named toolchain profiles ("base", "node-dev", ...) whose
// name→image mapping is deployment configuration (Config.AgentFlavors,
// SKQUAD_AGENT_FLAVORS from the chart's agentFlavors values). The API
// accepts only flavor NAMES on create/update, validates them against
// the configured map (plus the implicit "base"), and the CR writer
// resolves the image at CR-write time. The flavor map is therefore also
// the tenant-facing allowlist: free-form image selection is not part of
// this surface (admin-only, via the CR), and a flavor edit simply
// re-resolves spec.image — the operator then rolls the pod.

package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// agentFlavorNames lists the flavors an agent may select: the implicit
// "base" plus every key of the configured flavor map, sorted.
func (s *Server) agentFlavorNames() []string {
	names := []string{domain.DefaultAgentFlavor}
	for name := range s.cfg.AgentFlavors {
		if name != domain.DefaultAgentFlavor {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// resolveAgentFlavor normalises a requested flavor and validates it
// against the configured map. Empty input means the default flavor.
// Unknown flavors are rejected — the map is the allowlist.
func (s *Server) resolveAgentFlavor(raw string) (string, error) {
	flavor := domain.NormalizeAgentFlavor(raw)
	if flavor == domain.DefaultAgentFlavor {
		return flavor, nil
	}
	if _, ok := s.cfg.AgentFlavors[flavor]; !ok {
		return "", fmt.Errorf("unknown flavor %q (available: %s)", flavor, strings.Join(s.agentFlavorNames(), ", "))
	}
	return flavor, nil
}

// agentFlavorEntry is one dropdown option for the web UI. Image is
// informational (the resolved image ref); the UI submits the NAME only.
type agentFlavorEntry struct {
	Name    string `json:"name"`
	Image   string `json:"image"`
	Default bool   `json:"default"`
}

// listAgentFlavors serves GET /api/v1/agent-flavors: the flavors agents
// may select in this deployment, base first. Any authenticated user may
// read the list — it is configuration metadata, not admin-only data
// (image refs of approved toolchains are not secret; the allowlist
// semantics are enforced on write).
func (s *Server) listAgentFlavors(w http.ResponseWriter, r *http.Request) {
	flavors := make([]agentFlavorEntry, 0, len(s.cfg.AgentFlavors)+1)
	flavors = append(flavors, agentFlavorEntry{
		Name:    domain.DefaultAgentFlavor,
		Image:   s.cfg.AgentImage,
		Default: true,
	})
	for _, name := range s.agentFlavorNames() {
		if name == domain.DefaultAgentFlavor {
			continue
		}
		flavors = append(flavors, agentFlavorEntry{Name: name, Image: s.cfg.AgentFlavors[name]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"flavors": flavors})
}
