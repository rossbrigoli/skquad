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
	// key, base URL and kind, and the key fingerprint re-stamped.
	Updated []string `json:"updated"`
	// Unchanged: only the key was edited and it resolves to the key the
	// deployment already serves (same fingerprint).
	Unchanged []string `json:"unchanged"`
	// Missing: the model has no gateway deployment; "Reconcile gateway
	// models" registers it.
	Missing []string `json:"missing"`
	// Failed: the gateway or the registry refused; the deployment may
	// still serve the old values. "Reconcile gateway models" retries
	// every one of them (see gatewayFingerprintStale).
	Failed []gatewayModelFailure `json:"failed"`
}

// gatewayFingerprintStale is stamped on a model whose deployment could
// not be rewritten after a base URL or kind change. The key fingerprint
// alone cannot see such a change, and keyFingerprint only returns ""
// or 16 hex characters, so this value never matches and the next model
// reconcile rewrites the deployment from the provider's current spec.
const gatewayFingerprintStale = "stale"

// providerGatewayChange reports whether an update touches what the
// gateway deployments carry. keyTouched: the request set or cleared the
// key. specChanged: the kind or base URL differs, which the key
// fingerprint cannot see, so every deployment is rewritten.
func providerGatewayChange(before domain.AIProvider, after *domain.AIProvider, req *updateAIProviderRequest) (keyTouched, specChanged bool) {
	keyTouched = req.APIKey != nil || req.LegacyAPIKeyRef != nil
	specChanged = before.Kind != after.Kind || before.BaseURL != after.BaseURL
	return keyTouched, specChanged
}

// syncProviderGatewayModels rewrites the gateway deployment of every
// ACTIVE model of the provider. With specChanged false only deployments
// whose stored key fingerprint differs from the provider's current key
// are rewritten. Best effort: the provider update is already stored, so
// a gateway failure is reported per model and never fails the request.
// One gateway reload when anything was rewritten. Nil when the gateway
// is not configured.
func (s *Server) syncProviderGatewayModels(r *http.Request, provider *domain.AIProvider, specChanged bool) *providerGatewaySync {
	if !s.gatewayModelsEnabled() {
		return nil
	}
	ctx := r.Context()
	out := &providerGatewaySync{
		Updated:   make([]string, 0),
		Unchanged: make([]string, 0),
		Missing:   make([]string, 0),
		Failed:    make([]gatewayModelFailure, 0),
	}
	all, err := s.store.ListAIModels(ctx, domain.ResourceActive)
	if err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: "*", Error: "list models: " + err.Error()})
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
		for _, m := range models {
			out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: fmt.Sprintf("could not list gateway model deployments: %v", err)})
		}
		return out
	}
	byModel := make(map[string]string, len(deployments))
	for _, d := range deployments {
		byModel[d.ModelName] = d.DeploymentID
	}
	for _, m := range models {
		s.syncOneProviderGatewayModel(r, provider, m, byModel, specChanged, out)
	}
	if len(out.Updated) > 0 {
		s.reloadGateway(ctx)
	}
	metadata, _ := json.Marshal(map[string]any{"provider_id": provider.ID, "spec_changed": specChanged, "result": out})
	s.recordUserAudit(r, "gateway.models.provider_sync", string(domain.ResAIProvider), provider.ID, "", metadata)
	return out
}

func (s *Server) syncOneProviderGatewayModel(r *http.Request, provider *domain.AIProvider, m *domain.AIModel, byModel map[string]string, specChanged bool, out *providerGatewaySync) {
	spec, err := s.buildGatewayModelSpec(r.Context(), provider, m.ModelName, m.SupportsVision)
	if err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: err.Error()})
		return
	}
	if !specChanged && m.GatewayKeyFingerprint == spec.KeyFingerprint {
		out.Unchanged = append(out.Unchanged, m.ModelName)
		return
	}
	depID, ok := byModel[m.ModelName]
	if !ok {
		out.Missing = append(out.Missing, m.ModelName)
		return
	}
	if err := s.gwModels.UpdateModelDeployment(r.Context(), depID, spec); err != nil {
		msg := err.Error()
		// A failed key-only rewrite leaves the old fingerprint, which
		// already differs from the new key's. A failed spec rewrite
		// may not, so mark the row for the next reconcile.
		if specChanged {
			if serr := s.store.SetAIModelGatewayKeyFingerprint(r.Context(), m.ID, gatewayFingerprintStale); serr != nil {
				msg += "; could not mark it for reconcile: " + serr.Error()
			}
		}
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: msg})
		return
	}
	if err := s.store.SetAIModelGatewayKeyFingerprint(r.Context(), m.ID, spec.KeyFingerprint); err != nil {
		out.Failed = append(out.Failed, gatewayModelFailure{Model: m.ModelName, Error: "updated but fingerprint persist failed: " + err.Error()})
		return
	}
	out.Updated = append(out.Updated, m.ModelName)
}
