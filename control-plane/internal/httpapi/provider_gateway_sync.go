package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-430: a provider change that the gateway deployments carry (the API
// key, the base URL or the kind) reaches LiteLLM right after the update,
// not only at the next "Reconcile gateway models". Before this, rotating
// an expired key stored the new key in the managed Secret while every
// deployment built from the provider kept serving the old one.

// providerGatewaySync is the per-model outcome of pushing a provider
// change to its gateway deployments. It is returned with the provider
// (gateway_models) and recorded in the audit log.
type providerGatewaySync struct {
	// Updated: the deployment was rewritten with the provider's current
	// key, base URL and kind, and its fingerprint re-stamped.
	Updated []string `json:"updated"`
	// Unchanged: the deployment already carries the current values
	// (same deployment fingerprint).
	Unchanged []string `json:"unchanged"`
	// Missing: the model has no gateway deployment; "Reconcile gateway
	// models" registers it.
	Missing []string `json:"missing"`
	// Failed: the gateway or the registry refused. The stored
	// fingerprint still describes what the deployment last got, so
	// "Reconcile gateway models" sees the drift and retries.
	Failed []gatewayModelFailure `json:"failed"`
	// Ambiguous: the model has no recorded deployment id (a row from
	// before S-437) and its name has several unclaimed deployments, or
	// another such model shares the name, so the deployment cannot be
	// told apart and nothing was changed (gatewayDeploymentIndex).
	Ambiguous []gatewayModelFailure `json:"ambiguous"`
	// Error: the sync could not run at all (the model list or the
	// gateway's deployment list could not be read). Reconcile repairs it.
	Error string `json:"error,omitempty"`
	// written: a deployment was rewritten, even if its fingerprint could
	// not be stored afterwards, so the gateway must reload.
	written bool
}

// providerTouchesGateway reports whether an update changes what the
// gateway deployments carry: the request set or cleared the key, or the
// kind or base URL differs. A rename or a description edit does not.
func providerTouchesGateway(before domain.AIProvider, after *domain.AIProvider, req *updateAIProviderRequest) bool {
	return req.APIKey != nil || req.LegacyAPIKeyRef != nil ||
		before.Kind != after.Kind || before.BaseURL != after.BaseURL
}

// syncProviderGatewayModels rewrites the gateway deployment of every
// ACTIVE model of the provider whose stored deployment fingerprint
// differs from the provider's current key, base URL and kind. The
// deployment is found by the model's stored id, as in the model
// reconcile (gatewayDeploymentIndex); an ambiguous one is reported, not
// rewritten. Best
// effort: the provider update is already stored, so a gateway failure is
// reported and never fails the request. One gateway reload when anything
// was rewritten; audited whenever it runs. Nil when the gateway is not
// configured.
func (s *Server) syncProviderGatewayModels(r *http.Request, provider *domain.AIProvider) *providerGatewaySync {
	if !s.gatewayModelsEnabled() {
		return nil
	}
	ctx := r.Context()
	out := &providerGatewaySync{
		Updated:   make([]string, 0),
		Unchanged: make([]string, 0),
		Missing:   make([]string, 0),
		Failed:    make([]gatewayModelFailure, 0),
		Ambiguous: make([]gatewayModelFailure, 0),
	}
	defer func() {
		if out.written {
			s.reloadGateway(ctx)
		}
		metadata, _ := json.Marshal(map[string]any{"provider_id": provider.ID, "result": out})
		s.recordUserAudit(r, "gateway.models.provider_sync", string(domain.ResAIProvider), provider.ID, "", metadata)
	}()
	all, err := s.store.ListAIModels(ctx, domain.ResourceActive)
	if err != nil {
		out.Error = "could not list the provider's models: " + err.Error()
		return out
	}
	models := make([]*domain.AIModel, 0)
	for _, m := range all {
		if m.ProviderID == provider.ID {
			models = append(models, m)
		}
	}
	if len(models) == 0 {
		return out
	}
	deployments, err := s.gwModels.ListModelDeployments(ctx)
	if err != nil {
		out.Error = fmt.Sprintf("could not list gateway model deployments: %v", err)
		return out
	}
	rows, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		out.Error = "could not list the models: " + err.Error()
		return out
	}
	ix := newGatewayDeploymentIndex(deployments, rows, s.embedderGatewayModelName())
	for _, m := range models {
		s.syncOneProviderGatewayModel(r, provider, m, ix, out)
	}
	return out
}

func (s *Server) syncOneProviderGatewayModel(r *http.Request, provider *domain.AIProvider, m *domain.AIModel, ix *gatewayDeploymentIndex, out *providerGatewaySync) {
	dep, match, reason := ix.resolve(m)
	if match == deploymentMissing {
		out.Missing = append(out.Missing, m.ModelName)
		return
	}
	spec, err := s.buildGatewayModelSpec(r.Context(), provider, m.ModelName, m.SupportsVision)
	if err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: err.Error()})
		return
	}
	if match == deploymentAmbiguous {
		if m.GatewayKeyFingerprint == spec.Fingerprint {
			out.Unchanged = append(out.Unchanged, m.ModelName)
			return
		}
		out.Ambiguous = append(out.Ambiguous, gatewayModelFailure{Model: m.ModelName, Error: reason})
		return
	}
	// An adoptable deployment (a row from before S-437) is always
	// rewritten, whatever the row's fingerprint says: it records what the
	// row once wrote to some deployment of its name, not this one.
	if match == deploymentByID && m.GatewayKeyFingerprint == spec.Fingerprint {
		out.Unchanged = append(out.Unchanged, m.ModelName)
		return
	}
	if err := s.gwModels.UpdateModelDeployment(r.Context(), dep.DeploymentID, spec); err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: err.Error()})
		return
	}
	out.written = true
	if err := s.store.SetAIModelGatewayDeployment(r.Context(), m.ID, dep.DeploymentID, spec.Fingerprint); err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: "updated but fingerprint persist failed: " + err.Error()})
		return
	}
	out.Updated = append(out.Updated, m.ModelName)
}
