// S-GWREG: automatic LiteLLM gateway model-deployment registration.
//
// Registering an AI Model in the UI must fully provision the gateway:
// the registry row alone is dead weight — agents bound to a model with
// no gateway deployment die with "no healthy deployments for this
// model". These helpers wrap the gateway model-deployment surface
// (litellm_client.go) with the fail-loud semantics the AI-model CRUD
// handlers need, plus the admin drift-reconcile endpoint.
//
// Fail-loud contract: the gateway deployment is created BEFORE the
// registry row; a gateway failure returns 502 gateway_provision_failed
// and no registry row is written, so a silently-unusable model can
// never exist. If the registry write then fails, the just-created
// deployment is deleted again (compensate) and the gateway is reloaded.
//
// Reload contract: the litellm router does not pick up DB-persisted
// model changes until the gateway pod restarts (docs/llm-gateway.md),
// so every successful deployment mutation triggers one rollout restart
// via the K8s API (kube.GatewayReloader). Reload failures are logged
// loudly but do not fail the request — the deployment is persisted and
// the next restart picks it up; reconcile can also be re-run.
//
// When the gateway is not configured (dev mode, no LiteLLMAdminURL/
// master key) provisioning is skipped with a warning log, exactly like
// the pre-S-GWREG behaviour.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
)

// GatewayModelRegistry is the model-deployment half of the LiteLLM
// gateway admin surface. The production implementation is
// *liteLLMGatewayClient (same client + master key as the virtual-key
// surface); tests inject fakes.
type GatewayModelRegistry interface {
	// DeployModel registers a new deployment and returns its gateway id.
	DeployModel(ctx context.Context, spec GatewayModelSpec) (deploymentID string, err error)
	// UpdateModelDeployment rewrites an existing deployment's params.
	UpdateModelDeployment(ctx context.Context, deploymentID string, spec GatewayModelSpec) error
	// DeleteModelDeployment removes a deployment by gateway id.
	DeleteModelDeployment(ctx context.Context, deploymentID string) error
	// ListModelDeployments returns every deployment the gateway knows.
	ListModelDeployments(ctx context.Context) ([]GatewayModelDeployment, error)
}

// GatewayReloader triggers a rollout restart of the gateway deployment
// so the litellm router reloads DB-persisted model changes.
type GatewayReloader interface {
	ReloadGateway(ctx context.Context) error
}

// litellmModelPrefixes maps provider kind → litellm model prefix.
// Verified against the live gateway registration shape: the prefix is
// the provider kind itself for every supported kind.
var litellmModelPrefixes = map[string]string{
	"openai":      "openai",
	"anthropic":   "anthropic",
	"gemini":      "gemini",
	"ollama_chat": "ollama_chat",
	"ollama":      "ollama",
	"azure":       "azure",
}

// litellmModelPrefix resolves the litellm model prefix for a provider
// kind. Unknown kinds are rejected — registering with a guessed prefix
// would create a deployment that fails at call time, which is exactly
// the silent failure this feature exists to eliminate.
func litellmModelPrefix(kind string) (string, bool) {
	prefix, ok := litellmModelPrefixes[strings.TrimSpace(kind)]
	return prefix, ok
}

// gatewayModelsEnabled reports whether gateway model provisioning is
// wired (gateway configured). False in dev mode → handlers skip with a
// warning instead of failing.
func (s *Server) gatewayModelsEnabled() bool {
	return s.gwModels != nil
}

// newGatewayReloader builds the S-GWREG gateway rollout reloader from
// in-cluster K8s config (same guard as newPodRestarter). Absent config
// → nil, nil: dev mode, reload is skipped with a warning.
func newGatewayReloader(cfg *config.Config) (*kube.GatewayReloader, error) {
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil, nil
	}
	return kube.NewGatewayReloader(cfg)
}

// normalizeProviderAPIBase fixes the classic base-URL mismatch that
// 404s every call: admins naturally register Anthropic with an
// OpenAI-style base ending in /v1, but LiteLLM builds Anthropic URLs as
// {api_base}/v1/messages — a trailing /v1 doubles to /v1/v1/messages
// and Anthropic answers not_found_error (Jean Claude incident,
// 2026-12-14). Anthropic bases are normalized to the bare origin; other
// kinds keep their path (OpenAI-compatible servers live under /v1).
// Unparseable URLs pass through untouched (validation is elsewhere).
func normalizeProviderAPIBase(prefix, base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if prefix != "anthropic" || base == "" {
		return base
	}
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	u.Path = strings.TrimSuffix(u.Path, "/v1")
	return strings.TrimRight(u.String(), "/")
}

// buildGatewayModelSpec resolves the provider's kind, base_url and live
// API key into the litellm registration shape. The key is resolved
// through the S-155 Secret store and never logged. supportsVision (S-200)
// is carried into the deployment model_info. The deployment fingerprint
// (key, model and base URL; S-430) is what drift detection compares.
func (s *Server) buildGatewayModelSpec(ctx context.Context, provider *domain.AIProvider, modelName string, supportsVision bool) (GatewayModelSpec, error) {
	prefix, ok := litellmModelPrefix(provider.Kind)
	if !ok {
		return GatewayModelSpec{}, fmt.Errorf("provider kind %q has no LiteLLM model prefix mapping", provider.Kind)
	}
	apiKey, err := s.resolveProviderKey(ctx, provider)
	if err != nil {
		return GatewayModelSpec{}, fmt.Errorf("resolve provider %s key: %w", provider.ID, err)
	}
	litellmModel := prefix + "/" + modelName
	apiBase := normalizeProviderAPIBase(prefix, provider.BaseURL)
	return GatewayModelSpec{
		ModelName:      modelName,
		LitellmModel:   litellmModel,
		APIBase:        apiBase,
		APIKey:         apiKey,
		Fingerprint:    gatewayDeploymentFingerprint(litellmModel, apiBase, apiKey),
		SupportsVision: supportsVision,
	}, nil
}

// provisionGatewayModel creates the gateway deployment for (provider,
// modelName) and returns its id plus the key fingerprint baked into it
// (so the caller can persist it for drift detection). The caller
// triggers the reload only after the registry write succeeds, so a
// request causes at most one rollout restart on the happy path.
func (s *Server) provisionGatewayModel(ctx context.Context, provider *domain.AIProvider, modelName string, supportsVision bool) (deploymentID, keyFP string, err error) {
	spec, err := s.buildGatewayModelSpec(ctx, provider, modelName, supportsVision)
	if err != nil {
		return "", "", err
	}
	id, err := s.gwModels.DeployModel(ctx, spec)
	if err != nil {
		return "", "", err
	}
	return id, spec.Fingerprint, nil
}

// updateGatewayModelDeployment converges the gateway deployment when
// a PATCH changes provider_id and/or model_name. old is the row before
// the change; its deployment is found by its stored id (S-437; the name
// only for a row without one, see gatewayDeploymentIndex):
//
//   - same model_name (provider/credential change): /model/update in place.
//   - renamed: create the new deployment FIRST, then delete the old one
//     (avoids a window where the model has no deployment at all, and
//     avoids relying on litellm rename semantics on /model/update). If
//     the old deployment cannot be deleted, the new one is removed
//     again so no shadow deployment survives.
//   - old deployment missing (drift): plain create.
//   - ambiguous (a row without an id whose deployment cannot be told
//     apart from a same-name one): refused, nothing written; the model
//     reconcile gives the row a deployment of its own first.
//
// Returns the id of the model's deployment afterwards and its
// fingerprint.
func (s *Server) updateGatewayModelDeployment(ctx context.Context, old *domain.AIModel, provider *domain.AIProvider, newModelName string, supportsVision bool) (deploymentID, fingerprint string, err error) {
	spec, err := s.buildGatewayModelSpec(ctx, provider, newModelName, supportsVision)
	if err != nil {
		return "", "", err
	}
	dep, match, reason, err := s.resolveGatewayDeployment(ctx, old)
	if err != nil {
		return "", "", err
	}
	switch match {
	case deploymentAmbiguous:
		return "", "", &ambiguousDeploymentError{reason: reason}
	case deploymentMissing:
		id, err := s.gwModels.DeployModel(ctx, spec)
		return id, spec.Fingerprint, err
	}
	if old.ModelName == newModelName {
		// Also for an adoptable deployment: rewriting it with this
		// model's settings is what makes it the model's own.
		return dep.DeploymentID, spec.Fingerprint, s.gwModels.UpdateModelDeployment(ctx, dep.DeploymentID, spec)
	}
	newID, err := s.gwModels.DeployModel(ctx, spec)
	if err != nil {
		return "", "", err
	}
	if err := s.gwModels.DeleteModelDeployment(ctx, dep.DeploymentID); err != nil {
		if newID != "" {
			if cleanupErr := s.gwModels.DeleteModelDeployment(ctx, newID); cleanupErr != nil {
				log.Printf("gateway rename rollback: model %q: delete new deployment %s after failed old-deployment removal: %v", newModelName, newID, cleanupErr)
			}
		}
		return "", "", fmt.Errorf("delete old deployment %s for renamed model: %w", dep.DeploymentID, err)
	}
	return newID, spec.Fingerprint, nil
}

// loadGatewayDeploymentIndex reads the gateway's deployments and every
// model row (deprecated ones mark the ids they still store) and indexes
// them (gatewayDeploymentIndex).
func (s *Server) loadGatewayDeploymentIndex(ctx context.Context) (*gatewayDeploymentIndex, []*domain.AIModel, error) {
	deployments, err := s.gwModels.ListModelDeployments(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("could not list gateway model deployments: %w", err)
	}
	models, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		return nil, nil, fmt.Errorf("could not list the models: %w", err)
	}
	return newGatewayDeploymentIndex(deployments, models, s.embedderGatewayModelName()), models, nil
}

// embedderGatewayModelName is the model name of the memory embedder's
// gateway deployment (embedder_gateway.go), which has no ai_models row.
func (s *Server) embedderGatewayModelName() string {
	if s.cfg == nil {
		return ""
	}
	return s.cfg.MemoryEmbeddingModel
}

// resolveGatewayDeployment finds one model's gateway deployment against
// the current deployment list and model rows (gatewayDeploymentIndex).
// It also returns the index for further checks.
func (s *Server) resolveGatewayDeployment(ctx context.Context, m *domain.AIModel) (GatewayModelDeployment, deploymentMatch, string, error) {
	ix, _, err := s.loadGatewayDeploymentIndex(ctx)
	if err != nil {
		return GatewayModelDeployment{}, deploymentMissing, "", err
	}
	dep, match, reason := ix.resolve(m)
	return dep, match, reason, nil
}

// compensateGatewayDelete best-effort removes a gateway deployment
// after a registry write failure (fail-loud compensation), then
// reloads so the router never keeps serving a model skquad refused to
// register. Failures are logged loudly; the reconcile endpoint is the
// repair path.
func (s *Server) compensateGatewayDelete(ctx context.Context, deploymentID, modelName string) {
	if deploymentID == "" {
		return
	}
	if err := s.gwModels.DeleteModelDeployment(ctx, deploymentID); err != nil {
		log.Printf("gateway compensation: model %q: could not delete deployment %s after registry failure: %v (run POST /api/v1/admin/gateway/models/reconcile after fixing)", modelName, deploymentID, err)
		return
	}
	s.reloadGateway(ctx)
}

// reloadGateway triggers the rollout restart. A missing reloader (dev
// mode without K8s config) or a failed restart is logged loudly but
// does not fail the originating request: the deployment is persisted
// in the gateway DB and any restart will pick it up.
func (s *Server) reloadGateway(ctx context.Context) {
	if s.gwReloader == nil {
		log.Printf("gateway reload skipped: reloader not configured (dev mode) — restart %s manually to pick up model changes", "skquad-llm-gateway")
		return
	}
	if err := s.gwReloader.ReloadGateway(ctx); err != nil {
		log.Printf("gateway reload FAILED (model changes persisted but router is stale until next restart): %v", err)
	}
}

// ambiguousDeploymentError is an update refused because the model's
// gateway deployment cannot be told apart from a same-name one. It is a
// conflict with gateway state the model reconcile resolves, not a
// gateway failure.
type ambiguousDeploymentError struct{ reason string }

func (e *ambiguousDeploymentError) Error() string { return e.reason }

// gatewayModelFailure writes the fail-loud 502 used by create/update, or
// 409 when the update conflicts with gateway state (an ambiguous
// deployment, S-437).
func writeGatewayProvisionFailure(w http.ResponseWriter, op string, err error) {
	var ambiguous *ambiguousDeploymentError
	if errors.As(err, &ambiguous) {
		writeError(w, http.StatusConflict, "gateway_deployment_ambiguous",
			fmt.Sprintf("model was NOT %s: %s; no registry row was written", op, ambiguous.reason))
		return
	}
	writeError(w, http.StatusBadGateway, "gateway_provision_failed",
		fmt.Sprintf("model was NOT %s: LiteLLM gateway deployment failed (%v); fix the gateway and retry — no registry row was written", op, err))
}

// gatewayModelReconcileReport is the drift-reconcile response shape.
type gatewayModelReconcileReport struct {
	Registered     []string `json:"registered"`
	AlreadyPresent []string `json:"already_present"`
	Rekeyed        []string `json:"rekeyed"`
	// Removed (S-437): deployments that shadowed an active model whose
	// own deployment is known, or that a deprecated model still stored,
	// deleted.
	Removed []gatewayModelExtra   `json:"removed"`
	Failed  []gatewayModelFailure `json:"failed"`
	Extras  []gatewayModelExtra   `json:"extras"`
	// written: the gateway changed, so it reloads.
	written bool
}

type gatewayModelFailure struct {
	Model string `json:"model"`
	Error string `json:"error"`
}

// gatewayModelExtra is a gateway deployment: in extras one whose name
// has no ACTIVE model (reported, never deleted), in removed one the
// reconcile deleted.
type gatewayModelExtra struct {
	ModelName    string `json:"model_name"`
	DeploymentID string `json:"deployment_id"`
}

// reconcileGatewayModels compares every ACTIVE ai_models row against
// the gateway's model deployments, finding each model's deployment by
// its stored id (S-437; the name only for rows without one, see
// gatewayDeploymentIndex). Missing deployments are registered (same
// shape as create), and so is a fresh deployment for a row without an
// id whose deployment cannot be told apart; drifted or adopted ones are
// rewritten; deployments that shadow a model whose own deployment is
// known, or that a deprecated model still stores, are removed; and
// deployments whose name has no active model are reported WITHOUT
// deletion (extras). One reload if anything was written. platform_admin
// only, same auth as the keys reconcile endpoint.
func (s *Server) reconcileGatewayModels(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	if !s.gatewayModelsEnabled() {
		writeError(w, http.StatusServiceUnavailable, "gateway_unavailable", "LLM gateway is not configured; model reconcile is unavailable")
		return
	}
	deployments, err := s.gwModels.ListModelDeployments(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "gateway_unavailable", fmt.Sprintf("could not list gateway model deployments: %v", err))
		return
	}
	models, err := s.store.ListAIModels(r.Context(), "")
	if err != nil {
		writeStorageError(w, err)
		return
	}
	ix := newGatewayDeploymentIndex(deployments, models, s.embedderGatewayModelName())
	report := gatewayModelReconcileReport{
		Registered:     make([]string, 0),
		AlreadyPresent: make([]string, 0),
		Rekeyed:        make([]string, 0),
		Removed:        make([]gatewayModelExtra, 0),
		Failed:         make([]gatewayModelFailure, 0),
		Extras:         make([]gatewayModelExtra, 0),
	}
	for _, model := range models {
		if model.Status != domain.ResourceActive {
			continue
		}
		dep, match, _ := ix.resolve(model)
		if match == deploymentMissing || match == deploymentAmbiguous {
			// Ambiguous: nothing tells which same-name deployment is the
			// model's, so it gets one of its own; once every active model
			// of the name has one, the others are removed as stale.
			s.provisionMissingGatewayModel(r, model, ix, &report)
			continue
		}
		s.reconcileRegisteredGatewayModel(r, model, dep, match, ix, &report)
	}
	s.removeStaleGatewayDeployments(r, ix.stale(), &report)
	s.removeRetiredGatewayDeployments(r, ix.retiredDeployments(), &report)
	for _, d := range ix.extras() {
		report.Extras = append(report.Extras, gatewayModelExtra{ModelName: d.ModelName, DeploymentID: d.DeploymentID})
	}
	if report.written {
		s.reloadGateway(r.Context())
	}
	metadata, _ := json.Marshal(report)
	s.recordUserAudit(r, "gateway.models.reconcile", "gateway", "", "", metadata)
	writeJSON(w, http.StatusOK, report)
}

// reconcileRegisteredGatewayModel handles one ACTIVE model whose
// deployment is known (stored id, or adoptable for a row from before
// S-437): the drift check (S-303, widened to key, model and base URL by
// S-430) rebuilds the spec from the provider's CURRENT values and
// compares its fingerprint against the one last persisted on the
// registry row. A mismatch, or a never-stamped row, means the gateway
// deployment serves a stale credential or endpoint the Test button
// (provider-direct) cannot see: rewrite it in place and re-stamp. An
// adoptable deployment is always rewritten: the row's fingerprint
// records what it once wrote to some deployment of its name, not what
// this one carries, which may be another provider's. Appends the
// outcome to the report; never aborts the pass.
func (s *Server) reconcileRegisteredGatewayModel(r *http.Request, model *domain.AIModel, dep GatewayModelDeployment, match deploymentMatch, ix *gatewayDeploymentIndex, report *gatewayModelReconcileReport) {
	spec, err := s.buildGatewayModelSpec(r.Context(), s.providerForAIModel(r, model), model.ModelName, model.SupportsVision)
	if err != nil {
		report.Failed = append(report.Failed, gatewayModelFailure{Model: model.ModelName, Error: err.Error()})
		return
	}
	ix.claim(model, dep.DeploymentID)
	if match == deploymentByID && model.GatewayKeyFingerprint == spec.Fingerprint {
		report.AlreadyPresent = append(report.AlreadyPresent, model.ModelName)
		return
	}
	if err := s.gwModels.UpdateModelDeployment(r.Context(), dep.DeploymentID, spec); err != nil {
		report.Failed = append(report.Failed, gatewayModelFailure{Model: model.ModelName, Error: err.Error()})
		return
	}
	report.written = true
	if err := s.store.SetAIModelGatewayDeployment(r.Context(), model.ID, dep.DeploymentID, spec.Fingerprint); err != nil {
		report.Failed = append(report.Failed, gatewayModelFailure{Model: model.ModelName, Error: "rekeyed but fingerprint persist failed: " + err.Error()})
		return
	}
	report.Rekeyed = append(report.Rekeyed, model.ModelName)
}

// provisionMissingGatewayModel registers an ACTIVE model that has no
// gateway deployment yet (same shape as create) and stores its
// deployment id and fingerprint. Appends the outcome to the report;
// never aborts the pass.
func (s *Server) provisionMissingGatewayModel(r *http.Request, model *domain.AIModel, ix *gatewayDeploymentIndex, report *gatewayModelReconcileReport) {
	depID, fp, err := s.provisionGatewayModel(r.Context(), s.providerForAIModel(r, model), model.ModelName, model.SupportsVision)
	if err != nil {
		report.Failed = append(report.Failed, gatewayModelFailure{Model: model.ModelName, Error: err.Error()})
		return
	}
	report.written = true
	ix.claim(model, depID)
	if err := s.store.SetAIModelGatewayDeployment(r.Context(), model.ID, depID, fp); err != nil {
		report.Failed = append(report.Failed, gatewayModelFailure{Model: model.ModelName, Error: "registered but fingerprint persist failed: " + err.Error()})
		return
	}
	report.Registered = append(report.Registered, model.ModelName)
}

// removeStaleGatewayDeployments deletes deployments that shadow an
// ACTIVE model whose own deployment is known (gatewayDeploymentIndex.stale).
func (s *Server) removeStaleGatewayDeployments(r *http.Request, stale []GatewayModelDeployment, report *gatewayModelReconcileReport) {
	for _, d := range stale {
		if err := s.gwModels.DeleteModelDeployment(r.Context(), d.DeploymentID); err != nil {
			report.Failed = append(report.Failed, gatewayModelFailure{Model: d.ModelName, Error: fmt.Sprintf("could not remove stale deployment %s: %v", d.DeploymentID, err)})
			continue
		}
		report.written = true
		report.Removed = append(report.Removed, gatewayModelExtra{ModelName: d.ModelName, DeploymentID: d.DeploymentID})
	}
}

// removeRetiredGatewayDeployments deletes the deployments deprecated
// models still store (their removal at deprecate failed) and clears the
// rows.
func (s *Server) removeRetiredGatewayDeployments(r *http.Request, retired []retiredDeployment, report *gatewayModelReconcileReport) {
	for _, d := range retired {
		if err := s.gwModels.DeleteModelDeployment(r.Context(), d.DeploymentID); err != nil {
			report.Failed = append(report.Failed, gatewayModelFailure{Model: d.ModelName, Error: fmt.Sprintf("could not remove deployment %s of a deprecated model: %v", d.DeploymentID, err)})
			continue
		}
		report.written = true
		report.Removed = append(report.Removed, gatewayModelExtra{ModelName: d.ModelName, DeploymentID: d.DeploymentID})
		if err := s.store.SetAIModelGatewayDeployment(r.Context(), d.modelID, "", ""); err != nil {
			log.Printf("aimodel %s: gateway deployment %s removed but row not cleared: %v", d.modelID, d.DeploymentID, err)
		}
	}
}

// providerForAIModel resolves the model's provider for registration.
// A missing provider surfaces as a per-model registration error — it
// must never abort the whole reconcile pass.
func (s *Server) providerForAIModel(r *http.Request, model *domain.AIModel) *domain.AIProvider {
	provider, err := s.store.GetAIProvider(r.Context(), model.ProviderID)
	if err != nil {
		return &domain.AIProvider{ID: model.ProviderID, Kind: "__missing_provider__"}
	}
	return provider
}
