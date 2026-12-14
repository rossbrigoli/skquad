package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-437: deprecating or deleting a model removes its own gateway
// deployment. Before, the deployment stayed: LiteLLM kept routing the
// name to it, so a later model with the same name shared its traffic
// with a deployment serving an old key or another provider's endpoint.

// gatewayRemovalTarget is the deployment to remove with a model, found
// while the model is still in its pre-removal state.
type gatewayRemovalTarget struct {
	deployment GatewayModelDeployment
	// outcome is set when there is nothing to remove or it cannot be
	// decided: "none" or "kept: <reason>".
	outcome string
}

// gatewayDeploymentForRemoval finds the model's own deployment: by its
// stored id, or for an ACTIVE row without one by the same rules as
// reconcile (gatewayDeploymentIndex). A row without an id that is no
// longer active is never matched by name: its name may now belong to
// another model's deployment. A no-longer-active row's stored id that an
// active model also stores is never removed. Nil when the gateway is not
// configured.
func (s *Server) gatewayDeploymentForRemoval(ctx context.Context, m *domain.AIModel) *gatewayRemovalTarget {
	if !s.gatewayModelsEnabled() {
		return nil
	}
	if m.GatewayDeploymentID == "" && m.Status != domain.ResourceActive {
		return &gatewayRemovalTarget{outcome: "none"}
	}
	ix, _, err := s.loadGatewayDeploymentIndex(ctx)
	if err != nil {
		return &gatewayRemovalTarget{outcome: "kept: " + err.Error()}
	}
	dep, match, _ := ix.resolve(m)
	switch {
	case match == deploymentAmbiguous:
		return &gatewayRemovalTarget{outcome: fmt.Sprintf(
			"kept: the gateway deployments named %q cannot be told apart, so none was removed; the model reconcile removes them once every active model of that name has its own deployment, otherwise it lists them as extras", m.ModelName)}
	case match == deploymentMissing:
		return &gatewayRemovalTarget{outcome: "none"}
	case m.Status != domain.ResourceActive && ix.claimedByActive(dep.DeploymentID):
		return &gatewayRemovalTarget{outcome: "none"}
	}
	return &gatewayRemovalTarget{deployment: dep}
}

// removeModelGatewayDeployment deletes the target after the model was
// deprecated or deleted, clears the row's deployment fields (deprecate
// only; a deleted row is gone), reloads the gateway and audits the
// outcome. Best effort: the registry change stands either way. A
// deployment kept after a failed delete stays stored on the deprecated
// row and the next model reconcile removes it; one kept because it could
// not be identified is removed as stale once every active model of the
// name has its own deployment, else listed as an extra. Returns
// the outcome: "removed", "none" or "kept: ...".
func (s *Server) removeModelGatewayDeployment(r *http.Request, m *domain.AIModel, target *gatewayRemovalTarget, clearRow bool) string {
	if target == nil {
		return ""
	}
	outcome := target.outcome
	if outcome == "" {
		outcome = "removed"
		if err := s.gwModels.DeleteModelDeployment(r.Context(), target.deployment.DeploymentID); err != nil {
			next := "the next model reconcile removes it"
			if !clearRow {
				next = "the model reconcile removes it while an active model has the name, otherwise it lists it as an extra"
			}
			outcome = fmt.Sprintf("kept: could not remove deployment %s: %v; %s", target.deployment.DeploymentID, err, next)
		} else {
			s.reloadGateway(r.Context())
			if clearRow {
				if err := s.store.SetAIModelGatewayDeployment(r.Context(), m.ID, "", ""); err != nil {
					log.Printf("aimodel %s: gateway deployment removed but row not cleared: %v", m.ID, err)
				}
			}
		}
	}
	metadata, _ := json.Marshal(map[string]any{
		"model_name":    m.ModelName,
		"deployment_id": target.deployment.DeploymentID,
		"outcome":       outcome,
	})
	s.recordUserAudit(r, "gateway.models.remove", "ai_model", m.ID, "", metadata)
	return outcome
}
