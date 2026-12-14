package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// gatewayDeploymentIdentity is what tells two deployments with the same
// model_name apart: the litellm_params model and api_base. /model/info
// returns both (only the key is redacted).
type gatewayDeploymentIdentity struct {
	LitellmModel string
	APIBase      string
}

func specIdentity(spec GatewayModelSpec) gatewayDeploymentIdentity {
	return gatewayDeploymentIdentity{LitellmModel: spec.LitellmModel, APIBase: spec.APIBase}
}

// providerDeploymentIdentity is the identity a deployment of modelName
// built from provider carries. False for a kind with no LiteLLM prefix.
func providerDeploymentIdentity(provider *domain.AIProvider, modelName string) (gatewayDeploymentIdentity, bool) {
	prefix, ok := litellmModelPrefix(provider.Kind)
	if !ok {
		return gatewayDeploymentIdentity{}, false
	}
	return gatewayDeploymentIdentity{
		LitellmModel: prefix + "/" + modelName,
		APIBase:      normalizeProviderAPIBase(prefix, provider.BaseURL),
	}, true
}

func (d GatewayModelDeployment) matches(id gatewayDeploymentIdentity) bool {
	if d.LitellmModel == "" {
		return false
	}
	return d.LitellmModel == id.LitellmModel &&
		strings.TrimRight(d.APIBase, "/") == strings.TrimRight(id.APIBase, "/")
}

func groupGatewayDeployments(deployments []GatewayModelDeployment) map[string][]GatewayModelDeployment {
	byName := make(map[string][]GatewayModelDeployment, len(deployments))
	for _, d := range deployments {
		byName[d.ModelName] = append(byName[d.ModelName], d)
	}
	return byName
}

// activeModelNameCounts counts ACTIVE models per model_name. Names are
// unique per provider only, so two providers can both serve "gpt-4o".
func activeModelNameCounts(models []*domain.AIModel) map[string]int {
	counts := make(map[string]int, len(models))
	for _, m := range models {
		counts[m.ModelName]++
	}
	return counts
}

// pickGatewayDeployment chooses the deployment of one model among the
// gateway deployments with its model_name. LiteLLM keys deployments by
// id, not by name, and a deprecated model's deployment stays behind, so
// a name can have several. One deployment is the model's own unless
// another ACTIVE model shares the name (sharedName); otherwise exactly
// one deployment must match one of the given identities. Anything else
// is ambiguous: nothing is rewritten and the reason is returned, so a
// key or URL is never written into another provider's deployment.
// found=false with no reason: the model has no deployment.
func pickGatewayDeployment(deps []GatewayModelDeployment, sharedName bool, idents ...gatewayDeploymentIdentity) (dep GatewayModelDeployment, found bool, ambiguous string) {
	if len(deps) == 0 {
		return GatewayModelDeployment{}, false, ""
	}
	if len(deps) == 1 && !sharedName {
		return deps[0], true, ""
	}
	var match []GatewayModelDeployment
	for _, d := range deps {
		for _, id := range idents {
			if d.matches(id) {
				match = append(match, d)
				break
			}
		}
	}
	if len(match) == 1 {
		return match[0], true, ""
	}
	return GatewayModelDeployment{}, false, fmt.Sprintf(
		"the gateway has %d deployment(s) named %q and %d match this model's provider; none was changed", len(deps), deps[0].ModelName, len(match))
}
