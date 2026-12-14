package httpapi

import (
	"context"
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

// sharedGatewayNameError explains why a model's deployments are left
// alone: LiteLLM routes a model_name to every deployment with that name,
// and /model/info carries nothing that says which provider wrote one
// (the key is redacted; unknown model_info fields are dropped), so with
// two ACTIVE models of the same name a rewrite could give one provider's
// key or URL to the other's deployment. S-437 tracks the deployment id
// per model to fix this.
func sharedGatewayNameError(name string) string {
	return fmt.Sprintf("another active model is also named %q, so its gateway deployments cannot be told apart; none was changed", name)
}

// updateGatewayDeployments writes spec into every deployment of one
// model. With a single ACTIVE model of that name, every deployment
// named after it serves its traffic, including one left behind by a
// deprecated or deleted model, so all of them must carry the current
// key and endpoint. Stops at the first failure and returns how many
// deployments were written.
func (s *Server) updateGatewayDeployments(ctx context.Context, deps []GatewayModelDeployment, spec GatewayModelSpec) (int, error) {
	for i, d := range deps {
		if err := s.gwModels.UpdateModelDeployment(ctx, d.DeploymentID, spec); err != nil {
			if len(deps) > 1 {
				return i, fmt.Errorf("deployment %s (one of %d with this name): %w", d.DeploymentID, len(deps), err)
			}
			return i, err
		}
	}
	return len(deps), nil
}
