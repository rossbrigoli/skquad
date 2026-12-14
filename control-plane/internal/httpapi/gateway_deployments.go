package httpapi

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// gatewayDeploymentFingerprint is a short, non-reversible fingerprint
// (sha256, first 16 hex chars) of everything skquad writes into a
// deployment's litellm_params: the LiteLLM model (kind prefix + name),
// the base URL and the API key. It is stored on the ai_models row
// (gateway_key_fingerprint) when the deployment is written, so the model
// reconcile and the S-430 provider sync can tell that a key rotation, a
// base URL change or a kind change has not reached the deployment yet,
// without ever storing or comparing the key itself. S-303 hashed the key
// only, so a base URL or kind change was invisible to reconcile.
func gatewayDeploymentFingerprint(litellmModel, apiBase, apiKey string) string {
	h := sha256.New()
	for _, part := range []string{strings.TrimSpace(litellmModel), strings.TrimSpace(apiBase), strings.TrimSpace(apiKey)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// deploymentMatch is how a model's gateway deployment was found.
type deploymentMatch int

const (
	// deploymentMissing: the model has no deployment in the gateway.
	deploymentMissing deploymentMatch = iota
	// deploymentByID: the deployment with the model's stored id.
	deploymentByID
	// deploymentAdoptable: a model without a stored id (from before
	// S-437) and exactly one deployment with its name that no other
	// model claims; the caller rewrites it with the model's own settings
	// and stores its id.
	deploymentAdoptable
	// deploymentAmbiguous: a model without a stored id whose name has
	// several unclaimed deployments, or another active model without an
	// id shares the name, or the name is the embedder's. Nothing may be
	// written to those deployments: a guess could give one provider's
	// key to another provider's deployment. The model reconcile gives
	// such a model a deployment of its own instead.
	deploymentAmbiguous
)

// gatewayDeploymentIndex resolves the gateway deployment of each model
// (S-437). LiteLLM keys deployments by id, not by model_name, and model
// names are unique per provider only, so one name can have several
// deployments (two providers serving "gpt-4o", or a deployment a model
// left behind before S-437 removed them with the model). /model/info
// cannot say which provider wrote a deployment (the key is redacted and
// unknown model_info fields are dropped), so the id stored on the
// ai_models row is the source of truth and the name only a fallback for
// rows without one.
type gatewayDeploymentIndex struct {
	byID map[string]GatewayModelDeployment
	// claimed: deployment ids that belong to an ACTIVE model (stored or
	// adopted).
	claimed map[string]bool
	// retired: deployment ids still stored on a model that is no longer
	// active (its removal failed), by that model's id. Never adopted;
	// the model reconcile removes them.
	retired map[string]string
	// names: deployments per model_name, in /model/info order.
	names map[string][]GatewayModelDeployment
	// active: ACTIVE models per name; legacy: those without a stored id
	// that has not been adopted yet; resolved: those whose deployment is
	// known (stored and present, or adopted).
	active   map[string]int
	legacy   map[string]int
	resolved map[string]int
	// kept: the embedder's model name. Its deployment has no ai_models
	// row, so a deployment of that name is never adopted or removed.
	kept string
}

// newGatewayDeploymentIndex indexes the gateway's deployments against
// the models: ACTIVE ones claim their deployments, others only mark the
// ids they still store as retired. keptName is the embedder's model
// name ("" when there is none).
func newGatewayDeploymentIndex(deployments []GatewayModelDeployment, models []*domain.AIModel, keptName string) *gatewayDeploymentIndex {
	ix := &gatewayDeploymentIndex{
		byID:     make(map[string]GatewayModelDeployment, len(deployments)),
		claimed:  map[string]bool{},
		retired:  map[string]string{},
		names:    map[string][]GatewayModelDeployment{},
		active:   map[string]int{},
		legacy:   map[string]int{},
		resolved: map[string]int{},
		kept:     keptName,
	}
	for _, d := range deployments {
		ix.byID[d.DeploymentID] = d
		ix.names[d.ModelName] = append(ix.names[d.ModelName], d)
	}
	for _, m := range models {
		if m.Status != domain.ResourceActive {
			if _, ok := ix.byID[m.GatewayDeploymentID]; ok && m.GatewayDeploymentID != "" {
				ix.retired[m.GatewayDeploymentID] = m.ID
			}
			continue
		}
		ix.active[m.ModelName]++
		if m.GatewayDeploymentID == "" {
			ix.legacy[m.ModelName]++
			continue
		}
		if _, ok := ix.byID[m.GatewayDeploymentID]; ok {
			ix.claimed[m.GatewayDeploymentID] = true
			ix.resolved[m.ModelName]++
		}
	}
	for id := range ix.claimed {
		delete(ix.retired, id)
	}
	return ix
}

// unclaimed returns the deployments with this name that no model, active
// or retired, claims.
func (ix *gatewayDeploymentIndex) unclaimed(name string) []GatewayModelDeployment {
	var out []GatewayModelDeployment
	for _, d := range ix.names[name] {
		if !ix.claimed[d.DeploymentID] && ix.retired[d.DeploymentID] == "" {
			out = append(out, d)
		}
	}
	return out
}

// resolve finds the model's deployment. With a stored id only that id
// counts: a stored id the gateway no longer lists is missing, never
// replaced by a same-name guess. The reason explains an ambiguous
// result.
func (ix *gatewayDeploymentIndex) resolve(m *domain.AIModel) (GatewayModelDeployment, deploymentMatch, string) {
	if m.GatewayDeploymentID != "" {
		if d, ok := ix.byID[m.GatewayDeploymentID]; ok {
			return d, deploymentByID, ""
		}
		return GatewayModelDeployment{}, deploymentMissing, ""
	}
	cands := ix.unclaimed(m.ModelName)
	switch {
	case len(cands) == 0:
		return GatewayModelDeployment{}, deploymentMissing, ""
	case m.ModelName == ix.kept:
		return GatewayModelDeployment{}, deploymentAmbiguous, fmt.Sprintf(
			"the gateway deployment named %q may be the memory embedder's and none is recorded for this model; run the model reconcile, which gives the model a deployment of its own", m.ModelName)
	case ix.legacy[m.ModelName] > 1:
		return GatewayModelDeployment{}, deploymentAmbiguous, fmt.Sprintf(
			"another active model named %q has no recorded gateway deployment either, so the deployments cannot be told apart; run the model reconcile, which gives each model a deployment of its own", m.ModelName)
	case len(cands) == 1:
		return cands[0], deploymentAdoptable, ""
	default:
		return GatewayModelDeployment{}, deploymentAmbiguous, fmt.Sprintf(
			"the gateway has %d deployments named %q and none is recorded for this model, so they cannot be told apart; run the model reconcile, which gives the model a deployment of its own", len(cands), m.ModelName)
	}
}

// claim records that the model's deployment is now known: adopted for a
// row without an id, or newly registered.
func (ix *gatewayDeploymentIndex) claim(m *domain.AIModel, deploymentID string) {
	if deploymentID == "" || ix.claimed[deploymentID] {
		return
	}
	ix.claimed[deploymentID] = true
	ix.resolved[m.ModelName]++
	if m.GatewayDeploymentID == "" && ix.legacy[m.ModelName] > 0 {
		ix.legacy[m.ModelName]--
	}
}

// claimedByActive reports whether an ACTIVE model stores or adopted
// this deployment id.
func (ix *gatewayDeploymentIndex) claimedByActive(deploymentID string) bool {
	return ix.claimed[deploymentID]
}

// stale returns deployments that share a name with ACTIVE models when
// every active model of that name has its own deployment: left behind by
// a deleted or deprecated model, or by an earlier failed rename. LiteLLM
// routes the name to them too, with an old key or another provider's
// endpoint, so reconcile removes them. Names with an unresolved model,
// and the embedder's name, are left alone. Retired deployments are
// returned by retiredDeployments instead.
func (ix *gatewayDeploymentIndex) stale() []GatewayModelDeployment {
	var out []GatewayModelDeployment
	for name, deps := range ix.names {
		if name == ix.kept || ix.active[name] == 0 || ix.resolved[name] < ix.active[name] {
			continue
		}
		for _, d := range deps {
			if !ix.claimed[d.DeploymentID] && ix.retired[d.DeploymentID] == "" {
				out = append(out, d)
			}
		}
	}
	sortDeployments(out)
	return out
}

// retiredDeployment is a deployment a no-longer-active model still
// stores: its removal at deprecate failed.
type retiredDeployment struct {
	GatewayModelDeployment
	modelID string
}

// retiredDeployments returns the deployments that deprecated models
// still store and no active model claims, whatever their name: they
// belong to a model that should no longer be served.
func (ix *gatewayDeploymentIndex) retiredDeployments() []retiredDeployment {
	deps := make([]GatewayModelDeployment, 0, len(ix.retired))
	for id := range ix.retired {
		deps = append(deps, ix.byID[id])
	}
	sortDeployments(deps)
	out := make([]retiredDeployment, 0, len(deps))
	for _, d := range deps {
		out = append(out, retiredDeployment{GatewayModelDeployment: d, modelID: ix.retired[d.DeploymentID]})
	}
	return out
}

// extras returns deployments whose name has no ACTIVE model and that no
// deprecated model stores: reported, never removed (the embedder's
// deployment is one of them). Under the embedder's name every unclaimed
// deployment is reported, even with an active model of that name: the
// embedder's own cannot be told apart from leftovers, so none is ever
// removed and an admin has to look.
func (ix *gatewayDeploymentIndex) extras() []GatewayModelDeployment {
	var out []GatewayModelDeployment
	for name, deps := range ix.names {
		if ix.active[name] != 0 && name != ix.kept {
			continue
		}
		for _, d := range deps {
			if !ix.claimed[d.DeploymentID] && ix.retired[d.DeploymentID] == "" {
				out = append(out, d)
			}
		}
	}
	sortDeployments(out)
	return out
}

func sortDeployments(deps []GatewayModelDeployment) {
	slices.SortFunc(deps, func(a, b GatewayModelDeployment) int {
		return cmp.Or(cmp.Compare(a.ModelName, b.ModelName), cmp.Compare(a.DeploymentID, b.DeploymentID))
	})
}
