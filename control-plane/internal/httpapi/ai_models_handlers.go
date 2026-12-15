// AI Model CRUD + user-level model grant handlers (ADR-0010, S-107).
//
// AI Models are the grantable unit (D1); grants follow users (D3). All
// admin surfaces here mirror the existing AI-provider registry handler
// patterns (auth helpers, audit-ctx, error envelopes). Revoke/deprecate/
// delete cascades converge virtual keys via model_cascade.go (WP4, D9).

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// aiModelPricingRates are the four mandatory per-1M-token rates inside the
// pricing object (ADR-0010 D8). All must be present, numeric, non-negative.
var aiModelPricingRates = []string{
	"input_per_1m",
	"cached_input_per_1m",
	"cache_write_per_1m",
	"output_per_1m",
}

// aiModelUsageEntry describes one holder of a live reference to an AI
// Model being deleted: a user holding a grant (agent fields empty) or an
// agent bound to it (primary or fallback, with the owner identified).
// Mirrors the S-103 delete-with-in-use-warning shape so the UI reuses it.
type aiModelUsageEntry struct {
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	SquadID   string `json:"squad_id"`
	// Slot names which binding references the model ("primary" or
	// "fallback"); empty for grant-only entries. Additive to the S-103
	// shape so the WP6 dialog renders it unchanged.
	Slot string `json:"slot,omitempty"`
}

// validateAIModelPricing enforces the four-rate contract. Returns a
// field-named message on the first violation.
func validateAIModelPricing(pricing json.RawMessage) (string, bool) {
	if len(pricing) == 0 {
		return "pricing is required", false
	}
	var rates map[string]json.RawMessage
	if err := json.Unmarshal(pricing, &rates); err != nil || rates == nil {
		return "pricing must be a JSON object", false
	}
	for _, rate := range aiModelPricingRates {
		raw, ok := rates[rate]
		if !ok || string(raw) == "null" {
			return rate + " is required in pricing", false
		}
		var value float64
		if err := json.Unmarshal(raw, &value); err != nil {
			return rate + " in pricing must be numeric", false
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return rate + " in pricing must be finite", false
		}
		if value < 0 {
			return rate + " in pricing must be non-negative", false
		}
	}
	return "", true
}

func validateLongContextThreshold(value *int) (string, bool) {
	if value != nil && *value < 0 {
		return "long_context_threshold_tokens must be non-negative", false
	}
	return "", true
}

// maxContextWindowTokens bounds the context_window field (S-208). Values
// above this are typos or fabricated metadata, not real models; rejecting
// them keeps compaction thresholds sane.
const maxContextWindowTokens = 10_000_000

func validateContextWindow(value int) (string, bool) {
	if value < 0 {
		return "context_window must be non-negative", false
	}
	if value > maxContextWindowTokens {
		return "context_window must be at most 10000000 tokens", false
	}
	return "", true
}

// ensureAIModelProviderExists validates the internal provider credential
// reference (D2). Providers have no new public CRUD; the reference must
// point at an already-registered provider. The provider record is
// returned so S-GWREG gateway provisioning can resolve kind/base_url/key
// without a second lookup.
func (s *Server) ensureAIModelProviderExists(w http.ResponseWriter, r *http.Request, providerID string) (*domain.AIProvider, bool) {
	provider, err := s.store.GetAIProvider(r.Context(), providerID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "bad_request", "provider_id must reference an existing provider")
			return nil, false
		}
		writeStorageError(w, err)
		return nil, false
	}
	return provider, true
}

// isDuplicateAIModelName reports an existing model sharing the
// (provider_id, model_name) pair, excluding excludeID (for PATCH).
func (s *Server) isDuplicateAIModelName(ctx context.Context, providerID, modelName, excludeID string) (bool, error) {
	models, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		return false, err
	}
	for _, m := range models {
		if m.ID != excludeID && m.ProviderID == providerID && m.ModelName == modelName {
			return true, nil
		}
	}
	return false, nil
}

// thinkingLevelValuePattern accepts a thinking-effort token: lowercase
// letter start, then lowercase alphanumerics/underscore/hyphen (S-438).
var thinkingLevelValuePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// normalizeThinkingLevels cleans a registration thinking_levels list:
// trimmed, lowercased, deduplicated (order preserved), empties dropped.
// An empty result is valid and means "model supports no thinking knob".
// Returns (nil, message) on invalid input.
func normalizeThinkingLevels(levels []string) ([]string, string) {
	out := make([]string, 0, len(levels))
	seen := make(map[string]bool, len(levels))
	for _, raw := range levels {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if !thinkingLevelValuePattern.MatchString(v) {
			return nil, "thinking_levels entries must be lowercase tokens (letters, digits, _ or -)"
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if len(out) > 8 {
		return nil, "thinking_levels accepts at most 8 values"
	}
	return out, ""
}

// normalizeDefaultThinkingLevel validates the model's declared default
// effort (0082): empty is always fine (no default); otherwise the value
// must be one of the model's thinking_levels.
func normalizeDefaultThinkingLevel(value string, levels []string) (string, string) {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return "", ""
	}
	for _, l := range levels {
		if l == v {
			return v, ""
		}
	}
	return "", "default_thinking_level must be one of thinking_levels"
}

// validateAIModelBasics runs the shared create/update request
// validations (pricing, long-context threshold, context window). On
// invalid input it writes the HTTP error and returns false.
func validateAIModelBasics(w http.ResponseWriter, pricing json.RawMessage, threshold *int, contextWindow int) bool {
	if msg, ok := validateAIModelPricing(pricing); !ok {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return false
	}
	if msg, ok := validateLongContextThreshold(threshold); !ok {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return false
	}
	if msg, ok := validateContextWindow(contextWindow); !ok {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return false
	}
	return true
}

// checkAIModelDuplicate writes 409 when another model already uses
// (providerID, modelName), excluding excludeID (for PATCH). Returns
// false when the request must stop (error written or duplicate found).
func (s *Server) checkAIModelDuplicate(w http.ResponseWriter, ctx context.Context, providerID, modelName, excludeID string) bool {
	dup, err := s.isDuplicateAIModelName(ctx, providerID, modelName, excludeID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if dup {
		writeError(w, http.StatusConflict, "duplicate_model", "an AI model with this model_name already exists for the provider")
		return false
	}
	return true
}

func (s *Server) createAIModel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	var req struct {
		ProviderID                 string          `json:"provider_id"`
		DisplayName                string          `json:"display_name"`
		ModelName                  string          `json:"model_name"`
		ContextWindow              int             `json:"context_window"`
		SupportsTools              bool            `json:"supports_tools"`
		SupportsVision             bool            `json:"supports_vision"`
		ThinkingLevels             []string        `json:"thinking_levels"`
		DefaultThinkingLevel       string          `json:"default_thinking_level"`
		Pricing                    json.RawMessage `json:"pricing"`
		LongContextThresholdTokens *int            `json:"long_context_threshold_tokens"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateRequired(w, "provider_id", req.ProviderID) || !validateRequired(w, "model_name", req.ModelName) {
		return
	}
	if !validateAIModelBasics(w, req.Pricing, req.LongContextThresholdTokens, req.ContextWindow) {
		return
	}
	providerID := strings.TrimSpace(req.ProviderID)
	modelName := strings.TrimSpace(req.ModelName)
	provider, ok := s.ensureAIModelProviderExists(w, r, providerID)
	if !ok {
		return
	}
	if !s.checkAIModelDuplicate(w, r.Context(), providerID, modelName, "") {
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = modelName
	}
	threshold := 0
	if req.LongContextThresholdTokens != nil {
		threshold = *req.LongContextThresholdTokens
	}
	thinkingLevels, tlMsg := normalizeThinkingLevels(req.ThinkingLevels)
	if tlMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", tlMsg)
		return
	}
	defaultLevel, dtlMsg := normalizeDefaultThinkingLevel(req.DefaultThinkingLevel, thinkingLevels)
	if dtlMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", dtlMsg)
		return
	}
	u := currentUser(r.Context())
	model := &domain.AIModel{
		ProviderID:                 providerID,
		DisplayName:                displayName,
		ModelName:                  modelName,
		ContextWindow:              req.ContextWindow,
		SupportsTools:              req.SupportsTools,
		SupportsVision:             req.SupportsVision,
		ThinkingLevels:             thinkingLevels,
		DefaultThinkingLevel:       defaultLevel,
		Pricing:                    req.Pricing,
		LongContextThresholdTokens: threshold,
		Status:                     domain.ResourceActive,
		RegisteredBy:               u.ID,
	}
	// S-GWREG fail-loud: provision the gateway deployment BEFORE the
	// registry row. A gateway failure means no registry row, 502, and a
	// loud error — never a silently-unusable model. The returned key
	// fingerprint is stamped on the row for S-303 drift detection.
	gatewayDeploymentID, gatewayKeyFP, ok := s.provisionGatewayForNewModel(w, r, provider, modelName, model.SupportsVision)
	if !ok {
		return
	}
	model.GatewayKeyFingerprint = gatewayKeyFP
	model.GatewayDeploymentID = gatewayDeploymentID
	created, ok := s.persistNewAIModel(w, r, model, gatewayDeploymentID)
	if !ok {
		return
	}
	if gatewayDeploymentID != "" {
		s.reloadGateway(r.Context())
	}
	writeJSON(w, http.StatusCreated, created)
}

// provisionGatewayForNewModel provisions the gateway deployment for a
// model being registered. It returns the deployment id ("" when the
// LLM gateway is not configured — dev mode). On provisioning failure
// it writes the 502 and returns ok=false.
func (s *Server) provisionGatewayForNewModel(w http.ResponseWriter, r *http.Request, provider *domain.AIProvider, modelName string, supportsVision bool) (deploymentID, keyFP string, ok bool) {
	if !s.gatewayModelsEnabled() {
		log.Printf("aimodel: LLM gateway not configured — skipping gateway deployment for %q (dev mode; model will NOT be routable until registered in the gateway)", modelName)
		return "", "", true
	}
	deploymentID, keyFP, err := s.provisionGatewayModel(r.Context(), provider, modelName, supportsVision)
	if err != nil {
		writeGatewayProvisionFailure(w, "registered", err)
		return "", "", false
	}
	return deploymentID, keyFP, true
}

// persistNewAIModel stores the AI model registry row, compensating a
// provisioned gateway deployment when the store write fails. On
// failure it writes the storage error and returns ok=false.
func (s *Server) persistNewAIModel(w http.ResponseWriter, r *http.Request, model *domain.AIModel, gatewayDeploymentID string) (*domain.AIModel, bool) {
	created, err := s.store.CreateAIModel(s.pendingUserAuditCtx(r, "aimodel.create", "ai_model", "", "", nil), model)
	if err != nil {
		if gatewayDeploymentID != "" {
			s.compensateGatewayDelete(r.Context(), gatewayDeploymentID, model.ModelName)
		}
		writeStorageError(w, err)
		return nil, false
	}
	return created, true
}

func (s *Server) listAIModels(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	status := domain.ResourceStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	switch status {
	case "", domain.ResourceActive, domain.ResourceDeprecated:
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "status must be active or deprecated")
		return
	}
	models, err := s.store.ListAIModels(r.Context(), status)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if r.URL.Query().Get("include") != "usage" {
		writeJSON(w, http.StatusOK, models)
		return
	}
	agents, err := s.store.ListAllAgents(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, modelsWithUsage(models, agents))
}

// aiModelBinding is one agent bound to a model, as listed by
// GET /ai-models?include=usage (S-401: the AI models tab shows who uses
// each model and sizes the landscape dots by it).
type aiModelBinding struct {
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	SquadID   string `json:"squad_id"`
	Slot      string `json:"slot"`
}

// aiModelWithUsage is a model plus the agents bound to it. used_by is
// always present (an empty list means no agent binds the model).
type aiModelWithUsage struct {
	*domain.AIModel
	UsedBy []aiModelBinding `json:"used_by"`
}

// modelsWithUsage pairs every model with the agents that bind it as
// primary or fallback, in agent list order.
func modelsWithUsage(models []*domain.AIModel, agents []*domain.Agent) []aiModelWithUsage {
	byModel := make(map[string][]aiModelBinding, len(models))
	for _, agent := range agents {
		for _, id := range []string{agent.AIModelID, agent.FallbackAIModelID} {
			if id == "" {
				continue
			}
			byModel[id] = append(byModel[id], aiModelBinding{
				AgentID:   agent.ID,
				AgentName: agent.Name,
				SquadID:   agent.SquadID,
				Slot:      agentBoundSlot(agent, id),
			})
		}
	}
	out := make([]aiModelWithUsage, 0, len(models))
	for _, m := range models {
		used := byModel[m.ID]
		if used == nil {
			used = []aiModelBinding{}
		}
		out = append(out, aiModelWithUsage{AIModel: m, UsedBy: used})
	}
	return out
}

func (s *Server) getAIModel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	model, err := s.store.GetAIModel(r.Context(), chi.URLParam(r, "modelID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model)
}

// updateAIModelRequest is the PATCH body for an AI Model.
type updateAIModelRequest struct {
	ProviderID                 *string          `json:"provider_id"`
	DisplayName                *string          `json:"display_name"`
	ModelName                  *string          `json:"model_name"`
	ContextWindow              *int             `json:"context_window"`
	SupportsTools              *bool            `json:"supports_tools"`
	SupportsVision             *bool            `json:"supports_vision"`
	ThinkingLevels             *[]string        `json:"thinking_levels"`
	DefaultThinkingLevel       *string          `json:"default_thinking_level"`
	Pricing                    *json.RawMessage `json:"pricing"`
	LongContextThresholdTokens *int             `json:"long_context_threshold_tokens"`
}

// applyAIModelScalarFields validates and applies the non-pricing fields of
// an updateAIModel request. On invalid input it writes the HTTP error and
// returns false. Extracted for cognitive complexity (S-126 / S3776).
func (s *Server) applyAIModelScalarFields(w http.ResponseWriter, r *http.Request, model *domain.AIModel, req updateAIModelRequest) bool {
	if req.ProviderID != nil {
		providerID := strings.TrimSpace(*req.ProviderID)
		if !validateRequired(w, "provider_id", providerID) {
			return false
		}
		if _, ok := s.ensureAIModelProviderExists(w, r, providerID); !ok {
			return false
		}
		model.ProviderID = providerID
	}
	if !applyOptionalTrimmedString(w, "model_name", req.ModelName, &model.ModelName) {
		return false
	}
	if !applyOptionalTrimmedString(w, "display_name", req.DisplayName, &model.DisplayName) {
		return false
	}
	if req.ContextWindow != nil {
		if msg, ok := validateContextWindow(*req.ContextWindow); !ok {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return false
		}
		model.ContextWindow = *req.ContextWindow
	}
	if req.SupportsTools != nil {
		model.SupportsTools = *req.SupportsTools
	}
	if req.SupportsVision != nil {
		model.SupportsVision = *req.SupportsVision
	}
	return applyAIModelThinkingFields(w, req, model)
}

// applyAIModelThinkingFields validates and applies the thinking_levels /
// default_thinking_level pair (0082). Extracted for cognitive
// complexity (S3776); the default must be a member of the levels list,
// so both are applied together here.
func applyAIModelThinkingFields(w http.ResponseWriter, req updateAIModelRequest, model *domain.AIModel) bool {
	if req.ThinkingLevels != nil {
		levels, tlMsg := normalizeThinkingLevels(*req.ThinkingLevels)
		if tlMsg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", tlMsg)
			return false
		}
		model.ThinkingLevels = levels
	}
	if req.DefaultThinkingLevel != nil {
		def, dtlMsg := normalizeDefaultThinkingLevel(*req.DefaultThinkingLevel, model.ThinkingLevels)
		if dtlMsg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", dtlMsg)
			return false
		}
		model.DefaultThinkingLevel = def
	}
	return true
}

// applyOptionalTrimmedString applies *src (trimmed) to dst when src is
// set, requiring it to be non-empty. On invalid input it writes the
// HTTP error and returns false.
func applyOptionalTrimmedString(w http.ResponseWriter, field string, src *string, dst *string) bool {
	if src == nil {
		return true
	}
	v := strings.TrimSpace(*src)
	if !validateRequired(w, field, v) {
		return false
	}
	*dst = v
	return true
}

// applyAIModelPricingFields validates and applies the pricing-related
// fields of an updateAIModel request. On invalid input it writes the
// HTTP error and returns false. Extracted for cognitive complexity
// (S-126 / S3776).
func applyAIModelPricingFields(w http.ResponseWriter, model *domain.AIModel, req updateAIModelRequest) bool {
	if req.Pricing != nil {
		if msg, ok := validateAIModelPricing(*req.Pricing); !ok {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return false
		}
		model.Pricing = *req.Pricing
	}
	if req.LongContextThresholdTokens != nil {
		if msg, ok := validateLongContextThreshold(req.LongContextThresholdTokens); !ok {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return false
		}
		model.LongContextThresholdTokens = *req.LongContextThresholdTokens
	}
	return true
}

// convergeGatewayForAIModelUpdate converges the gateway deployment when
// the model's routing identity changed. It returns touched=true only
// when the gateway was updated, and ok=false when the request must stop
// (the HTTP error has already been written).
func (s *Server) convergeGatewayForAIModelUpdate(w http.ResponseWriter, r *http.Request, model *domain.AIModel, old domain.AIModel) (touched, ok bool) {
	identityChanged := model.ProviderID != old.ProviderID || model.ModelName != old.ModelName
	if !identityChanged {
		return false, true
	}
	// A deprecated model has no deployment to converge (S-437 removes it
	// with the deprecation), and must not get one back.
	if model.Status != domain.ResourceActive {
		return false, true
	}
	if !s.gatewayModelsEnabled() {
		log.Printf("aimodel: LLM gateway not configured — skipping gateway update for %q (dev mode; gateway deployment NOT converged)", model.ModelName)
		return false, true
	}
	provider, ok := s.ensureAIModelProviderExists(w, r, model.ProviderID)
	if !ok {
		return false, false
	}
	depID, fp, err := s.updateGatewayModelDeployment(r.Context(), &old, provider, model.ModelName, model.SupportsVision)
	if err != nil {
		writeGatewayProvisionFailure(w, "updated", err)
		return false, false
	}
	// Persist the deployment id and fingerprint now in the gateway
	// (S-303, S-437).
	model.GatewayKeyFingerprint = fp
	model.GatewayDeploymentID = depID
	return true, true
}

func (s *Server) updateAIModel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	model, err := s.store.GetAIModel(r.Context(), chi.URLParam(r, "modelID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	var req updateAIModelRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	old := *model
	if !s.applyAIModelScalarFields(w, r, model, req) {
		return
	}
	if !applyAIModelPricingFields(w, model, req) {
		return
	}
	if !s.checkAIModelDuplicate(w, r.Context(), model.ProviderID, model.ModelName, model.ID) {
		return
	}
	// S-GWREG fail-loud: when the routing identity changed (provider or
	// model_name), converge the gateway deployment BEFORE persisting.
	// A gateway failure → 502 and the registry keeps the old, working
	// configuration.
	gatewayTouched, ok := s.convergeGatewayForAIModelUpdate(w, r, model, old)
	if !ok {
		return
	}
	updated, err := s.store.UpdateAIModel(s.pendingUserAuditCtx(r, "aimodel.update", "ai_model", model.ID, "", nil), model)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if gatewayTouched {
		s.reloadGateway(r.Context())
	}
	if updated.ModelName != old.ModelName {
		writeJSON(w, http.StatusOK, aiModelUpdateResponse{AIModel: updated, KeyConvergence: s.convergeKeysAfterModelRename(r, updated, old.ModelName)})
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// deprecateAIModel deprecates the model and then runs the WP4 cascade:
// every agent bound to it (primary or fallback, any owner) has the slot
// cleared and its virtual key converged. Deprecation does NOT hard-block
// on in-use references — it is the intended "stop using this" action —
// but it reports how many agents/users were affected and any key
// convergence failures. Response is 200 with the cascade report.
func (s *Server) deprecateAIModel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	modelID := chi.URLParam(r, "modelID")
	model, err := s.store.GetAIModel(r.Context(), modelID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	target := s.gatewayDeploymentForRemoval(r.Context(), model)
	if err := s.store.DeprecateAIModel(s.pendingUserAuditCtx(r, "aimodel.deprecate", "ai_model", modelID, "", nil), modelID); err != nil {
		writeStorageError(w, err)
		return
	}
	report := s.deprecateAIModelCascade(r, model)
	// S-437: after the keys no longer allow it, the model's own gateway
	// deployment goes too.
	report.GatewayDeployment = s.removeModelGatewayDeployment(r, model, target, true)
	s.finishCascade(w, r, report, false)
}

// aiModelUsage enumerates every live reference to an AI Model: user grants
// (agent fields empty) and agent bindings in the primary or fallback slot
// (with the squad owner identified where resolvable).
func (s *Server) aiModelUsage(ctx context.Context, modelID string) ([]aiModelUsageEntry, error) {
	usage := make([]aiModelUsageEntry, 0)
	grants, err := s.store.ListUsersGrantedModel(ctx, modelID)
	if err != nil {
		return nil, err
	}
	for _, grant := range grants {
		user, err := s.store.GetUser(ctx, grant.GranteeUserID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		usage = append(usage, aiModelUsageEntry{UserID: user.ID, UserEmail: user.Email})
	}
	agents, err := s.store.ListAllAgents(ctx)
	if err != nil {
		return nil, err
	}
	for _, agent := range agents {
		if agent.AIModelID != modelID && agent.FallbackAIModelID != modelID {
			continue
		}
		entry := aiModelUsageEntry{AgentID: agent.ID, AgentName: agent.Name, SquadID: agent.SquadID, Slot: agentBoundSlot(agent, modelID)}
		// Owner identification is best-effort: the agent binding is the
		// load-bearing signal even if the owner lookup fails.
		if ownerID, ownerEmail, ok := s.squadOwnerOf(ctx, agent.SquadID); ok {
			entry.UserID = ownerID
			entry.UserEmail = ownerEmail
		}
		usage = append(usage, entry)
	}
	return usage, nil
}

// squadOwnerOf resolves the owner user of a squad for usage reporting.
// Extracted from aiModelUsage for cognitive complexity (S-126 / S3776).
func (s *Server) squadOwnerOf(ctx context.Context, squadID string) (userID, email string, ok bool) {
	squad, err := s.store.GetSquad(ctx, squadID)
	if err != nil {
		return "", "", false
	}
	owner, err := s.store.GetUser(ctx, squad.OwnerID)
	if err != nil {
		return "", "", false
	}
	return owner.ID, owner.Email, true
}

// deleteAIModel hard-deletes a model with the S-103 in-use warning shape.
// force=true unbinds every agent referencing the model (the store
// RESTRICTs deletion while bindings exist) and cascades the user grants.
func (s *Server) deleteAIModel(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	modelID := chi.URLParam(r, "modelID")
	model, err := s.store.GetAIModel(r.Context(), modelID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	force := r.URL.Query().Get("force") == "true"
	usage, err := s.aiModelUsage(r.Context(), modelID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !force && len(usage) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "in_use",
			"message": fmt.Sprintf("AI model is granted to users and/or bound by %d referencing(s); retry with force to delete it, revoke the grants and unbind those agents", len(usage)),
			"usage":   usage,
		})
		return
	}
	if force && !s.convergeForAIModelDelete(w, r, modelID, model) {
		return
	}
	target := s.gatewayDeploymentForRemoval(r.Context(), model)
	if err := s.store.DeleteAIModel(s.pendingUserAuditCtx(r, "aimodel.delete", "ai_model", modelID, "", nil), modelID); err != nil {
		writeStorageError(w, err)
		return
	}
	// S-437: the model's own gateway deployment goes with it (audited;
	// a kept one shows in the next model reconcile).
	s.removeModelGatewayDeployment(r, model, target, false)
	w.WriteHeader(http.StatusNoContent)
}

// convergeForAIModelDelete runs the WP4 pre-delete convergence: every
// affected virtual key must converge before the model disappears, or a
// live key could keep calling a deleted model. If any convergence fails
// the delete is NOT performed (502, retryable) so a half-applied state
// is never reported as success. Returns true when the delete may proceed;
// on failure it writes the HTTP response and returns false. Extracted
// from deleteAIModel for cognitive complexity (S-126 / S3776).
func (s *Server) convergeForAIModelDelete(w http.ResponseWriter, r *http.Request, modelID string, model *domain.AIModel) bool {
	affected, err := s.modelBoundAgents(r.Context(), modelID, "")
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	userSet := map[string]bool{}
	for _, agent := range affected {
		if squad, err := s.store.GetSquad(r.Context(), agent.SquadID); err == nil && squad.OwnerID != "" {
			userSet[squad.OwnerID] = true
		}
	}
	report := &cascadeReport{
		ModelID:        modelID,
		Operation:      "delete",
		AffectedAgents: len(affected),
		AffectedUsers:  make([]string, 0, len(userSet)),
	}
	for uid := range userSet {
		report.AffectedUsers = append(report.AffectedUsers, uid)
	}
	if len(affected) > 0 {
		actions, failures := s.convergeAfterModelRemoval(r, modelID, model.ModelName, "deleted", affected)
		report.KeyActions = actions
		report.Failures = failures
		s.notifyCascadeOwners(r.Context(), model.ModelName, "deleted", affected)
	}
	if report.hasFailures() {
		s.finishCascade(w, r, report, true)
		return false
	}
	return true
}

// grantedAIModels resolves a user's grants to model records.
func (s *Server) grantedAIModels(ctx context.Context, userID string) ([]*domain.AIModel, error) {
	grants, err := s.store.ListUserModelGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]*domain.AIModel, 0, len(grants))
	for _, grant := range grants {
		model, err := s.store.GetAIModel(ctx, grant.AIModelID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, model)
	}
	return out, nil
}

// listUsers handles GET /api/v1/users — the platform_admin directory
// read for the Settings → Access tab (WP6). Returns a lean projection
// (id, email, name, role, created_at) rather than the full domain.User:
// the grant editor never needs OIDC issuer/subject, so they stay behind
// the store boundary.
func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, map[string]any{
			"id":         u.ID,
			"email":      u.Email,
			"name":       u.Name,
			"role":       u.Role,
			"created_at": u.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listUserModels(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	userID := chi.URLParam(r, "userID")
	if _, err := s.store.GetUser(r.Context(), userID); err != nil {
		writeStorageError(w, err)
		return
	}
	models, err := s.grantedAIModels(r.Context(), userID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, models)
}

// setUserModels sets the user's grant set idempotently: the request is
// the desired state; adds and removes are diffed and applied; re-granting
// an existing grant is a no-op. Returns the resulting granted set.
func (s *Server) setUserModels(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	userID := chi.URLParam(r, "userID")
	user, err := s.store.GetUser(r.Context(), userID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	var req struct {
		ModelIDs []string `json:"model_ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	desired, desiredIDs, ok := s.validateDesiredModelIDs(w, r, req.ModelIDs)
	if !ok {
		return
	}
	current, err := s.store.ListUserModelGrants(r.Context(), userID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	currentSet := make(map[string]bool, len(current))
	for _, grant := range current {
		currentSet[grant.AIModelID] = true
	}

	// WP4 (D9): removals from the desired set are revokes and must not
	// strand live keys. If any user-owned agent still binds a model that
	// is about to be removed, require ?force=true; with force the full
	// cascade (clear slots → converge keys) runs for each removal.
	force := r.URL.Query().Get("force") == "true"
	removals, boundTotal, err := s.pendingGrantRemovals(r, userID, current, desired)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if s.writeGrantRemovalConflict(w, user, removals, boundTotal, force) {
		return
	}

	u := currentUser(r.Context())
	metadata, _ := json.Marshal(map[string]any{"user_id": userID, "model_ids": desiredIDs})
	if err := s.recordUserAuditRequired(r, "aimodel.grants.set", "user_model_grant", userID, "", metadata); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to audit model grant update")
		return
	}
	if !s.grantMissingModels(w, r, userID, desiredIDs, currentSet, u.ID) {
		return
	}
	cascadeFailures, ok := s.revokeGrantsAndConverge(w, r, userID, user, removals)
	if !ok {
		return
	}
	if len(cascadeFailures) > 0 {
		// Grants were applied — that part is done — but some virtual keys
		// did not converge. Report truthfully instead of a clean 200.
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":    "convergence_failed",
			"message":  fmt.Sprintf("grants updated but %d virtual key(s) failed to converge; the gateway reconcile endpoint repairs them", len(cascadeFailures)),
			"failures": cascadeFailures,
		})
		return
	}
	models, err := s.grantedAIModels(r.Context(), userID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, models)
}

func (s *Server) writeGrantRemovalConflict(w http.ResponseWriter, user *domain.User, removals []pendingGrantRemoval, boundTotal int, force bool) bool {
	if boundTotal == 0 || force {
		return false
	}
	usage := make([]aiModelUsageEntry, 0, boundTotal)
	for _, rem := range removals {
		usage = append(usage, cascadeUsage(user.ID, user.Email, rem.agents, rem.modelID)...)
	}
	writeInUseConflict(w,
		fmt.Sprintf("removing grants would orphan %d bound agent(s); retry with force=true to revoke the grants, clear the bindings and converge the virtual keys", boundTotal),
		usage)
	return true
}

// pendingGrantRemoval is a grant that is about to be revoked together
// with the user-owned agents still bound to that model.
type pendingGrantRemoval struct {
	modelID string
	agents  []*domain.Agent
}

// validateDesiredModelIDs trims, dedupes and existence-checks the
// requested grant set. On invalid input it writes the HTTP error and
// returns ok=false. Extracted from setUserModels for cognitive
// complexity (S-126 / S3776).
func (s *Server) validateDesiredModelIDs(w http.ResponseWriter, r *http.Request, rawIDs []string) (map[string]bool, []string, bool) {
	desired := make(map[string]bool, len(rawIDs))
	desiredIDs := make([]string, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "model_ids entries must not be empty")
			return nil, nil, false
		}
		if desired[id] {
			continue
		}
		if _, err := s.store.GetAIModel(r.Context(), id); err != nil {
			writeStorageError(w, err)
			return nil, nil, false
		}
		desired[id] = true
		desiredIDs = append(desiredIDs, id)
	}
	return desired, desiredIDs, true
}

// pendingGrantRemovals diffs current grants against the desired set and
// resolves the agents still bound to each removal. Extracted from
// setUserModels for cognitive complexity (S-126 / S3776).
func (s *Server) pendingGrantRemovals(r *http.Request, userID string, current []*domain.UserModelGrant, desired map[string]bool) ([]pendingGrantRemoval, int, error) {
	removals := make([]pendingGrantRemoval, 0)
	boundTotal := 0
	for _, grant := range current {
		if desired[grant.AIModelID] {
			continue
		}
		bound, err := s.modelBoundAgents(r.Context(), grant.AIModelID, userID)
		if err != nil {
			return nil, 0, err
		}
		if len(bound) > 0 {
			boundTotal += len(bound)
		}
		removals = append(removals, pendingGrantRemoval{modelID: grant.AIModelID, agents: bound})
	}
	return removals, boundTotal, nil
}

// grantMissingModels applies the additions (grants present in the desired
// set but not currently granted). Idempotent: an existing-grant conflict
// is a no-op. Extracted from setUserModels (S-126 / S3776).
func (s *Server) grantMissingModels(w http.ResponseWriter, r *http.Request, userID string, desiredIDs []string, currentSet map[string]bool, grantedBy string) bool {
	for _, id := range desiredIDs {
		if currentSet[id] {
			continue
		}
		if _, err := s.store.GrantModelToUser(r.Context(), &domain.UserModelGrant{
			GranteeUserID: userID,
			AIModelID:     id,
			GrantedBy:     grantedBy,
		}); err != nil && !errors.Is(err, storage.ErrConflict) {
			writeStorageError(w, err)
			return false
		}
	}
	return true
}

// revokeGrantsAndConverge revokes each pending removal and converges the
// affected virtual keys (WP4 D9). Returns the accumulated convergence
// failures; on a store error it writes the HTTP error and returns
// ok=false. Extracted from setUserModels (S-126 / S3776).
func (s *Server) revokeGrantsAndConverge(w http.ResponseWriter, r *http.Request, userID string, user *domain.User, removals []pendingGrantRemoval) ([]cascadeFailure, bool) {
	var cascadeFailures []cascadeFailure
	for _, rem := range removals {
		meta, _ := json.Marshal(map[string]any{"user_id": userID, "model_id": rem.modelID, "forced": true})
		if err := s.store.RevokeModelFromUser(s.pendingUserAuditCtx(r, "aimodel.grant.revoke", "user_model_grant", rem.modelID, "", meta), userID, rem.modelID); err != nil && !errors.Is(err, storage.ErrNotFound) {
			writeStorageError(w, err)
			return nil, false
		}
		model, err := s.store.GetAIModel(r.Context(), rem.modelID)
		modelName := rem.modelID
		if err == nil {
			modelName = model.ModelName
		}
		_, failures := s.convergeAfterModelRemoval(r, rem.modelID, modelName, "revoked", rem.agents)
		cascadeFailures = append(cascadeFailures, failures...)
		s.notifyCascadeOwners(r.Context(), modelName, "revoked from user "+user.Email, rem.agents)
	}
	return cascadeFailures, true
}

// listMyModels is the self-service read for the agent UI: only models
// granted to the CALLING user AND still active. Deprecated models must
// never appear (ADR-0010: deprecation stops new bindings).
func (s *Server) listMyModels(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	grants, err := s.store.ListUserModelGrants(r.Context(), u.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	out := make([]*domain.AIModel, 0, len(grants))
	for _, grant := range grants {
		model, err := s.store.GetAIModel(r.Context(), grant.AIModelID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			writeStorageError(w, err)
			return
		}
		if model.Status != domain.ResourceActive {
			continue
		}
		out = append(out, model)
	}
	writeJSON(w, http.StatusOK, out)
}
