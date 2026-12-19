// Package httpapi exposes the skquad control-plane REST API.
package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skquad-ai/skquad/control-plane/internal/auth"
	"github.com/skquad-ai/skquad/control-plane/internal/breakglass"
	"github.com/skquad-ai/skquad/control-plane/internal/config"
	"github.com/skquad-ai/skquad/control-plane/internal/domain"
	"github.com/skquad-ai/skquad/control-plane/internal/egresspolicy"
	"github.com/skquad-ai/skquad/control-plane/internal/embeddings"
	"github.com/skquad-ai/skquad/control-plane/internal/grantlint"
	"github.com/skquad-ai/skquad/control-plane/internal/kube"
	"github.com/skquad-ai/skquad/control-plane/internal/metrics"
	"github.com/skquad-ai/skquad/control-plane/internal/promptcompo"
	"github.com/skquad-ai/skquad/control-plane/internal/search"
	"github.com/skquad-ai/skquad/control-plane/internal/storage"
	"github.com/skquad-ai/skquad/shared/mcppolicy"
)

const (
	maxAgentMemoryContentChars = 4000
	defaultTaskExecutionLease  = 2 * time.Minute

	// Route path templates reused across chi route registrations (S-126:
	// S1192 duplicated literal). Kept as constants so the three HTTP verbs
	// for each resource share a single source of truth.
	routeAIProvider       = "/registry/ai-providers/{providerID}"
	routeAIModel          = "/ai-models/{modelID}"
	routeRegistryResource = "/registry/{registryType}/{resourceID}"

	// BYO credential custody messages/codes (S-1192).
	agentCredentialRoute            = "/registry/{registryType}/{resourceID}/agent-credentials/{agentID}"
	invalidAuthPayloadCode          = "invalid_auth_payload"
	authPayloadFailedValidationMsg  = "auth payload failed validation"
	secretStoreUnavailableCode      = "secret_store_unavailable"
	byoRequiresKubeSecretStorageMsg = "BYO credentials require Kubernetes secret storage"

	// errWrapFormat wraps a sentinel error with a contextual field name.
	errWrapFormat               = "%w: %s"
	auditAccessDenied           = "access.denied"
	msgNotSquadOwner            = "you do not own this squad"
	msgTaskNotAssigned          = "task is not assigned to this agent"
	msgTypeInvalid              = "type is invalid"
	msgUpdateAgentState         = "failed to update agent state"
	msgUpdateAssignedAgentState = "failed to update assigned agent state"
	msgUpdateTargetAgentState   = "failed to update target agent state"
	routeAgent                  = "/agents/{agentID}"
	routeSquad                  = "/squads/{squadID}"
	routeTask                   = "/tasks/{taskID}"
)

// Binding errors (ADR-0010 D4/D5, WP3). These replace the old
// errNoGatewayModels / "no_llm_models_granted" S-104 error, which blamed
// a missing provider grant for what is really a missing or invalid model
// binding. writeBindingError maps them to HTTP semantics.
type bindingError struct {
	code    string
	message string
}

func (e *bindingError) Error() string { return e.message }

var (
	errModelNotBound   = &bindingError{"model_not_bound", "agent has no primary AI model bound"}
	errModelNotFound   = &bindingError{"model_not_found", "bound AI model does not exist"}
	errModelNotGranted = &bindingError{"model_not_granted", "bound AI model is not granted to the agent's owner"}
	errModelDeprecated = &bindingError{"model_deprecated", "bound AI model is deprecated"}
)

// writeBindingError maps a binding error to its HTTP response and returns
// true when err was a binding error. Provisioning failures that are not
// binding errors fall through to the caller's gateway-unavailable mapping.
func writeBindingError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, errModelNotBound):
		writeError(w, http.StatusConflict, "model_not_bound", err.Error())
	case errors.Is(err, errModelNotFound):
		writeError(w, http.StatusBadRequest, "model_not_found", err.Error())
	case errors.Is(err, errModelNotGranted):
		writeError(w, http.StatusForbidden, "model_not_granted", err.Error())
	case errors.Is(err, errModelDeprecated):
		writeError(w, http.StatusConflict, "model_deprecated", err.Error())
	default:
		return false
	}
	return true
}

// Store is the persistence surface required by the current API slice.
type Store interface {
	storage.UserStore
	storage.SquadStore
	storage.AgentStore
	storage.BoardStore
	storage.GrantStore
	storage.RegistryStore
	storage.AIModelStore
	storage.PermissionStore
	storage.BuiltinGrantStore
	storage.ExecSettingsStore
	storage.MeteringStore
	storage.WakeLatencyStore
	storage.KubernetesOutboxStore
	storage.AuditStore
	storage.TaskStore
	storage.AgentMemoryStore
	storage.MessageStore
	storage.InboxStore
	storage.NotificationStore
	storage.GrantRequestStore
	storage.ConfirmationStore
	storage.WorkNotificationStore
	storage.PromptTierStore
	storage.PromptTemplateStore
	storage.BuiltinToolStore
	storage.ScheduledJobStore
	storage.MemoryCompactionStore
	storage.WaitStore
	storage.PlatformSettingsStore
	storage.BudgetStore
	storage.BudgetEnforcementStore
	storage.AgentMirrorQueue
	storage.UploadStore
	storage.DriftStore
	storage.ToolEventStore
	storage.PlatformHealthStore
	storage.ChatStreamStore
}

// Server owns HTTP routing and request-scoped dependencies.
type Server struct {
	cfg        *config.Config
	store      Store
	oidcAuth   OIDCAuthenticator
	crWriter   CRWriter
	llmGateway LLMGatewayProvisioner
	// breakGlass is the OIDC-independent admin path. nil or disabled means the
	// endpoints return 404 and no break-glass bearer is ever accepted.
	breakGlass *breakglass.Auth
	// platformPrompt is the operator platform-tier prompt override loaded
	// once at startup from SKQUAD_PLATFORM_PROMPT_FILE ("" => embedded
	// default). WP2's composePromptForAgent passes it as the composer's
	// platformOverride argument (see platform_prompt.go).
	platformPrompt string
	// searchProviders backs the BT-2 web_search proxy (ADR-0012 §3).
	// Built at startup from control-plane secrets; keyed by provider name
	// (duckduckgo is always present — keyless). A provider whose API key
	// is unset is absent, which the proxy maps to 502.
	searchProviders map[string]search.Provider
	// providerKeys is the S-155 Secret backend for pasted provider API
	// keys. Built at startup when K8s connection config is present;
	// nil elsewhere (dev without a cluster). Creating/updating a provider
	// with a key while nil returns 503 rather than storing plaintext.
	providerKeys ProviderKeyStore
	// resourceSecrets is the TG-4 Secret backend for BYO REST resource
	// credentials (same custody pattern as S-155 provider keys). Built
	// at startup when K8s connection config is present; nil elsewhere
	// (dev without a cluster) — BYO registration then answers 503
	// rather than storing plaintext secrets.
	resourceSecrets ResourceSecretStore
	// podRestarter is the S-162 restart path: deletes agent pods by
	// label through the K8s API. Built at startup when K8s connection
	// config is present; nil elsewhere (dev). Restart while nil → 503.
	podRestarter PodRestarter
	// providerProbes caches the dashboard's provider liveness probes
	// (S-427).
	providerProbes *providerProbeCache
	// serviceStatuses caches the dashboard's platform service status
	// (S-431); nil without a cluster or configured services.
	serviceStatuses *serviceStatusCache
	// userSeen throttles users.last_seen_at writes (S-431): user id to
	// the time this replica last wrote it.
	userSeen sync.Map
	// agentStates reads the Agent CRs for Agent.runtime (S-473) and, in
	// per-agent browser mode, Agent.browser (S-375); nil without cluster
	// access, and both fields are omitted.
	agentStates AgentCRStates
	// showBrowser is true when Agent.browser is reported (per-agent mode,
	// or an explicit test reader).
	showBrowser bool
	// workspaceExec (S-332) runs file-management commands inside a
	// running agent pod via the K8s exec subresource. Nil when K8s
	// config is absent; workspace handlers answer 503 then.
	workspaceExec AgentWorkspaceExec
	// workspaceLease (WS-LEASE) stamps the browse lease on the Agent CR
	// so the operator wakes/keeps the pod while a human browses. Rides
	// the same K8s client as workspaceExec; nil in dev.
	workspaceLease WorkspaceLeaseToucher
	wsLeaseMu      sync.Mutex
	wsLeaseLast    map[string]time.Time
	// chatStreams counts open chat event streams (ADR-0031 D1 limits).
	chatStreams *chatStreamLimiter
	// chatHub follows live chat turns and feeds the open streams;
	// chatPublish rate-limits agent publishes and caches turn liveness
	// (ADR-0031 D3).
	chatHub     *chatStreamHub
	chatPublish *chatPublishGuard
	// gwModels is the S-GWREG gateway model-deployment registry (the
	// model_list half of the LiteLLM admin API). Built from the same
	// LiteLLMAdminURL/master-key config as llmGateway; nil when the
	// gateway is unconfigured (dev) — AI-model CRUD then skips gateway
	// provisioning with a warning instead of failing.
	gwModels GatewayModelRegistry
	// gwReloader rollout-restarts the gateway Deployment after model
	// deployment changes (litellm router only picks up DB-persisted
	// models on pod restart — docs/llm-gateway.md). Built from K8s
	// config; nil in dev → reload skipped with a warning.
	gwReloader GatewayReloader
	// embeddings (S-212) generates memory embeddings through the
	// LiteLLM gateway's /v1/embeddings endpoint. Built at startup only
	// when SKQUAD_MEMORY_EMBEDDINGS_ENABLED=true and a model + gateway
	// are configured; nil otherwise — write paths then store rows
	// without vectors and the search endpoint answers 503.
	embeddings EmbeddingsClient
	// embedderConfig (S-212, ADR-0013 §5) writes the admin's embedder
	// runtime override into the ConfigMap the operator reconciles.
	// Built at startup when K8s connection config is present; nil in
	// dev — PUT embedder_runtime then answers 503 instead of silently
	// storing a setting nothing acts on.
	embedderConfig EmbedderConfigWriter
	// agentResourcesConfig (S-287) writes the admin's agent pod
	// resource choices into the ConfigMap the operator reconciles.
	// Built at startup when K8s connection config is present; nil in
	// dev — PUT agent_resources then answers 503 instead of silently
	// storing a setting nothing acts on.
	agentResourcesConfig AgentResourcesConfigWriter
	// mcpEnumerate (TG-5 slice B2a) is the CP→gateway trusted-internal
	// client used to enumerate MCP tool sets at registration/rotation
	// (POST /internal/mcp/enumerate). Built from SKQUAD_TOOL_GATEWAY_URL
	// + SKQUAD_GATEWAY_INTERNAL_TOKEN; nil when either is absent — MCP
	// registration then answers 503 rather than creating unverified
	// resources.
	mcpEnumerate MCPEnumerateClient
	// grantLinter (TG-8 slice B) is the grant-change linter injected per
	// the §A pinned signature. nil ⇒ no findings (auto-approval stays
	// enabled); production wires the real grantlint.LintChange via
	// NewWithGrantLinter at merge time without touching call sites.
	grantLinter GrantLinter
	// confirmationNow (TG-8 slice C) is the injectable clock for
	// confirmation TTL / standing-grant expiry. nil ⇒ time.Now().UTC();
	// tests drive it to age approvals past the 15-minute TTL.
	confirmationNow func() time.Time
	// workloadAuth (S-359 release N) authenticates projected
	// ServiceAccount tokens on the internal listener via TokenReview.
	// nil ⇒ unconfigured: every workload-guarded route answers 503.
	workloadAuth *workloadAuthenticator
	// tokenAuth authenticates console sign-in in token auth mode.
	tokenAuth *workloadAuthenticator
	// workloadRoles is the exact ServiceAccount username → role map
	// (cfg.InternalWorkloadRoles). Unknown username ⇒ 403.
	workloadRoles map[string]string
}

// EmbedderConfigWriter persists the admin's embedder runtime choice to
// the operator-consumed override ConfigMap (ADR-0013 §5).
type EmbedderConfigWriter interface {
	SetEmbedderRuntime(ctx context.Context, runtime string) error
}

// AgentResourcesConfigWriter persists the admin's agent pod resource
// choices to the operator-consumed override ConfigMap (S-287).
type AgentResourcesConfigWriter interface {
	SetAgentResources(ctx context.Context, res domain.AgentResourceSettings) error
}

// EmbeddingsClient generates text embeddings via the gateway (S-212).
// Production implementation is *embeddings.Client; tests inject fakes
// (or point the config at an httptest fake gateway).
type EmbeddingsClient interface {
	Embed(ctx context.Context, text string) ([]float64, error)
}

// OIDCAuthenticator authenticates OIDC Authorization headers.
type OIDCAuthenticator interface {
	Authenticate(ctx context.Context, authorization string) (*auth.Profile, error)
}

// CRWriter mirrors persisted squad/agent state into Kubernetes custom
// resources for the operator.
type CRWriter interface {
	UpsertSquad(ctx context.Context, squad *domain.Squad) error
	DeleteSquad(ctx context.Context, squad *domain.Squad) error
	UpsertAgent(ctx context.Context, agent *domain.Agent, identity *domain.AgentIdentity) error
	DeleteAgent(ctx context.Context, agent *domain.Agent) error
	WriteAgentCredential(ctx context.Context, credentialRef string, agentID string, token string) error
	DeleteAgentCredential(ctx context.Context, credentialRef string) error
}

// LLMGatewayProvisioner issues and maintains agent-scoped LiteLLM virtual keys.
type LLMGatewayProvisioner interface {
	// ProvisionAgentKey creates a new virtual key and returns the key
	// (handed to the agent) plus its token (kept for later update/revoke).
	ProvisionAgentKey(ctx context.Context, req GatewayKeyRequest) (key string, token string, err error)
	// UpdateAgentKey rewrites the model allow-list and fallback/router
	// configuration of an existing key.
	UpdateAgentKey(ctx context.Context, token string, req GatewayKeyRequest) error
	// RevokeAgentKey deletes a key so further model calls fail.
	RevokeAgentKey(ctx context.Context, token string) error
	// FindKeyByAlias returns the token of an existing key with the given
	// alias (found=false when absent). Used to adopt a gateway key whose
	// token the identity row lost (S-129).
	FindKeyByAlias(ctx context.Context, alias string) (token string, found bool, err error)
}

// GatewayKeyRequest describes the access a new runtime virtual key should have.
type GatewayKeyRequest struct {
	AgentID string
	SquadID string
	Models  []string
	// PrimaryModel is the LiteLLM model name of the agent's bound primary.
	// It keys the gateway's fallback mapping.
	PrimaryModel string
	// FallbackModel is the LiteLLM model name of the agent's bound
	// fallback. The gateway router performs the failover (ADR-0010 D6);
	// the runtime never sees this and never implements fallback itself.
	FallbackModel string
}

// New returns an HTTP handler for the control-plane API.
func New(cfg *config.Config, store Store) http.Handler {
	return NewWithOIDCAuthenticator(cfg, store, nil)
}

// NewWithCRWriter returns an HTTP handler that mirrors squad/agent mutations
// to Kubernetes CRs.
func NewWithCRWriter(cfg *config.Config, store Store, crWriter CRWriter) http.Handler {
	return newServer(cfg, store, serverDeps{crWriter: crWriter})
}

// NewWithDependencies returns an HTTP handler with explicit optional
// integrations for tests and production startup.
func NewWithDependencies(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, crWriter CRWriter, providerKeys ProviderKeyStore) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, crWriter: crWriter, providerKeys: providerKeys})
}

// NewWithPodRestarter wires an explicit PodRestarter (S-162 tests).
func NewWithPodRestarter(cfg *config.Config, store Store, restarter PodRestarter) http.Handler {
	return newServer(cfg, store, serverDeps{restarter: restarter})
}

// NewWithWorkspaceExec wires an explicit workspace exec client (S-332 tests).
func NewWithWorkspaceExec(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, exec AgentWorkspaceExec) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, workspaceExec: exec})
}

// NewWithOIDCAuthenticator returns an HTTP handler using oidcAuth when
// SKQUAD_AUTH_MODE=oidc.
func NewWithOIDCAuthenticator(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth})
}

// NewWithGrantLinting returns an HTTP handler with the production
// grant-change linter (TG-8 slice A) wired into the grant-request
// workflow on top of the standard dependency set.
func NewWithGrantLinting(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, crWriter CRWriter, providerKeys ProviderKeyStore) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, crWriter: crWriter, providerKeys: providerKeys, grantLinter: grantlint.LintChange})
}

// NewWithGrantLinter returns an HTTP handler whose grant-request workflow
// runs the given linter (TG-8 slice B). Production wires
// grantlint.LintChange here once the package lands; tests inject stubs.
func NewWithGrantLinter(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, linter GrantLinter) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, grantLinter: linter})
}

// NewWithSearchProviders returns an HTTP handler whose web_search proxy
// uses the given providers (BT-2). A nil map builds the production set
// from config secrets (duckduckgo always; brave/perplexity only when
// their API keys are set). Tests inject stub providers here.
func NewWithSearchProviders(cfg *config.Config, store Store, providers map[string]search.Provider) http.Handler {
	return newServer(cfg, store, serverDeps{searchProviders: providers})
}

// NewWithProviderKeyStore returns an HTTP handler whose pasted provider
// API keys are stored through the given Secret store (S-155). Tests use
// this to inject a fake; production builds the store from config inside
// newServer.
func NewWithProviderKeyStore(cfg *config.Config, store Store, keys ProviderKeyStore) http.Handler {
	return newServer(cfg, store, serverDeps{providerKeys: keys})
}

// NewWithGatewayReload returns an HTTP handler using the given gateway
// rollout reloader (S-GWREG tests). The gateway model registry itself
// is built from cfg.LiteLLMAdminURL/master key (point those at an
// httptest fake gateway in tests); the reloader is injected here.
func NewWithGatewayReload(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, reloader GatewayReloader) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, gwReloader: reloader})
}

// NewWithEmbedderRuntimeWriter wires an explicit EmbedderConfigWriter
// (S-212, ADR-0013 §5 tests). Production builds the writer from
// in-cluster K8s config inside newServer.
func NewWithEmbedderRuntimeWriter(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, crWriter CRWriter, writer EmbedderConfigWriter) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, crWriter: crWriter, embedderConfig: writer})
}

// NewWithAgentResourcesWriter wires an explicit AgentResourcesConfigWriter
// (S-287 tests). Production builds the writer from in-cluster K8s
// config inside newServer.
func NewWithAgentResourcesWriter(cfg *config.Config, store Store, oidcAuth OIDCAuthenticator, crWriter CRWriter, writer AgentResourcesConfigWriter) http.Handler {
	return newServer(cfg, store, serverDeps{oidcAuth: oidcAuth, crWriter: crWriter, agentResources: writer})
}

// serverDeps bundles the optional integrations for newServer (S-189:
// params struct replaces the 10-arg signature). Zero values mean
// "not wired", exactly like the previous nil arguments.
type serverDeps struct {
	oidcAuth           OIDCAuthenticator
	crWriter           CRWriter
	searchProviders    map[string]search.Provider
	providerKeys       ProviderKeyStore
	resourceSecrets    ResourceSecretStore
	restarter          PodRestarter
	workspaceExec      AgentWorkspaceExec
	gwReloader         GatewayReloader
	injectedEmbeddings EmbeddingsClient
	embedderConfig     EmbedderConfigWriter
	agentResources     AgentResourcesConfigWriter
	mcpEnumerate       MCPEnumerateClient
	grantLinter        GrantLinter
	// agentStates (S-375/S-473 test seam) replaces the Agent CR reader
	// behind Agent.browser and Agent.runtime.
	agentStates AgentCRStates
	// platformServices (S-431 test seam) replaces the Deployment reader
	// behind GET /dashboard/health services.
	platformServices PlatformServiceStatuses
	// tokenReviewer (S-359 release N test seam) replaces the Kubernetes
	// TokenReview client behind the internal listener. Non-nil always
	// enables workload authentication with cfg.InternalAudience.
	tokenReviewer TokenReviewer
	// workloadNow is the workload-auth cache clock (nil ⇒ time.Now).
	workloadNow func() time.Time
}

// buildLLMGateway constructs the LiteLLM gateway provisioner and model
// registry from config (S-189 split out of newServer). Missing config
// leaves the noop provisioner in place. Misconfiguration with a partial
// setup panics — same as the pre-split inline code.
func buildLLMGateway(cfg *config.Config) (LLMGatewayProvisioner, GatewayModelRegistry) {
	llmGateway := LLMGatewayProvisioner(noopLLMGateway{})
	var gwModels GatewayModelRegistry
	if cfg == nil || cfg.LiteLLMAdminURL == "" || cfg.LiteLLMMasterKey == "" {
		return llmGateway, gwModels
	}
	gw, err := newLiteLLMGatewayClient(cfg.LiteLLMAdminURL, cfg.LiteLLMMasterKey)
	if err != nil {
		panic(fmt.Sprintf("litellm gateway client: %v", err))
	}
	// S-GWREG: same client, model-deployment surface (avoids a
	// second HTTP pool / duplicated master-key handling).
	return gw, gw
}

// resolveProviderKeys returns the explicit provider-key store when given,
// otherwise builds one from in-cluster K8s config (S-189 split).
func resolveProviderKeys(cfg *config.Config, explicit ProviderKeyStore) ProviderKeyStore {
	if explicit != nil || cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return explicit
	}
	keys, err := kube.NewSecretStore(cfg)
	if err != nil {
		log.Printf("provider key store unavailable (provider key paste disabled): %v", err)
		return nil
	}
	return keys
}

// resolveResourceSecrets returns the explicit resource-secret store
// when given, otherwise builds one from in-cluster K8s config (TG-4,
// same posture as resolveProviderKeys).
func resolveResourceSecrets(cfg *config.Config, explicit ResourceSecretStore) ResourceSecretStore {
	if explicit != nil || cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return explicit
	}
	store, err := kube.NewSecretStore(cfg)
	if err != nil {
		log.Printf("resource secret store unavailable (BYO REST credentials disabled): %v", err)
		return nil
	}
	return store
}

// resolvePodRestarter returns the explicit restarter when given, otherwise
// builds from in-cluster K8s config. Guard against the typed-nil trap:
// newPodRestarter returns a nil *kube.PodRestarter when config is absent,
// which must not be assigned to the non-nil PodRestarter interface.
func resolvePodRestarter(cfg *config.Config, explicit PodRestarter) PodRestarter {
	if explicit != nil {
		return explicit
	}
	built, err := newPodRestarter(cfg)
	if err != nil {
		log.Printf("pod restarter unavailable (restart agent disabled): %v", err)
		return nil
	}
	if built == nil {
		return nil
	}
	return built
}

// resolveGatewayReloader returns the explicit reloader when given,
// otherwise builds from in-cluster K8s config. Same typed-nil guard
// pattern as the pod restarter.
func resolveGatewayReloader(cfg *config.Config, explicit GatewayReloader) GatewayReloader {
	if explicit != nil {
		return explicit
	}
	built, err := newGatewayReloader(cfg)
	if err != nil {
		log.Printf("gateway reloader unavailable (model changes need a manual gateway restart): %v", err)
		return nil
	}
	if built == nil {
		return nil
	}
	return built
}

// resolveEmbedderConfig returns the explicit embedder runtime override
// writer when given, otherwise builds from in-cluster K8s config.
func resolveEmbedderConfig(cfg *config.Config, explicit EmbedderConfigWriter) EmbedderConfigWriter {
	if explicit != nil {
		return explicit
	}
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil
	}
	built, err := kube.NewEmbedderConfigStore(cfg)
	if err != nil {
		log.Printf("embedder runtime override writer unavailable (PUT embedder_runtime disabled): %v", err)
		return nil
	}
	if built == nil {
		return nil
	}
	return built
}

// resolveAgentResourcesConfig returns the explicit agent resources
// override writer when given, otherwise builds from in-cluster K8s
// config (S-287, same posture as resolveEmbedderConfig).
func resolveAgentResourcesConfig(cfg *config.Config, explicit AgentResourcesConfigWriter) AgentResourcesConfigWriter {
	if explicit != nil {
		return explicit
	}
	if cfg == nil || !cfg.K8sEnabled || cfg.K8sAPIBase == "" || cfg.K8sTokenFile == "" {
		return nil
	}
	built, err := kube.NewAgentResourcesConfigStore(cfg)
	if err != nil {
		log.Printf("agent resources override writer unavailable (PUT agent_resources disabled): %v", err)
		return nil
	}
	if built == nil {
		return nil
	}
	return built
}

// buildMemoryEmbeddings builds the memory-RAG embeddings client when the
// feature is enabled with a model and a reachable gateway config.
// Gateway base prefers the admin URL (same LiteLLM instance) and falls
// back to the agent-facing gateway URL; the master key authenticates the
// control plane as a platform caller.
func buildMemoryEmbeddings(cfg *config.Config) EmbeddingsClient {
	if cfg == nil || !cfg.MemoryEmbeddingsEnabled || cfg.MemoryEmbeddingModel == "" {
		return nil
	}
	gatewayBase := cfg.LiteLLMAdminURL
	if gatewayBase == "" {
		gatewayBase = cfg.LLMGatewayURL
	}
	if gatewayBase == "" || cfg.LiteLLMMasterKey == "" {
		return nil
	}
	embedder, err := embeddings.NewClient(gatewayBase, cfg.LiteLLMMasterKey, cfg.MemoryEmbeddingModel)
	if err != nil {
		log.Printf("memory embeddings client unavailable (memories stored without vectors): %v", err)
		return nil
	}
	return embedder
}

// buildBreakGlass builds the break-glass emergency admin path from config.
// Returns nil when disabled; panics when enabled-but-misconfigured so the
// failure surfaces at startup, not at 3am.
func buildBreakGlass(cfg *config.Config) *breakglass.Auth {
	if cfg == nil || !cfg.BreakGlassEnabled {
		return nil
	}
	bgCfg, err := cfg.BreakGlassConfig()
	if err != nil {
		panic(fmt.Sprintf("break-glass is enabled but misconfigured: %v", err))
	}
	bg, err := breakglass.New(*bgCfg)
	if err != nil {
		panic(fmt.Sprintf("break-glass is enabled but misconfigured: %v", err))
	}
	log.Printf("break-glass admin path ENABLED (username=%q, allowed_cidrs=%d, ttl=%s) - reachable only from the allowlisted networks",
		cfg.BreakGlassUsername, len(bgCfg.AllowedCIDRs), cfg.BreakGlassTokenTTL)
	return bg
}

func newServer(cfg *config.Config, store Store, deps serverDeps) http.Handler {
	return buildServer(cfg, store, deps).publicRouter()
}

// buildServer wires a Server and its optional integrations. One Server
// backs every listener (public, internal, metrics) so caches and guards
// are shared.
func buildServer(cfg *config.Config, store Store, deps serverDeps) *Server {
	crWriter := deps.crWriter
	if crWriter == nil {
		crWriter = noopCRWriter{}
	}
	llmGateway, gwModels := buildLLMGateway(cfg)
	s := &Server{cfg: cfg, store: store, oidcAuth: deps.oidcAuth, crWriter: crWriter, llmGateway: llmGateway}
	s.providerProbes = newProviderProbeCache()
	s.serviceStatuses = newServiceStatusCache(resolvePlatformServices(cfg, deps.platformServices))
	// S-155: provider-key Secret store. Explicit argument wins (tests);
	// otherwise build from in-cluster K8s config. Absent config is fine
	// (dev); handlers surface the gap when a key is actually pasted.
	s.providerKeys = resolveProviderKeys(cfg, deps.providerKeys)
	// TG-4: BYO REST resource-secret store. Explicit argument wins
	// (tests); otherwise build from in-cluster K8s config. Absent
	// config is fine (dev); handlers surface the gap.
	s.resourceSecrets = resolveResourceSecrets(cfg, deps.resourceSecrets)
	// S-162: pod restarter for the Restart Agent button. Explicit
	// argument wins (tests); otherwise build from in-cluster K8s config.
	s.podRestarter = resolvePodRestarter(cfg, deps.restarter)
	// S-375/S-473: Agent.browser (per-agent mode only) and Agent.runtime
	// from the Agent CRs.
	s.agentStates, s.showBrowser = resolveAgentCRStates(cfg, deps.agentStates)
	// S-332: workspace file browser exec client. Same resolve pattern.
	s.workspaceExec = resolveWorkspaceExec(cfg, deps.workspaceExec)
	// WS-LEASE: the browse-lease patcher rides the same K8s client as
	// the workspace exec (same resolve pattern).
	if s.workspaceExec != nil {
		if t, ok := s.workspaceExec.(WorkspaceLeaseToucher); ok {
			s.workspaceLease = t
		}
	}
	// ADR-0031 (S-477): chat streams, their limits and the hub.
	s.initChatStreaming(cfg, store)
	// S-GWREG: gateway rollout reloader. Explicit argument wins (tests);
	// otherwise build from in-cluster K8s config.
	s.gwReloader = resolveGatewayReloader(cfg, deps.gwReloader)
	s.gwModels = gwModels
	// S-212 (ADR-0013 §5): embedder runtime override writer. Built
	// from the same in-cluster K8s config as the provider-key store;
	// absent config (dev) leaves nil and the admin PUT answers 503
	// rather than storing a setting nothing acts on.
	s.embedderConfig = resolveEmbedderConfig(cfg, deps.embedderConfig)
	s.agentResourcesConfig = resolveAgentResourcesConfig(cfg, deps.agentResources)
	// TG-5 slice B2a: MCP enumerate client (CP→gateway). Explicit
	// argument wins (tests); otherwise build from the gateway URL +
	// internal token config. Absent config leaves nil and MCP
	// registration surfaces the gap as 503.
	s.mcpEnumerate = deps.mcpEnumerate
	s.grantLinter = deps.grantLinter
	if s.mcpEnumerate == nil && cfg != nil && cfg.ToolGatewayURL != "" && cfg.GatewayInternalToken != "" {
		client, err := newGatewayMCPEnumerateClient(cfg.ToolGatewayURL, cfg.GatewayInternalToken)
		if err != nil {
			log.Printf("mcp enumerate client unavailable (MCP registration disabled): %v", err)
		} else {
			s.mcpEnumerate = client
		}
	}
	// S-375: in per-agent browser mode, browser resources register and
	// drift-check against the pinned tool set (browser_pinned_tools.go).
	s.mcpEnumerate = withPinnedBrowserTools(s.mcpEnumerate, cfg != nil && cfg.BrowserPerAgent)
	// S-212: embeddings client for memory RAG. Built only when the
	// feature is enabled with a model and a reachable gateway config.
	s.embeddings = buildMemoryEmbeddings(cfg)
	searchProviders := deps.searchProviders
	if searchProviders == nil {
		searchProviders = defaultSearchProviders(cfg)
	}
	s.searchProviders = searchProviders
	// S-212 test seam: an injected embeddings client wins over the
	// config-built one (mirrors the providerKeys/restarter pattern).
	if deps.injectedEmbeddings != nil {
		s.embeddings = deps.injectedEmbeddings
	}

	// Platform-prompt override is loaded at startup and fails loudly: an
	// operator who configured a platform prompt must never silently get
	// the embedded default instead (ADR-0011 D4).
	platformPrompt, err := loadPlatformPromptOverride()
	if err != nil {
		panic(fmt.Sprintf("platform prompt override is configured but unusable: %v", err))
	}
	s.platformPrompt = platformPrompt

	// Break-glass is built at startup. If it is ENABLED but misconfigured we fail
	// loudly here rather than quietly running with a broken emergency path — a
	// silent failure would only be discovered at 3am when it is actually needed.
	s.breakGlass = buildBreakGlass(cfg)

	// S-359 (ADR-0021): workload identity for the internal listener.
	s.workloadAuth = resolveWorkloadAuth(cfg, deps)
	s.tokenAuth = resolveTokenAuth(cfg, deps)
	if cfg != nil {
		s.workloadRoles = cfg.InternalWorkloadRoles
	}
	return s
}

// publicRouter is the public listener (:8080): /healthz and /api/v1/*.
//
// S-359 (ADR-0021 release N+1): nothing internal is served here. The
// tool gateway and drift routes (/internal/v1/*) live only on the
// internal listener (internalRouter, :8081) and /metrics only on the
// metrics listener (metricsRouter, :9091); here both answer 404. Agent
// pods reach this listener (they need /api/v1/agents/me/*), so a route
// added here is reachable by every agent: TestS359N1PublicRouterServes
// NoInternalRoutes walks this router and fails on /internal or /metrics.
func (s *Server) publicRouter() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", s.health)

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/gateway/metering", s.ingestGatewayMetering)

		// R2: unauthenticated version probe so deployed versions are
		// verifiable without registry access. No auth, no store access
		// (same trust level as /healthz); the existing ingress
		// PathPrefix(`/api`) exposes it at
		// https://<skquad-host>/api/v1/versionz with no chart changes.
		r.Get("/versionz", s.versionz)

		// Break-glass login. Registered outside the human-auth middleware because
		// it is the thing that has to work when that middleware cannot be satisfied.
		r.Route("/auth/breakglass", func(r chi.Router) {
			r.Get("/status", s.breakGlassStatus)
			r.Post("/login", s.breakGlassLogin)
		})

		r.Route("/agents/me", func(r chi.Router) {
			r.Use(s.authenticateAgent)

			r.Get("/tasks", s.listCurrentAgentTasks)
			r.Get("/resources", s.listCurrentAgentResources)
			r.Get("/messages", s.listCurrentAgentMessages)
			r.Get("/messages/history", s.listCurrentAgentMessageHistory)
			// S-164: squad-peer roster so runtimes can resolve a target agent
			// name ("Mary") for the send_message tool.
			r.Get("/peers", s.listMySquadPeers)
			// S-395: sessions_history reads a squad-mate's chat (same
			// squad only, sessions_history grant required).
			r.Get("/peers/{agentID}/chat", s.listPeerChatHistory)
			r.Post("/messages", s.createCurrentAgentMessage)
			// ADR-0031 (S-477): live chat turn events for the stream.
			r.Post("/chat/stream", s.publishAgentChatStream)
			r.With(s.requireBuiltinTool(domain.BuiltinToolNotifyOwner)).Post("/notify-owner", s.notifyOwnerFromAgent)
			// S-193: send_inbox builtin — agent-authored content to the
			// squad owner's inbox (kind=agent_message).
			r.With(s.requireBuiltinTool(domain.BuiltinToolSendInbox)).Post("/inbox", s.sendInboxFromAgent)
			r.Post("/messages/{messageID}/ack", s.ackCurrentAgentMessage)
			r.Post("/messages/{messageID}/fail", s.failCurrentAgentMessage)
			// S-194: an agent can fetch images attached inside its own
			// squad (the chat/task payload URLs).
			r.Get("/uploads/{uploadID}", s.getMyUploadBytes)
			// S-200: the runtime reads its bound model's vision/tool
			// capability at wake to gate image passthrough.
			r.Get("/model", s.getMyModel)
			// S-175: the runtime polls a turn's status to notice user cancels.
			r.Get("/messages/{messageID}", s.getCurrentAgentMessage)
			r.Get("/work/wait", s.waitCurrentAgentWork)
			r.Post("/tasks/claim", s.claimCurrentAgentTask)
			// S-292 (ADR-0016 D1): board.* builtin backing endpoints —
			// agent-driven board work, each verb a server-guarded
			// transition (no free-form status write).
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardCreateTask)).Post("/tasks", s.createMyTask)
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardAssign)).Patch("/tasks/{taskID}/assignee", s.assignMyTask)
			r.Get("/tasks/{taskID}/context", s.getCurrentAgentTaskContext)
			r.Post("/tasks/{taskID}/start", s.startCurrentAgentTask)
			r.Post("/tasks/{taskID}/complete", s.completeCurrentAgentTask)
			r.Post("/tasks/{taskID}/block", s.blockCurrentAgentTask)
			// S-290 (ADR-0016 D3): assignee-only reopen, in-review →
			// in-progress with a NEW fenced execution attempt.
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardReopen)).Post("/tasks/{taskID}/reopen", s.reopenCurrentAgentTask)
			// S-341 (ADR-0016 D9): assignee-only unblock, blocked →
			// to-do (incident-residue recovery; capped, audited, owner notified).
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardUnblock)).Post("/tasks/{taskID}/unblock", s.unblockCurrentAgentTask)
			// S-292 (ADR-0016 D1): assignee returns its own reviewed card
			// to the pool — in-review → to-do, assignee cleared.
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardRequestChanges)).Post("/tasks/{taskID}/request-changes", s.requestChangesOnMyTask)
			// S-294 (ADR-0016 D5/D8): leader approval of others' tasks —
			// in-review → done, gated on leader grant + leader_approval_allowed.
			r.With(s.requireBuiltinTool(domain.BuiltinToolBoardApprove)).Post("/tasks/{taskID}/approve", s.approveTaskAsLeader)
			r.Post("/tasks/{taskID}/workspace", s.reportCurrentAgentTaskWorkspace)
			// S-183: the runtime streams the agent's working turns into the
			// task thread while the task runs.
			r.Post("/tasks/{taskID}/thread", s.appendCurrentAgentTaskThread)
			// S-330: wait_for — "wake me when an external condition is
			// true". Agent-scoped CRUD; the poller fires the wakes.
			r.Group(func(r chi.Router) {
				r.Use(s.requireBuiltinTool(domain.BuiltinToolWaitFor))
				r.Post("/waits", s.createWait)
				r.Get("/waits", s.listWaits)
				r.Get("/waits/{waitID}", s.getWait)
				r.Delete("/waits/{waitID}", s.deleteWait)
			})
			// ADR-0028 D3: at tier high, the owner's approval for a
			// command off the agent's allowed list (exec_confirmations.go).
			r.Group(func(r chi.Router) {
				r.Use(s.requireBuiltinTool(domain.BuiltinToolExec))
				r.Post("/exec/confirmations", s.requestMyExecConfirmation)
				r.Post("/exec/confirmations/{confID}/consume", s.consumeMyExecConfirmation)
			})
			// S-301: task-subagent live thread snapshot (replaceable view).
			r.Post("/tasks/{taskID}/subagent-thread", s.publishCurrentAgentSubagentThread)
			r.Post("/heartbeat", s.currentAgentHeartbeat)
			// ADR-0024: in-pod tool-call events for a task execution
			// (lenient decoder, 256 KiB cap; see tool_events.go).
			r.Post("/tasks/{taskID}/tool-events", s.ingestToolEvents)
			// S-PROMPT WP2: composed effective prompt for the runtime
			// (ETag = composition sha256, ADR-0011 D4).
			r.Get("/prompt", s.getMyComposedPrompt)
			// BT-2: built-in tools config for the runtime (ETag, ADR-0012 §2).
			r.Get("/tools", s.getMyBuiltinTools)
			// S-212: semantic recall over the agent's own long-term memory.
			r.With(s.requireBuiltinTool(domain.BuiltinToolMemorySearch)).Get("/memory/search", s.searchMyAgentMemory)
			// S-461: memory_plan task protocol (not a grantable built-in;
			// authorized by plan -> task -> agent, see memory_compaction.go).
			r.Get("/memory/compactions/{planID}/entries", s.listMyCompactionEntries)
			r.Post("/memory/compactions/{planID}/batches", s.submitMyCompactionBatch)
			// S-281: cron builtin — scheduled jobs scoped to the calling
			// agent (create/list/get/delete/pause/resume). The scheduler
			// goroutine (RunScheduledJobScheduler) fires due jobs from
			// these rows through the canonical task-wake path.
			r.Group(func(r chi.Router) {
				r.Use(s.requireBuiltinTool(domain.BuiltinToolCron))
				r.Post("/scheduled-jobs", s.createScheduledJob)
				r.Get("/scheduled-jobs", s.listScheduledJobs)
				r.Get("/scheduled-jobs/{jobID}", s.getScheduledJob)
				r.Delete("/scheduled-jobs/{jobID}", s.deleteScheduledJob)
				r.Post("/scheduled-jobs/{jobID}/pause", s.pauseScheduledJob)
				r.Post("/scheduled-jobs/{jobID}/resume", s.resumeScheduledJob)
			})
		})

		// BT-2: built-in tool proxies (agent-credential auth). Keys stay
		// server-side; the runtime only ever sees results.
		r.Route("/tools", func(r chi.Router) {
			r.Use(s.authenticateAgent)
			r.Post("/web_search", s.agentWebSearch)
			// BT-6: web_fetch proxy — agent pods have no internet egress
			// (default-deny), so the guarded fetch runs here.
			r.Post("/web_fetch", s.agentWebFetch)
		})

		r.Group(func(r chi.Router) {
			r.Use(s.authenticate)

			r.Get("/auth/me", s.me)

			// S-130: component versions for the About page. Readable by any
			// authenticated user of any role.
			r.Get("/versions", s.getVersions)

			r.Get("/dashboard", s.getDashboard)
			r.Get("/dashboard/health", s.getDashboardHealth)
			// S-190: daily usage series + MTD totals for the dashboard
			// histograms and provider usage section.
			r.Get("/dashboard/usage", s.getDashboardUsage)
			r.Get("/inbox", s.listInbox)
			r.Post("/inbox/{messageID}/read", s.markInboxRead)
			// S-193: explicit user delete — the only removal path inbox
			// messages ever have.
			r.Delete("/inbox/{messageID}", s.deleteInboxMessage)
			// S-216: inbox attachments — recipient/admin-only metadata and
			// authenticated byte downloads (the agent upload path is the
			// multipart variant of POST /agents/me/inbox).
			r.Get("/inbox/{messageID}/attachments", s.listInboxMessageAttachments)
			r.Get("/inbox/{messageID}/attachments/{attachmentID}", s.serveInboxAttachment)
			// S-193: bell notifications (task failed/stuck, agent died,
			// task blocked). ?user_id= is the platform-admin filter.
			r.Get("/notifications", s.listNotifications)
			// S-199: per-user notification mute preferences (Settings screen).
			r.Get("/notifications/preferences", s.getNotificationPreferences)
			r.Put("/notifications/preferences", s.putNotificationPreferences)
			r.Post("/notifications/{notificationID}/read", s.markNotificationRead)
			r.Post("/notifications/read-all", s.markAllNotificationsRead)
			// Notifications page: explicit delete of one alert, and of the
			// caller's whole notification list (recipient-only, same scope
			// rule as mark-read).
			r.Delete("/notifications/all", s.deleteAllNotifications)
			r.Delete("/notifications/{notificationID}", s.deleteNotification)

			// S-194: image attachments (chat composer + task threads).
			r.Post("/uploads", s.createUpload)
			r.Get("/uploads/{uploadID}", s.getUpload)

			r.Post("/squads", s.createSquad)
			r.Get("/squads", s.listSquads)
			r.Get(routeSquad, s.getSquad)
			r.Patch(routeSquad, s.updateSquad)
			r.Delete(routeSquad, s.deleteSquad)
			r.Post("/squads/{squadID}/access-grants", s.createGrant)
			r.Get("/squads/{squadID}/access-grants", s.listGrants)
			r.Get("/squads/{squadID}/wake-latency", s.listSquadWakeLatency)
			r.Delete("/access-grants/{grantID}", s.deleteGrant)

			r.Post("/squads/{squadID}/agents", s.createAgent)
			r.Get("/squads/{squadID}/agents", s.listAgents)
			r.Get(routeAgent, s.getAgent)
			r.Patch(routeAgent, s.updateAgent)
			r.Delete(routeAgent, s.deleteAgent)
			// S-294: the selectable agent flavors (name + resolved image) for
			// the create dialog and the Configuration tab.
			r.Get("/agent-flavors", s.listAgentFlavors)
			r.Post("/agents/{agentID}/chat", s.createAgentChatMessage)
			r.Get("/agents/{agentID}/chat", s.listAgentChatMessages)
			// ADR-0028 D5: the agent's confirmations, for its chat.
			r.Get("/agents/{agentID}/confirmations", s.listAgentConfirmations)
			// S-175: stop button — cancel the agent's in-flight chat turn.
			r.Post("/agents/{agentID}/chat/cancel", s.cancelAgentChatTurn)
			// ADR-0031 (S-477): chat event stream (SSE).
			r.Get("/agents/{agentID}/chat/stream", s.streamAgentChat)
			// S-162: reset the chat thread / restart the agent pod.
			r.Post("/agents/{agentID}/chat/reset", s.resetAgentChat)
			r.Post("/agents/{agentID}/restart", s.restartAgent)

			// S-332: workspace explorer (squad owner only; see workspace_files.go).
			r.Get("/agents/{agentID}/workspace", s.listWorkspace)
			r.Get("/agents/{agentID}/workspace/content", s.downloadWorkspace)
			r.Put("/agents/{agentID}/workspace/content", s.uploadWorkspace)
			r.Post("/agents/{agentID}/workspace/mkdir", s.createWorkspaceFolder)
			r.Post("/agents/{agentID}/workspace/move", s.moveWorkspace)
			r.Post("/agents/{agentID}/workspace/copy", s.copyWorkspace)
			r.Delete("/agents/{agentID}/workspace", s.deleteWorkspace)
			// S-309: bulk memory import (owner-only, trusted provenance).
			r.Post("/agents/{agentID}/memory/import", s.importAgentMemory)
			// S-355: read-only memory view for the Memory tab (owner or admin,
			// same rule as the S-174 inbox screens).
			r.Get("/agents/{agentID}/memory", s.listAgentMemory)
			// S-447: delete one memory (owner or admin; audited with its content).
			r.Delete("/agents/{agentID}/memory/{memoryID}", s.deleteAgentMemory)
			// S-461: memory maintenance (owner or admin; see memory_compaction.go).
			r.Post("/agents/{agentID}/memory/compactions", s.startMemoryCompaction)
			r.Get("/agents/{agentID}/memory/compactions", s.listMemoryCompactions)
			r.Get("/agents/{agentID}/memory/compactions/{planID}", s.getMemoryCompaction)
			r.Post("/agents/{agentID}/memory/compactions/{planID}/apply", s.applyMemoryCompaction)
			r.Post("/agents/{agentID}/memory/compactions/{planID}/discard", s.discardMemoryCompaction)
			r.Post("/agents/{agentID}/wake", s.wakeAgent)
			// Composer autocomplete: discoverable slash commands (see
			// slash_commands.go — the registry is the source of truth).
			r.Get("/agents/{agentID}/commands", s.listAgentChatCommands)
			r.Post("/agents/{agentID}/identity", s.createAgentIdentity)
			r.Post("/agents/{agentID}/identity/rotate", s.rotateAgentIdentity)
			r.Get("/agents/{agentID}/permissions", s.listAgentPermissions)
			r.Put("/agents/{agentID}/permissions", s.setAgentPermissions)
			// S-390 (ADR-0023): per-agent built-in tool grants (owner only;
			// PUT requires If-Match — builtin_grants_handlers.go).
			r.Get("/agents/{agentID}/builtin-grants", s.getAgentBuiltinGrants)
			r.Put("/agents/{agentID}/builtin-grants", s.setAgentBuiltinGrants)
			r.Get("/agents/{agentID}/exec-settings", s.getAgentExecSettings)
			r.Put("/agents/{agentID}/exec-settings", s.setAgentExecSettings)
			// Owner-facing effective tool view for the agent page
			// (agent_tools_view.go; the runtime's own view stays
			// GET /agents/me/tools).
			r.Get("/agents/{agentID}/tools", s.listAgentEffectiveTools)

			r.Get("/squads/{squadID}/board", s.getBoard)
			// S-289 (ADR-0016 D8): squad board policy (owner-only, audited).
			r.Get("/squads/{squadID}/egress", s.getSquadEgress)
			r.Put("/squads/{squadID}/egress", s.setSquadEgress)
			r.Get("/squads/{squadID}/board-policy", s.getBoardPolicy)
			r.Put("/squads/{squadID}/board-policy", s.putBoardPolicy)
			r.Get("/squads/{squadID}/metering", s.getSquadMetering)
			r.Get("/squads/{squadID}/audit", s.listSquadAudit)
			r.Post("/squads/{squadID}/board/tasks", s.createTask)
			r.Get(routeTask, s.getTask)
			// ADR-0024 D7: a task's tool-call events and gap verdict
			// (squad owner or platform admin).
			r.Get("/squads/{squadID}/tasks/{taskID}/tool-events", s.listTaskToolEvents)
			r.Get("/tasks/{taskID}/messages", s.listTaskMessages)
			// S-301: chat task-card Details panel data source.
			r.Get("/tasks/{taskID}/subagent-thread", s.getTaskSubagentThread)
			r.Post("/tasks/{taskID}/messages", s.createTaskMessage)
			r.Patch(routeTask, s.updateTask)
			r.Post("/tasks/{taskID}/move", s.moveTask)
			r.Post("/squads/{squadID}/board/columns/{status}/order", s.reorderBoardColumn)
			// S-278: task dependencies — declare/list/remove + picker search.
			r.Get("/tasks/{taskID}/dependencies", s.getTaskDependencies)
			r.Post("/tasks/{taskID}/dependencies", s.addTaskDependency)
			r.Delete("/tasks/{taskID}/dependencies/{depTaskID}", s.removeTaskDependency)
			r.Get("/squads/{squadID}/tasks/search", s.searchSquadTasks)
			r.Delete(routeTask, s.deleteTask)
			r.Get("/agents/{agentID}/metering", s.getAgentMetering)

			// S-174: agent inbox observability + owner dead-letter replay
			// (squad owner or platform_admin, enforced in-handler).
			r.Get("/agents/{agentID}/inbox", s.getAgentInbox)
			r.Post("/agents/{agentID}/messages/{messageID}/replay", s.replayAgentDeadMessage)

			// S-348 (UI-1): scheduled-jobs (cron) observability + management
			// for the agent detail screen (squad owner or platform_admin,
			// enforced in-handler — same rule as the inbox screen).
			r.Get("/agents/{agentID}/scheduled-jobs", s.listAgentScheduledJobs)
			r.Post("/agents/{agentID}/scheduled-jobs", s.createAgentScheduledJob)
			r.Patch("/agents/{agentID}/scheduled-jobs/{jobID}", s.updateAgentScheduledJob)
			r.Post("/agents/{agentID}/scheduled-jobs/{jobID}/pause", s.pauseAgentScheduledJob)
			r.Post("/agents/{agentID}/scheduled-jobs/{jobID}/resume", s.resumeAgentScheduledJob)
			r.Delete("/agents/{agentID}/scheduled-jobs/{jobID}", s.deleteAgentScheduledJob)

			// S-174: platform-admin dead-letter screen (list / replay any /
			// prune any).
			r.Get("/admin/dead-letters", s.listAdminDeadLetters)
			r.Post("/admin/dead-letters/{messageID}/replay", s.replayAdminDeadLetter)
			r.Delete("/admin/dead-letters/{messageID}", s.pruneAdminDeadLetter)

			// S-353 (UI-6): artifact drift reports browse surface
			// (platform_admin only, read-only).
			r.Get("/admin/drift-reports", s.handleAdminDriftReports)

			// S-183: platform-admin settings (idle scale-to-zero minutes).
			r.Get("/admin/settings", s.getAdminSettings)
			r.Put("/admin/settings", s.putAdminSettings)

			// S-203 WP1: budget control plane (platform_admin only).
			r.Get("/admin/budgets", s.listBudgetsAdmin)
			r.Get("/admin/budgets/platform", s.getPlatformBudget)
			r.Put("/admin/budgets/platform", s.putPlatformBudget)
			r.Get("/admin/budgets/users/{userID}", s.getUserBudgetAdmin)
			r.Put("/admin/budgets/users/{userID}", s.putUserBudgetAdmin)

			// TG-8 slice B: grant-request workflow (state machine + tier
			// routing). Authorization is per-state: owner attribute for
			// approve-owner, platform_admin for approve-admin; see
			// grant_requests.go.
			r.Post("/grant-requests", s.createGrantRequestHandler)
			r.Get("/grant-requests", s.listGrantRequestsHandler)
			r.Post("/grant-requests/{requestID}/approve-owner", s.approveGrantOwnerHandler)
			r.Post("/grant-requests/{requestID}/approve-admin", s.approveGrantAdminHandler)
			r.Post("/grant-requests/{requestID}/deny", s.denyGrantHandler)

			// TG-8 slice C: confirmation gates + standing grants.
			// Decisions need the resource owner attribute or
			// platform_admin (see confirmations.go).
			r.Get("/confirmations", s.listConfirmationsHandler)
			r.Post("/confirmations/{confID}/approve-once", s.approveConfirmationOnceHandler)
			r.Post("/confirmations/{confID}/approve-standing", s.approveConfirmationStandingHandler)
			r.Post("/confirmations/{confID}/deny", s.denyConfirmationHandler)
			r.Get("/standing-grants", s.listStandingGrantsHandler)
			r.Delete("/standing-grants/{grantID}", s.revokeStandingGrantHandler)
			// S-331: direct pre-authorization from the UI (owner/admin,
			// same authority as confirmation decisions). See standing_grants.go.
			r.Post("/standing-grants", s.createStandingGrantHandler)

			r.Post("/registry/ai-providers", s.createAIProvider)
			r.Get("/registry/ai-providers", s.listAIProviders)
			r.Get(routeAIProvider, s.getAIProvider)
			r.Patch(routeAIProvider, s.updateAIProvider)
			r.Post("/registry/ai-providers/{providerID}/deprecate", s.deprecateAIProvider)
			r.Delete(routeAIProvider, s.deleteAIProvider)
			// S-125: live model list from the provider (OpenAI-compatible
			// passthrough) for the register-model dropdown.
			r.Get("/registry/ai-providers/{providerID}/models", s.listAIProviderModels)
			r.Get("/registry/ai-providers/{providerID}/model-metadata", s.getAIProviderModelMetadata)
			// S-180: pre-save Test buttons (provider connection + model round-trip).
			r.Post("/registry/ai-providers/test", s.testProviderConnection)

			r.Get("/ai-models", s.listAIModels)
			r.Post("/ai-models", s.createAIModel)
			// S-180: pre-save model round-trip test ("Reply exactly with PONG").
			r.Post("/ai-models/test", s.testModelRoundTrip)
			r.Get(routeAIModel, s.getAIModel)
			r.Patch(routeAIModel, s.updateAIModel)
			r.Post("/ai-models/{modelID}/deprecate", s.deprecateAIModel)
			r.Delete(routeAIModel, s.deleteAIModel)

			r.Get("/users", s.listUsers)
			r.Patch("/users/{userID}/role", s.setUserRole)
			r.Get("/users/{userID}/models", s.listUserModels)
			r.Put("/users/{userID}/models", s.setUserModels)
			r.Delete("/users/{userID}/models/{modelID}", s.revokeUserModel)

			// Self-service read for the agent UI: calling user's granted,
			// active models only (ADR-0010 D3).
			r.Get("/models/me", s.listMyModels)

			r.Post("/registry/{registryType}", s.createRegistryResource)
			r.Get("/registry/{registryType}", s.listRegistryResources)
			r.Get(routeRegistryResource, s.getRegistryResource)
			r.Patch(routeRegistryResource, s.updateRegistryResource)
			r.Post("/registry/{registryType}/{resourceID}/deprecate", s.deprecateRegistryResource)
			// TG-5 slice B2b (S-244-series): MCP upstream drift surface
			// (platform admin; mcp-only, enforced in-handler).
			r.Post("/registry/{registryType}/{resourceID}/re-enumerate", s.reEnumerateMCP)
			r.Post("/registry/{registryType}/{resourceID}/approve-tools", s.approveMCPTools)
			// TG-4c (S-259): per-agent BYO REST credentials — set/probe/
			// clear one agent's own credential (write-only; owner or admin).
			r.Put(agentCredentialRoute, s.putRestAgentCredential)
			r.Get(agentCredentialRoute, s.getRestAgentCredentialStatus)
			r.Delete(agentCredentialRoute, s.deleteRestAgentCredential)
			r.Delete(routeRegistryResource, s.deleteRegistryResource)

			r.Get("/metering/summary", s.getMeteringSummary)
			// S-269: per-resource metering rollups (platform-admin
			// views — About/Platform cost breakdown and the admin
			// audit surface). Handlers enforce admin.
			r.Get("/metering/resources", s.listResourceMetering)
			r.Get("/resources/{resourceID}/metering", s.getResourceMetering)
			// S-203 WP1: scoped cost aggregation for the WP2 Cost
			// Management UI (admin sees all, users see owned+granted).
			r.Get("/costs/summary", s.getCostSummary)
			r.Get("/audit", s.listAudit)
			r.Post("/admin/gateway/keys/reconcile", s.reconcileGatewayKeys)
			// S-GWREG: model-deployment drift reconcile — registers active
			// registry models missing from the gateway, reports extras
			// without deleting them. platform_admin only, same as keys
			// reconcile.
			r.Post("/admin/gateway/models/reconcile", s.reconcileGatewayModels)

			// BT-2: built-in platform tools admin surface (platform_admin
			// only, ADR-0012 §2).
			r.Get("/admin/tools", s.listBuiltinToolsAdmin)
			r.Patch("/admin/tools/{name}", s.patchBuiltinTool)
			// S-232: explicit no-delete for built-ins (clear 405, not a hidden UI detail).
			r.Delete("/admin/tools/{name}", s.deleteBuiltinTool)

			// S-PROMPT WP2: prompt tier APIs (ADR-0011 §3).
			r.Get("/settings/prompt", s.getOrgPrompt)
			r.Put("/settings/prompt", s.putOrgPrompt)
			r.Get("/prompt/effective", s.getEffectivePrompt)
			r.Get("/prompt/revisions", s.listPromptRevisions)
			r.Post("/prompt/validate", s.validatePrompt)

			// S-158: prompt templates. Every authenticated user may list
			// them (create-time picker); only platform admins may mutate.
			r.Get("/prompt-templates", s.listPromptTemplates)
			r.Get(routePromptTemplateByID, s.getPromptTemplate)
			r.Post("/prompt-templates", s.createPromptTemplate)
			r.Patch(routePromptTemplateByID, s.updatePromptTemplate)
			r.Delete("/prompt-templates/bulk", s.bulkDeletePromptTemplates)
			r.Delete(routePromptTemplateByID, s.deletePromptTemplate)
		})
	})

	return r
}

type noopCRWriter struct{}

func (noopCRWriter) UpsertSquad(context.Context, *domain.Squad) error { return nil }
func (noopCRWriter) DeleteSquad(context.Context, *domain.Squad) error { return nil }
func (noopCRWriter) UpsertAgent(context.Context, *domain.Agent, *domain.AgentIdentity) error {
	return nil
}
func (noopCRWriter) DeleteAgent(context.Context, *domain.Agent) error { return nil }
func (noopCRWriter) WriteAgentCredential(context.Context, string, string, string) error {
	return nil
}
func (noopCRWriter) DeleteAgentCredential(context.Context, string) error { return nil }

type noopLLMGateway struct{}

func (noopLLMGateway) ProvisionAgentKey(context.Context, GatewayKeyRequest) (string, string, error) {
	key, err := generateCredential()
	if err != nil {
		return "", "", err
	}
	return key, "noop-" + key, nil
}

func (noopLLMGateway) UpdateAgentKey(context.Context, string, GatewayKeyRequest) error { return nil }
func (noopLLMGateway) RevokeAgentKey(context.Context, string) error                    { return nil }
func (noopLLMGateway) FindKeyByAlias(context.Context, string) (string, bool, error) {
	return "", false, nil
}

type principalKey struct{}
type agentPrincipalKey struct{}

// agentIDHeader names the agent the runtime authenticates as; it travels
// with the agent's bearer credential on every agent call.
const agentIDHeader = "X-Skquad-Agent-ID"

// isLoopbackPeer reports whether the TCP peer in r.RemoteAddr is a loopback
// address (127.0.0.0/8 or ::1, IPv4-mapped forms included). Headers such as
// X-Forwarded-For are never consulted.
func isLoopbackPeer(remoteAddr string) bool {
	a, ok := sourceAddr(remoteAddr)
	return ok && a.IsLoopback()
}

// sourceAddr extracts the TCP peer IP from r.RemoteAddr ("ip:port" or
// a bare ip), normalising IPv4-mapped IPv6 and dropping any zone.
func sourceAddr(remoteAddr string) (netip.Addr, bool) {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

type agentPrincipal struct {
	Agent    *domain.Agent
	Identity *domain.AgentIdentity
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Break-glass is checked AHEAD of the AuthMode switch so an operator can
		// get in regardless of mode and regardless of Dex being reachable.
		if s.breakGlass != nil && s.breakGlass.Enabled() && s.tryBreakGlassAuth(w, r, next) {
			return
		}
		switch s.cfg.AuthMode {
		case config.AuthDev:
			s.serveDevAuth(w, r, next)
		case config.AuthOIDC:
			s.serveOIDCAuth(w, r, next)
		case config.AuthToken:
			s.serveTokenAuth(w, r, next)
		default:
			writeError(w, http.StatusInternalServerError, "internal", "unsupported auth mode")
		}
	})
}

// tryBreakGlassAuth handles a break-glass bearer token when one is present.
// It returns true when the request was fully handled (allowed or rejected);
// false means the token is not a break-glass token and normal auth proceeds.
func (s *Server) tryBreakGlassAuth(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	tok := bearerToken(r.Header.Get("Authorization"))
	if !breakglass.IsBreakGlassToken(tok) {
		return false
	}
	claims, err := s.breakGlass.VerifyToken(tok, time.Now())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired break-glass token")
		return true
	}
	user := &domain.User{
		ID:            claims.ID,
		Email:         claims.Email,
		Name:          "break-glass",
		Role:          domain.RolePlatformAdmin,
		OIDCIssuer:    "local",
		OIDCSubject:   "breakglass",
		EmailVerified: true,
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, user)))
	return true
}

// serveDevAuth provisions the configured dev principal and serves the request.
//
// S-361: dev mode makes the caller a platform admin with no login, so it is
// fenced twice before the principal is handed out:
//   - a request that presents agent credentials is never upgraded to the
//     dev principal, whatever SKQUAD_DEV_AUTH_ALLOW_REMOTE says. Agent
//     credentials are the X-Skquad-Agent-ID header, or a bearer whose hash
//     belongs to an agent identity (so the runtime's credential is caught
//     even when sent without the header). Agents have their own routes
//     (/agents/me/*, /tools/*) and authenticate there.
//   - only loopback callers (TCP peer 127.0.0.0/8 or ::1; never
//     X-Forwarded-For) get the principal unless DevAuthAllowRemote is set.
//
// This does not stop a caller that presents no credentials at all: with
// DevAuthAllowRemote on, any peer that can reach the API (an agent pod
// included) gets the dev principal. Dev mode is for development installs.
//
// Break-glass runs before this (authenticate), so it is unaffected.
func (s *Server) serveDevAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	isAgent, err := s.presentsAgentCredentials(r)
	if err != nil {
		// Fail closed: an unanswered lookup never hands out the principal.
		writeError(w, http.StatusServiceUnavailable, "credentials_check_unavailable", "could not check the request credentials")
		return
	}
	if isAgent {
		writeError(w, http.StatusUnauthorized, "agent_credentials_not_accepted",
			"agent credentials are not accepted on this route; agents use /api/v1/agents/me")
		return
	}
	if !s.cfg.DevAuthAllowRemote && !isLoopbackPeer(r.RemoteAddr) {
		writeError(w, http.StatusUnauthorized, "dev_auth_loopback_only",
			"dev auth mode serves loopback callers only; use OIDC, or set SKQUAD_DEV_AUTH_ALLOW_REMOTE=true on a development install")
		return
	}
	u := &domain.User{
		Email: s.cfg.DevEmail,
		Name:  s.cfg.DevName,
		Role:  domain.RolePlatformAdmin,
	}
	user, err := s.store.UpsertUser(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load dev principal")
		return
	}
	s.ensureDefaultBudget(r, user.ID)
	if err := s.store.SetUserRole(r.Context(), user.ID, domain.RolePlatformAdmin); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to promote dev principal")
		return
	}
	user.Role = domain.RolePlatformAdmin
	s.noteUserSeen(r.Context(), user.ID)
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, user)))
}

// presentsAgentCredentials reports whether r carries agent credentials: the
// agent-id header, or a bearer whose hash is an agent identity's credential
// hash. A break-glass token never gets here (authenticate handles it first).
func (s *Server) presentsAgentCredentials(r *http.Request) (bool, error) {
	if strings.TrimSpace(r.Header.Get(agentIDHeader)) != "" {
		return true, nil
	}
	// The scheme is matched case-insensitively here (RFC 9110): dev mode
	// ignores the bearer otherwise, so "bearer <agent credential>" must not
	// slip past this check.
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return false, nil
	}
	return s.store.AgentCredentialHashExists(r.Context(), hashCredential(token))
}

// serveOIDCAuth authenticates the bearer token against the OIDC provider,
// bootstraps the Layer-1 role from group claims on first login, and
// serves the request.
func (s *Server) serveOIDCAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if s.oidcAuth == nil {
		writeError(w, http.StatusInternalServerError, "internal", "OIDC authentication is not configured")
		return
	}
	profile, err := s.oidcAuth.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
		return
	}
	// Role binding: platform_admin only via a configured IdP group.
	// Everyone else lands as RoleUser.
	desiredRole := domain.RoleUser
	if s.cfg.AdminGroupMatched(profile.Groups) {
		desiredRole = domain.RolePlatformAdmin
	}
	user, err := s.store.UpsertUser(r.Context(), &domain.User{
		OIDCIssuer:    profile.Issuer,
		OIDCSubject:   profile.Subject,
		Email:         profile.Email,
		EmailVerified: profile.EmailVerified,
		Name:          profile.Name,
		Role:          desiredRole,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load authenticated principal")
		return
	}
	s.ensureDefaultBudget(r, user.ID)
	// Group claims bootstrap the role on FIRST login (INSERT) only.
	// After the row exists, the role is app-managed exclusively via
	// PATCH /api/v1/users/{userID}/role: in-app promotions and
	// demotions stick across logins, and a stale or misconfigured
	// SKQUAD_OIDC_ADMIN_GROUPS can neither re-promote an existing
	// row nor demote one. Recovery with no usable admin is what the
	// break-glass path is for.
	s.noteUserSeen(r.Context(), user.ID)
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, user)))
}

func currentUser(ctx context.Context) *domain.User {
	u, _ := ctx.Value(principalKey{}).(*domain.User)
	return u
}

func currentAgent(ctx context.Context) *agentPrincipal {
	p, _ := ctx.Value(agentPrincipalKey{}).(*agentPrincipal)
	return p
}

// validAgentID reports whether an agent id is a well-formed UUID. Agent ids
// are uuid columns in Postgres: a malformed id (e.g. the gateway probe's
// literal "probe") reaches the store as a SQL syntax error logged as an
// "unexpected storage error". Rejecting before the store turns that noise
// into a clean 400 without changing behavior for valid (even unknown) uuids.
func validAgentID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

func (s *Server) authenticateAgent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentID := strings.TrimSpace(r.Header.Get(agentIDHeader))
		if agentID == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing agent id")
			return
		}
		if !validAgentID(agentID) {
			writeError(w, http.StatusBadRequest, "invalid_agent_id", "agent id must be a well-formed UUID")
			return
		}
		token := bearerToken(r.Header.Get("Authorization"))
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		agent, err := s.store.GetAgent(r.Context(), agentID)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		identity, err := s.store.GetAgentIdentity(r.Context(), agent.ID)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		if !matchesAgentCredential(token, identity) {
			if identity.CredentialHash == "" {
				slog.Warn("agent identity has no credential hash; rotate the agent identity",
					"agent_id", agent.ID, "squad_id", agent.SquadID)
			}
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid agent credential")
			return
		}
		principal := &agentPrincipal{Agent: agent, Identity: identity}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), agentPrincipalKey{}, principal)))
	})
}

func (s *Server) requirePlatformAdmin(w http.ResponseWriter, r *http.Request) bool {
	if currentUser(r.Context()).Role != domain.RolePlatformAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "platform admin role is required")
		return false
	}
	return true
}

func (s *Server) requireGatewayCallback(w http.ResponseWriter, r *http.Request) bool {
	expected := ""
	if s.cfg != nil {
		expected = strings.TrimSpace(s.cfg.GatewayCallbackToken)
	}
	if expected == "" {
		writeError(w, http.StatusNotFound, "not_found", "gateway callback endpoint is not configured")
		return false
	}
	actual := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if actual == "" {
		actual = strings.TrimSpace(r.Header.Get("X-Skquad-Callback-Token"))
	}
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		writeError(w, http.StatusUnauthorized, "unauthorized", "gateway callback token is invalid")
		return false
	}
	return true
}

func registryTypeFromRequest(w http.ResponseWriter, r *http.Request) (domain.ResourceType, bool) {
	switch chi.URLParam(r, "registryType") {
	case "skills":
		return domain.ResSkill, true
	case "tools":
		return domain.ResTool, true
	case "apis":
		// TG-2 type widening: 'api' is the legacy alias for 'rest'.
		return domain.ResRest, true
	case "rest":
		return domain.ResRest, true
	case "web":
		return domain.ResWeb, true
	case "mcp":
		return domain.ResMCP, true
	case "git":
		return domain.ResGit, true
	case "ssh":
		// TG-10: Terminal-as-a-Service (§6.6).
		return domain.ResSSH, true
	case "knowledge-bases":
		return domain.ResKnowledgeBase, true
	case "project-workspaces":
		return domain.ResProjectWorkspace, true
	default:
		writeError(w, http.StatusNotFound, "not_found", "registry resource type not found")
		return "", false
	}
}

// resourceTypeFromString maps a grant request to a GRANTABLE resource type.
// ai_provider is deliberately absent (ADR-0010 / S-107): model access is
// granted to users via AI Models, not to agents via providers. The constant
// itself stays until WP8 drops the DB CHECK constraint.
func resourceTypeFromString(value string) (domain.ResourceType, bool) {
	switch domain.ResourceType(value) {
	case domain.ResSkill, domain.ResTool, domain.ResAPI, domain.ResWeb, domain.ResRest,
		domain.ResMCP, domain.ResGit, domain.ResSSH, domain.ResKnowledgeBase, domain.ResProjectWorkspace:
		// TG-2: 'api' canonicalizes to 'rest' so grant paths operate on
		// migrated rows transparently.
		return domain.CanonicalResourceType(domain.ResourceType(value)), true
	default:
		return "", false
	}
}

func validateName(w http.ResponseWriter, name string) bool {
	return validateRequired(w, "name", name)
}

// validateGitWorkspace enforces the v1 contract for a git-backed project
// workspace: it must declare kind=git, a repo URL in endpoint, a default
// branch, and a credential ref (auth_ref) the operator mounts into agent
// pods. The credential type (HTTPS token vs SSH key) is opaque here — the
// operator resolves auth_ref to a Secret, so both work.
func validateGitWorkspace(endpoint, authRef string, manifest json.RawMessage) (string, bool) {
	var m struct {
		Kind          string `json:"kind"`
		DefaultBranch string `json:"default_branch"`
	}
	if len(manifest) > 0 {
		if err := json.Unmarshal(manifest, &m); err != nil {
			return "manifest must be valid JSON", false
		}
	}
	if strings.TrimSpace(m.Kind) != "git" {
		return "workspace manifest.kind must be \"git\"", false
	}
	if strings.TrimSpace(endpoint) == "" {
		return "workspace endpoint (repo URL) is required", false
	}
	if strings.TrimSpace(m.DefaultBranch) == "" {
		return "workspace manifest.default_branch is required", false
	}
	if strings.TrimSpace(authRef) == "" {
		return "workspace auth_ref (git credential reference) is required", false
	}
	return "", true
}

func validateRequired(w http.ResponseWriter, field, value string) bool {
	if strings.TrimSpace(value) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", field+" is required")
		return false
	}
	return true
}

func defaultRawJSON(value json.RawMessage, fallback string) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(fallback)
	}
	return value
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// versionz reports the deployed build's version and commit from env
// (SKQUAD_VERSION / SKQUAD_COMMIT); defaults "dev"/"unknown" when unset.
// Unauthenticated by design (R2): no secrets, no store access.
func (s *Server) versionz(w http.ResponseWriter, _ *http.Request) {
	version := os.Getenv("SKQUAD_VERSION")
	if version == "" {
		version = "dev"
	}
	commit := os.Getenv("SKQUAD_COMMIT")
	if commit == "" {
		commit = s.cfg.GitCommit
	}
	if commit == "" {
		commit = "unknown"
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"version": version,
		"commit":  commit,
	})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentUser(r.Context()))
}

// getVersions serves the running component versions for the About page
// (S-130). Values come from env (SKQUAD_*_VERSION), which the Helm chart
// fills from the image tags it deploys; "unknown" means not supplied.
// S-141 adds the release commit SHA alongside the semantic versions.
func (s *Server) getVersions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"api_server":    s.cfg.APIServerVersion,
		"operator":      s.cfg.OperatorVersion,
		"agent_runtime": s.cfg.AgentRuntimeVersion,
		"llm_gateway":   s.cfg.LLMGatewayVersion,
		"web_ui":        s.cfg.WebUIVersion,
		"commit":        s.cfg.GitCommit,
	})
}

func (s *Server) createAIProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		BaseURL string `json:"base_url"`
		// APIKey is the pasted provider key (S-155). Write-only: stored
		// in a managed Kubernetes Secret, never echoed back.
		APIKey string `json:"api_key"`
		// LegacyAPIKeyRef keeps old clients from hard-failing; the value
		// is treated as a pasted key (wrapped into a Secret), never as a
		// caller-chosen reference.
		LegacyAPIKeyRef string `json:"api_key_ref,omitempty"`
		// WP8 (0014): legacy "default_model"/"models" (and S-128's
		// "pricing") are no longer honored on providers. decodeJSON
		// rejects unknown fields, so the deprecated keys are accepted
		// here as blank fields and discarded.
		LegacyDefaultModel json.RawMessage `json:"default_model,omitempty"`
		LegacyModels       json.RawMessage `json:"models,omitempty"`
		LegacyPricing      json.RawMessage `json:"pricing,omitempty"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateName(w, req.Name) || !validateRequired(w, "kind", req.Kind) || !validateRequired(w, "base_url", req.BaseURL) {
		return
	}
	key := strings.TrimSpace(req.APIKey)
	if key == "" {
		key = strings.TrimSpace(req.LegacyAPIKeyRef)
	}
	u := currentUser(r.Context())
	provider := &domain.AIProvider{
		Name:         strings.TrimSpace(req.Name),
		Kind:         strings.TrimSpace(req.Kind),
		BaseURL:      strings.TrimSpace(req.BaseURL),
		Status:       domain.ResourceActive,
		RegisteredBy: u.ID,
	}
	ctx := s.pendingUserAuditCtx(r, "registry.ai_provider.create", string(domain.ResAIProvider), "", "", nil)
	key = s.devFallbackProviderKey(provider, key)
	created, err := s.store.CreateAIProvider(ctx, provider)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if key != "" {
		updated, ok := s.persistProviderKeyCreate(w, ctx, created, key)
		if !ok {
			return
		}
		created = updated
	}
	writeJSON(w, http.StatusCreated, providerJSON(created))
}

// devFallbackProviderKey keeps out-of-cluster dev working: with no K8s
// Secret store configured the pasted key is stored literally (S-189
// split out of createAIProvider). Returns the key that still needs
// Secret-store persistence ("" when fully handled here).
func (s *Server) devFallbackProviderKey(provider *domain.AIProvider, key string) string {
	if key == "" || s.providerKeys != nil {
		return key
	}
	// Dev fallback (no K8s store configured): keep today's literal
	// behavior so out-of-cluster dev works. Production always has
	// the Secret store and never lands here.
	log.Printf("provider %q: no Kubernetes secret store configured — storing the API key literally (dev mode only)", provider.Name)
	provider.APIKeyRef = key
	provider.APIKeyMask = maskProviderKey(key)
	return ""
}

// persistProviderKeyCreate stores the provider key in the managed Secret
// store right after row creation, rolling the row back if the Secret
// write fails (never leave a provider row whose key failed to land).
func (s *Server) persistProviderKeyCreate(w http.ResponseWriter, ctx context.Context, created *domain.AIProvider, key string) (*domain.AIProvider, bool) {
	if err := s.setProviderKey(ctx, created, key); err != nil {
		// Compensate: never leave a provider row whose key failed to
		// land in the Secret store.
		if delErr := s.store.DeleteAIProvider(ctx, created.ID); delErr != nil {
			log.Printf("provider %s: rollback after secret failure: %v", created.ID, delErr)
		}
		writeError(w, http.StatusBadGateway, "provider_key_store_failed", "could not store the provider key as a Kubernetes Secret")
		return nil, false
	}
	updated, err := s.store.UpdateAIProvider(ctx, created)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	return updated, true
}

func (s *Server) listAIProviders(w http.ResponseWriter, r *http.Request) {
	providers, err := s.store.ListAIProviders(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, providerJSONList(providers))
}

func (s *Server) getAIProvider(w http.ResponseWriter, r *http.Request) {
	provider, err := s.store.GetAIProvider(r.Context(), chi.URLParam(r, "providerID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, providerJSON(provider))
}

func (s *Server) updateAIProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	provider, err := s.store.GetAIProvider(r.Context(), chi.URLParam(r, "providerID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	var req updateAIProviderRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	before := *provider
	if !applyProviderFieldUpdates(w, provider, &req) {
		return
	}
	if !s.applyProviderKeyUpdate(w, r, provider, &req) {
		return
	}
	updated, err := s.store.UpdateAIProvider(s.pendingUserAuditCtx(r, "registry.ai_provider.update", string(domain.ResAIProvider), provider.ID, "", nil), provider)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// S-429: a new key or URL makes the dashboard's cached health stale.
	s.providerProbes.forget(provider.ID)
	body := providerJSON(updated)
	// S-430: push a new key, base URL or kind to the provider's gateway
	// deployments now, instead of waiting for a manual model reconcile.
	if providerTouchesGateway(before, updated, &req) {
		if sync := s.syncProviderGatewayModels(r, updated); sync != nil {
			body["gateway_models"] = sync
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// updateAIProviderRequest is the JSON body for PUT /registry/ai-providers/{id}.
type updateAIProviderRequest struct {
	Name    *string `json:"name"`
	Kind    *string `json:"kind"`
	BaseURL *string `json:"base_url"`
	// APIKey (S-155): omitted = keep the stored key; non-empty =
	// replace it; empty string = clear the key and delete the
	// managed Secret.
	APIKey *string `json:"api_key"`
	// LegacyAPIKeyRef (S-155): a cached old web bundle still sends
	// the previously-visible value here — which was the literal key.
	// Treat it as a pasted key, never as a caller-chosen reference.
	LegacyAPIKeyRef *string `json:"api_key_ref"`
	// WP8 (0014): legacy "default_model"/"models" accepted-and-
	// discarded on update too (see create for why).
	LegacyDefaultModel json.RawMessage `json:"default_model,omitempty"`
	LegacyModels       json.RawMessage `json:"models,omitempty"`
	LegacyPricing      json.RawMessage `json:"pricing,omitempty"`
}

// applyProviderFieldUpdates validates and stages the optional scalar
// fields of a provider update (S-189 split out of updateAIProvider).
func applyProviderFieldUpdates(w http.ResponseWriter, provider *domain.AIProvider, req *updateAIProviderRequest) bool {
	if req.Name != nil {
		if !validateName(w, *req.Name) {
			return false
		}
		provider.Name = strings.TrimSpace(*req.Name)
	}
	if req.Kind != nil {
		if !validateRequired(w, "kind", *req.Kind) {
			return false
		}
		provider.Kind = strings.TrimSpace(*req.Kind)
	}
	if req.BaseURL != nil {
		if !validateRequired(w, "base_url", *req.BaseURL) {
			return false
		}
		provider.BaseURL = strings.TrimSpace(*req.BaseURL)
	}
	return true
}

// applyProviderKeyUpdate handles the S-155 key semantics on update:
// omitted keeps the stored key, non-empty replaces it, empty clears the
// key and deletes the managed Secret.
func (s *Server) applyProviderKeyUpdate(w http.ResponseWriter, r *http.Request, provider *domain.AIProvider, req *updateAIProviderRequest) bool {
	if req.APIKey == nil && req.LegacyAPIKeyRef == nil {
		return true
	}
	key := ""
	if req.APIKey != nil {
		key = strings.TrimSpace(*req.APIKey)
	} else if req.LegacyAPIKeyRef != nil {
		key = strings.TrimSpace(*req.LegacyAPIKeyRef)
	}
	switch {
	case key == "":
		s.clearProviderKey(r.Context(), provider)
	case s.providerKeys == nil:
		log.Printf("provider %s: no Kubernetes secret store configured — storing the API key literally (dev mode only)", provider.ID)
		provider.APIKeyRef = key
		provider.APIKeyMask = maskProviderKey(key)
	default:
		if err := s.setProviderKey(r.Context(), provider, key); err != nil {
			writeError(w, http.StatusBadGateway, "provider_key_store_failed", "could not store the provider key as a Kubernetes Secret")
			return false
		}
	}
	return true
}

func (s *Server) deprecateAIProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	providerID := chi.URLParam(r, "providerID")
	if err := s.store.DeprecateAIProvider(s.pendingUserAuditCtx(r, "registry.ai_provider.deprecate", string(domain.ResAIProvider), providerID, "", nil), providerID); err != nil {
		writeStorageError(w, err)
		return
	}
	s.providerProbes.forget(providerID)
	// Best-effort: converge the virtual keys of every agent granted this
	// provider so deprecation does not leave models reachable. The
	// reconcile endpoint repairs anything this misses.
	s.syncAgentsWithAIProvider(r.Context(), providerID)
	w.WriteHeader(http.StatusNoContent)
}

// syncAgentsWithAIProvider re-converges gateway keys for all agents holding a
// permission on the given AI provider. Returns an action summary.
func (s *Server) syncAgentsWithAIProvider(ctx context.Context, providerID string) map[string]any {
	counts := map[string]int{"checked": 0, "errors": 0}
	agents, err := s.store.ListAllAgents(ctx)
	if err != nil {
		counts["errors"]++
		return toAnyMap(counts)
	}
	for _, agent := range agents {
		perms, err := s.store.ListAgentPermissions(ctx, agent.ID)
		if err != nil {
			counts["errors"]++
			continue
		}
		if !permissionsGrantProvider(perms, providerID) {
			continue
		}
		counts["checked"]++
		action, err := s.syncAgentGatewayKey(ctx, agent)
		if err != nil {
			counts["errors"]++
			continue
		}
		if action != "none" {
			counts[action]++
		}
	}
	return toAnyMap(counts)
}

// permissionsGrantProvider reports whether any permission grants the given
// AI provider resource.
func permissionsGrantProvider(perms []*domain.AgentPermission, providerID string) bool {
	for _, perm := range perms {
		if perm.ResourceType == domain.ResAIProvider && perm.ResourceID == providerID {
			return true
		}
	}
	return false
}

func toAnyMap(in map[string]int) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// reconcileGatewayKeys converges every agent's gateway virtual key with its
// current grants. Idempotent; safe to re-run after partial failures.
func (s *Server) reconcileGatewayKeys(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	agents, err := s.store.ListAllAgents(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	summary := map[string]int{"checked": len(agents), "provisioned": 0, "updated": 0, "revoked": 0, "adopted": 0, "none": 0}
	var failures []map[string]string
	for _, agent := range agents {
		action, err := s.syncAgentGatewayKey(r.Context(), agent)
		if err != nil {
			failures = append(failures, map[string]string{"agent_id": agent.ID, "error": err.Error()})
			continue
		}
		summary[action]++
	}
	summary["errors"] = len(failures)
	out := toAnyMap(summary)
	if len(failures) > 0 {
		out["failures"] = failures
	}
	metadata, _ := json.Marshal(out)
	s.recordUserAudit(r, "gateway.keys.reconcile", "gateway", "", "", metadata)
	writeJSON(w, http.StatusOK, out)
}

// createRegistryResourceReq is the POST body for registry resource
// creation (named for helper reuse, S-3776 extraction).
type createRegistryResourceReq struct {
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Endpoint       string          `json:"endpoint"`
	AuthRef        string          `json:"auth_ref"`
	Auth           json.RawMessage `json:"auth"`
	Manifest       json.RawMessage `json:"manifest"`
	EndpointConfig json.RawMessage `json:"endpoint_config"`
	PolicyCeiling  json.RawMessage `json:"policy_ceiling"`
	RiskTier       string          `json:"risk_tier"`
	EgressClass    string          `json:"egress_class"`
	OwnerUserID    string          `json:"owner_user_id"`
	// S-269: optional per-resource metering config (see
	// resource_metering.go for the billing semantics).
	Metered      *bool    `json:"metered,omitempty"`
	PricePerCall *float64 `json:"price_per_call,omitempty"`
	Currency     string   `json:"currency,omitempty"`
}

// validateCreateRegistryRequest checks a create body: the name, no
// client-supplied auth_ref (S-381: the CP writes it for the types it
// resolves), the typed shape and the metering fields. It writes the error.
func validateCreateRegistryRequest(w http.ResponseWriter, typ domain.ResourceType, req *createRegistryResourceReq) bool {
	return validateName(w, req.Name) &&
		!rejectClientAuthRefOnCreate(w, typ, req.AuthRef) &&
		validateCreateResourceShape(w, typ, req) &&
		validateMeteringCreate(w, req)
}

func (s *Server) createRegistryResource(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	var req createRegistryResourceReq
	if !decodeJSON(w, r, &req) || !validateCreateRegistryRequest(w, typ, &req) {
		return
	}
	byoAuth, ok := s.resolveBYOAuthForCreate(w, typ, &req)
	if !ok {
		return
	}
	if !s.validateCreateOwner(w, r.Context(), req.OwnerUserID) {
		return
	}
	if len(req.Manifest) == 0 {
		req.Manifest = json.RawMessage(`{}`)
	}
	u := currentUser(r.Context())
	resource := buildRegistryResource(typ, &req, u.ID)
	created, err := s.store.CreateResource(s.pendingUserAuditCtx(r, "registry.resource.create", string(typ), "", "", nil), resource)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// TG-5 slice B2a: MCP snapshot — enumerate the REAL tool set through
	// the gateway before the resource is usable, and validate the ceiling's
	// tools_allow against it. Any failure compensates by deleting the row:
	// a half-registered MCP resource must never exist.
	if typ == domain.ResMCP && !s.snapshotMCPForCreate(w, r.Context(), created, byoAuth) {
		return
	}
	if len(byoAuth) > 0 {
		updated, ok := s.attachCreatedResourceSecret(w, r.Context(), created, byoAuth)
		if !ok {
			return
		}
		created = updated
	}
	writeJSON(w, http.StatusCreated, created)
}

// validateCreateOwner checks that a create request's optional owner reference
// resolves to an existing user. Extracted from createRegistryResource to keep
// cognitive complexity within limits (S-268/S3776).
func (s *Server) validateCreateOwner(w http.ResponseWriter, ctx context.Context, ownerUserID string) bool {
	if ownerUserID == "" {
		return true
	}
	if _, err := s.store.GetUser(ctx, ownerUserID); err != nil {
		writeStorageError(w, err)
		return false
	}
	return true
}

// validateCreateResourceShape runs the workspace + typed-shape gates
// for a create request.
func validateCreateResourceShape(w http.ResponseWriter, typ domain.ResourceType, req *createRegistryResourceReq) bool {
	if typ == domain.ResProjectWorkspace {
		if msg, ok := validateGitWorkspace(req.Endpoint, req.AuthRef, req.Manifest); !ok {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return false
		}
	}
	// TG-2: typed egress resources validate endpoint_config/policy_ceiling
	// per type; unknown keys and bad values are rejected with structured
	// violations before anything is written.
	if v := validateTypedResourceFields(string(typ), req.EndpointConfig, req.PolicyCeiling, req.RiskTier, req.EgressClass); len(v) > 0 {
		writeViolations(w, "invalid_resource_shape", "resource config/ceiling failed validation", v)
		return false
	}
	return true
}

// resolveBYOAuthForCreate validates and collects the write-only BYO
// auth payload for a create (TG-4/TG-4b/TG-5/TG-6). Returns
// (fields, handled-ok); on false the failure response is already
// written. The secret itself lands in a managed K8s Secret after the
// row exists (name derived from the row id); the response never
// carries it.
func (s *Server) resolveBYOAuthForCreate(w http.ResponseWriter, typ domain.ResourceType, req *createRegistryResourceReq) (map[string]string, bool) {
	// TG-6 slice D: browser-driver mcp resources broker auth via
	// gateway-managed session tokens; a BYO bearer is OPTIONAL (custody
	// still applies when one is supplied) and the ceiling carries the
	// browser policy shape instead of the plain-mcp one.
	browserResource := typ == domain.ResMCP && egresspolicy.IsBrowserConfig(req.EndpointConfig)
	switch {
	case typ == domain.ResRest || typ == domain.ResGit || (typ == domain.ResMCP && !browserResource):
		return s.resolvePlainBYOAuthForCreate(w, typ, req)
	case browserResource:
		return s.resolveBrowserBYOAuthForCreate(w, req)
	case typ == domain.ResSSH:
		return s.resolveSSHBYOAuthForCreate(w, req)
	case !isEmptyJSONObject(req.Auth):
		writeError(w, http.StatusBadRequest, "bad_request", authPayloadTypesMsg)
		return nil, false
	}
	return nil, true
}

// resolvePlainBYOAuthForCreate handles the rest/git/plain-mcp BYO
// payload (TG-4b: git uses a fixed bearer kind (PAT) and the
// "skquad-git-" Secret prefix; TG-5 slice B2a: mcp uses a fixed
// bearer kind and the "skquad-mcp-" prefix — the token is MANDATORY
// because registration enumerates the upstream through the gateway
// with it).
func (s *Server) resolvePlainBYOAuthForCreate(w http.ResponseWriter, typ domain.ResourceType, req *createRegistryResourceReq) (map[string]string, bool) {
	kind := restAuthKindFromConfig(req.EndpointConfig)
	if typ == domain.ResGit {
		kind = gitAuthKind
	}
	if typ == domain.ResMCP {
		if k := restAuthKindFromConfig(req.EndpointConfig); k != "bearer" {
			writeError(w, http.StatusBadRequest, "bad_request", "mcp resources require endpoint_config.auth_kind=bearer")
			return nil, false
		}
		kind = "bearer"
	}
	fields, v := parseRestAuth(kind, req.Auth)
	if len(v) > 0 {
		writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
		return nil, false
	}
	if len(fields) > 0 && s.resourceSecrets == nil {
		writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
		return nil, false
	}
	if typ == domain.ResMCP && len(fields) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "mcp registration requires a bearer credential (auth.token) to enumerate the upstream")
		return nil, false
	}
	return fields, true
}

// resolveBrowserBYOAuthForCreate handles the optional BYO bearer on a
// browser-driver mcp resource and re-materializes the browser ceiling
// defaults so the grant payload the gateway reads is fully explicit
// (the gateway would fold the same defaults; explicit beats implicit).
func (s *Server) resolveBrowserBYOAuthForCreate(w http.ResponseWriter, req *createRegistryResourceReq) (map[string]string, bool) {
	var byoAuth map[string]string
	if !isEmptyJSONObject(req.Auth) {
		fields, v := parseRestAuth("bearer", req.Auth)
		if len(v) > 0 {
			writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
			return nil, false
		}
		if len(fields) > 0 && s.resourceSecrets == nil {
			writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
			return nil, false
		}
		byoAuth = fields
	}
	normalized, ok := normalizeBrowserCeilingUpdate(w, req.PolicyCeiling)
	if !ok {
		return nil, false
	}
	req.PolicyCeiling = normalized
	return byoAuth, true
}

// normalizeBrowserCeilingUpdate folds the browser ceiling defaults in,
// answering with violations when normalization fails.
func normalizeBrowserCeilingUpdate(w http.ResponseWriter, ceiling json.RawMessage) (json.RawMessage, bool) {
	normalized, nv := egresspolicy.NormalizeBrowserCeiling(ceiling)
	if len(nv) > 0 {
		writeViolations(w, "invalid_resource_shape", "browser ceiling failed normalization", nv)
		return nil, false
	}
	return normalized, true
}

// buildRegistryResource assembles the domain row from the create
// request.
func buildRegistryResource(typ domain.ResourceType, req *createRegistryResourceReq, registeredBy string) *domain.RegistryResource {
	resource := &domain.RegistryResource{
		Type:         typ,
		Name:         strings.TrimSpace(req.Name),
		Description:  req.Description,
		Endpoint:     req.Endpoint,
		AuthRef:      req.AuthRef,
		Manifest:     req.Manifest,
		Status:       domain.ResourceActive,
		RegisteredBy: registeredBy,
		RiskTier:     req.RiskTier,
		EgressClass:  req.EgressClass,
		OwnerUserID:  req.OwnerUserID,
	}
	if len(req.EndpointConfig) > 0 {
		resource.EndpointConfig = req.EndpointConfig
	}
	if len(req.PolicyCeiling) > 0 {
		resource.PolicyCeiling = req.PolicyCeiling
	}
	// S-269: metering config (default Metered=false → every call to
	// this resource costs 0, explicitly).
	if req.Metered != nil {
		resource.Metered = *req.Metered
	}
	resource.PricePerCall = req.PricePerCall
	if req.Currency != "" {
		resource.Currency = strings.TrimSpace(req.Currency)
	}
	return resource
}

// snapshotMCPForCreate runs the TG-5 enumerate-and-validate step,
// compensating with a row delete on any failure.
func (s *Server) snapshotMCPForCreate(w http.ResponseWriter, ctx context.Context, created *domain.RegistryResource, byoAuth map[string]string) bool {
	if fail := s.snapshotMCPTools(ctx, created, byoAuth["token"]); fail != nil {
		s.rollbackCreatedResource(ctx, created, "after enumerate failure")
		fail.respond(w)
		return false
	}
	return true
}

// rollbackCreatedResource deletes a just-created row whose post-create
// step failed; a half-registered resource must never exist.
func (s *Server) rollbackCreatedResource(ctx context.Context, created *domain.RegistryResource, why string) {
	if delErr := s.store.DeleteResource(ctx, created.Type, created.ID); delErr != nil {
		log.Printf("resource %s: rollback %s: %v", created.ID, why, delErr)
	}
}

// resourceSecretStoreMsg is the operator-facing error when a BYO
// credential cannot be persisted (S1192: three call sites).
const resourceSecretStoreMsg = "could not store the resource credential as a Kubernetes Secret"

// attachCreatedResourceSecret stores the BYO credential for a freshly
// created resource and persists the resulting auth_ref, compensating
// with a row delete when the secret cannot land (same posture as
// provider keys).
func (s *Server) attachCreatedResourceSecret(w http.ResponseWriter, ctx context.Context, created *domain.RegistryResource, byoAuth map[string]string) (*domain.RegistryResource, bool) {
	if err := s.setResourceSecret(ctx, created, byoAuth); err != nil {
		s.rollbackCreatedResource(ctx, created, "after secret failure")
		writeError(w, http.StatusBadGateway, "resource_secret_store_failed", resourceSecretStoreMsg)
		return nil, false
	}
	updated, err := s.store.UpdateResource(ctx, created)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	return updated, true
}

func (s *Server) listRegistryResources(w http.ResponseWriter, r *http.Request) {
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	resources, err := s.store.ListResources(r.Context(), typ)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// TG-5 slice B2b: surface the MCP drift view on every item.
	for _, res := range resources {
		attachMCPDrift(res)
	}
	if includeGrants(r) {
		counted, err := s.withGrantCounts(r.Context(), typ, resources)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, counted)
		return
	}
	writeJSON(w, http.StatusOK, resources)
}

func (s *Server) getRegistryResource(w http.ResponseWriter, r *http.Request) {
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	resource, err := s.store.GetResource(r.Context(), typ, chi.URLParam(r, "resourceID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// TG-5 slice B2b: surface the MCP drift view (no-op for non-mcp).
	attachMCPDrift(resource)
	writeJSON(w, http.StatusOK, resource)
}

// updateRegistryResourceReq is the PATCH body for registry resource
// updates (named for helper reuse, S-3776 extraction).
type updateRegistryResourceReq struct {
	Name           *string          `json:"name"`
	Description    *string          `json:"description"`
	Endpoint       *string          `json:"endpoint"`
	AuthRef        *string          `json:"auth_ref"`
	Auth           *json.RawMessage `json:"auth"`
	Manifest       *json.RawMessage `json:"manifest"`
	EndpointConfig *json.RawMessage `json:"endpoint_config"`
	PolicyCeiling  *json.RawMessage `json:"policy_ceiling"`
	RiskTier       *string          `json:"risk_tier"`
	EgressClass    *string          `json:"egress_class"`
	OwnerUserID    *string          `json:"owner_user_id"`
	// S-269: optional per-resource metering config update.
	Metered      *bool    `json:"metered,omitempty"`
	PricePerCall *float64 `json:"price_per_call,omitempty"`
	Currency     *string  `json:"currency,omitempty"`
}

// updateEffective carries the post-request values of the typed fields
// (stored value overridden by any provided update).
type updateEffective struct {
	config      json.RawMessage
	ceiling     json.RawMessage
	riskTier    string
	egressClass string
}

// applyBrowserCeilingUpdate re-materializes browser-driver ceiling defaults on
// update so the stored ceiling stays fully explicit for the gateway's policy
// fold (TG-6 slice D). Non-browser resources and requests without a ceiling
// change pass through unchanged. Extracted from updateRegistryResource to keep
// cognitive complexity within limits (S-268/S3776).
func (s *Server) applyBrowserCeilingUpdate(w http.ResponseWriter, browserResource bool, req *updateRegistryResourceReq, eff *updateEffective) bool {
	if !browserResource || req.PolicyCeiling == nil {
		return true
	}
	normalized, ok := normalizeBrowserCeilingUpdate(w, eff.ceiling)
	if !ok {
		return false
	}
	eff.ceiling = normalized
	return true
}

// applyUpdateRegistryRequest applies an update body's plain fields after
// checking its auth_ref (S-381: it may be cleared or echoed, never
// repointed). It writes the error.
func applyUpdateRegistryRequest(w http.ResponseWriter, resource *domain.RegistryResource, req *updateRegistryResourceReq) bool {
	return !rejectClientAuthRefOnUpdate(w, resource, req.AuthRef) &&
		applyUpdateScalarFields(w, resource, req) &&
		applyMeteringUpdate(w, resource, req)
}

func (s *Server) updateRegistryResource(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	resource, err := s.store.GetResource(r.Context(), typ, chi.URLParam(r, "resourceID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	var req updateRegistryResourceReq
	if !decodeJSON(w, r, &req) || !applyUpdateRegistryRequest(w, resource, &req) {
		return
	}
	eff := resolveUpdateEffective(resource, &req)
	// TG-2: validate any typed-field changes against the resource's type
	// before writing. Ceiling changes are checked for shape here; the
	// grant-change linter (inv.4, TG-8) adds risky-delta review later.
	if v := validateTypedResourceFields(string(resource.Type), eff.config, eff.ceiling, eff.riskTier, eff.egressClass); len(v) > 0 {
		writeViolations(w, "invalid_resource_shape", "resource config/ceiling failed validation", v)
		return
	}
	// TG-6 slice D: browser-driver resources re-materialize the ceiling
	// defaults on update so the stored ceiling stays fully explicit for
	// the gateway's policy fold.
	browserResource := resource.Type == domain.ResMCP && egresspolicy.IsBrowserConfig(eff.config)
	if !s.applyBrowserCeilingUpdate(w, browserResource, &req, &eff) {
		return
	}
	// TG-5 slice B2a: MCP snapshot maintenance. Rotating the bearer or
	// moving the upstream URL re-enumerates through the gateway (the
	// snapshot must describe what the URL actually serves); a ceiling
	// change alone is validated against the effective stored snapshot so
	// admins still cannot allowlist tools that do not exist. Runs BEFORE
	// the field assignments below so the old config is still readable.
	//
	// S-388: a rotation re-enumeration goes through the drift machinery;
	// driftAudit is its drift-detected entry (nil when nothing drifted),
	// committed with the update below.
	var driftAudit *domain.AuditEntry
	if resource.Type == domain.ResMCP {
		if driftAudit, ok = s.mcpUpdateMaintenance(w, r, resource, &req, &eff, browserResource); !ok {
			return
		}
	}
	commitUpdateTypedFields(resource, &req, eff)
	// S-389: a narrower ceiling must not leave wider grants behind.
	if !s.refuseCeilingConflictsThenApplyOwner(w, r, resource, &req) {
		return
	}
	if !s.validateAndRotateUpdateAuth(w, r, resource, eff, &req) {
		return
	}
	auditCtx := storage.WithPendingAudit(r.Context(),
		s.userAuditEntry(r, "registry.resource.update", string(typ), resource.ID, "", nil), driftAudit)
	updated, ok := s.storeResourceUpdate(w, r.WithContext(auditCtx), resource, req.touchesGrantLimits())
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// validateAndRotateUpdateAuth enforces the BYO auth payload type gate and
// performs REST credential rotation for an update. `auth` (write-only) replaces
// the managed Secret contents; rotating to auth_kind=none drops the managed
// Secret and blanks the ref. Values never echo back. Extracted from
// updateRegistryResource to keep cognitive complexity within limits (S-268/S3776).
func (s *Server) validateAndRotateUpdateAuth(
	w http.ResponseWriter,
	r *http.Request,
	resource *domain.RegistryResource,
	eff updateEffective,
	req *updateRegistryResourceReq,
) bool {
	if req.Auth != nil && resource.Type != domain.ResRest && resource.Type != domain.ResGit && resource.Type != domain.ResMCP && resource.Type != domain.ResSSH {
		writeError(w, http.StatusBadRequest, "bad_request", authPayloadTypesMsg)
		return false
	}
	if resource.Type == domain.ResSSH && !s.rotateSSHCredential(w, r, resource, eff.config, req.Auth) {
		return false
	}
	if resource.Type == domain.ResRest && req.Auth != nil && !s.rotateRestCredential(w, r, resource, eff.config, *req.Auth) {
		return false
	}
	// TG-4c (live incident 2026-11-03): git resources were missing from
	// this path — editing a git resource with a new PAT failed with
	// "auth payload is only valid for rest and mcp resources" even though
	// CREATE supports git custody. Git custody is the fixed bearer kind
	// (single `token` field); an empty payload leaves the stored Secret
	// untouched (edit-without-rotation).
	if resource.Type == domain.ResGit && req.Auth != nil && !s.rotateGitCredential(w, r, resource, *req.Auth) {
		return false
	}
	return true
}

// rotateGitCredential replaces the managed Secret for a git resource.
// Mirrors the CREATE-path custody: fixed bearer kind, one `token`
// field, write-only. An empty payload is a no-op (the UI omits it
// when the operator is not rotating).
func (s *Server) rotateGitCredential(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, authRaw json.RawMessage) bool {
	fields, v := parseRestAuth(gitAuthKind, authRaw)
	if len(v) > 0 {
		writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
		return false
	}
	if len(fields) == 0 {
		return true
	}
	if s.resourceSecrets == nil {
		writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
		return false
	}
	if err := s.setResourceSecret(r.Context(), resource, fields); err != nil {
		writeError(w, http.StatusBadGateway, "resource_secret_store_failed", resourceSecretStoreMsg)
		return false
	}
	return true
}

// applyUpdateScalarFields applies the non-typed scalar fields, answering
// with a violation when the name is invalid.
func applyUpdateScalarFields(w http.ResponseWriter, resource *domain.RegistryResource, req *updateRegistryResourceReq) bool {
	if req.Name != nil {
		if !validateName(w, *req.Name) {
			return false
		}
		resource.Name = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		resource.Description = *req.Description
	}
	if req.Endpoint != nil {
		resource.Endpoint = *req.Endpoint
	}
	if req.AuthRef != nil {
		resource.AuthRef = updatedAuthRef(resource, *req.AuthRef)
	}
	if req.Manifest != nil {
		resource.Manifest = *req.Manifest
	}
	return true
}

// resolveUpdateEffective computes the post-request typed-field values
// without committing them (MCP maintenance needs the old config).
func resolveUpdateEffective(resource *domain.RegistryResource, req *updateRegistryResourceReq) updateEffective {
	eff := updateEffective{
		config:      resource.EndpointConfig,
		ceiling:     resource.PolicyCeiling,
		riskTier:    resource.RiskTier,
		egressClass: resource.EgressClass,
	}
	if req.EndpointConfig != nil {
		eff.config = *req.EndpointConfig
	}
	if req.PolicyCeiling != nil {
		eff.ceiling = *req.PolicyCeiling
	}
	if req.RiskTier != nil {
		eff.riskTier = *req.RiskTier
	}
	if req.EgressClass != nil {
		eff.egressClass = *req.EgressClass
	}
	return eff
}

// commitUpdateTypedFields writes the effective typed-field values for
// the fields the request actually touched.
func commitUpdateTypedFields(resource *domain.RegistryResource, req *updateRegistryResourceReq, eff updateEffective) {
	if req.EndpointConfig != nil {
		resource.EndpointConfig = eff.config
	}
	if req.PolicyCeiling != nil {
		resource.PolicyCeiling = eff.ceiling
	}
	if req.RiskTier != nil {
		resource.RiskTier = *req.RiskTier
	}
	if req.EgressClass != nil {
		resource.EgressClass = *req.EgressClass
	}
}

// applyUpdateOwner validates and sets the owner_user_id field.
func (s *Server) applyUpdateOwner(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, ownerID string) bool {
	if ownerID != "" {
		if _, err := s.store.GetUser(r.Context(), ownerID); err != nil {
			writeStorageError(w, err)
			return false
		}
	}
	resource.OwnerUserID = ownerID
	return true
}

// mcpUpdateMaintenance performs the TG-5 snapshot maintenance for an
// mcp resource update. Returns ok=false when the request was answered.
// A rotation may return the drift-detected audit entry (S-388) that the
// caller must commit with the update; eff.ceiling then carries the
// ceiling after the drift deny rewrite.
func (s *Server) mcpUpdateMaintenance(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, req *updateRegistryResourceReq, eff *updateEffective, browserResource bool) (*domain.AuditEntry, bool) {
	mcpToken := ""
	if req.Auth != nil {
		fields, v := parseRestAuth("bearer", *req.Auth)
		if len(v) > 0 {
			writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
			return nil, false
		}
		if strings.TrimSpace(fields["token"]) == "" && !browserResource {
			writeError(w, http.StatusBadRequest, "bad_request", "mcp rotation requires a bearer credential (auth.token)")
			return nil, false
		}
		mcpToken = fields["token"]
	}
	urlChanged := req.EndpointConfig != nil && mcpURLFromConfig(eff.config) != mcpURLFromConfig(resource.EndpointConfig)
	switch {
	case mcpToken != "" || urlChanged:
		return s.reEnumerateMCPForUpdate(w, r, resource, eff, mcpToken, browserResource)
	case req.PolicyCeiling != nil:
		return nil, validateMCPAgainstSnapshot(w, resource, eff.ceiling)
	}
	return nil, true
}

// reEnumerateMCPForUpdate rotates the upstream (token and/or URL) by
// re-enumerating through the gateway and re-storing the credential.
//
// S-388: the fresh tool set replaces the snapshot through the drift
// machinery (stageMCPRotationDrift), the same as the drift scan: a tool
// that is new upstream and matched by a ceiling wildcard is marked
// pending and the wildcard is expanded so the gateway denies it until an
// admin approves it. The effective ceiling (the request's, when it sets
// one) is validated against the fresh tools first, then the drift runs
// on it; eff.ceiling carries the result.
func (s *Server) reEnumerateMCPForUpdate(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, eff *updateEffective, mcpToken string, browserResource bool) (*domain.AuditEntry, bool) {
	token := mcpToken
	if token == "" {
		if browserResource {
			// Browser upstream needs no BYO credential (session-
			// brokered auth); enumerate with the placeholder and
			// store no Secret.
			token = browserEnumeratePlaceholder
		} else {
			// URL moved with no fresh credential: reuse the stored one.
			tok, err := s.mcpStoredToken(r.Context(), resource)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "credentials_unavailable", "stored MCP credential could not be resolved to re-enumerate the new upstream URL")
				return nil, false
			}
			token = tok
		}
	}
	resource.EndpointConfig = eff.config
	fresh, fail := s.enumerateMCPUpstream(r.Context(), resource, token)
	if fail == nil {
		fail = mcpAllowlistFailure(eff.ceiling, fresh.Tools)
	}
	if fail != nil {
		fail.respond(w)
		return nil, false
	}
	resource.PolicyCeiling = eff.ceiling
	actorType, actorID := requestAuditActor(r)
	driftAudit, err := stageMCPRotationDrift(resource, fresh, actorType, actorID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mcp_drift_failed", "could not apply MCP drift processing to the new tool set")
		return nil, false
	}
	eff.ceiling = resource.PolicyCeiling
	if token != browserEnumeratePlaceholder {
		if err := s.setResourceSecret(r.Context(), resource, map[string]string{"token": token}); err != nil {
			writeError(w, http.StatusBadGateway, "resource_secret_store_failed", "could not store the MCP credential as a Kubernetes Secret")
			return nil, false
		}
	}
	return driftAudit, true
}

// validateMCPAgainstSnapshot checks a ceiling-only change against the
// effective stored tool snapshot.
func validateMCPAgainstSnapshot(w http.ResponseWriter, resource *domain.RegistryResource, newCeiling json.RawMessage) bool {
	tools, ok := mcpSnapshotTools(resource.ToolsSnapshot)
	if !ok || len(tools) == 0 {
		writeError(w, http.StatusBadRequest, "snapshot_missing", "no MCP tool snapshot to validate the ceiling against; rotate the credential (auth) to re-enumerate")
		return false
	}
	if v := mcpAllowlistViolations(newCeiling, tools); len(v) > 0 {
		writeViolations(w, "invalid_tool_allowlist", "tools_allow entries must exist in the enumerated MCP tool set", v)
		return false
	}
	return true
}

// rotateRestCredential applies a BYO REST credential rotation
// (TG-4). Returns false when the request was answered.
func (s *Server) rotateRestCredential(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, newConfig, authRaw json.RawMessage) bool {
	kind := restAuthKindFromConfig(newConfig)
	if kind == "none" {
		if !isEmptyJSONObject(authRaw) {
			writeViolations(w, "invalid_auth_payload", "auth payload is not allowed with auth_kind=none", nil)
			return false
		}
		s.clearResourceSecret(r.Context(), resource)
		return true
	}
	fields, v := parseRestAuth(kind, authRaw)
	if len(v) > 0 {
		writeViolations(w, invalidAuthPayloadCode, authPayloadFailedValidationMsg, v)
		return false
	}
	if len(fields) == 0 {
		return true
	}
	if s.resourceSecrets == nil {
		writeError(w, http.StatusServiceUnavailable, secretStoreUnavailableCode, byoRequiresKubeSecretStorageMsg)
		return false
	}
	if err := s.setResourceSecret(r.Context(), resource, fields); err != nil {
		writeError(w, http.StatusBadGateway, "resource_secret_store_failed", resourceSecretStoreMsg)
		return false
	}
	return true
}

func (s *Server) deprecateRegistryResource(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	if err := s.store.DeprecateResource(s.pendingUserAuditCtx(r, "registry.resource.deprecate", string(typ), chi.URLParam(r, "resourceID"), "", nil), typ, chi.URLParam(r, "resourceID")); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteUsage describes one agent that holds a grant on a resource being
// deleted; surfaced to the UI so the operator sees the blast radius (S-103).
type deleteUsage struct {
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	SquadID   string `json:"squad_id"`
}

// resourceUsage lists the agents currently granted the given resource.
func (s *Server) resourceUsage(ctx context.Context, typ domain.ResourceType, resourceID string) ([]deleteUsage, error) {
	perms, err := s.store.ListPermissionsByResource(ctx, typ, resourceID)
	if err != nil {
		return nil, err
	}
	usage := make([]deleteUsage, 0, len(perms))
	for _, perm := range perms {
		agent, err := s.store.GetAgent(ctx, perm.AgentID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		usage = append(usage, deleteUsage{AgentID: agent.ID, AgentName: agent.Name, SquadID: agent.SquadID})
	}
	return usage, nil
}

// deleteAIProvider hard-deletes a provider (S-103). While any agent still
// holds a grant on it, the delete is refused with 409 + the usage list so
// the UI can warn; force=true deletes and revokes those grants.
func (s *Server) deleteAIProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	providerID := chi.URLParam(r, "providerID")
	force := r.URL.Query().Get("force") == "true"
	if !force {
		usage, err := s.resourceUsage(r.Context(), domain.ResAIProvider, providerID)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		if len(usage) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   "in_use",
				"message": fmt.Sprintf("provider is granted to %d agent(s); retry with force to delete it and revoke those grants", len(usage)),
				"usage":   usage,
			})
			return
		}
	}
	if err := s.store.DeleteAIProvider(s.pendingUserAuditCtx(r, "registry.ai_provider.delete", string(domain.ResAIProvider), providerID, "", nil), providerID); err != nil {
		writeStorageError(w, err)
		return
	}
	s.providerProbes.forget(providerID)
	// S-155: drop the managed key Secret with the provider (best-effort —
	// an orphan Secret is harmless and GC-able by label).
	if s.providerKeys != nil {
		if err := s.providerKeys.DeleteProviderKey(r.Context(), providerSecretName(providerID)); err != nil {
			log.Printf("provider %s: delete managed key secret: %v", providerID, err)
		}
	}
	// Best-effort convergence of gateway keys after the provider is gone.
	s.syncAgentsWithAIProvider(r.Context(), providerID)
	w.WriteHeader(http.StatusNoContent)
}

// deleteRegistryResource hard-deletes a registry resource (S-103) with the
// same in-use warning semantics as deleteAIProvider.
func (s *Server) deleteRegistryResource(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	typ, ok := registryTypeFromRequest(w, r)
	if !ok {
		return
	}
	resourceID := chi.URLParam(r, "resourceID")
	force := r.URL.Query().Get("force") == "true"
	if !force {
		usage, err := s.resourceUsage(r.Context(), typ, resourceID)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		if len(usage) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   "in_use",
				"message": fmt.Sprintf("resource is granted to %d agent(s); retry with force to delete it and revoke those grants", len(usage)),
				"usage":   usage,
			})
			return
		}
	}
	// TG-4: drop the managed BYO Secret (if any) so a deleted rest
	// resource never leaves orphaned credential material behind.
	// S-260: keep the fetched resource around — after the store delete
	// we sweep ALL custody Secrets for this resource (resource-level +
	// every per-agent skquad-*-<id>-agent-* derivative), which is only
	// possible while we still know the resource's type and id.
	existing, getErr := s.store.GetResource(r.Context(), typ, resourceID)
	if getErr == nil && existing.Type == domain.ResRest && existing.AuthRef != "" {
		s.clearResourceSecret(r.Context(), existing)
	}
	if err := s.store.DeleteResource(s.pendingUserAuditCtx(r, "registry.resource.delete", string(typ), resourceID, "", nil), typ, resourceID); err != nil {
		writeStorageError(w, err)
		return
	}
	// S-260: orphan sweep for per-agent custody Secrets. Runs after
	// the store delete so a failed delete never strips credentials
	// from a live resource; failures here orphan Secret material that
	// is logged and audited (names/counts only, never values).
	if getErr == nil {
		s.sweepResourceCustodySecrets(r, existing)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createSquad(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           string          `json:"name"`
		Mission        string          `json:"mission"`
		Prompt         string          `json:"prompt"`
		OperatingModel json.RawMessage `json:"operating_model"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	// S-158: an optional squad prompt (optionally pre-populated from a
	// prompt template) is accepted at creation, with the same squad-tier
	// validation as the squad prompt editor.
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt != "" {
		if _, _, failure := checkPromptDraft(promptcompo.TierSquad, req.Prompt); failure != nil {
			writePromptFailure(w, failure)
			return
		}
	}
	// S-179: the mission reaches every agent's composed system prompt, so
	// it gets the same save-time validation as the Squad Context text.
	if _, _, failure := checkPromptDraft(promptcompo.TierSquad, req.Mission); failure != nil {
		writePromptFailure(w, failure)
		return
	}
	if len(req.OperatingModel) == 0 {
		req.OperatingModel = json.RawMessage(`{}`)
	}
	// ADR-0029: egress given at creation gets the PUT /egress checks.
	if !validCreateOperatingModel(w, req.OperatingModel) {
		return
	}

	u := currentUser(r.Context())
	// S-156: a user may not create two squads with the same name (other
	// users may reuse it — the owner segment keeps the namespace distinct).
	if existing, err := s.store.GetSquadByName(r.Context(), u.ID, req.Name); err != nil && !errors.Is(err, storage.ErrNotFound) {
		writeStorageError(w, err)
		return
	} else if existing != nil {
		writeError(w, http.StatusConflict, "name_taken", "you already have a squad named "+existing.Name+"; squad names must be unique per user")
		return
	}
	// S-156: namespace is skquad-<owner>-<squad> and is fixed at creation
	// (K8s namespaces cannot be renamed).
	namespace, err := s.uniqueSquadNamespace(r.Context(), squadNamespaceFor(ownerSlug(u), req.Name))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to allocate squad namespace")
		return
	}
	squad := &domain.Squad{
		Name:           req.Name,
		Mission:        req.Mission,
		Prompt:         req.Prompt,
		OperatingModel: req.OperatingModel,
		OwnerID:        u.ID,
		Namespace:      namespace,
		Status:         domain.SquadActive,
	}
	createCtx := s.pendingUserAuditCtx(r, "squad.create", "squad", "", "", nil)
	if req.Prompt != "" {
		createCtx = storage.WithPromptRevision(createCtx, storage.PromptRevisionIntent{
			Scope:   domain.PromptScopeSquad,
			ScopeID: "", // store fills the new squad id into the revision
			SavedBy: u.ID,
		})
	}
	created, err := s.store.CreateSquad(createCtx, squad)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) listSquads(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	ownerID := u.ID
	if u.Role == domain.RolePlatformAdmin && r.URL.Query().Get("all") == "true" {
		ownerID = ""
	}
	squads, err := s.store.ListSquads(r.Context(), ownerID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, squads)
}

func (s *Server) getSquad(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadAccessibleSquad(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, squad)
}

func (s *Server) updateSquad(w http.ResponseWriter, r *http.Request) {
	// S-133: platform admins may edit any squad, not only the owner.
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}

	var req struct {
		Name           *string          `json:"name"`
		Mission        *string          `json:"mission"`
		Prompt         *string          `json:"prompt"`
		OperatingModel *json.RawMessage `json:"operating_model"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !s.applySquadNameUpdate(w, squad, req.Name) {
		return
	}
	if !s.applySquadMissionUpdate(w, squad, req.Mission) {
		return
	}
	// S-PROMPT WP2: the squad tier gets sanitize + template-var + budget
	// validation, and the save carries a revision intent so the history row
	// commits with the squad update.
	promptIntent, ok := s.applySquadPromptUpdate(w, r, squad, req.Prompt)
	if !ok {
		return
	}
	if req.OperatingModel != nil {
		// ADR-0029: the store keeps the stored "egress" key whatever the
		// body says; PUT /squads/{id}/egress is the only way to change it.
		if !operatingModelIsObject(w, *req.OperatingModel) {
			return
		}
		squad.OperatingModel = *req.OperatingModel
	}

	ctx := s.pendingUserAuditCtx(r, "squad.update", "squad", squad.ID, squad.ID, nil)
	if promptIntent != nil {
		ctx = storage.WithPromptRevision(ctx, *promptIntent)
	}
	updated, err := s.store.UpdateSquad(ctx, squad)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// applySquadNameUpdate validates an optional squad rename (S-156: names
// are immutable because the K8s namespace is derived from them).
// Returns false when an error response was written.
func (s *Server) applySquadNameUpdate(w http.ResponseWriter, squad *domain.Squad, raw *string) bool {
	if raw == nil {
		return true
	}
	name := strings.TrimSpace(*raw)
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name must not be empty")
		return false
	}
	// S-156: the K8s namespace is derived from the squad name, so a
	// rename would desync the squad from its namespace. Names are
	// immutable; sending the same name back is a no-op.
	if !strings.EqualFold(name, squad.Name) {
		writeError(w, http.StatusBadRequest, "name_immutable", "squad name cannot be changed after creation (it is bound to the Kubernetes namespace "+squad.Namespace+")")
		return false
	}
	return true
}

// applySquadMissionUpdate validates and stages the optional mission
// change (S-179: same save-time prompt validation as the Squad Context
// text, since the mission is injected into the composed squad tier).
func (s *Server) applySquadMissionUpdate(w http.ResponseWriter, squad *domain.Squad, raw *string) bool {
	if raw == nil {
		return true
	}
	if _, _, failure := checkPromptDraft(promptcompo.TierSquad, *raw); failure != nil {
		writePromptFailure(w, failure)
		return false
	}
	squad.Mission = *raw
	return true
}

// applySquadPromptUpdate validates and stages the optional squad prompt
// change, returning the revision intent to commit alongside the update.
func (s *Server) applySquadPromptUpdate(w http.ResponseWriter, r *http.Request, squad *domain.Squad, raw *string) (*storage.PromptRevisionIntent, bool) {
	if raw == nil {
		return nil, true
	}
	prompt := strings.TrimSpace(*raw)
	if _, _, failure := checkPromptDraft(promptcompo.TierSquad, prompt); failure != nil {
		writePromptFailure(w, failure)
		return nil, false
	}
	squad.Prompt = prompt
	return &storage.PromptRevisionIntent{
		Scope:   domain.PromptScopeSquad,
		ScopeID: squad.ID,
		SavedBy: currentUser(r.Context()).ID,
	}, true
}

func (s *Server) deleteSquad(w http.ResponseWriter, r *http.Request) {
	// S-133: platform admins may delete any squad (orphan cleanup), not only the owner.
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}
	agents, err := s.store.ListAgents(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	identities, err := s.collectAgentIdentities(r.Context(), agents)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// Revoke live gateway keys before the squad rows disappear so no
	// untracked key survives the delete. S-222: best-effort — a gateway
	// outage must not block squad deletion (see deleteAgent).
	s.revokeLiveGatewayKeys(r.Context(), identities)
	if err := s.store.DeleteSquad(s.pendingUserAuditCtx(r, "squad.delete", "squad", squad.ID, squad.ID, nil), squad.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	for _, identity := range identities {
		_ = s.crWriter.DeleteAgentCredential(r.Context(), identity.CredentialRef)
		_ = s.crWriter.DeleteAgentCredential(r.Context(), identity.VirtualKeyRef)
	}
	w.WriteHeader(http.StatusNoContent)
}

// collectAgentIdentities gathers the identity rows for the given agents,
// skipping agents that have no identity yet.
func (s *Server) collectAgentIdentities(ctx context.Context, agents []*domain.Agent) ([]*domain.AgentIdentity, error) {
	identities := make([]*domain.AgentIdentity, 0, len(agents))
	for _, agent := range agents {
		identity, err := s.store.GetAgentIdentity(ctx, agent.ID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		identities = append(identities, identity)
	}
	return identities, nil
}

// revokeLiveGatewayKeys revokes the active gateway virtual keys held by
// the given identities. S-222: revocation is best-effort — failures are
// logged (with the identity id for later reconciliation) and never abort
// the surrounding delete flow.
func (s *Server) revokeLiveGatewayKeys(ctx context.Context, identities []*domain.AgentIdentity) {
	for _, identity := range identities {
		if identity.GatewayKeyStatus == domain.GatewayKeyActive && identity.GatewayKeyToken != "" {
			if err := s.llmGateway.RevokeAgentKey(ctx, identity.GatewayKeyToken); err != nil {
				slog.Warn("squad delete: llm gateway key revoke failed (continuing with delete)",
					"agent_id", identity.AgentID, "identity_id", identity.ID, "error", err)
			}
		}
	}
}

func (s *Server) createGrant(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	var req struct {
		GranteeType domain.GranteeType `json:"grantee_type"`
		GranteeID   string             `json:"grantee_id"`
		Permissions string             `json:"permissions"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.GranteeType != domain.GranteeUser && req.GranteeType != domain.GranteeAgent {
		writeError(w, http.StatusBadRequest, "bad_request", "grantee_type is invalid")
		return
	}
	req.GranteeID = strings.TrimSpace(req.GranteeID)
	if req.GranteeID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "grantee_id is required")
		return
	}
	if req.Permissions == "" {
		req.Permissions = "talk"
	}
	if req.GranteeType == domain.GranteeUser {
		if _, err := s.store.GetUser(r.Context(), req.GranteeID); err != nil {
			writeStorageError(w, err)
			return
		}
	} else if _, err := s.store.GetAgent(r.Context(), req.GranteeID); err != nil {
		writeStorageError(w, err)
		return
	}

	u := currentUser(r.Context())
	grant := &domain.AccessGrant{
		SquadID:     squad.ID,
		GranteeType: req.GranteeType,
		GranteeID:   req.GranteeID,
		Permissions: req.Permissions,
		GrantedBy:   u.ID,
	}
	// S-456: the audit entry commits with the grant, or neither does.
	ctx := s.pendingUserAuditCtx(r, "access_grant.create", "access_grant", req.GranteeID, squad.ID, nil)
	created, err := s.store.CreateGrant(ctx, grant)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) listGrants(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	grants, err := s.store.ListGrants(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, grants)
}

// listSquadWakeLatency returns wake-path latency events (S-87) for a squad,
// newest-first, with a nearest-rank percentile summary over e2e_ms — the
// SLO surface (target p95 < 20s). Query: since=RFC3339 (default 7 days),
// limit (default 500, max 2000).
func (s *Server) listSquadWakeLatency(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	since := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "since must be RFC3339")
			return
		}
		since = parsed.UTC()
	}
	limit := 500
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		if parsed > 2000 {
			parsed = 2000
		}
		limit = parsed
	}
	events, err := s.store.ListWakeLatency(r.Context(), squad.ID, since, limit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"since":   since,
		"events":  events,
		"summary": summarizeWakeLatency(events),
	})
}

// wakeLatencySummary is the aggregated SLO view over a set of wake events.
type wakeLatencySummary struct {
	Count           int     `json:"count"`
	ColdStarts      int     `json:"cold_starts"`
	P50E2EMs        float64 `json:"p50_e2e_ms"`
	P95E2EMs        float64 `json:"p95_e2e_ms"`
	P99E2EMs        float64 `json:"p99_e2e_ms"`
	MaxE2EMs        float64 `json:"max_e2e_ms"`
	P95QueueMs      float64 `json:"p95_queue_ms"`
	P95ScaleupMs    float64 `json:"p95_scaleup_ms"`
	P95ClaimDelayMs float64 `json:"p95_claim_delay_ms"`
	SloTargetMs     float64 `json:"slo_target_ms"`
	SloMet          bool    `json:"slo_met"`
}

const wakeLatencySLOTargetMs = 20_000 // S-87: p95 e2e < 20s (validate/adjust after first data)

func summarizeWakeLatency(events []*domain.WakeLatencyEvent) wakeLatencySummary {
	sum := wakeLatencySummary{SloTargetMs: wakeLatencySLOTargetMs}
	if len(events) == 0 {
		return sum
	}
	e2e := make([]float64, 0, len(events))
	queue := make([]float64, 0, len(events))
	scaleup := make([]float64, 0, len(events))
	claimDelay := make([]float64, 0, len(events))
	for _, e := range events {
		e2e = append(e2e, e.E2EMs)
		queue = append(queue, e.QueueMs)
		scaleup = append(scaleup, e.ScaleupMs)
		claimDelay = append(claimDelay, e.ClaimDelayMs)
		if e.ColdStart {
			sum.ColdStarts++
		}
	}
	sum.Count = len(events)
	sum.P50E2EMs = nearestRankPercentile(e2e, 0.50)
	sum.P95E2EMs = nearestRankPercentile(e2e, 0.95)
	sum.P99E2EMs = nearestRankPercentile(e2e, 0.99)
	sum.MaxE2EMs = nearestRankPercentile(e2e, 1.0)
	sum.P95QueueMs = nearestRankPercentile(queue, 0.95)
	sum.P95ScaleupMs = nearestRankPercentile(scaleup, 0.95)
	sum.P95ClaimDelayMs = nearestRankPercentile(claimDelay, 0.95)
	sum.SloMet = sum.P95E2EMs < wakeLatencySLOTargetMs
	return sum
}

// nearestRankPercentile returns the nearest-rank percentile of values
// (ceil(p*n)-th smallest, 1-based). Empty input returns 0.
func nearestRankPercentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)
	rank := int(math.Ceil(p * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func (s *Server) deleteGrant(w http.ResponseWriter, r *http.Request) {
	grant, err := s.store.GetGrant(r.Context(), chi.URLParam(r, "grantID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if _, ok := s.ensureSquadAccess(w, r, grant.SquadID, true); !ok {
		return
	}
	ctx := s.pendingUserAuditCtx(r, "access_grant.delete", "access_grant", grant.ID, grant.SquadID, nil)
	if err := s.store.RevokeGrant(ctx, grant.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// createAgentRequest is the POST body for createAgent.
type createAgentRequest struct {
	Name           string          `json:"name"`
	Role           string          `json:"role"`
	SystemPrompt   string          `json:"system_prompt"`
	Permissions    json.RawMessage `json:"permissions"`
	IdleTimeoutSec int             `json:"idle_timeout_sec"`
	// Storage (S-138): squad owners choose whether the agent gets a
	// durable workspace PVC and how large. storageClass is NOT accepted
	// here — platform-admin only (SKQUAD_STORAGE_CLASS).
	StorageEnabled *bool  `json:"storage_enabled"`
	StorageSize    string `json:"storage_size"`
	// S-170: optional primary model at creation. When set, the agent
	// is born bound AND with its runtime identity auto-provisioned —
	// no separate "Provision Identity" step. Omit it and the agent is
	// created unbound; identity can be provisioned later from the
	// agent screen once a model is bound.
	AIModelID string `json:"ai_model_id"`
	// Flavor (S-294): toolchain profile name, validated against the
	// configured flavor map. Empty/absent = "base" (platform default
	// agent image). Free-form image choice is NOT accepted here — the
	// flavor name is the tenant-facing surface.
	Flavor string `json:"flavor"`
	// S-298: optional per-agent task-subagent turn budget at creation.
	// Tri-state via raw JSON: absent/null = no override (platform
	// default 128 applies), integer 1..512 = per-agent override.
	TaskSubagentMaxTurns json.RawMessage `json:"task_subagent_max_turns,omitempty"`
	// S-439: optional per-agent chat tool budget at creation. Tri-state
	// like the turn budget: absent/null = platform default (8),
	// integer 2..128 = per-agent override.
	ChatMaxToolSteps json.RawMessage `json:"chat_max_tool_steps,omitempty"`
	// WP8 (0014): legacy "default_provider_id"/"default_model" are
	// accepted-and-discarded (decodeJSON rejects unknown fields, so
	// they are declared as blank fields). Model selection is via the
	// ai_model_id binding (ADR-0010 D4).
	LegacyDefaultProviderID json.RawMessage `json:"default_provider_id,omitempty"`
	LegacyDefaultModel      json.RawMessage `json:"default_model,omitempty"`
}

// validateCreateAgentRequest validates and normalises the decoded
// createAgent body. On invalid input it writes the HTTP error and
// returns false.
func validateCreateAgentRequest(w http.ResponseWriter, req *createAgentRequest) bool {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name is required")
		return false
	}
	// S-PROMPT WP2: fail closed at the create door too — an agent must not
	// be born with a forged or over-cap prompt.
	req.SystemPrompt = strings.TrimSpace(req.SystemPrompt)
	if req.SystemPrompt != "" {
		if _, _, failure := checkPromptDraft(promptcompo.TierAgent, req.SystemPrompt); failure != nil {
			writePromptFailure(w, failure)
			return false
		}
	}
	if len(req.Permissions) == 0 {
		req.Permissions = json.RawMessage(`[]`)
	}
	if req.IdleTimeoutSec < 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "idle_timeout_sec cannot be negative")
		return false
	}
	return true
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	var req createAgentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateCreateAgentRequest(w, &req) {
		return
	}
	// S-183: 0/unset means "follow the platform idle scale-to-zero
	// setting" — the deploy-time default is no longer baked into the row.
	// S-156: agent names are unique per user (across all their squads) and
	// immutable — the K8s Deployment name is derived from them.
	owner, err := s.store.GetUser(r.Context(), squad.OwnerID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !s.ensureAgentNameFree(w, r, squad, req.Name) {
		return
	}
	storageEnabled, storageSize, ok := s.resolveCreateAgentStorage(w, req.StorageEnabled, req.StorageSize)
	if !ok {
		return
	}
	// S-170: validate the requested primary model BEFORE creating the
	// row — a bad model must not produce a half-born agent.
	requestedModel := strings.TrimSpace(req.AIModelID)
	if requestedModel != "" && !s.validateCreateAgentModel(w, r, squad.OwnerID, requestedModel) {
		return
	}

	// S-298: parse the per-agent turn budget BEFORE creating the row —
	// a bad budget must not produce a half-born agent.
	turnBudget, err := parseTaskSubagentMaxTurns(req.TaskSubagentMaxTurns)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// S-439: same rule for the chat tool budget.
	chatBudget, err := parseChatMaxToolSteps(req.ChatMaxToolSteps)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	// S-294: resolve the flavor BEFORE creating the row — an unknown
	// flavor must not produce a half-born agent (same rule as the model).
	agentFlavor, err := s.resolveAgentFlavor(req.Flavor)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	agent := &domain.Agent{
		SquadID:        squad.ID,
		Name:           req.Name,
		Role:           req.Role,
		SystemPrompt:   strings.TrimSpace(req.SystemPrompt),
		Permissions:    req.Permissions,
		IdleTimeoutSec: req.IdleTimeoutSec,
		Status:         domain.AgentIdle,
		StorageEnabled: storageEnabled,
		StorageSize:    storageSize,
		AIModelID:      requestedModel,
		Flavor:         agentFlavor,
		// S-156: deterministic K8s Deployment name, fixed at creation.
		DeploymentName: agentDeploymentNameFor(ownerSlug(owner), req.Name),
		// S-298: nil = inherit the platform default (128).
		TaskSubagentMaxTurns: turnBudget,
		// S-439: nil = inherit the platform default (8).
		ChatMaxToolSteps: chatBudget,
	}
	createCtx := s.pendingUserAuditCtx(r, "agent.create", "agent", "", squad.ID, nil)
	if agent.SystemPrompt != "" {
		createCtx = storage.WithPromptRevision(createCtx, storage.PromptRevisionIntent{
			Scope:   domain.PromptScopeAgent,
			ScopeID: "", // store fills the new agent id into the revision
			SavedBy: currentUser(r.Context()).ID,
		})
	}
	created, err := s.store.CreateAgent(createCtx, agent)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// S-170: auto-provision the runtime identity when a primary model
	// was supplied. Creation is atomic from the caller's point of view:
	// if provisioning fails the agent row is rolled back so no agent
	// exists without the identity it can never use.
	if requestedModel != "" && !s.provisionIdentityOrRollback(w, r, created, squad) {
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// provisionIdentityOrRollback auto-provisions the runtime identity for
// a freshly created agent. On failure the agent row is rolled back and
// the HTTP error is written (returns false).
func (s *Server) provisionIdentityOrRollback(w http.ResponseWriter, r *http.Request, created *domain.Agent, squad *domain.Squad) bool {
	_, err := s.provisionAgentIdentity(s.pendingUserAuditCtx(r, "agent_identity.create", "agent_identity", "", squad.ID, nil), created, squad, currentUser(r.Context()).ID)
	if err == nil {
		return true
	}
	rollbackCtx := s.pendingUserAuditCtx(r, "agent.create_rollback", "agent", created.ID, squad.ID, json.RawMessage(fmt.Sprintf(`{"reason":%q}`, err.Error())))
	_ = s.store.DeleteAgent(rollbackCtx, created.ID)
	writeIdentityProvisionError(w, err)
	return false
}

// ensureAgentNameFree enforces S-156 name uniqueness (per user, across
// squads) for a new agent, writing the conflict response when taken.
func (s *Server) ensureAgentNameFree(w http.ResponseWriter, r *http.Request, squad *domain.Squad, name string) bool {
	existing, err := s.store.GetAgentByNameForOwner(r.Context(), squad.OwnerID, name)
	switch {
	case err != nil && !errors.Is(err, storage.ErrNotFound):
		writeStorageError(w, err)
		return false
	case existing == nil:
		return true
	}
	where := "another squad"
	if existing.SquadID == squad.ID {
		where = "this squad"
	}
	writeError(w, http.StatusConflict, "name_taken", "you already have an agent named "+existing.Name+" in "+where+"; agent names must be unique per user")
	return false
}

// resolveCreateAgentStorage validates the requested storage size and
// applies the platform default when storage is enabled without a size
// (S-189 split out of createAgent).
func (s *Server) resolveCreateAgentStorage(w http.ResponseWriter, enabledPtr *bool, rawSize string) (bool, string, bool) {
	storageEnabled := enabledPtr != nil && *enabledPtr
	storageSize := strings.TrimSpace(rawSize)
	if storageSize != "" {
		if err := s.validateStorageSize(storageSize); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return false, "", false
		}
	}
	if storageEnabled && storageSize == "" {
		storageSize = s.cfg.DefaultAgentStorageSize
	}
	return storageEnabled, storageSize, true
}

// validateCreateAgentModel checks the requested primary model against the
// owner's grants before the agent row exists (S-170: a bad model must
// not produce a half-born agent).
func (s *Server) validateCreateAgentModel(w http.ResponseWriter, r *http.Request, ownerID, requestedModel string) bool {
	granted, err := s.ownerGrantedModelIDs(r.Context(), ownerID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if _, err := s.resolveBindingModel(r.Context(), requestedModel, "ai_model_id", granted); err != nil {
		writeBindingError(w, err)
		return false
	}
	return true
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadAccessibleSquad(w, r)
	if !ok {
		return
	}
	agents, err := s.store.ListAgents(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	s.attachBrowserStates(r.Context(), squad.ID, agents...)
	writeJSON(w, http.StatusOK, agents)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAccessibleAgent(w, r)
	if !ok {
		return
	}
	s.attachBrowserStates(r.Context(), agent.SquadID, agent)
	writeJSON(w, http.StatusOK, agent)
}

// updateAgentRequest is the PATCH body for an agent (WP8 / 0014: legacy
// default_provider_id / default_model accepted-and-discarded, see agent
// create).
type updateAgentRequest struct {
	Name                    *string          `json:"name"`
	Role                    *string          `json:"role"`
	SystemPrompt            *string          `json:"system_prompt"`
	Permissions             *json.RawMessage `json:"permissions"`
	IdleTimeoutSec          *int             `json:"idle_timeout_sec"`
	LegacyDefaultProviderID json.RawMessage  `json:"default_provider_id,omitempty"`
	LegacyDefaultModel      json.RawMessage  `json:"default_model,omitempty"`
	// AI model binding (ADR-0010 D4). Pointer semantics: nil = leave
	// unchanged, "" = clear the slot, id = bind. A successful binding
	// change converges the agent's virtual key immediately (D5).
	AIModelID         *string `json:"ai_model_id"`
	FallbackAIModelID *string `json:"fallback_ai_model_id"`
	// Storage (S-138). Pointer semantics like the model bindings:
	// nil = leave unchanged. storageClass is not accepted (platform only).
	StorageEnabled *bool   `json:"storage_enabled"`
	StorageSize    *string `json:"storage_size"`
	// ThinkingLevel (S-178). Pointer semantics: nil = leave unchanged,
	// "" = unset (provider default), one of low|medium|high = set.
	ThinkingLevel *string `json:"thinking_level"`
	// Flavor (S-294). Pointer semantics: nil = leave unchanged, "" = back
	// to the default "base", a known name = switch profile. Changing it
	// re-resolves the Agent CR image; the operator rolls the pod.
	Flavor *string `json:"flavor"`
	// SelfApproveAllowed (S-291, ADR-0016 D2). Tri-state via raw JSON:
	// field absent = leave unchanged, null = clear the per-agent override
	// (inherit the squad's self_approve_default), true/false = set the
	// override. json.RawMessage is required because *bool cannot tell
	// "null" apart from "missing".
	SelfApproveAllowed json.RawMessage `json:"self_approve_allowed"`
	// TaskSubagentMaxTurns (S-298). Tri-state via raw JSON: field absent
	// = leave unchanged, null = clear the per-agent override (inherit
	// the platform default of 128), integer 1..512 = set the override.
	TaskSubagentMaxTurns json.RawMessage `json:"task_subagent_max_turns"`
	// ChatMaxToolSteps (S-439). Same tri-state as the turn budget:
	// absent = unchanged, null = clear (platform default of 8),
	// integer 2..128 = set the override.
	ChatMaxToolSteps json.RawMessage `json:"chat_max_tool_steps"`
}

// applyAgentScalarUpdates copies the non-binding scalar fields from the
// request onto the agent, returning a validation error (HTTP 400 message)
// when one is invalid. Extracted from updateAgent for cognitive
// complexity (S-126 / S3776).
func (s *Server) applyAgentScalarUpdates(agent *domain.Agent, req updateAgentRequest) error {
	// S-156: req.Name is deliberately NOT applied here — renames are
	// rejected up front in updateAgent (the Deployment name is derived
	// from the agent name).
	if req.Role != nil {
		agent.Role = *req.Role
	}
	if req.SystemPrompt != nil {
		agent.SystemPrompt = strings.TrimSpace(*req.SystemPrompt)
	}
	if req.Permissions != nil {
		agent.Permissions = *req.Permissions
	}
	if err := applyIdleTimeoutUpdate(agent, req.IdleTimeoutSec); err != nil {
		return err
	}
	if req.StorageEnabled != nil {
		agent.StorageEnabled = *req.StorageEnabled
	}
	if err := applyStorageSizeUpdate(agent, req.StorageSize, s.validateStorageSize); err != nil {
		return err
	}
	if err := applyThinkingLevelUpdate(agent, req.ThinkingLevel); err != nil {
		return err
	}
	if req.Flavor != nil {
		flavor, err := s.resolveAgentFlavor(*req.Flavor)
		if err != nil {
			return err
		}
		agent.Flavor = flavor
	}
	if err := applySelfApproveUpdate(agent, req.SelfApproveAllowed); err != nil {
		return err
	}
	if err := applyAgentBudgetUpdates(agent, req); err != nil {
		return err
	}
	if agent.StorageEnabled && agent.StorageSize == "" {
		agent.StorageSize = s.cfg.DefaultAgentStorageSize
	}
	return nil
}

// applyIdleTimeoutUpdate stages the per-agent idle timeout (S-183: 0
// clears the override and follows the platform setting; negative is
// invalid). S-189 split out of applyAgentScalarUpdates.
func applyIdleTimeoutUpdate(agent *domain.Agent, v *int) error {
	if v == nil {
		return nil
	}
	if *v < 0 {
		return errors.New("idle_timeout_sec cannot be negative")
	}
	agent.IdleTimeoutSec = *v
	return nil
}

// applyStorageSizeUpdate stages the per-agent storage size, running the
// supplied validator for non-empty values (S-189 split).
func applyStorageSizeUpdate(agent *domain.Agent, v *string, validate func(string) error) error {
	if v == nil {
		return nil
	}
	size := strings.TrimSpace(*v)
	if size != "" {
		if err := validate(size); err != nil {
			return err
		}
	}
	agent.StorageSize = size
	return nil
}

// applyThinkingLevelUpdate stages the S-178 thinking level. Empty string
// unsets it (provider default). S-189 split.
func applyThinkingLevelUpdate(agent *domain.Agent, v *string) error {
	if v == nil {
		return nil
	}
	level := strings.TrimSpace(*v)
	// 0082: thinking levels are model-defined tokens (GPT-6.1 Sol adds
	// xhigh/max; other providers may invent more). Format is validated
	// here; membership in the bound model's list is enforced at the
	// runtime gate (and in the UI, which only offers the model's set).
	if level != "" && !thinkingLevelValuePattern.MatchString(level) {
		return errors.New("thinking_level must be empty or a lowercase token (letters, digits, _ or -)")
	}
	agent.ThinkingLevel = level
	return nil
}

// applySelfApproveUpdate stages the S-291 (ADR-0016 D2) per-agent
// self-approval override. Raw-JSON tri-state: absent = leave unchanged,
// null = clear the override (inherit squad default), bool = set it.
func applySelfApproveUpdate(agent *domain.Agent, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		agent.SelfApproveAllowed = nil
		return nil
	}
	var allowed bool
	if err := json.Unmarshal(raw, &allowed); err != nil {
		return errors.New("self_approve_allowed must be true, false, or null (null clears the override)")
	}
	agent.SelfApproveAllowed = &allowed
	return nil
}

// parseTaskSubagentMaxTurns decodes the S-298 tri-state turn-budget
// JSON: absent/empty or null = no per-agent override (nil — the
// platform default of 128 applies); an integer in [1, 512] = the
// override. Anything else is a validation error. The 512 ceiling keeps
// a single nested run inside one wake's practical cost envelope.
func parseTaskSubagentMaxTurns(raw json.RawMessage) (*int, error) {
	return parseOptionalIntInRange(raw, "task_subagent_max_turns", 1, 512)
}

// parseChatMaxToolSteps decodes the S-439 per-agent chat tool budget:
// absent/empty or null = no override (the platform default of 8
// applies); an integer in [2, 128] = the override. 2 is the floor
// because the last step is always kept for the text answer, so 1
// would allow no tool call at all.
func parseChatMaxToolSteps(raw json.RawMessage) (*int, error) {
	return parseOptionalIntInRange(raw, "chat_max_tool_steps", 2, 128)
}

// parseOptionalIntInRange decodes a tri-state per-agent override:
// absent/empty or null = nil (no override); an integer in [lo, hi] =
// the override; anything else is a validation error naming field.
func parseOptionalIntInRange(raw json.RawMessage, field string, lo, hi int) (*int, error) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("%s must be an integer between %d and %d, or null (null clears the override)", field, lo, hi)
	}
	if n < lo || n > hi {
		return nil, fmt.Errorf("%s must be between %d and %d", field, lo, hi)
	}
	return &n, nil
}

// applyAgentBudgetUpdates stages the per-agent budgets (S-298 task turn
// budget, S-439 chat tool budget) from a PATCH.
func applyAgentBudgetUpdates(agent *domain.Agent, req updateAgentRequest) error {
	if err := applyTaskSubagentMaxTurnsUpdate(agent, req.TaskSubagentMaxTurns); err != nil {
		return err
	}
	return applyChatMaxToolStepsUpdate(agent, req.ChatMaxToolSteps)
}

// applyChatMaxToolStepsUpdate stages the S-439 per-agent chat tool
// budget. Field absent = leave unchanged; null = clear the override;
// integer = set it.
func applyChatMaxToolStepsUpdate(agent *domain.Agent, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	v, err := parseChatMaxToolSteps(raw)
	if err != nil {
		return err
	}
	agent.ChatMaxToolSteps = v
	return nil
}

// applyTaskSubagentMaxTurnsUpdate stages the S-298 per-agent
// task-subagent turn budget. Field absent = leave unchanged; null =
// clear the override (inherit the platform default); integer = set it.
func applyTaskSubagentMaxTurnsUpdate(agent *domain.Agent, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	v, err := parseTaskSubagentMaxTurns(raw)
	if err != nil {
		return err
	}
	agent.TaskSubagentMaxTurns = v
	return nil
}

// validateStorageSize enforces the S-138 front-door rules: a valid
// Kubernetes quantity, positive, and within the platform maximum
// (SKQUAD_MAX_AGENT_STORAGE, default 10Gi).
func (s *Server) validateStorageSize(raw string) error {
	max := strings.TrimSpace(s.cfg.MaxAgentStorage)
	if max == "" {
		max = "10Gi"
	}
	return domain.ValidateStorageSizeWithin(raw, max)
}

// applyAgentModelBinding validates and applies the requested primary /
// fallback model change to agent, converging the gateway virtual key
// before returning true. On any failure it writes the HTTP error response
// and returns false. Extracted from updateAgent for cognitive complexity
// (S-126 / S3776).
func (s *Server) applyAgentModelBinding(w http.ResponseWriter, r *http.Request, agent *domain.Agent, req updateAgentRequest) bool {
	newPrimary := agent.AIModelID
	if req.AIModelID != nil {
		newPrimary = strings.TrimSpace(*req.AIModelID)
	}
	newFallback := agent.FallbackAIModelID
	if req.FallbackAIModelID != nil {
		newFallback = strings.TrimSpace(*req.FallbackAIModelID)
	}
	if newPrimary == "" && newFallback != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "cannot keep a fallback model without a primary model")
		return false
	}
	if newFallback != "" && newFallback == newPrimary {
		// The store enforces this too (ErrConflict); surface it as a
		// clean 400 instead of leaking the constraint error.
		writeError(w, http.StatusBadRequest, "fallback_same_as_primary", "fallback_ai_model_id must differ from ai_model_id")
		return false
	}
	if !s.validateAgentBindingModels(w, r, agent.SquadID, newPrimary, newFallback) {
		return false
	}
	return s.convergeAgentBinding(w, r, agent, newPrimary, newFallback)
}

func (s *Server) validateAgentBindingModels(w http.ResponseWriter, r *http.Request, squadID, newPrimary, newFallback string) bool {
	squad, err := s.store.GetSquad(r.Context(), squadID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	granted, err := s.ownerGrantedModelIDs(r.Context(), squad.OwnerID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	type bindingSlot struct {
		id    string
		field string
	}
	for _, slot := range []bindingSlot{{newPrimary, "ai_model_id"}, {newFallback, "fallback_ai_model_id"}} {
		if slot.id == "" {
			continue
		}
		if _, err := s.resolveBindingModel(r.Context(), slot.id, slot.field, granted); err != nil {
			writeBindingError(w, err)
			return false
		}
	}
	return true
}

func (s *Server) convergeAgentBinding(w http.ResponseWriter, r *http.Request, agent *domain.Agent, newPrimary, newFallback string) bool {
	// Converge the virtual key BEFORE persisting so a gateway failure
	// aborts the mutation with the previous binding intact (same
	// ordering discipline the permission-set path used).
	prevPrimary, prevFallback := agent.AIModelID, agent.FallbackAIModelID
	agent.AIModelID, agent.FallbackAIModelID = newPrimary, newFallback
	if _, err := s.syncAgentGatewayKey(r.Context(), agent); err != nil {
		agent.AIModelID, agent.FallbackAIModelID = prevPrimary, prevFallback
		if writeBindingError(w, err) {
			return false
		}
		writeError(w, http.StatusBadGateway, "llm_gateway_unavailable", "failed to converge LLM gateway virtual key")
		return false
	}
	return true
}

func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request) {
	// S-133: platform admins may edit any agent, not only the owner.
	agent, ok := s.loadOwnedOrAdminAgent(w, r)
	if !ok {
		return
	}
	var req updateAgentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateAgentNameImmutable(w, agent, req.Name) {
		return
	}
	// S-PROMPT WP2: the agent tier gets the same sanitize + template-var +
	// budget battery as the other editable tiers before anything is applied.
	if req.SystemPrompt != nil {
		if _, _, failure := checkPromptDraft(promptcompo.TierAgent, strings.TrimSpace(*req.SystemPrompt)); failure != nil {
			writePromptFailure(w, failure)
			return
		}
	}
	// Captured before any mutation so a post-gateway persist failure can
	// roll the virtual key back to the pre-request binding.
	prevPrimary, prevFallback := agent.AIModelID, agent.FallbackAIModelID
	if err := s.applyAgentScalarUpdates(agent, req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	bindingTouched := false
	if req.AIModelID != nil || req.FallbackAIModelID != nil {
		if !s.applyAgentModelBinding(w, r, agent, req) {
			return
		}
		bindingTouched = true
	}

	agentCtx := s.pendingUserAuditCtx(r, "agent.update", "agent", agent.ID, agent.SquadID, nil)
	if req.SystemPrompt != nil {
		agentCtx = storage.WithPromptRevision(agentCtx, storage.PromptRevisionIntent{
			Scope:   domain.PromptScopeAgent,
			ScopeID: agent.ID,
			SavedBy: currentUser(r.Context()).ID,
		})
	}
	updated, err := s.store.UpdateAgent(agentCtx, agent)
	if err != nil {
		// If the binding converged at the gateway but the row failed to
		// persist, roll the key back to the previous binding best-effort;
		// the reconcile endpoint is the final repair path either way.
		if bindingTouched {
			agent.AIModelID, agent.FallbackAIModelID = prevPrimary, prevFallback
			_, _ = s.syncAgentGatewayKey(r.Context(), agent)
		}
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// validateAgentNameImmutable enforces S-156: the K8s Deployment name is
// derived from the agent name, so renames are rejected. Sending the same
// name back is a no-op.
func validateAgentNameImmutable(w http.ResponseWriter, agent *domain.Agent, raw *string) bool {
	if raw == nil {
		return true
	}
	name := strings.TrimSpace(*raw)
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name must not be empty")
		return false
	}
	if !strings.EqualFold(name, agent.Name) {
		writeError(w, http.StatusBadRequest, "name_immutable", "agent name cannot be changed after creation (it is bound to the Kubernetes deployment "+agent.DeploymentName+")")
		return false
	}
	return true
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	// S-133: platform admins may delete any agent (orphan cleanup), not only the owner.
	agent, ok := s.loadOwnedOrAdminAgent(w, r)
	if !ok {
		return
	}
	// Capture the credential refs before the row (and its cascaded identity
	// rows) disappears, so the Kubernetes secrets can be cleaned up after.
	identity, err := s.store.GetAgentIdentity(r.Context(), agent.ID)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		writeStorageError(w, err)
		return
	}
	// Revoke the live gateway key before the identity row disappears so no
	// untracked key survives the delete. S-222: revocation is best-effort —
	// a gateway hiccup must not block agent deletion. The credential refs
	// are already captured above, so k8s cleanup proceeds; an orphaned
	// gateway key is a reconcile problem, not a reason to fail the user's
	// delete with 502.
	if identity != nil && identity.GatewayKeyStatus == domain.GatewayKeyActive && identity.GatewayKeyToken != "" {
		if err := s.llmGateway.RevokeAgentKey(r.Context(), identity.GatewayKeyToken); err != nil {
			slog.Warn("agent delete: llm gateway key revoke failed (continuing with delete)",
				"agent_id", agent.ID, "identity_id", identity.ID, "error", err)
		}
	}
	if err := s.store.DeleteAgent(s.pendingUserAuditCtx(r, "agent.delete", "agent", agent.ID, agent.SquadID, nil), agent.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	// Best-effort: an orphaned credential secret must not block the delete.
	if identity != nil {
		_ = s.crWriter.DeleteAgentCredential(r.Context(), identity.CredentialRef)
		_ = s.crWriter.DeleteAgentCredential(r.Context(), identity.VirtualKeyRef)
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxInboxMessageChars caps one inbox message body (S-229: raised from
// 2000 to 10000 so agents can deliver substantial reports to the owner).
// The runtime tool defaults (send_inbox, notify_owner, send_message) and
// the seeded builtin-tool policies mirror this value — change them together.
const maxInboxMessageChars = 10000

const (
	maxInboxSubjectChars = 300
	maxInboxBodyChars    = 4000
)

// maxTaskThreadTurnChars caps one streamed working turn (S-183). Working
// narration is longer than an inbox ping but must not flood the thread or
// the messages table with megabyte "turns".
const maxTaskThreadTurnChars = 4000

// appendTaskThreadEvent writes a thread-only message for a task lifecycle
// event (S-181): created/assigned by the user, agent completion, agent
// block. The row is addressed to the task's assignee with task_id in the
// payload so the task-page thread (ListAgentMessageHistory filtered by
// task_id) renders it, and it is stored as DELIVERED so it never enters
// the agent's pending inbox — the agent learns about the task through the
// task wake path, not by re-processing its own thread. Best-effort: a
// failure is logged, never surfaced to the caller.
func (s *Server) appendTaskThreadEvent(ctx context.Context, task *domain.Task, fromType, fromID string, messageType domain.MessageType, text string) {
	if task == nil || task.AssigneeAgentID == "" {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	payload, err := json.Marshal(map[string]string{"message": text, "task_id": task.ID})
	if err != nil {
		return
	}
	if _, err := s.store.CreateMessage(ctx, &domain.Message{
		FromType:  fromType,
		FromID:    fromID,
		ToAgentID: task.AssigneeAgentID,
		SquadID:   task.SquadID,
		Type:      messageType,
		Payload:   payload,
		Status:    domain.MessageDelivered,
	}); err != nil {
		slog.Warn("task thread event failed", "task_id", task.ID, "from_type", fromType, "error", err)
	}
}

// appendTaskLifecycleEvent writes a thread-only lifecycle marker for a
// task (S-301 follow-up): "started" (on claim), "delegated" (the nested
// task-subagent hand-off), or "done" (on completion). The payload
// carries task_lifecycle + task_ref + task_title so the chat renders a
// thin divider (started/done) or a 🤖 Details chip (delegated) instead
// of a plain bubble. Thread-only and DELIVERED, exactly like
// appendTaskThreadEvent — it never enters the agent's pending inbox.
func (s *Server) appendTaskLifecycleEvent(ctx context.Context, task *domain.Task, fromType, fromID, lifecycle, text string) {
	if task == nil || task.AssigneeAgentID == "" {
		return
	}
	ref := ""
	if task.TaskNumber > 0 {
		ref = fmt.Sprintf("T-%d", task.TaskNumber)
	}
	payload, err := json.Marshal(map[string]string{
		"message":        text,
		"task_id":        task.ID,
		"task_lifecycle": lifecycle,
		"task_ref":       ref,
		"task_title":     task.Title,
	})
	if err != nil {
		return
	}
	if _, err := s.store.CreateMessage(ctx, &domain.Message{
		FromType:  fromType,
		FromID:    fromID,
		ToAgentID: task.AssigneeAgentID,
		SquadID:   task.SquadID,
		Type:      domain.MessageReply,
		Payload:   payload,
		Status:    domain.MessageDelivered,
	}); err != nil {
		slog.Warn("task lifecycle event failed", "task_id", task.ID, "lifecycle", lifecycle, "error", err)
	}
}

// notifyDelegationResult closes the loop for a task that was materialized from
// a delegate/handoff message: the requesting agent receives a reply carrying
// the completion summary, and the requesting squad's owner receives an inbox
// notification. Best-effort: failures never roll back the completion itself.
func (s *Server) notifyDelegationResult(ctx context.Context, task *domain.Task, completingAgent *domain.Agent, status, summary string) {
	if task.OriginMessageID == "" || task.CreatedByType != "agent" || task.CreatedByID == "" {
		return
	}
	source, err := s.store.GetAgent(ctx, task.CreatedByID)
	if err != nil || source.ID == completingAgent.ID {
		return
	}
	text := fmt.Sprintf("Delegated task %q finished with status %s. Summary: %s", task.Title, status, strings.TrimSpace(summary))
	payload, err := json.Marshal(map[string]string{"message": text, "task_id": task.ID, "task_status": status})
	if err != nil {
		return
	}
	if _, err := s.store.CreateMessage(ctx, &domain.Message{
		FromType:      "agent",
		FromID:        completingAgent.ID,
		ToAgentID:     source.ID,
		SquadID:       source.SquadID,
		Type:          domain.MessageReply,
		Payload:       payload,
		Status:        domain.MessagePending,
		CorrelationID: task.OriginMessageID,
	}); err == nil {
		_ = s.syncAgentStatusFromPendingWork(ctx, source.ID)
	}
	// S-317: the completion path already filed one task_completed inbox
	// message for the task squad's owner. When the requesting squad has
	// the same inbox recipient (same squad, or different squads sharing
	// one owner) the delegation copy would be a second message for the
	// same event — skip it. The agent-facing reply above still flows.
	if s.sameInboxOwner(ctx, source.SquadID, task.SquadID) {
		return
	}
	delegSubject, delegBody := taskNotifySubjectBody(task, completingAgent.Name, status, summary)
	s.notifySquadOwnerRich(ctx, ownerNotification{
		SquadID:     source.SquadID,
		Kind:        domain.InboxTaskCompleted,
		FromAgentID: completingAgent.ID,
		TaskID:      task.ID,
		Message:     fmt.Sprintf("Task %q delegated from agent %s finished with status %s", task.Title, source.Name, status),
		Subject:     delegSubject,
		Body:        delegBody,
	})
}

// sameInboxOwner reports whether two squads deliver inbox messages to the
// same human recipient (S-317). Inbox is keyed by user, not squad, so two
// squads with one owner would otherwise each file a message for a single
// task event. An unresolvable squad or empty owner counts as distinct —
// a missed duplicate is safer than a dropped notification.
func (s *Server) sameInboxOwner(ctx context.Context, squadID, otherSquadID string) bool {
	if squadID == otherSquadID {
		return true
	}
	a, err := s.store.GetSquad(ctx, squadID)
	if err != nil || a.OwnerID == "" {
		return false
	}
	b, err := s.store.GetSquad(ctx, otherSquadID)
	if err != nil || b.OwnerID == "" {
		return false
	}
	return a.OwnerID == b.OwnerID
}

// notifyDelegationBlocked informs the requesting squad's owner when a
// delegated task is blocked. Best-effort.
func (s *Server) notifyDelegationBlocked(ctx context.Context, task *domain.Task, blockingAgent *domain.Agent) {
	if task.OriginMessageID == "" || task.CreatedByType != "agent" || task.CreatedByID == "" {
		return
	}
	source, err := s.store.GetAgent(ctx, task.CreatedByID)
	if err != nil || source.ID == blockingAgent.ID {
		return
	}
	// S-317: same dedupe as the completion path — the block handler
	// already notified the task squad's owner.
	if s.sameInboxOwner(ctx, source.SquadID, task.SquadID) {
		return
	}
	delegSubject, delegBody := taskNotifySubjectBody(task, blockingAgent.Name, string(domain.TaskBlocked), task.Result)
	s.notifySquadOwnerRich(ctx, ownerNotification{
		SquadID:     source.SquadID,
		Kind:        domain.InboxActionRequired,
		FromAgentID: blockingAgent.ID,
		TaskID:      task.ID,
		Message:     fmt.Sprintf("Task %q delegated from agent %s was blocked by %s", task.Title, source.Name, blockingAgent.Name),
		Subject:     delegSubject,
		Body:        delegBody,
	})
}

// notifySquadOwner files an owner-facing inbox notification. It is best-effort
// by design: a notification failure must never fail the underlying task flow.
func (s *Server) notifySquadOwner(ctx context.Context, squadID string, kind domain.InboxKind, fromAgentID string, taskID string, message string) {
	s.notifySquadOwnerRich(ctx, ownerNotification{SquadID: squadID, Kind: kind, FromAgentID: fromAgentID, TaskID: taskID, Message: message})
}

// notifySquadOwnerRich (S-181) files an owner-facing inbox notification with
// an optional email-style subject and body alongside the legacy one-line
// message. Consumers that predate the richer payload keep reading Message;
// newer ones prefer Subject/Body. Best-effort like notifySquadOwner.
// ownerNotification carries the fields for one owner-facing inbox
// notification (S-189: params struct replaces the 8-arg signature).
type ownerNotification struct {
	SquadID     string
	Kind        domain.InboxKind
	FromAgentID string
	TaskID      string
	Message     string
	Subject     string
	Body        string
}

func (s *Server) notifySquadOwnerRich(ctx context.Context, n ownerNotification) {
	squadID, kind, fromAgentID, taskID, message, subject, body := n.SquadID, n.Kind, n.FromAgentID, n.TaskID, n.Message, n.Subject, n.Body
	squad, err := s.store.GetSquad(ctx, squadID)
	if err != nil || squad.OwnerID == "" {
		return
	}
	_, _ = s.store.CreateInboxMessage(ctx, &domain.InboxMessage{
		SquadID:     squadID,
		UserID:      squad.OwnerID,
		FromAgentID: fromAgentID,
		TaskID:      taskID,
		Kind:        kind,
		Message:     trimRunes(strings.TrimSpace(message), maxInboxMessageChars),
		Subject:     trimRunes(strings.TrimSpace(subject), maxInboxSubjectChars),
		Body:        trimRunes(strings.TrimSpace(body), maxInboxBodyChars),
	})
}

// taskNotifySubjectBody (S-181) builds the email-style subject/body for
// owner inbox notifications about a task reaching a terminal outcome.
// The subject is a one-line summary ("Task \"X\" is blocked because of
// …"), the body carries the key context plus a link to the task screen.
func taskNotifySubjectBody(task *domain.Task, agentName, status, summary string) (subject, body string) {
	oneLine := firstLine(summary, 140)
	switch status {
	case string(domain.TaskBlocked):
		if oneLine == "" {
			oneLine = "no reason was given"
		}
		subject = fmt.Sprintf("Task %q is blocked because of %s", task.Title, oneLine)
	case string(domain.TaskDone):
		if oneLine == "" {
			subject = fmt.Sprintf("Task %q completed", task.Title)
		} else {
			subject = fmt.Sprintf("Task %q completed: %s", task.Title, oneLine)
		}
	default:
		if oneLine == "" {
			subject = fmt.Sprintf("Task %q is now %s", task.Title, status)
		} else {
			subject = fmt.Sprintf("Task %q is now %s: %s", task.Title, status, oneLine)
		}
	}
	outcome := strings.TrimSpace(summary)
	if outcome == "" {
		outcome = "(no summary provided)"
	}
	taskPath := fmt.Sprintf("/squads/%s/tasks/%s", task.SquadID, task.ID)
	body = fmt.Sprintf(
		"Task: %s\nStatus: %s\nAgent: %s\nWhen: %s\n\n%s\n\nOpen the task: %s",
		task.Title, status, agentName, time.Now().UTC().Format(time.RFC3339), outcome, taskPath,
	)
	return trimRunes(subject, maxInboxSubjectChars), trimRunes(body, maxInboxBodyChars)
}

// firstLine returns the first non-empty line of text, truncated to max runes.
func firstLine(text string, max int) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimRunes(trimmed, max)
		}
	}
	return ""
}

func (s *Server) markInboxRead(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	updated, err := s.store.MarkInboxMessageRead(r.Context(), u.ID, chi.URLParam(r, "messageID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// notifyOwnerFromAgent lets an agent ask the squad owner for an action (for
// example approval to proceed). task_completed is server-emitted only.
func (s *Server) notifyOwnerFromAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message string `json:"message"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	message := trimRunes(strings.TrimSpace(req.Message), maxInboxMessageChars)
	if message == "" {
		writeError(w, http.StatusBadRequest, "bad_request", msgMessageRequired)
		return
	}
	principal := currentAgent(r.Context())
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if squad.OwnerID == "" {
		writeError(w, http.StatusNotFound, "not_found", "squad owner not found for notification")
		return
	}
	created, err := s.store.CreateInboxMessage(s.pendingAgentAuditCtx(r, principal.Agent.ID, "inbox.notify_owner", "inbox_message", "", principal.Agent.SquadID, nil), &domain.InboxMessage{
		SquadID:     principal.Agent.SquadID,
		UserID:      squad.OwnerID,
		FromAgentID: principal.Agent.ID,
		Kind:        domain.InboxActionRequired,
		Message:     message,
	})
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "squad owner not found for notification")
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) createAgentIdentity(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	squad, err := s.store.GetSquad(r.Context(), agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	u := currentUser(r.Context())
	// S-170: the heavy lifting lives in provisionAgentIdentity so the
	// create-agent path can auto-provision too. This handler is now the
	// manual/retry door (legacy agents created before auto-provisioning).
	created, err := s.provisionAgentIdentity(s.pendingUserAuditCtx(r, "agent_identity.create", "agent_identity", "", agent.SquadID, nil), agent, squad, u.ID)
	if err != nil {
		writeIdentityProvisionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// identityProvisionError tags which step of identity provisioning failed
// so HTTP handlers can preserve the exact status/code each step has
// always returned (S-170 refactor: the steps moved into
// provisionAgentIdentity, but their error contract did not change).
type identityProvisionError struct {
	step    string // credential | gateway | credential_secret | virtualkey_secret | store
	err     error
	message string
}

func (e *identityProvisionError) Error() string { return e.message }
func (e *identityProvisionError) Unwrap() error { return e.err }

// writeIdentityProvisionError maps a provisioning failure to the HTTP
// response the pre-refactor inline code produced.
func writeIdentityProvisionError(w http.ResponseWriter, err error) {
	var pe *identityProvisionError
	if !errors.As(err, &pe) {
		writeError(w, http.StatusInternalServerError, "internal", "identity provisioning failed")
		return
	}
	switch pe.step {
	case "gateway":
		if writeBindingError(w, pe.err) {
			return
		}
		writeError(w, http.StatusBadGateway, "llm_gateway_unavailable", msgGatewayKeyFailed)
	case "store":
		writeStorageError(w, pe.err)
	default:
		writeError(w, http.StatusInternalServerError, "internal", pe.message)
	}
}

// provisionAgentIdentity creates an agent's runtime identity end to end:
// control-plane credential, LLM gateway virtual key (allow-list derived
// from the agent's current model binding), the two projected Secrets, and
// the identity row. Partial secrets are cleaned up on failure; the caller
// decides whether to roll back the agent itself (createAgent does —
// S-170 auto-provisioning; the manual retry handler does not).
//
// The passed ctx should carry the pending audit intent for the identity
// creation so the row and its audit commit together.
func (s *Server) provisionAgentIdentity(ctx context.Context, agent *domain.Agent, squad *domain.Squad, userID string) (*domain.AgentIdentity, error) {
	identity := &domain.AgentIdentity{
		AgentID:        agent.ID,
		CredentialRef:  generatedCredentialRef(squad.Namespace, agent.ID),
		CredentialHash: "",
		VirtualKeyRef:  generatedVirtualKeyRef(squad.Namespace, agent.ID),
		CreatedBy:      userID,
	}
	credential, err := generateCredential()
	if err != nil {
		return nil, &identityProvisionError{step: "credential", err: err, message: "failed to generate agent credential"}
	}
	virtualKey, keyToken, err := s.provisionAgentVirtualKey(ctx, agent)
	if err != nil {
		return nil, &identityProvisionError{step: "gateway", err: err, message: msgGatewayKeyFailed}
	}
	identity.CredentialHash = hashCredential(credential)
	identity.GatewayKeyToken = keyToken
	identity.GatewayKeyStatus = domain.GatewayKeyActive
	if err := s.crWriter.WriteAgentCredential(ctx, identity.CredentialRef, agent.ID, credential); err != nil {
		return nil, &identityProvisionError{step: "credential_secret", err: err, message: "failed to write agent credential secret"}
	}
	if err := s.crWriter.WriteAgentCredential(ctx, identity.VirtualKeyRef, agent.ID, virtualKey); err != nil {
		_ = s.crWriter.DeleteAgentCredential(ctx, identity.CredentialRef)
		return nil, &identityProvisionError{step: "virtualkey_secret", err: err, message: "failed to write agent virtual-key secret"}
	}
	created, err := s.store.CreateAgentIdentity(ctx, identity)
	if err != nil {
		_ = s.crWriter.DeleteAgentCredential(ctx, identity.CredentialRef)
		_ = s.crWriter.DeleteAgentCredential(ctx, identity.VirtualKeyRef)
		return nil, &identityProvisionError{step: "store", err: err, message: "failed to persist agent identity"}
	}
	return created, nil
}

func (s *Server) rotateAgentIdentity(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	squad, err := s.store.GetSquad(r.Context(), agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	existing, err := s.store.GetAgentIdentity(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	credential, err := generateCredential()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to generate agent credential")
		return
	}
	virtualKey, keyToken, err := s.provisionAgentVirtualKey(r.Context(), agent)
	if err != nil {
		if writeBindingError(w, err) {
			return
		}
		writeError(w, http.StatusBadGateway, "llm_gateway_unavailable", msgGatewayKeyFailed)
		return
	}
	credentialRef := generatedCredentialRef(squad.Namespace, agent.ID)
	virtualKeyRef := generatedVirtualKeyRef(squad.Namespace, agent.ID)
	if err := s.crWriter.WriteAgentCredential(r.Context(), credentialRef, agent.ID, credential); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to write agent credential secret")
		return
	}
	if err := s.crWriter.WriteAgentCredential(r.Context(), virtualKeyRef, agent.ID, virtualKey); err != nil {
		_ = s.crWriter.DeleteAgentCredential(r.Context(), credentialRef)
		writeError(w, http.StatusInternalServerError, "internal", "failed to write agent virtual-key secret")
		return
	}
	identity, err := s.store.RotateAgentIdentity(s.pendingUserAuditCtx(r, "agent_identity.rotate", "agent_identity", "", agent.SquadID, nil), agent.ID, credentialRef, hashCredential(credential), virtualKeyRef)
	if err != nil {
		_ = s.crWriter.DeleteAgentCredential(r.Context(), credentialRef)
		_ = s.crWriter.DeleteAgentCredential(r.Context(), virtualKeyRef)
		writeStorageError(w, err)
		return
	}
	if updated, err := s.store.SetAgentIdentityGatewayKey(r.Context(), agent.ID, keyToken, domain.GatewayKeyActive); err != nil {
		s.recordUserAudit(r, "agent_identity.gateway_key_record_stale", "agent_identity", identity.ID, agent.SquadID, nil)
	} else {
		identity = updated
	}
	_ = s.crWriter.DeleteAgentCredential(r.Context(), existing.CredentialRef)
	_ = s.crWriter.DeleteAgentCredential(r.Context(), existing.VirtualKeyRef)
	writeJSON(w, http.StatusOK, identity)
}

func (s *Server) gatewayConfigured() bool {
	return s.cfg != nil && s.cfg.LiteLLMAdminURL != "" && s.cfg.LiteLLMMasterKey != ""
}

func (s *Server) provisionAgentVirtualKey(ctx context.Context, agent *domain.Agent) (string, string, error) {
	req := GatewayKeyRequest{AgentID: agent.ID, SquadID: agent.SquadID}
	if s.gatewayConfigured() {
		models, primary, fallback, err := s.boundModelAllowList(ctx, agent)
		if err != nil {
			return "", "", err
		}
		req.Models = models
		req.PrimaryModel = primary
		req.FallbackModel = fallback
	}
	return s.llmGateway.ProvisionAgentKey(ctx, req)
}

// ownerGrantedModelIDs returns the set of AI model IDs granted to a user
// (ADR-0010 D3: grants follow people; the agent's authorisation boundary
// is its squad owner's grant set).
func (s *Server) ownerGrantedModelIDs(ctx context.Context, userID string) (map[string]bool, error) {
	grants, err := s.store.ListUserModelGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(grants))
	for _, g := range grants {
		set[g.AIModelID] = true
	}
	return set, nil
}

// resolveBindingModel validates one bound model id: it must exist, be
// granted to the agent's owner, and still be active. field names the
// offending agent column so the error message is actionable.
func (s *Server) resolveBindingModel(ctx context.Context, modelID, field string, granted map[string]bool) (*domain.AIModel, error) {
	model, err := s.store.GetAIModel(ctx, modelID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, fmt.Errorf(errWrapFormat, errModelNotFound, field)
	}
	if err != nil {
		return nil, err
	}
	if !granted[modelID] {
		return nil, fmt.Errorf(errWrapFormat, errModelNotGranted, field)
	}
	if model.Status != domain.ResourceActive {
		return nil, fmt.Errorf(errWrapFormat, errModelDeprecated, field)
	}
	return model, nil
}

// boundModelAllowList resolves the agent's primary+fallback binding into the
// LiteLLM virtual-key allow-list (ADR-0010 D5: the grant compiles into the
// key; the runtime never re-checks grants).
//
// ⚠️ CRITICAL INVARIANT: whenever a fallback is bound, the returned allow-
// list MUST contain BOTH the primary and the fallback model names. If the
// key were provisioned with only [primary], the fallback would fail
// authorisation at the gateway at the exact moment it is needed — during a
// primary outage — turning an availability feature into an auth failure.
// Never filter the fallback out of this list (covered explicitly by
// TestBoundKeyContainsPrimaryAndFallback).
func (s *Server) boundModelAllowList(ctx context.Context, agent *domain.Agent) ([]string, string, string, error) {
	if strings.TrimSpace(agent.AIModelID) == "" {
		return nil, "", "", errModelNotBound
	}
	squad, err := s.store.GetSquad(ctx, agent.SquadID)
	if err != nil {
		return nil, "", "", err
	}
	granted, err := s.ownerGrantedModelIDs(ctx, squad.OwnerID)
	if err != nil {
		return nil, "", "", err
	}
	primary, err := s.resolveBindingModel(ctx, agent.AIModelID, "ai_model_id", granted)
	if err != nil {
		return nil, "", "", err
	}
	models := []string{primary.ModelName}
	fallbackName := ""
	if strings.TrimSpace(agent.FallbackAIModelID) != "" {
		fallback, err := s.resolveBindingModel(ctx, agent.FallbackAIModelID, "fallback_ai_model_id", granted)
		if err != nil {
			return nil, "", "", err
		}
		fallbackName = fallback.ModelName
		// Distinct IDs can still share a model name across providers; the
		// allow-list is a set of names, so only append a distinct one.
		if fallbackName != primary.ModelName {
			models = append(models, fallbackName)
		}
	}
	return models, primary.ModelName, fallbackName, nil
}

// syncAgentGatewayKey converges an agent's LiteLLM virtual key to its
// current model binding (ADR-0010 D5) in every direction: primary changed,
// fallback added, fallback removed, or fully unbound. It is idempotent and
// used by the agent-binding PATCH, the admin reconcile endpoint, and
// provider deprecation. Returns the action taken:
// "none"|"updated"|"revoked"|"provisioned".
func (s *Server) syncAgentGatewayKey(ctx context.Context, agent *domain.Agent) (string, error) {
	identity, err := s.store.GetAgentIdentity(ctx, agent.ID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return "none", nil
		}
		return "", err
	}
	hasKey := identity.GatewayKeyStatus == domain.GatewayKeyActive && identity.GatewayKeyToken != ""

	models, primary, fallback, bindErr := s.boundModelAllowList(ctx, agent)
	if bindErr != nil {
		return s.convergeUnboundGatewayKey(ctx, agent, identity, hasKey, bindErr)
	}

	keyReq := GatewayKeyRequest{
		AgentID:       agent.ID,
		SquadID:       agent.SquadID,
		Models:        models,
		PrimaryModel:  primary,
		FallbackModel: fallback,
	}
	if hasKey {
		// Always rewrite the allow-list so primary changes, fallback adds
		// and fallback removals all converge (the gateway update is cheap
		// and idempotent).
		if err := s.llmGateway.UpdateAgentKey(ctx, identity.GatewayKeyToken, keyReq); err != nil {
			return "", err
		}
		return "updated", nil
	}
	squad, err := s.store.GetSquad(ctx, agent.SquadID)
	if err != nil {
		return "", err
	}
	return s.provisionOrAdoptGatewayKey(ctx, agent, squad, keyReq)
}

// provisionOrAdoptGatewayKey issues a fresh virtual key for an agent that
// has none recorded, or adopts the key that already exists at the gateway.
//
// LiteLLM enforces unique key aliases ("skquad-agent-<agentID>"). When the
// identity row shows no active token but the gateway still holds the key
// for that alias — the legacy/stuck state that triggered S-129 — a plain
// /key/generate fails with 400 "alias already exists", which previously
// aborted the binding PATCH with 502 and left the new binding
// unpersisted. Adopting the existing key (rewrite its allow-list, record
// its token) makes provisioning idempotent so the rebind succeeds.
func (s *Server) provisionOrAdoptGatewayKey(ctx context.Context, agent *domain.Agent, squad *domain.Squad, keyReq GatewayKeyRequest) (string, error) {
	alias := fmt.Sprintf("skquad-agent-%s", agent.ID)
	if existing, found, ferr := s.llmGateway.FindKeyByAlias(ctx, alias); ferr == nil && found {
		return s.adoptGatewayKey(ctx, agent, existing, keyReq)
	}
	key, token, err := s.llmGateway.ProvisionAgentKey(ctx, keyReq)
	if err != nil {
		// A concurrent provision may have created the key between the
		// pre-check and the generate; adopt it rather than failing.
		if existing, found, ferr := s.llmGateway.FindKeyByAlias(ctx, alias); ferr == nil && found {
			return s.adoptGatewayKey(ctx, agent, existing, keyReq)
		}
		return "", err
	}
	ref := generatedVirtualKeyRef(squad.Namespace, agent.ID)
	if err := s.crWriter.WriteAgentCredential(ctx, ref, agent.ID, key); err != nil {
		_ = s.llmGateway.RevokeAgentKey(ctx, token)
		return "", err
	}
	if _, err := s.store.SetAgentIdentityGatewayKey(ctx, agent.ID, token, domain.GatewayKeyActive); err != nil {
		_ = s.llmGateway.RevokeAgentKey(ctx, token)
		_ = s.crWriter.DeleteAgentCredential(ctx, ref)
		return "", err
	}
	return "provisioned", nil
}

// adoptGatewayKey converges an already-existing gateway key (identified by
// its token) onto the agent's current binding and records the token so the
// identity row stops claiming "none". The full secret is not recoverable
// from the gateway, so the k8s credential secret is left untouched — it
// already holds the runtime key from the original provisioning.
func (s *Server) adoptGatewayKey(ctx context.Context, agent *domain.Agent, token string, keyReq GatewayKeyRequest) (string, error) {
	if err := s.llmGateway.UpdateAgentKey(ctx, token, keyReq); err != nil {
		return "", err
	}
	if _, err := s.store.SetAgentIdentityGatewayKey(ctx, agent.ID, token, domain.GatewayKeyActive); err != nil {
		return "", err
	}
	return "adopted", nil
}

// convergeUnboundGatewayKey decides what to do with a gateway key when the
// agent's model binding failed. An unbound agent must not keep a live key:
// convergence here means revoke. Other binding failures (not found / not
// granted / deprecated) refuse convergence so the operator sees the precise
// error instead of a silently revoked or stale key; WP4's force cascade
// owns grant-revocation cleanup.
func (s *Server) convergeUnboundGatewayKey(ctx context.Context, agent *domain.Agent, identity *domain.AgentIdentity, hasKey bool, bindErr error) (string, error) {
	if !errors.Is(bindErr, errModelNotBound) {
		return "", bindErr
	}
	if !hasKey {
		return "none", nil
	}
	if err := s.llmGateway.RevokeAgentKey(ctx, identity.GatewayKeyToken); err != nil {
		return "", err
	}
	if _, err := s.store.SetAgentIdentityGatewayKey(ctx, agent.ID, identity.GatewayKeyToken, domain.GatewayKeyRevoked); err != nil {
		return "", err
	}
	return "revoked", nil
}

func (s *Server) listAgentPermissions(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentForSettingsRead(w, r)
	if !ok {
		return
	}
	perms, err := s.store.ListAgentPermissions(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writePermissionsETag(w, perms)
	writeJSON(w, http.StatusOK, perms)
}

// agentPermissionRequest is one grant entry in the setAgentPermissions body.
// Constraints (TG-2) optionally narrow the resource's policy_ceiling for
// this agent; they are validated against the ceiling (no-escalation
// invariant) before anything is written.
type agentPermissionRequest struct {
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	Constraints  json.RawMessage `json:"constraints"`
}

// buildAgentPermissions validates the requested grant entries and builds the
// deduplicated permission set for the agent. On the first invalid entry it
// writes the corresponding HTTP error and returns ok=false.
func (s *Server) buildAgentPermissions(ctx context.Context, w http.ResponseWriter, agent *domain.Agent, req []agentPermissionRequest, u *domain.User) ([]domain.AgentPermission, bool) {
	perms := make([]domain.AgentPermission, 0, len(req))
	seen := map[string]bool{}
	for _, item := range req {
		// ADR-0010 / S-107: the old door is closed. ai_provider grants are
		// replaced by user-level AI Model grants; give the operator an
		// actionable error instead of a generic invalid-type rejection.
		if strings.TrimSpace(item.ResourceType) == string(domain.ResAIProvider) {
			writeError(w, http.StatusBadRequest, "provider_not_grantable",
				"ai_provider is no longer grantable to agents; grant AI Models to the user instead (Settings \u2192 AI Models)")
			return nil, false
		}
		typ, ok := resourceTypeFromString(item.ResourceType)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "resource_type is invalid")
			return nil, false
		}
		resourceID := strings.TrimSpace(item.ResourceID)
		if resourceID == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "resource_id is required")
			return nil, false
		}
		if err := s.ensureRegistryResourceExists(ctx, typ, resourceID); err != nil {
			writeStorageError(w, err)
			return nil, false
		}
		// TG-2 no-escalation invariant: grant constraints must be a
		// subset of the resource's policy_ceiling. Reject with the full
		// structured violation list before any write happens.
		if !s.validateGrantConstraints(ctx, w, typ, resourceID, item.Constraints) {
			return nil, false
		}
		key := string(typ) + ":" + resourceID
		if seen[key] {
			continue
		}
		seen[key] = true
		perms = append(perms, domain.AgentPermission{
			AgentID:      agent.ID,
			ResourceType: typ,
			ResourceID:   resourceID,
			GrantedBy:    u.ID,
			Constraints:  item.Constraints,
		})
	}
	return perms, true
}

// validateGrantConstraints enforces the TG-2 no-escalation invariant
// for one grant entry. Returns false when the request was answered.
func (s *Server) validateGrantConstraints(ctx context.Context, w http.ResponseWriter, typ domain.ResourceType, resourceID string, constraints json.RawMessage) bool {
	if len(constraints) == 0 || string(constraints) == "{}" {
		return true
	}
	resource, err := s.store.GetResource(ctx, typ, resourceID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if gv := grantConstraintViolations(resource, constraints); len(gv) > 0 {
		writeViolations(w, codeGrantEscalation, msgGrantEscalation, gv)
		return false
	}
	return true
}

// Error code and message for grant constraints that fail the TG-2
// no-escalation check. Shared by PUT /agents/{id}/permissions and
// POST /grant-requests (S-391) so clients see one 400 shape.
const (
	codeGrantEscalation = "grant_escalation"
	msgGrantEscalation  = "grant constraints exceed the resource policy ceiling (no-escalation invariant)"
)

// grantConstraintViolations checks one grant's constraints against the
// resource's current policy_ceiling (TG-2 no-escalation invariant). Empty
// constraints ("" or {}) inherit the ceiling and always pass. Every path
// that writes agent_permissions.constraints runs this first: the
// permissions PUT and grant-request materialization (S-391).
//
// The store runs the same check again under the resource row lock
// (S-389), so this one is the fast answer, not the one that holds.
func grantConstraintViolations(resource *domain.RegistryResource, constraints json.RawMessage) egresspolicy.Violations {
	return egresspolicy.GrantViolations(string(resource.Type), resource.EndpointConfig, resource.PolicyCeiling, constraints)
}

// PUT /api/v1/agents/{agentID}/permissions replaces the agent's grant set.
// S-385: If-Match with the ETag from GET /permissions makes it a
// compare-and-set (412 precondition_failed when the set changed since);
// "*" matches any set. Without If-Match the write goes through unless
// SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH is set (then 428).
func (s *Server) setAgentPermissions(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" {
		metrics.PermissionsPutWithoutIfMatch.Inc()
	}
	if ifMatch == "" && s.cfg.PermissionsRequireIfMatch {
		writeError(w, http.StatusPreconditionRequired, "precondition_required",
			"If-Match with the grant set's ETag (from GET /permissions) is required")
		return
	}
	var req []agentPermissionRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	u := currentUser(r.Context())
	perms, ok := s.buildAgentPermissions(r.Context(), w, agent, req, u)
	if !ok {
		return
	}
	// S-390 (ADR-0023 D6): an explicit add/drop of system-web carries the
	// web_fetch built-in grant with it (store, same transaction); record
	// that in the audit entry.
	webChange, err := s.systemWebPermissionsChange(r, agent.ID, perms)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// ADR-0010 D5: agent permissions no longer decide the LLM allow-list —
	// the agent's model binding does. This endpoint must NOT touch the virtual
	// key; key convergence for binding changes happens in the agent PATCH
	// handler and the admin reconcile endpoint.
	meta := map[string]any{"count": len(perms)}
	if webChange != "" {
		meta["builtin_web_fetch"] = webChange
	}
	if ifMatch != "" {
		meta["if_match"] = true
	}
	metadata, _ := json.Marshal(meta)
	// The audit entry is written in the store's transaction, so a write
	// refused by the version check leaves none.
	ctx := s.pendingUserAuditCtx(r, "agent_permissions.set", "agent", agent.ID, agent.SquadID, metadata)
	if err := s.store.SetAgentPermissionsIfMatch(ctx, agent.ID, perms, permissionsIfMatch(ifMatch)); err != nil {
		if errors.Is(err, storage.ErrPreconditionFailed) {
			writeError(w, http.StatusPreconditionFailed, "precondition_failed",
				"the agent's grants changed since they were read; reload them and apply the change again")
			return
		}
		writeStorageError(w, err)
		return
	}
	current, err := s.store.ListAgentPermissions(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writePermissionsETag(w, current)
	writeJSON(w, http.StatusOK, current)
}

// permissionsIfMatch is the store's version check for an If-Match header:
// nil (no check) when the header is absent or "*" (the agent exists, so
// any set matches), otherwise a match against the tag list.
func permissionsIfMatch(ifMatch string) func(string) bool {
	if ifMatch == "" || ifMatch == "*" {
		return nil
	}
	return func(etag string) bool { return etagListMatches(ifMatch, etag) }
}

// writePermissionsETag sets the grant set's version (S-385) on a
// GET or PUT /permissions answer.
func writePermissionsETag(w http.ResponseWriter, perms []*domain.AgentPermission) {
	w.Header().Set("ETag", `"`+domain.AgentPermissionsETag(perms)+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
}

func (s *Server) ensureRegistryResourceExists(ctx context.Context, typ domain.ResourceType, resourceID string) error {
	_, err := s.store.GetResource(ctx, typ, resourceID)
	return err
}

func (s *Server) getBoard(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadAccessibleSquad(w, r)
	if !ok {
		return
	}
	board, err := s.store.GetBoard(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	tasks, err := s.store.ListTasks(r.Context(), board.ID, "")
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// Tasks carry no lease columns of their own; the live execution attempt is a
	// separate row. Attach it here so one board request is enough for clients to
	// show what agents are working on right now.
	executions, err := s.store.ListBoardTaskExecutions(r.Context(), board.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	attachExecutionState(tasks, executions)
	// S-278: annotate each task with its unfinished-dependency count so
	// the board can render the blocked badge in one round trip.
	if counts, err := s.store.BlockedCountsByBoard(r.Context(), board.ID); err == nil {
		for _, t := range tasks {
			t.BlockedByCount = counts[t.ID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"board": board,
		"tasks": tasks,
	})
}

// attachExecutionState stamps each task with its newest active execution
// attempt. Tasks without an attempt keep zero values, which clients read as
// "not in flight".
func attachExecutionState(tasks []*domain.Task, executions []*domain.TaskExecution) {
	newest := make(map[string]*domain.TaskExecution, len(executions))
	for _, exec := range executions {
		if exec == nil {
			continue
		}
		current, ok := newest[exec.TaskID]
		if !ok || exec.StartedAt.After(current.StartedAt) {
			newest[exec.TaskID] = exec
		}
	}
	for _, task := range tasks {
		if task == nil {
			continue
		}
		exec, ok := newest[task.ID]
		if !ok {
			continue
		}
		task.ExecutionID = exec.ID
		task.WorkerID = exec.WorkerID
		task.LeaseExpiresAt = exec.LeaseExpiresAt
		task.PromptSHA = exec.PromptSHA
		// FencingToken is deliberately not copied: it authorises runtime
		// heartbeat/complete calls, so it belongs to the claiming worker and must
		// not leak to everyone who can read the board.
	}
}

func (s *Server) getSquadMetering(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}
	usage, err := s.store.SumMetering(r.Context(), squad.ID, "", time.Time{})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) getAgentMetering(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedOrAdminAgent(w, r)
	if !ok {
		return
	}
	// S-169: optional ?since=<RFC3339> restricts the sum (month-to-date
	// spend chip). Absent = lifetime, preserving the old contract.
	since := time.Time{}
	if raw := r.URL.Query().Get("since"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_since", "since must be an RFC3339 timestamp")
			return
		}
		since = parsed
	}
	usage, err := s.store.SumMetering(r.Context(), "", agent.ID, since)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) getMeteringSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	usage, err := s.store.SumMetering(r.Context(), "", "", time.Time{})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

type gatewayMeteringRequest struct {
	Status       string    `json:"status"`
	AgentID      string    `json:"agent_id"`
	SquadID      string    `json:"squad_id"`
	TaskID       string    `json:"task_id"`
	ProviderID   string    `json:"provider_id"`
	Model        string    `json:"model"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	Cost         float64   `json:"cost"`
	Currency     string    `json:"currency"`
	Error        string    `json:"error"`
	Timestamp    time.Time `json:"timestamp"`
	// ModelUsed names the model that actually served the call when the
	// reporter knows it (WP5 / ADR-0010 Risk 3). The gateway callback
	// currently reports only the requested model, so this is optional and
	// falls back to Model at ingest.
	ModelUsed string `json:"model_used"`
	// Alert carries a gateway-raised alert signal, e.g.
	// "upstream_auth_failure" for upstream 401/403 (ADR-0010 D7: fall
	// back AND alert so a dead key never runs silently on fallback).
	Alert string `json:"alert"`
}

// validateGatewayMeteringRequest normalises and validates the required
// fields of a gateway metering callback. On failure it writes the HTTP
// error and returns false. Extracted from ingestGatewayMetering for
// cognitive complexity (S-126 / S3776).
func validateGatewayMeteringRequest(w http.ResponseWriter, req *gatewayMeteringRequest) bool {
	req.Status = strings.TrimSpace(req.Status)
	if req.Status == "" {
		req.Status = "success"
	}
	if req.Status != "success" && req.Status != "failure" {
		writeError(w, http.StatusBadRequest, "bad_request", "status must be success or failure")
		return false
	}
	if req.AgentID == "" || req.SquadID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "agent_id and squad_id are required")
		return false
	}
	return true
}

// recordGatewayFailureAudit records the failure audit event plus, when
// the gateway raised an alert, the dedicated upstream-auth alert event
// (ADR-0010 D7: fall back AND alert so a dead key never runs silently on
// fallback). Extracted from ingestGatewayMetering (S-126 / S3776).
func (s *Server) recordGatewayFailureAudit(ctx context.Context, req gatewayMeteringRequest, metadata []byte) {
	_ = s.recordSystemAudit(ctx, "llm.failure", "agent", req.AgentID, req.SquadID, metadata)
	if req.Alert == "" {
		return
	}
	// Loud alert per ADR-0010 D7: the gateway fell back past an
	// upstream auth failure. Dedicated audit action so it is
	// greppable independently of ordinary LLM failures.
	alertMeta, _ := json.Marshal(map[string]any{"alert": req.Alert, "error": trimRunes(req.Error, 512), "model": req.Model})
	_ = s.recordSystemAudit(ctx, "llm.upstream_auth_alert", "agent", req.AgentID, req.SquadID, alertMeta)
}

// meteringPricingSnapshot is the event-time pricing resolved for a
// metering event. When Snapshot is false the reporter-supplied cost is
// kept and no rates are recorded, so the gap stays visible rather than
// fabricated (WP5 / ADR-0010 D8 + Risk 3).
type meteringPricingSnapshot struct {
	Cost                 float64
	RateInputPer1M       *float64
	RateCachedInputPer1M *float64
	RateCacheWritePer1M  *float64
	RateOutputPer1M      *float64
	Snapshot             bool
	// ProviderID is the owning provider of the resolved AI model, used
	// to stamp metering events that arrive without provider linkage
	// (S-238). Empty when no model resolves.
	ProviderID string
}

// resolveMeteringPricing snapshots the pricing of the model that served
// the call. Extracted from ingestGatewayMetering for cognitive
// complexity (S-126 / S3776).
func (s *Server) resolveMeteringPricing(ctx context.Context, agent *domain.Agent, modelUsed string, req gatewayMeteringRequest) meteringPricingSnapshot {
	snap := meteringPricingSnapshot{Cost: req.Cost}
	if modelUsed == "" {
		return snap
	}
	model, ok := s.resolveMeteringModel(ctx, agent, modelUsed)
	if !ok {
		return snap
	}
	snap.ProviderID = model.ProviderID
	pricing, err := domain.ParseModelPricing(model.Pricing)
	if err != nil || pricing == nil {
		return snap
	}
	snap.Cost = pricing.CostFor(req.InputTokens, req.OutputTokens)
	snap.RateInputPer1M = &pricing.InputPer1M
	snap.RateCachedInputPer1M = &pricing.CachedInputPer1M
	snap.RateCacheWritePer1M = &pricing.CacheWritePer1M
	snap.RateOutputPer1M = &pricing.OutputPer1M
	snap.Snapshot = true
	return snap
}

func (s *Server) ingestGatewayMetering(w http.ResponseWriter, r *http.Request) {
	if !s.requireGatewayCallback(w, r) {
		return
	}
	var req gatewayMeteringRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateGatewayMeteringRequest(w, &req) {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), req.AgentID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if agent.SquadID != req.SquadID {
		writeError(w, http.StatusForbidden, "forbidden", "agent does not belong to squad")
		return
	}

	metadata, _ := json.Marshal(map[string]any{
		"model":         req.Model,
		"model_used":    orString(strings.TrimSpace(req.ModelUsed), req.Model),
		"provider_id":   req.ProviderID,
		"task_id":       req.TaskID,
		"input_tokens":  req.InputTokens,
		"output_tokens": req.OutputTokens,
		"cost":          req.Cost,
		"currency":      defaultMeteringCurrency(req.Currency),
		"error":         trimRunes(req.Error, 512),
	})
	if req.Status == "failure" {
		s.recordGatewayFailureAudit(r.Context(), req, metadata)
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if req.InputTokens < 0 || req.OutputTokens < 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "token counts must not be negative")
		return
	}
	if req.Cost < 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "cost must not be negative")
		return
	}

	// WP5 / ADR-0010 D8 + Risk 3: resolve the model that served the call
	// and snapshot its pricing at event time. When a snapshot resolves, the
	// stored cost is computed FROM THE SNAPSHOT (never the reporter's
	// figure, and never re-derived from live pricing later). When no
	// snapshot resolves we keep the reporter-supplied cost and record no
	// rates, so the gap is visible rather than fabricated.
	modelUsed := strings.TrimSpace(req.ModelUsed)
	if modelUsed == "" {
		modelUsed = strings.TrimSpace(req.Model)
	}
	snap := s.resolveMeteringPricing(r.Context(), agent, modelUsed, req)

	// S-238: stamp the provider identity at WRITE time. The gateway
	// callback usually omits provider_id, which left every metering row
	// unlinked and made per-provider cost rollups depend entirely on
	// query-time registry joins. When the reporter omits it, use the
	// provider of the AI model that served the call; a reporter-supplied
	// provider_id always wins.
	providerID := strings.TrimSpace(req.ProviderID)
	if providerID == "" {
		providerID = snap.ProviderID
	}

	if err := s.store.RecordMetering(r.Context(), &domain.MeteringEvent{
		AgentID:              req.AgentID,
		SquadID:              req.SquadID,
		TaskID:               req.TaskID,
		ProviderID:           providerID,
		Model:                req.Model,
		ModelUsed:            modelUsed,
		InputTokens:          req.InputTokens,
		OutputTokens:         req.OutputTokens,
		Cost:                 snap.Cost,
		Currency:             req.Currency,
		Timestamp:            req.Timestamp,
		RateInputPer1M:       snap.RateInputPer1M,
		RateCachedInputPer1M: snap.RateCachedInputPer1M,
		RateCacheWritePer1M:  snap.RateCacheWritePer1M,
		RateOutputPer1M:      snap.RateOutputPer1M,
		RateSnapshot:         snap.Snapshot,
	}); err != nil {
		writeStorageError(w, err)
		return
	}
	_ = s.recordSystemAudit(r.Context(), "llm.metering.ingest", "agent", req.AgentID, req.SquadID, metadata)
	// S-203 WP3: every recorded cost is an enforcement evaluation point
	// for the squad owner's budget and the platform-wide limit.
	s.enforceBudgetsAfterMetering(r.Context(), req.SquadID)
	w.WriteHeader(http.StatusAccepted)
}

// resolveMeteringModel finds the AI Model row whose model_name matches the
// served model, preferring the agent's own binding (primary, then
// fallback) because the binding is the authoritative context the key was
// provisioned with. Returns ok=false when nothing matches so the caller
// records no rate snapshot instead of guessing.
func (s *Server) resolveMeteringModel(ctx context.Context, agent *domain.Agent, modelUsed string) (*domain.AIModel, bool) {
	if model, ok := s.meteringModelByBinding(ctx, agent.AIModelID, modelUsed); ok {
		return model, true
	}
	if model, ok := s.meteringModelByBinding(ctx, agent.FallbackAIModelID, modelUsed); ok {
		return model, true
	}
	models, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		return nil, false
	}
	var fallbackMatch *domain.AIModel
	for _, model := range models {
		if model.ModelName != modelUsed {
			continue
		}
		if model.Status == domain.ResourceActive {
			return model, true
		}
		if fallbackMatch == nil {
			fallbackMatch = model
		}
	}
	// Prefer an active match; a deprecated model still prices honestly for
	// historical turns over recording nothing.
	return fallbackMatch, fallbackMatch != nil
}

// meteringModelByBinding resolves a bound model id (primary or fallback
// slot) to its AI Model row when the id is set and its model_name matches
// the served model. Extracted from resolveMeteringModel for cognitive
// complexity (S-126 / S3776).
func (s *Server) meteringModelByBinding(ctx context.Context, boundID, modelUsed string) (*domain.AIModel, bool) {
	id := strings.TrimSpace(boundID)
	if id == "" {
		return nil, false
	}
	model, err := s.store.GetAIModel(ctx, id)
	if err != nil || model.ModelName != modelUsed {
		return nil, false
	}
	return model, true
}

func (s *Server) listSquadAudit(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}
	if auditPaged(r) {
		s.writeAuditPage(w, r, squad.ID)
		return
	}
	entries, err := s.store.ListAudit(r.Context(), squad.ID, auditLimit(r))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// S-235: resolve actor display names so the timeline shows
	// "agent Bob" / "Ross" instead of GUIDs.
	decorateAuditEntries(entries, s.resolveActorDisplays(r.Context(), auditActorRefs(entries)))
	writeJSON(w, http.StatusOK, entries)
}

// auditActorRefs collects the user/agent actor references from audit
// entries (system actors are skipped — they have no name to resolve).
func auditActorRefs(entries []*domain.AuditEntry) []actorRef {
	refs := make([]actorRef, 0, len(entries))
	for _, entry := range entries {
		if entry.ActorType == "user" || entry.ActorType == "agent" {
			refs = append(refs, actorRef{kind: entry.ActorType, id: entry.ActorID})
		}
	}
	return refs
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	if auditPaged(r) {
		squadID := strings.TrimSpace(r.URL.Query().Get("squad_id"))
		if squadID != "" && uuid.Validate(squadID) != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "squad_id must be a UUID")
			return
		}
		s.writeAuditPage(w, r, squadID)
		return
	}
	entries, err := s.store.ListAudit(r.Context(), r.URL.Query().Get("squad_id"), auditLimit(r))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	board, err := s.store.GetBoard(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	var req createTaskRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "title is required")
		return
	}
	// S-213: allow creating directly into a non-default column (Backlog).
	// Without this the UI would create in the TO DO column and move afterwards, leaving
	// a race where an agent can claim the task before the move lands.
	initialStatus := req.Status
	if initialStatus == "" {
		initialStatus = domain.TaskTodo
	}
	if !initialStatus.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", msgStatusInvalid)
		return
	}
	if req.AssigneeAgentID != "" && !s.validateTaskAssignee(w, r, squad.ID, req.AssigneeAgentID) {
		return
	}
	u := currentUser(r.Context())
	task := &domain.Task{
		BoardID:         board.ID,
		SquadID:         squad.ID,
		Title:           req.Title,
		Description:     req.Description,
		Status:          initialStatus,
		AssigneeAgentID: req.AssigneeAgentID,
		CreatedByType:   "user",
		CreatedByID:     u.ID,
	}
	created, err := s.store.CreateTask(s.pendingUserAuditCtx(r, "task.create", "task", "", squad.ID, nil), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if created.AssigneeAgentID != "" && !s.seedTaskThreadOnCreate(w, r, created, u.ID) {
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// createTaskRequest is the JSON body for POST /tasks (S-189: named for
// the extracted validation helpers).
type createTaskRequest struct {
	Title           string            `json:"title"`
	Description     string            `json:"description"`
	AssigneeAgentID string            `json:"assignee_agent_id"`
	Status          domain.TaskStatus `json:"status"`
	Metadata        map[string]string `json:"metadata"`
}

// validateTaskAssignee checks the assignee exists and belongs to the
// squad, writing the error response when not (S-189 split).
func (s *Server) validateTaskAssignee(w http.ResponseWriter, r *http.Request, squadID, assigneeAgentID string) bool {
	agent, err := s.store.GetAgent(r.Context(), assigneeAgentID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if agent.SquadID != squadID {
		writeError(w, http.StatusBadRequest, "bad_request", "assignee_agent_id must belong to this squad")
		return false
	}
	return true
}

// seedTaskThreadOnCreate files the opening thread message for a newly
// created assigned task and syncs the assignee's pending-work status
// (S-181; S-189 split out of createTask).
func (s *Server) seedTaskThreadOnCreate(w http.ResponseWriter, r *http.Request, created *domain.Task, userID string) bool {
	// ADR-0016 D6: a backlog task is invisible in the agent's chat until
	// a human prioritises it, so no thread event is seeded while the task
	// sits in Backlog. The event fires on the backlog→to-do move instead.
	if created.Status == domain.TaskBacklog {
		return true
	}
	// S-181: seed the task thread so the page is not empty for tasks
	// that actually ran — the creation itself is the opening message.
	threadText := created.Title
	if desc := strings.TrimSpace(created.Description); desc != "" {
		threadText = created.Title + "\n\n" + desc
	}
	s.appendTaskThreadEvent(r.Context(), created, "user", userID, domain.MessageConsult, threadText)
	if err := s.syncAgentStatusFromPendingWork(r.Context(), created.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return false
	}
	return true
}

func (s *Server) listCurrentAgentTasks(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	tasks, err := s.store.ListAgentTasks(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (s *Server) listCurrentAgentResources(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	resources, err := s.currentAgentResources(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resources)
}

func (s *Server) currentAgentResources(ctx context.Context, agentID string) ([]agentRuntimeResource, error) {
	perms, err := s.store.ListAgentPermissions(ctx, agentID)
	if err != nil {
		return nil, err
	}
	resources := []agentRuntimeResource{}
	for _, perm := range perms {
		resource, ok, err := s.agentRuntimeResource(ctx, perm)
		if err != nil {
			return nil, err
		}
		if ok {
			resources = append(resources, resource)
		}
	}
	return resources, nil
}

type agentTaskContext struct {
	Task      *domain.Task           `json:"task"`
	Resources []agentRuntimeResource `json:"resources"`
	Memory    []*domain.AgentMemory  `json:"memory"`
	Limits    map[string]int         `json:"limits"`
	// MemoryCompaction (S-461) is set only on a memory tidy-up task: the
	// runtime offers memory_plan for exactly that plan.
	MemoryCompaction *taskMemoryCompaction `json:"memory_compaction,omitempty"`
}

func (s *Server) getCurrentAgentTaskContext(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgTaskNotAssigned)
		return
	}
	resources, err := s.currentAgentResources(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	memoryLimit := boundedIntQuery(r, "memory_limit", 10, 20)
	memories, err := s.store.ListAgentMemory(r.Context(), principal.Agent.ID, task.SquadID, nil, memoryLimit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agentTaskContext{
		Task:             task,
		Resources:        resources,
		Memory:           memories,
		MemoryCompaction: s.taskCompactionContext(r, task),
		Limits: map[string]int{
			"memory_limit":              memoryLimit,
			"memory_content_chars":      maxAgentMemoryContentChars,
			"memory_embeddings_enabled": boolAsInt(s.cfg.MemoryEmbeddingsEnabled),
		},
	})
}

func (s *Server) listCurrentAgentMessages(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	messages, err := s.store.ListPendingMessages(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, messages)
}

// listCurrentAgentMessageHistory returns the full chat history addressed to the
// current agent (all statuses), oldest first. The runtime uses this to build a
// contextual prompt when replying to user chat messages.
func (s *Server) listCurrentAgentMessageHistory(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	messages, err := s.store.ListAgentMessageHistory(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// T-15: held task-thread messages (unclaimed task) are not part of
	// the agent's context yet.
	writeJSON(w, http.StatusOK, filterHeldMessages(messages))
}

type agentWorkWaitResponse struct {
	WorkAvailable bool `json:"work_available"`
}

func (s *Server) waitCurrentAgentWork(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	timeout := durationSecondsQuery(r, "timeout_seconds", 25*time.Second, 60*time.Second)
	started := time.Now()
	available, err := s.store.WaitForAgentWork(r.Context(), principal.Agent.ID, timeout)
	recordAgentWorkWait(available, err, time.Since(started))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agentWorkWaitResponse{WorkAvailable: available})
}

// recordAgentWorkWait counts one work long-poll by how it ended (chat
// wake step 1).
func recordAgentWorkWait(available bool, err error, held time.Duration) {
	outcome := "timeout"
	switch {
	case err != nil:
		outcome = "error"
	case available:
		outcome = "work"
	}
	metrics.AgentWorkWaits.WithLabelValues(outcome).Inc()
	metrics.AgentWorkWaitSeconds.WithLabelValues(outcome).Observe(held.Seconds())
}

type messageRequest struct {
	ToAgentID     string             `json:"to_agent_id"`
	ToID          string             `json:"to_id"`
	Type          domain.MessageType `json:"type"`
	Payload       json.RawMessage    `json:"payload"`
	Message       string             `json:"message"`
	Title         string             `json:"title"`
	CorrelationID string             `json:"correlation_id"`
	MaxAttempts   int                `json:"max_attempts"`
	TTLSeconds    int                `json:"ttl_seconds"`
	// ConsultTimeoutSeconds (S-173) overrides the reply deadline for a
	// consult send. Only meaningful for type=consult; capped at 24h.
	ConsultTimeoutSeconds int `json:"consult_timeout_seconds"`
	// Attachments (S-194) are upload ids (POST /api/v1/uploads) to bind
	// to the message. Each must reference an image uploaded into the
	// message's squad; the handler normalizes them into
	// payload.attachments.
	Attachments []string `json:"attachments"`
}

type messageFailureRequest struct {
	Reason string `json:"reason"`
}

// maxCorrelationChainMessages (S-164) bounds how many messages may share one
// correlation_id. Consult/reply follow-ups between two agents keep the same
// correlation chain, so a runaway reply loop hits this ceiling instead of
// burning tokens forever. Generous for real conversations (6 full
// consult→reply round trips), loud on loops.
const maxCorrelationChainMessages = 12

// isUUID guards the correlation-chain count query so a malformed id is a
// clean 400 instead of a Postgres cast error surfacing as a 500.
func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	hex := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
	}
	for i, r := range []byte(value) {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !hex(r) {
				return false
			}
		}
	}
	return true
}

// listMySquadPeers (S-164) returns the other agents of the calling agent's
// squad — id/name/role/status only. It is the roster the runtime uses to
// resolve a send_message target by name; no prompts, credentials, or model
// configuration are exposed.
func (s *Server) listMySquadPeers(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	agents, err := s.store.ListAgents(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	type peer struct {
		ID     string             `json:"id"`
		Name   string             `json:"name"`
		Role   string             `json:"role"`
		Status domain.AgentStatus `json:"status"`
	}
	out := make([]peer, 0, len(agents))
	for _, a := range agents {
		if a.ID == principal.Agent.ID {
			continue
		}
		out = append(out, peer{ID: a.ID, Name: a.Name, Role: a.Role, Status: a.Status})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createCurrentAgentMessage(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	var req messageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	targetID := strings.TrimSpace(req.ToAgentID)
	if targetID == "" {
		targetID = strings.TrimSpace(req.ToID)
	}
	if targetID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "to_agent_id is required")
		return
	}
	messageType := req.Type
	if messageType == "" {
		messageType = domain.MessageConsult
	}
	if !messageType.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", msgTypeInvalid)
		return
	}
	// S-390 phase 2: a new send to another agent needs send_message; a
	// self-addressed message or a reply to a received consult does not.
	if !s.requireSendMessageGrant(w, r, targetID, messageType, strings.TrimSpace(req.CorrelationID)) {
		return
	}
	// S-PROMPT: agent-authored message content is NOT rejected for reserved
	// <skquad_ delimiters. Message content is DATA, never instructions: the
	// receiving runtime wraps it in <skquad_untrusted source="inbox"> (WP3)
	// before any LLM sees it, so forged blocks are inert there. Rejecting at
	// save broke legitimate agent communication — an agent truthfully
	// quoting its own prompt layers ("my context contains <skquad_...>")
	// got a 400 and the reply was lost. Tier-level forgery rejection stays
	// where composition actually consumes text (prompt save paths).
	target, err := s.store.GetAgent(r.Context(), targetID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !s.agentMayMessageTarget(w, r, principal, target, messageType) {
		return
	}
	// S-164: bound the depth of a correlated conversation chain. Every
	// consult/reply/ping that continues a thread carries the same
	// correlation_id; once the chain hits the budget the send is rejected
	// and audited so a runaway agent loop fails loudly instead of looping.
	correlationID := strings.TrimSpace(req.CorrelationID)
	if correlationID != "" && !s.checkCorrelationChainBudget(w, r, principal, target, correlationID) {
		return
	}
	// Delegate and handoff messages materialize into a real task on the
	// target squad's board: the task is the durable unit of work, the
	// message becomes its delivered audit record (the target runtime is
	// woken by the task, never by the message itself).
	if messageType == domain.MessageDelegate || messageType == domain.MessageHandoff {
		s.deliverDelegatedMessage(w, r, principal, target, messageType, req)
		return
	}
	created, err := s.store.CreateMessage(s.pendingAgentAuditCtx(r, principal.Agent.ID, "message.send", "message", "", target.SquadID, nil), &domain.Message{
		FromType:      "agent",
		FromID:        principal.Agent.ID,
		ToAgentID:     target.ID,
		SquadID:       target.SquadID,
		Type:          messageType,
		Payload:       sanitizeChatToolLog(messagePayload(req)), // S-418
		Status:        domain.MessagePending,
		CorrelationID: strings.TrimSpace(req.CorrelationID),
		MaxAttempts:   req.MaxAttempts,
		ExpiresAt:     messageExpiresAt(req),
		TimeoutAt:     s.consultDeadline(messageType, req),
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// ADR-0031: a reply to a chat turn ends (or, interim, advances) its
	// stream; the page fetches the stored message at once.
	s.notifyChatReply(r.Context(), principal.Agent.ID, created)
	if err := s.syncAgentStatusFromPendingWork(r.Context(), target.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateTargetAgentState)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// checkCorrelationChainBudget enforces the S-164 cap on correlated
// conversation chains: a chain at/over budget is rejected and audited so
// a runaway agent loop fails loudly instead of looping.
func (s *Server) checkCorrelationChainBudget(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, target *domain.Agent, correlationID string) bool {
	if !isUUID(correlationID) {
		writeError(w, http.StatusBadRequest, "bad_request", "correlation_id must be a UUID")
		return false
	}
	chainLen, err := s.store.CountMessagesByCorrelation(r.Context(), correlationID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if chainLen >= maxCorrelationChainMessages {
		s.recordAgentAudit(r, principal.Agent.ID, "message.chain_exceeded", "agent", target.ID, target.SquadID, json.RawMessage(fmt.Sprintf(`{"correlation_id":%q,"chain_length":%d}`, correlationID, chainLen)))
		writeError(w, http.StatusConflict, "chain_exceeded", "correlation chain message budget exhausted")
		return false
	}
	return true
}

// materializeDelegatedTask creates the task a delegate/handoff message stands
// for: assigned to the target agent on the target squad's board, linked back
// to the originating message via origin_message_id.
func (s *Server) materializeDelegatedTask(ctx context.Context, source, target *domain.Agent, message *domain.Message) (*domain.Task, error) {
	board, err := s.store.GetBoard(ctx, target.SquadID)
	if err != nil {
		return nil, err
	}
	title := delegatedTaskTitle(message.Payload, source)
	description := delegatedTaskDescription(message.Payload, source, target, message.ID)
	return s.store.CreateTask(ctx, &domain.Task{
		BoardID:         board.ID,
		SquadID:         target.SquadID,
		Title:           title,
		Description:     description,
		Status:          domain.TaskTodo,
		AssigneeAgentID: target.ID,
		CreatedByType:   "agent",
		CreatedByID:     source.ID,
		OriginMessageID: message.ID,
	})
}

func delegatedTaskTitle(payload json.RawMessage, source *domain.Agent) string {
	var p struct {
		Title   string `json:"title"`
		Subject string `json:"subject"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(payload, &p)
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = strings.TrimSpace(p.Subject)
	}
	if title == "" {
		title = strings.TrimSpace(strings.SplitN(strings.TrimSpace(p.Message), "\n", 2)[0])
	}
	if title == "" {
		title = fmt.Sprintf("Delegated task from %s", source.Name)
	}
	return trimRunes(title, 200)
}

func delegatedTaskDescription(payload json.RawMessage, source, target *domain.Agent, messageID string) string {
	var p struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(payload, &p)
	body := strings.TrimSpace(p.Message)
	if body == "" {
		body = "(no description provided)"
	}
	origin := fmt.Sprintf("\n\n---\nDelegated by agent %s (%s) to %s via message %s",
		source.Name, source.ID, target.Name, messageID)
	return trimRunes(body+origin, maxAgentMemoryContentChars)
}

func withTaskID(payload json.RawMessage, taskID string) json.RawMessage {
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		obj = map[string]any{}
	}
	obj["task_id"] = taskID
	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(fmt.Sprintf(`{"task_id":%q}`, taskID))
	}
	return out
}

func (s *Server) ackCurrentAgentMessage(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	updated, err := s.store.AckMessage(s.pendingAgentAuditCtx(r, principal.Agent.ID, "message.ack", "message", "", principal.Agent.SquadID, nil), principal.Agent.ID, chi.URLParam(r, "messageID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) failCurrentAgentMessage(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	var req messageFailureRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = "runtime message handler failed"
	}
	updated, err := s.store.FailMessage(s.pendingAgentAuditCtx(r, principal.Agent.ID, "message.fail", "message", "", principal.Agent.SquadID, nil), principal.Agent.ID, chi.URLParam(r, "messageID"), req.Reason)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) createAgentChatMessage(w http.ResponseWriter, r *http.Request) {
	target, ok := s.loadAgentForAction(w, r, "talk")
	if !ok {
		return
	}
	var req messageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	messageType := req.Type
	if messageType == "" {
		messageType = domain.MessageConsult
	}
	if !messageType.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", msgTypeInvalid)
		return
	}
	u := currentUser(r.Context())
	attachments, err := s.resolveUploadAttachments(r, target.SquadID, req.Attachments)
	if err != nil {
		s.writeAttachmentError(w, err)
		return
	}
	// S-320 / S-203 WP3-R2 (WI-4): reject budget-blocked sends BEFORE
	// creating the message row. Previously the row was created, the busy
	// transition was silently refused at the chokepoint, and the client
	// still got 201 Created — the message vanished into a pending void.
	// Now: blocked ⇒ 402 typed body, unverifiable ⇒ 503 retry, allowed
	// ⇒ unchanged path. The chokepoint stays as enforcement; this check
	// produces the response.
	if rej := s.checkBudgetForSend(r.Context(), target.ID); rej != nil {
		recordBudgetSendRejection(rej)
		writeBudgetSendRejection(w, rej)
		return
	}
	created, err := s.store.CreateMessage(s.pendingUserAuditCtx(r, "message.create", "message", "", target.SquadID, nil), &domain.Message{
		FromType:      "user",
		FromID:        u.ID,
		ToAgentID:     target.ID,
		SquadID:       target.SquadID,
		Type:          messageType,
		Payload:       withAttachments(messagePayload(req), attachments),
		Status:        domain.MessagePending,
		CorrelationID: strings.TrimSpace(req.CorrelationID),
		MaxAttempts:   req.MaxAttempts,
		ExpiresAt:     messageExpiresAt(req),
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), target.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateTargetAgentState)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// wakeAgent pre-warms a scaled-to-zero agent (S-154). The chat UI calls it
// when the user starts typing so the runtime pod is already coming up by
// the time the message is actually sent. Idempotent and cheap: it flips a
// wakeable agent (idle or S-300 blocked) to busy, which drives the Agent
// CR's desiredActive via the outbox; any other status is reported back
// untouched so we never clobber error/paused/busy state. A blocked agent
// MUST stay wakeable — otherwise a direct chat message could never reach it.
func (s *Server) wakeAgent(w http.ResponseWriter, r *http.Request) {
	target, ok := s.loadAgentForAction(w, r, "talk")
	if !ok {
		return
	}
	if !target.Status.Wakeable() {
		writeJSON(w, http.StatusOK, map[string]any{"waking": false, "status": string(target.Status)})
		return
	}
	// S-203 WP3 / S-319: budget-blocked owners cannot pre-warm their
	// agents, and an unverifiable check also refuses (fail closed). The
	// refusal is typed: confirmed block vs verification failure are
	// distinct reasons so the client can retry the latter.
	switch s.checkAgentBudget(r.Context(), target.ID) {
	case BudgetBlocked:
		// S-321 / WI-9: refused pre-warm counts as a rejected turn.
		metrics.TurnsRejectedBudget.WithLabelValues(s.budgetBlockSourceForAgent(r.Context(), target.ID), "wake").Inc()
		writeJSON(w, http.StatusOK, map[string]any{
			"waking": false,
			"status": string(target.Status),
			"reason": budgetStopNotice,
		})
		return
	case BudgetUnverifiable:
		writeJSON(w, http.StatusOK, map[string]any{
			"waking": false,
			"status": string(target.Status),
			"reason": budgetVerificationFailedNotice,
		})
		return
	}
	if err := s.setAgentStatusAndMirror(r.Context(), target.ID, domain.AgentBusy); err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"waking": true, "status": string(domain.AgentBusy)})
}

func (s *Server) listAgentChatMessages(w http.ResponseWriter, r *http.Request) {
	target, ok := s.loadAccessibleAgent(w, r)
	if !ok {
		return
	}
	messages, err := s.store.ListAgentMessageHistory(r.Context(), target.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// T-15: held task-thread messages (unclaimed task) do not belong in
	// the agent's chat window yet — they surface when the agent claims.
	messages = filterHeldMessages(messages)
	u := currentUser(r.Context())
	squad, err := s.store.GetSquad(r.Context(), target.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if squad.OwnerID != u.ID && u.Role != domain.RolePlatformAdmin {
		filtered := []*domain.Message{}
		for _, msg := range messages {
			if msg.FromType == "user" && msg.FromID == u.ID {
				filtered = append(filtered, msg)
			}
		}
		messages = filtered
	}
	// S-272: resolve sender display names (same S-235 pattern as the
	// task thread) so the chat UI can render the ACTUAL sender's avatar
	// and name instead of the logged-in viewer's.
	refs := make([]actorRef, 0, len(messages))
	for _, msg := range messages {
		refs = append(refs, actorRef{kind: msg.FromType, id: msg.FromID})
	}
	decorateMessages(messages, s.resolveActorDisplays(r.Context(), refs))
	writeJSON(w, http.StatusOK, messages)
}

func messagePayload(req messageRequest) json.RawMessage {
	if len(req.Payload) > 0 {
		return defaultRawJSON(req.Payload, "{}")
	}
	fields := map[string]string{}
	if strings.TrimSpace(req.Message) != "" {
		fields["message"] = req.Message
	}
	if title := strings.TrimSpace(req.Title); title != "" {
		fields["title"] = req.Title
	}
	if len(fields) == 0 {
		return json.RawMessage(`{}`)
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return payload
}

func messageExpiresAt(req messageRequest) time.Time {
	if req.TTLSeconds <= 0 {
		return time.Time{}
	}
	return time.Now().UTC().Add(time.Duration(req.TTLSeconds) * time.Second)
}

// consultDeadline (S-173) stamps agent consults with the deadline by
// which a correlated reply must land, else the sweeper notifies the
// asker. Per-send override wins; otherwise the platform default
// (SKQUAD_CONSULT_TIMEOUT_SECONDS, 15 min). Non-consult types never
// carry a deadline — delegate/handoff is the task loop, ping needs no
// answer, and replies close threads rather than opening them.
func (s *Server) consultDeadline(messageType domain.MessageType, req messageRequest) time.Time {
	if messageType != domain.MessageConsult {
		return time.Time{}
	}
	seconds := req.ConsultTimeoutSeconds
	if seconds <= 0 && s.cfg != nil {
		seconds = int(s.cfg.ConsultTimeout.Seconds())
	}
	if seconds <= 0 {
		return time.Time{}
	}
	if seconds > 86400 {
		seconds = 86400
	}
	return time.Now().UTC().Add(time.Duration(seconds) * time.Second)
}

func requiredMessageAction(messageType domain.MessageType) string {
	switch messageType {
	case domain.MessagePing:
		return "ping"
	case domain.MessageDelegate, domain.MessageHandoff:
		return "add_task"
	default:
		return "talk"
	}
}

type agentRuntimeResource struct {
	ResourceType domain.ResourceType `json:"resource_type"`
	ResourceID   string              `json:"resource_id"`
	Name         string              `json:"name"`
	Description  string              `json:"description,omitempty"`
	Endpoint     string              `json:"endpoint,omitempty"`
	Manifest     json.RawMessage     `json:"manifest"`
	// TG-2 typed egress fields (present only for web/rest/mcp/git).
	// Config is emitted secret-stripped; Constraints are the grant's
	// effective narrowing of the resource ceiling.
	EndpointConfig json.RawMessage `json:"endpoint_config,omitempty"`
	Constraints    json.RawMessage `json:"constraints,omitempty"`
	RiskTier       string          `json:"risk_tier,omitempty"`
	EgressClass    string          `json:"egress_class,omitempty"`
	// Tools is the fetch-at-wake tool surface (TG-4): the typed tools
	// this grant unlocks for the runtime. Present only when the grant
	// enables one (rest → rest_call); absent otherwise, so an ungranted
	// agent never sees the tool name at all.
	Tools json.RawMessage `json:"tools,omitempty"`
	// MCPTools (S-387) is set only for an mcp grant that is not a
	// browser: the tool names mcp_call can actually call, folded like the
	// gateway folds them (drift-pending tools excluded). Present means
	// authoritative, even with an empty list; absent means an older
	// control plane or a browser grant.
	MCPTools *mcppolicy.Published `json:"mcp_tools,omitempty"`
}

func (s *Server) agentRuntimeResource(ctx context.Context, perm *domain.AgentPermission) (agentRuntimeResource, bool, error) {
	if perm.ResourceType == domain.ResAIProvider {
		provider, err := s.store.GetAIProvider(ctx, perm.ResourceID)
		if err != nil {
			return agentRuntimeResource{}, false, err
		}
		if provider.Status != domain.ResourceActive {
			return agentRuntimeResource{}, false, nil
		}
		manifest, err := json.Marshal(map[string]any{
			"kind": provider.Kind,
		})
		if err != nil {
			return agentRuntimeResource{}, false, err
		}
		return agentRuntimeResource{
			ResourceType: perm.ResourceType,
			ResourceID:   provider.ID,
			Name:         provider.Name,
			Description:  provider.Kind,
			Endpoint:     provider.BaseURL,
			Manifest:     manifest,
		}, true, nil
	}
	resource, err := s.store.GetResource(ctx, perm.ResourceType, perm.ResourceID)
	if err != nil {
		return agentRuntimeResource{}, false, err
	}
	if resource.Status != domain.ResourceActive {
		return agentRuntimeResource{}, false, nil
	}
	rt := agentRuntimeResource{
		ResourceType: resource.Type,
		ResourceID:   resource.ID,
		Name:         resource.Name,
		Description:  resource.Description,
		Endpoint:     resource.Endpoint,
		Manifest:     defaultRawJSON(resource.Manifest, "{}"),
	}
	// TG-2: typed resources surface their (secret-free) endpoint config
	// and the grant's effective constraints so agents/runtimes can see
	// what they may actually do with the resource.
	if egresspolicy.IsTyped(string(resource.Type)) {
		rt.EndpointConfig = safeConfigJSON(resource.EndpointConfig)
		rt.Constraints = safeConstraintsJSON(resource.Type, perm.Constraints)
		rt.RiskTier = resource.RiskTier
		rt.EgressClass = resource.EgressClass
	}
	// TG-4b: git resources publish the GATEWAY git base as their
	// endpoint — the agent's git remote points at the gateway, never
	// at the upstream with a secret. Derived from SKQUAD_TOOL_GATEWAY_URL
	// (chart-injected). No synthetic tool: the agent uses the git CLI
	// and the prompt line renders this endpoint.
	if resource.Type == domain.ResGit && s.cfg != nil && s.cfg.ToolGatewayURL != "" {
		rt.Endpoint = strings.TrimRight(s.cfg.ToolGatewayURL, "/") + "/git/" + resource.ID + "/"
	}
	// TG-4: rest grants publish the rest_call tool schema (effective
	// ceiling ∧ grant). Non-rest typed resources gain no tools in v1.
	if resource.Type == domain.ResRest {
		rt.Tools = restCallToolSchema(resource.Name, resource.ID, resource.PolicyCeiling, perm.Constraints)
	}
	// TG-10: ssh grants publish the ssh_exec + ssh_session_* tool
	// schemas (effective ceiling ∧ grant), mirroring the rest surface.
	if resource.Type == domain.ResSSH {
		rt.Tools = sshToolSchema(resource.Name, resource.ID, resource.PolicyCeiling, perm.Constraints, resource.EndpointConfig)
	}
	rt.MCPTools = publishedMCPTools(resource, perm)
	return rt, true, nil
}

// agentMayMessageTarget enforces cross-squad messaging permissions. Same-squad
// messages are always allowed; cross-squad messages need the required action
// grant. On denial it records the audit event, writes the HTTP error and
// returns false.
func (s *Server) agentMayMessageTarget(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, target *domain.Agent, messageType domain.MessageType) bool {
	if target.SquadID == principal.Agent.SquadID {
		return true
	}
	messageAction := requiredMessageAction(messageType)
	ok, err := s.store.AgentMayMessageSquad(r.Context(), principal.Agent.ID, target.SquadID, messageAction)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if !ok {
		s.recordAgentAudit(r, principal.Agent.ID, "message.denied", "agent", target.ID, target.SquadID, nil)
		writeError(w, http.StatusForbidden, "forbidden", "agent cannot message the target squad")
		return false
	}
	return true
}

// deliverDelegatedMessage materializes a delegate/handoff message into a real
// task on the target squad's board and links the message to it as delivered.
func (s *Server) deliverDelegatedMessage(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, target *domain.Agent, messageType domain.MessageType, req messageRequest) {
	created, err := s.store.CreateMessage(r.Context(), &domain.Message{
		FromType:      "agent",
		FromID:        principal.Agent.ID,
		ToAgentID:     target.ID,
		SquadID:       target.SquadID,
		Type:          messageType,
		Payload:       sanitizeChatToolLog(messagePayload(req)), // S-418
		Status:        domain.MessagePending,
		CorrelationID: strings.TrimSpace(req.CorrelationID),
		MaxAttempts:   req.MaxAttempts,
		ExpiresAt:     messageExpiresAt(req),
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	task, err := s.materializeDelegatedTask(r.Context(), principal.Agent, target, created)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to materialize delegated task")
		return
	}
	delegateMeta, _ := json.Marshal(map[string]any{
		"message_id": created.ID,
		"task_id":    task.ID,
		"type":       string(messageType),
	})
	created, err = s.store.UpdateMessagePayload(s.pendingAgentAuditCtx(r, principal.Agent.ID, "message.delegate_materialized", "task", task.ID, target.SquadID, delegateMeta), created.ID, withTaskID(created.Payload, task.ID), domain.MessageDelivered)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to link delegated task to message")
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), target.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to update target agent state")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) claimCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	// Lenient decode: the claim body was historically ignored, so unknown
	// fields and even malformed bodies must not break claiming — they simply
	// mean "no started_at" (no wake-latency sample).
	wake := parseClaimWakeReport(r)
	task, err := s.store.ClaimNextTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.claim", "task", "", principal.Agent.SquadID, nil), principal.Agent.ID, workerIDFromRequest(r, principal.Agent.ID), defaultTaskExecutionLease)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
				writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeStorageError(w, err)
		return
	}
	if err := s.setAgentStatusAndMirror(r.Context(), principal.Agent.ID, domain.AgentBusy); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	// T-15: the claim is the moment the task becomes the agent's — release
	// any thread messages (e.g. an image attached at creation time) that
	// were held while the task sat unclaimed.
	if n, err := s.store.ReleaseHeldTaskMessages(r.Context(), task.ID, principal.Agent.ID); err != nil {
		slog.Warn("release held task messages failed", "task_id", task.ID, "error", err)
	} else if n > 0 {
		if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
			slog.Warn("agent status sync after held release failed", "task_id", task.ID, "error", err)
		}
	}
	s.recordWakeLatency(r.Context(), principal.Agent, task.ID, wake)
	writeJSON(w, http.StatusOK, task)
}

// recordWakeLatency attributes a completed wake path (S-87): the most recent
// applied upsert_agent outbox event gives wake-requested (created) and
// CR-applied (updated) timestamps; the runtime reports its container start;
// now is the claim that delivered the task. Best-effort observability — a
// recording failure never fails the claim. Deduped per (agent, container
// start) in the store, so only the first task-delivering claim of a
// container start records.
func (s *Server) recordWakeLatency(ctx context.Context, agent *domain.Agent, taskID string, report claimWakeReport) {
	containerStarted := report.StartedAt
	if agent == nil || taskID == "" || containerStarted.IsZero() {
		return
	}
	upsert, err := s.store.LatestAppliedAgentUpsert(ctx, agent.ID)
	if err != nil {
		return // no attributable wake (no applied upsert yet)
	}
	claimed := time.Now().UTC()
	wakeRequested := upsert.CreatedAt.UTC()
	crApplied := upsert.UpdatedAt.UTC()
	containerStarted = containerStarted.UTC()
	if claimed.Before(wakeRequested) {
		return // clock skew beyond the wake window; not a trustworthy sample
	}
	scaleup := containerStarted.Sub(crApplied)
	if scaleup < 0 {
		scaleup = 0 // warm container: existed before the CR write
	}
	claimAnchor := crApplied
	if containerStarted.After(claimAnchor) {
		claimAnchor = containerStarted
	}
	claimDelay := claimed.Sub(claimAnchor)
	if claimDelay < 0 {
		claimDelay = 0
	}
	event := &domain.WakeLatencyEvent{
		AgentID:            agent.ID,
		SquadID:            agent.SquadID,
		TaskID:             taskID,
		WakeRequestedAt:    wakeRequested,
		CRAppliedAt:        crApplied,
		ContainerStartedAt: containerStarted,
		ClaimedAt:          claimed,
		QueueMs:            float64(crApplied.Sub(wakeRequested).Milliseconds()),
		ScaleupMs:          float64(scaleup.Milliseconds()),
		ClaimDelayMs:       float64(claimDelay.Milliseconds()),
		E2EMs:              float64(claimed.Sub(wakeRequested).Milliseconds()),
		ColdStart:          !containerStarted.Before(wakeRequested),
	}
	// S-454: store the runtime-reported segments when present. pre_claim_ms
	// is the claim delay with the inbox drain taken out; it never redefines
	// claim_delay_ms itself, which stays the raw wall-clock SLO number.
	if report.BootMs != nil {
		v := *report.BootMs
		event.BootMs = &v
	}
	if report.InboxMs != nil {
		v := *report.InboxMs
		if v > float64(claimDelay.Milliseconds()) {
			v = 0 // inbox cannot exceed the claim delay it sits inside
		}
		event.InboxMs = &v
		pre := float64(claimDelay.Milliseconds()) - v
		event.PreClaimMs = &pre
	}
	if report.InboxRuns != nil {
		runs := *report.InboxRuns
		event.InboxRuns = &runs
	}
	event.SegmentsReported = report.BootMs != nil || report.InboxMs != nil || report.InboxRuns != nil
	if _, err := s.store.RecordWakeLatency(ctx, event); err != nil {
		slog.Warn("wake latency recording failed", "agent_id", agent.ID, "task_id", taskID, "error", err)
	}
}

// parseStartPromptSHA decodes the optional start body and validates the
// reported composed-prompt sha (S-PROMPT WP5 run-audit: the runtime
// reports the composed-prompt sha it runs under, or "env_legacy", so
// "what did the agent see for run X" is one server-side query). Old
// runtimes send no body — that stays valid (sha stays "").
func parseStartPromptSHA(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req struct {
		PromptSHA string `json:"prompt_sha"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return "", false
		}
	}
	promptSHA := strings.TrimSpace(req.PromptSHA)
	if promptSHA != "" && !validRunPromptSHA(promptSHA) {
		writeError(w, http.StatusBadRequest, "invalid_prompt_sha", "prompt_sha must be a 64-char hex sha256 or the literal env_legacy")
		return "", false
	}
	return promptSHA, true
}

// validateTaskStartable enforces the S-213/S-228 pickup-column rule —
// an agent may only start work from a pickup column: TO DO, or resuming
// its own in-progress task (Backlog and every other column are rejected
// with a machine-readable reason; a human moving the card out of
// Backlog is the instruction to start it) — and the S-278 dependency
// guard (no starting work that depends on unfinished work). Writes the
// error response and returns false when the start must not proceed.
// Missing/foreign tasks are still reported by updateCurrentAgentTaskStatus.
func (s *Server) validateTaskStartable(w http.ResponseWriter, ctx context.Context, taskID string) bool {
	existing, existingErr := s.store.GetTask(ctx, taskID)
	if existingErr == nil && !existing.Status.IsAgentPickupStatus() {
		if existing.Status == domain.TaskBacklog {
			writeError(w, http.StatusConflict, "task_in_backlog", "task is in the backlog and must be moved out by a human before it can be started")
			return false
		}
		writeError(w, http.StatusConflict, "task_not_claimable", fmt.Sprintf("task is in %q and is not ready to start; only TO DO column tasks are claimable", existing.Status))
		return false
	}
	if existingErr == nil {
		if blocking, berr := s.store.UnsatisfiedDependencies(ctx, existing.ID); berr == nil && len(blocking) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]string{
					"code":    "dependencies_unsatisfied",
					"message": "task depends on unfinished work; complete the blocking tasks before starting",
				},
				"blocking": blocking,
			})
			return false
		}
	}
	return true
}

// prepareStartExecution resolves the live-execution picture for the
// start path (S-292, ADR-0016 D1). It returns the agent's existing
// live execution when one is owned by this agent, and/or a freshly
// minted execution when neither this agent nor another holds a live
// lease. Writes the error response and returns false when minting
// fails. A live execution owned by another agent yields (nil, nil,
// true): the start proceeds but carries no fence.
func (s *Server) prepareStartExecution(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, taskID string) (liveExec, newExec *domain.TaskExecution, ok bool) {
	exec, execErr := s.store.GetLatestTaskExecution(r.Context(), taskID)
	if execErr != nil && !errors.Is(execErr, storage.ErrNotFound) {
		writeStorageError(w, execErr)
		return nil, nil, false
	}
	liveOwned := execErr == nil && exec.Status == domain.TaskExecutionActive && exec.AgentID == principal.Agent.ID
	liveOther := execErr == nil && exec.Status == domain.TaskExecutionActive &&
		exec.LeaseExpiresAt.After(time.Now().UTC()) && exec.AgentID != principal.Agent.ID
	if liveOwned {
		return exec, nil, true
	}
	if liveOther {
		return nil, nil, true
	}
	created, err := s.store.StartTaskExecution(r.Context(), principal.Agent.ID, taskID, workerIDFromRequest(r, principal.Agent.ID), defaultTaskExecutionLease)
	if err != nil {
		if errors.Is(err, storage.ErrConflict) {
			writeError(w, http.StatusConflict, "already_active_task", "agent already holds a live task execution; finish or release it before claiming another task")
			return nil, nil, false
		}
		writeStorageError(w, err)
		return nil, nil, false
	}
	return nil, created, true
}

func (s *Server) startCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	promptSHA, ok := parseStartPromptSHA(w, r)
	if !ok {
		return
	}
	taskID := chi.URLParam(r, "taskID")
	if !s.validateTaskStartable(w, r.Context(), taskID) {
		return
	}
	principal := currentAgent(r.Context())
	// S-290 (ADR-0016 D3): surface the active execution's reviewer_feedback
	// (carried when the attempt was created by a reopen) plus the live
	// fencing details, so the runtime's task brief can include the
	// reviewer's message immediately.
	//
	// S-292 (ADR-0016 D1): board.claim rides this endpoint from the chat
	// path, where no prior claim created an execution. When the task has
	// no live execution owned by this agent, mint one BEFORE the status
	// write so a conflict (the agent already holds a live execution on
	// another task) leaves the task untouched. A live execution owned by
	// another agent is never hijacked — the response then simply carries
	// no fence. The fencing token is attached so the agent-side tool can
	// hold it internally; it is never rendered into tool output.
	liveExec, newExec, ok := s.prepareStartExecution(w, r, principal, taskID)
	if !ok {
		return
	}
	updated, ok := s.updateCurrentAgentTaskStatus(w, r, domain.TaskInProgress, domain.AgentBusy, "task.start")
	if !ok {
		return
	}
	// T-15: releasing held thread messages on start covers the chat-path
	// claim that rides this endpoint (S-292) without a prior claim call.
	if n, err := s.store.ReleaseHeldTaskMessages(r.Context(), updated.ID, principal.Agent.ID); err != nil {
		slog.Warn("release held task messages failed", "task_id", updated.ID, "error", err)
	} else if n > 0 {
		if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
			slog.Warn("agent status sync after held release failed", "task_id", updated.ID, "error", err)
		}
	}
	// S-301 follow-up: mark the claim in the chat thread with a thin
	// "Task started" divider so the run has a clear beginning.
	s.appendTaskLifecycleEvent(r.Context(), updated, "agent", principal.Agent.ID, "started", "Task started")
	if promptSHA != "" {
		if _, err := s.store.SetTaskExecutionPromptSHA(r.Context(), principal.Agent.ID, updated.ID, promptSHA); err != nil {
			writeStorageError(w, err)
			return
		}
		updated.PromptSHA = promptSHA
	}
	if liveExec != nil {
		updated.ExecutionID = liveExec.ID
		updated.WorkerID = liveExec.WorkerID
		updated.LeaseExpiresAt = liveExec.LeaseExpiresAt
		updated.ReviewerFeedback = liveExec.ReviewerFeedback
		updated.FencingToken = liveExec.FencingToken
	} else if newExec != nil {
		updated.ExecutionID = newExec.ID
		updated.WorkerID = newExec.WorkerID
		updated.LeaseExpiresAt = newExec.LeaseExpiresAt
		updated.FencingToken = newExec.FencingToken
	}
	writeJSON(w, http.StatusOK, updated)
}

// appendCurrentAgentTaskThread S-183: stream one assistant working turn
// of the current task into the task thread, so the task page shows the
// agent's work-in-progress rather than only the final summary. Only the
// assigned agent may append; turns are capped like inbox messages. The
// runtime treats failures as best-effort (logged, never task-fatal).
func (s *Server) appendCurrentAgentTaskThread(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message string `json:"message"`
		// S-301 follow-up: an optional lifecycle marker. The runtime sets
		// "delegated" on the "Delegating this task to a task subagent"
		// turn so the chat renders it as a 🤖 Details chip rather than a
		// plain bubble. Empty = an ordinary working turn.
		Marker string `json:"marker"`
	}
	if r.Body == nil || r.ContentLength == 0 {
		writeError(w, http.StatusBadRequest, "missing_body", msgMessageRequired)
		return
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Message)
	if text == "" {
		writeError(w, http.StatusBadRequest, "empty_message", "message must not be empty")
		return
	}
	principal := currentAgent(r.Context())
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "not_assignee", "only the assigned agent can append turns to this task thread")
		return
	}
	if req.Marker == "delegated" {
		s.appendTaskLifecycleEvent(r.Context(), task, "agent", principal.Agent.ID, "delegated", text)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.appendTaskThreadEvent(r.Context(), task, "agent", principal.Agent.ID, domain.MessageReply, trimRunes(text, maxTaskThreadTurnChars))
	w.WriteHeader(http.StatusNoContent)
}

// maxSubagentThreadSnapshotBytes caps one published task-subagent thread
// snapshot (S-301). The runner's own caps keep real snapshots well under
// this; the ceiling stops a buggy client from bloating the row.
const maxSubagentThreadSnapshotBytes = 128 * 1024

// publishCurrentAgentSubagentThread stores the task-subagent's live
// thread snapshot from the runtime (S-301). The snapshot REPLACES the
// previous one on the active execution row — it is a view, not a log.
// Nested turns no longer travel as message rows, so they surface neither
// in the agent chat feed nor in the task thread; the chat task card's
// Details panel reads them here instead.
func (s *Server) publishCurrentAgentSubagentThread(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSubagentThreadSnapshotBytes)
	var req struct {
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	snapshot := strings.TrimSpace(string(req.Snapshot))
	if snapshot == "" || snapshot[0] != '{' {
		writeError(w, http.StatusBadRequest, "bad_snapshot", "snapshot must be a JSON object")
		return
	}
	principal := currentAgent(r.Context())
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "not_assignee", "only the assigned agent can publish subagent thread snapshots")
		return
	}
	// S-418: the snapshot is stored and shown; reduce its tool log.
	if err := s.store.SaveSubagentThreadSnapshot(r.Context(), task.ID, sanitizeSubagentSnapshot([]byte(snapshot))); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			// The run ended between turns — there is nothing left to
			// attach the snapshot to. Best-effort for the runtime.
			writeError(w, http.StatusNotFound, "no_active_execution", "task has no active execution to attach the snapshot to")
			return
		}
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getTaskSubagentThread serves the latest task-subagent thread snapshot
// to the UI (S-301): the chat task card's Details panel polls this
// while the nested run is in flight, exactly like the regular
// spawn_subagent chip opens SubagentThreadPanel.
func (s *Server) getTaskSubagentThread(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadAccessibleTask(w, r)
	if !ok {
		return
	}
	snapshot, updatedAt, running, err := s.store.GetSubagentThread(r.Context(), task.ID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{
				"snapshot":   map[string]any{},
				"running":    false,
				"updated_at": time.Time{},
			})
			return
		}
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshot":   json.RawMessage(snapshot),
		"running":    running,
		"updated_at": updatedAt,
	})
}

// claimWakeReport is the leniently parsed wake-path report from the claim
// body (S-87, segmented by S-454). StartedAt zero means "no sample"; the
// segment pointers are nil when the runtime did not send them (old runtime)
// or carried garbage (never a claim failure).
type claimWakeReport struct {
	StartedAt time.Time
	BootMs    *float64
	InboxMs   *float64
	InboxRuns *int
}

// parseClaimWakeReport leniently extracts the wake report from the claim
// request body. Missing bodies, decode failures and unparseable values all
// yield an empty report (no wake-latency sample) — claiming never breaks on
// observability data.
func parseClaimWakeReport(r *http.Request) claimWakeReport {
	if r.Body == nil || r.ContentLength == 0 {
		return claimWakeReport{}
	}
	var probe struct {
		StartedAt string   `json:"started_at"`
		BootMs    *float64 `json:"boot_ms"`
		InboxMs   *float64 `json:"inbox_ms"`
		InboxRuns *int     `json:"inbox_runs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&probe); err != nil {
		return claimWakeReport{}
	}
	out := claimWakeReport{}
	if probe.StartedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, probe.StartedAt); err == nil {
			out.StartedAt = parsed
		} else if parsed, err := time.Parse(time.RFC3339Nano, probe.StartedAt); err == nil {
			out.StartedAt = parsed
		}
	}
	out.BootMs = saneDurationMs(probe.BootMs)
	out.InboxMs = saneDurationMs(probe.InboxMs)
	if probe.InboxRuns != nil && *probe.InboxRuns >= 0 {
		runs := *probe.InboxRuns
		out.InboxRuns = &runs
	}
	return out
}

// saneDurationMs keeps a reported duration only if it is non-negative and
// below one day; anything else is treated as not reported.
func saneDurationMs(v *float64) *float64 {
	if v == nil || *v < 0 || *v > 86_400_000 {
		return nil
	}
	clamped := *v
	return &clamped
}

// taskCompletionRequest is the JSON body for completing the agent's current task.
type taskCompletionRequest struct {
	Status        domain.TaskStatus `json:"status"`
	Summary       string            `json:"summary"`
	PersistMemory bool              `json:"persist_memory"`
	ExecutionID   string            `json:"execution_id"`
	FencingToken  string            `json:"fencing_token"`
	// ReviewNeeded is the agent's review decision (S-290, ADR-0016 D2).
	// nil or true keeps today's behaviour (in-review); false self-approves
	// straight to done — gated by EffectiveSelfApprove and a required
	// justification.
	ReviewNeeded *bool `json:"review_needed"`
	// Justification is the one-line reason no human review is warranted.
	// Required when ReviewNeeded is false; recorded in the audit trail.
	Justification string `json:"justification"`
}

// decodeTaskCompletionRequest decodes the completion body and
// normalises/validates the requested status (default in-review).
// Writes the error response and returns false on rejection.
func decodeTaskCompletionRequest(w http.ResponseWriter, r *http.Request) (taskCompletionRequest, bool) {
	var req taskCompletionRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return req, false
		}
	}
	if req.Status == "" {
		req.Status = domain.TaskInReview
	}
	if req.Status != domain.TaskInReview && req.Status != domain.TaskDone {
		writeError(w, http.StatusBadRequest, "bad_request", "status must be in-review or done")
		return req, false
	}
	return req, true
}

// validateSelfApproval checks the S-290 (ADR-0016 D2) self-approval
// path: review_needed=false is the self-approval path — straight to
// done, but only with a recorded justification and only when the
// effective policy allows it. Rejections apply nothing: the task stays
// in-progress. Writes the error response and returns false on reject.
func (s *Server) validateSelfApproval(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, justification string) bool {
	if justification == "" {
		writeError(w, http.StatusBadRequest, "self_approval_justification_required", "completing without review requires a non-empty justification")
		return false
	}
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if !domain.EffectiveSelfApprove(principal.Agent, squad) {
		writeError(w, http.StatusConflict, "self_approval_disabled", "self-approval is disabled for this agent; complete with review_needed=true instead")
		return false
	}
	return true
}

func (s *Server) completeCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeTaskCompletionRequest(w, r)
	if !ok {
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	selfApproved := req.ReviewNeeded != nil && !*req.ReviewNeeded
	justification := trimRunes(strings.TrimSpace(req.Justification), maxAgentMemoryContentChars)
	if selfApproved {
		if !s.validateSelfApproval(w, r, principal, justification) {
			return
		}
		req.Status = domain.TaskDone
	}
	executionID, fencingToken, ok := requireExecutionFence(w, req.ExecutionID, req.FencingToken)
	if !ok {
		return
	}
	summary := trimRunes(strings.TrimSpace(req.Summary), maxAgentMemoryContentChars)
	updated, err := s.store.CompleteTaskExecution(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.complete", "task", taskID, principal.Agent.SquadID, completionAuditMeta(selfApproved, justification)), principal.Agent.ID, taskID, executionID, fencingToken, req.Status, summary)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	// S-300: completing this task satisfies its downstream edges —
	// re-sync agents holding tasks that depend on it so they wake for
	// newly-claimable work instead of idling on a stale graph.
	if updated.Status == domain.TaskDone {
		if err := s.syncDependentsFromTaskChange(r.Context(), updated.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
			return
		}
	}
	s.notifyTaskCompletion(r.Context(), updated, principal, string(req.Status), summary)
	if req.PersistMemory && strings.TrimSpace(req.Summary) != "" {
		s.persistCompletionMemory(w, r, principal, updated, summary, strings.TrimSpace(req.Summary), req)
	}
	writeJSON(w, http.StatusOK, updated)
}

// completionAuditMeta builds the audit metadata attached to a task
// completion. Only self-approvals carry metadata; ordinary completions
// return nil (S3776 extraction).
func completionAuditMeta(selfApproved bool, justification string) json.RawMessage {
	if !selfApproved {
		return nil
	}
	if meta, err := json.Marshal(map[string]any{"self_approved": true, "justification": justification}); err == nil {
		return meta
	}
	return nil
}

// notifyTaskCompletion fans out the owner inbox notification, delegation
// result and chat-thread events for a completed task run (S3776
// extraction; behavior identical to the former inline block).
func (s *Server) notifyTaskCompletion(ctx context.Context, updated *domain.Task, principal *agentPrincipal, status, summary string) {
	subject, body := taskNotifySubjectBody(updated, principal.Agent.Name, status, summary)
	s.notifySquadOwnerRich(ctx, ownerNotification{
		SquadID:     updated.SquadID,
		Kind:        domain.InboxTaskCompleted,
		FromAgentID: principal.Agent.ID,
		TaskID:      updated.ID,
		Message:     fmt.Sprintf("Agent %s moved task %q to %s", principal.Agent.Name, updated.Title, status),
		Subject:     subject,
		Body:        body,
	})
	s.notifyDelegationResult(ctx, updated, principal.Agent, status, summary)
	// S-181: the agent's turn itself must appear in the task thread, not
	// only in the owner's inbox. Empty summaries are surfaced explicitly
	// rather than silently vanishing (see S-182).
	threadText := strings.TrimSpace(summary)
	if threadText == "" {
		threadText = fmt.Sprintf("Moved this task to %s without a summary.", status)
	}
	s.appendTaskThreadEvent(ctx, updated, "agent", principal.Agent.ID, domain.MessageReply, threadText)
	// S-301 follow-up: a thin "Task done" divider closes the run in the
	// chat thread. Only for a genuine done (not an in-review hand-off).
	if updated.Status == domain.TaskDone {
		s.appendTaskLifecycleEvent(ctx, updated, "agent", principal.Agent.ID, "done", "Task done")
	}
}

// persistCompletionMemory stores the runtime completion summary as raw-model
// agent memory pending review. A persistence failure is audited but never
// fails the completion itself.
func (s *Server) persistCompletionMemory(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, updated *domain.Task, summary, rawSummary string, req taskCompletionRequest) {
	executionID := strings.TrimSpace(req.ExecutionID)
	metadata, err := json.Marshal(map[string]any{
		"kind":         "task_completion",
		"task_status":  string(req.Status),
		"execution_id": executionID,
		"source":       "runtime_completion_summary",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to prepare memory metadata")
		return
	}
	embedding, embeddingModel := s.embedMemoryText(r.Context(), summary)
	if _, err := s.store.CreateAgentMemory(r.Context(), &domain.AgentMemory{
		AgentID:        principal.Agent.ID,
		SquadID:        updated.SquadID,
		SourceTaskID:   updated.ID,
		Content:        summary,
		RawContent:     rawSummary,
		TrustLevel:     "raw_model_output",
		Provenance:     "task_completion",
		ReviewStatus:   "pending_review",
		Embedding:      embedding,
		EmbeddingModel: embeddingModel,
		Metadata:       metadata,
	}); err != nil {
		auditMetadata, _ := json.Marshal(map[string]string{"error": err.Error(), "execution_id": executionID})
		s.recordAgentAudit(r, principal.Agent.ID, "task.memory_persist_failed", "task", updated.ID, updated.SquadID, auditMetadata)
	}
}

// embedMemoryText (S-212) produces the write-time embedding for memory
// content. Best-effort by contract: when the embedder is unconfigured
// or fails, the memory is still stored — without a vector — and the
// backfill job (cmd/embed-backfill) re-embeds it later. Returns
// (nil, "") in those cases; errors are logged, never surfaced to the
// completion path.
func (s *Server) embedMemoryText(ctx context.Context, content string) ([]float64, string) {
	if s.embeddings == nil || s.cfg == nil || s.cfg.MemoryEmbeddingModel == "" {
		return nil, ""
	}
	vec, err := s.embeddings.Embed(ctx, content)
	if err != nil {
		log.Printf("memory embedding generation failed (storing without vector): %v", err)
		return nil, ""
	}
	return vec, s.cfg.MemoryEmbeddingModel
}

func (s *Server) reportCurrentAgentTaskWorkspace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WorkspaceResourceID string `json:"workspace_resource_id"`
		Branch              string `json:"branch"`
		CommitSHA           string `json:"commit_sha"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgTaskNotAssigned)
		return
	}
	resID := strings.TrimSpace(req.WorkspaceResourceID)
	branch := strings.TrimSpace(req.Branch)
	commitSHA := strings.TrimSpace(req.CommitSHA)
	if resID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "workspace_resource_id is required")
		return
	}
	// The agent may only link a git workspace it is actually granted and that
	// is active — prevents forging refs to workspaces the agent cannot access.
	perms, err := s.store.ListAgentPermissions(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	granted := false
	for _, p := range perms {
		if p.ResourceType == domain.ResProjectWorkspace && p.ResourceID == resID {
			res, err := s.store.GetResource(r.Context(), domain.ResProjectWorkspace, resID)
			if err == nil && res.Status == domain.ResourceActive {
				granted = true
			}
			break
		}
	}
	if !granted {
		s.recordAgentAudit(r, principal.Agent.ID, "task.workspace_link_denied", "task", taskID, task.SquadID, nil)
		writeError(w, http.StatusForbidden, "forbidden", "workspace is not granted to this agent")
		return
	}
	meta, _ := json.Marshal(map[string]string{"workspace_resource_id": resID, "branch": branch, "commit_sha": commitSHA})
	updated, err := s.store.SetTaskWorkspace(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.workspace_linked", "task", taskID, task.SquadID, meta), taskID, resID, branch, commitSHA)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// reopenCurrentAgentTask S-290 (ADR-0016 D3): the assignee moves its own
// in-review task back to in-progress with a NEW fenced execution attempt
// (new fencing token + lease, prior completed attempt retained), so the
// chat-driven "not happy → fix it" loop works immediately. Valid only
// for the current assignee and only from in-review — `done` is never
// agent-reopenable (D4). The rolling-24h reopen cap (squad board policy,
// default 3) breaks the loop with 429 when the agent cannot fix the
// issue; the cap counts agent reopens only.
// validateAgentReopen enforces the S-290 (ADR-0016 D3/D4) reopen
// preconditions on the loaded task: never from done (D4), assignee-only,
// in-review-only. Writes the error response and returns false on reject.
func validateAgentReopen(w http.ResponseWriter, task *domain.Task, agentID string) bool {
	if task.Status == domain.TaskDone {
		writeError(w, http.StatusConflict, "reopen_final_status", "done is the approved terminal state; only a human may reopen it (ADR-0016 D4)")
		return false
	}
	if task.AssigneeAgentID != agentID {
		writeError(w, http.StatusConflict, "reopen_not_allowed", "only the assigned agent can reopen this task")
		return false
	}
	if task.Status != domain.TaskInReview {
		writeError(w, http.StatusConflict, "reopen_wrong_status", fmt.Sprintf("task is in %q; only in-review tasks can be reopened", task.Status))
		return false
	}
	return true
}

// writeReopenError maps a ReopenTaskExecution failure to its HTTP
// response (cap exceeded → 429, state race → 409, else the generic
// storage mapping).
func writeReopenError(w http.ResponseWriter, err error, reopenCap int) {
	switch {
	case errors.Is(err, storage.ErrReopenCapExceeded):
		writeError(w, http.StatusTooManyRequests, "reopen_cap_exceeded", fmt.Sprintf("reopen cap of %d per rolling 24h reached; the task stays in-review and needs human intervention", reopenCap))
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, "reopen_wrong_status", "task is no longer reopenable (state changed concurrently)")
	default:
		writeStorageError(w, err)
	}
}

func (s *Server) reopenCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason           string `json:"reason"`
		ReviewerFeedback string `json:"reviewer_feedback"`
		WorkerID         string `json:"worker_id"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeError(w, http.StatusBadRequest, "reopen_reason_required", "reason must not be empty")
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !validateAgentReopen(w, task, principal.Agent.ID) {
		return
	}
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	reopenCap := domain.EffectiveReopenCap(squad)
	feedback := trimRunes(strings.TrimSpace(req.ReviewerFeedback), maxAgentMemoryContentChars)
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" {
		workerID = workerIDFromRequest(r, principal.Agent.ID)
	}
	auditMeta, _ := json.Marshal(map[string]string{"reason": reason, "reviewer_feedback": feedback})
	updated, err := s.store.ReopenTaskExecution(
		s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.reopen", "task", taskID, principal.Agent.SquadID, auditMeta),
		principal.Agent.ID,
		taskID,
		workerID,
		feedback,
		defaultTaskExecutionLease,
		reopenCap,
	)
	if err != nil {
		writeReopenError(w, err, reopenCap)
		return
	}
	if err := s.setAgentStatusAndMirror(r.Context(), principal.Agent.ID, domain.AgentBusy); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageReply, trimRunes("Reopened this task: "+reason, maxTaskThreadTurnChars))
	writeJSON(w, http.StatusOK, updated)
}

// unblockCurrentAgentTask S-341 (ADR-0016 D9): the board.unblock
// builtin — the assignee returns its OWN blocked task to TO DO. Blocks
// are designed to wait on a human, but a block raised by a platform
// incident stays raised forever if nobody can clear it (task #11, 2026-12-08:
// blocked by the prompt-fetch-500 incident, unrecoverable after the fix —
// reopen works only in review, claim only in TO DO). This is the guarded
// recovery path: assignee-only, blocked-only, non-empty reason, rolling-24h
// cap (unblock_cap_per_day, default 3 — beyond it the card needs human
// intervention), audited as task.unblock, recorded in the task thread, and
// the squad owner is notified (inbox task_unblocked) so the earlier
// action_required wait is visibly resolved. The task keeps its assignee and
// lands at the bottom of TO DO; the agent re-claims it through the normal
// claim path (dependency guard S-278 still applies at claim time).
func (s *Server) unblockCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeError(w, http.StatusBadRequest, "unblock_reason_required", "reason must not be empty")
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "unblock_not_assignee", "only the assigned agent can unblock this task")
		return
	}
	if task.Status != domain.TaskBlocked {
		writeError(w, http.StatusConflict, "unblock_wrong_status", fmt.Sprintf("task is in %q; only blocked tasks can be unblocked", task.Status))
		return
	}
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	unblockCap := domain.EffectiveUnblockCap(squad)
	auditMeta, _ := json.Marshal(map[string]string{"reason": reason})
	updated, err := s.store.UnblockTask(
		s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.unblock", "task", taskID, principal.Agent.SquadID, auditMeta),
		principal.Agent.ID,
		taskID,
		unblockCap,
	)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrUnblockCapExceeded):
			writeError(w, http.StatusTooManyRequests, "unblock_cap_exceeded", fmt.Sprintf("unblock cap of %d per rolling 24h reached; the task stays blocked and needs human intervention", unblockCap))
		case errors.Is(err, storage.ErrConflict):
			writeError(w, http.StatusConflict, "unblock_wrong_status", "task is no longer unblockable (state changed concurrently)")
		default:
			writeStorageError(w, err)
		}
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageReply, trimRunes("Unblocked this task back to TO DO: "+reason, maxTaskThreadTurnChars))
	trimmed := trimRunes(reason, maxAgentMemoryContentChars)
	subject, body := taskNotifySubjectBody(updated, principal.Agent.Name, string(domain.TaskTodo), trimmed)
	s.notifySquadOwnerRich(r.Context(), ownerNotification{
		SquadID:     updated.SquadID,
		Kind:        domain.InboxTaskUnblocked,
		FromAgentID: principal.Agent.ID,
		TaskID:      updated.ID,
		Message:     fmt.Sprintf("Agent %s unblocked task %q: %s", principal.Agent.Name, updated.Title, trimmed),
		Subject:     subject,
		Body:        body,
	})
	writeJSON(w, http.StatusOK, updated)
}

// createMyTask S-292 (ADR-0016 D1): the board.create_task builtin — an
// agent creates a task on its OWN squad's board. The task lands in
// BACKLOG: not claimable and (per D6) invisible in agent chat until a
// human prioritises it. ready=true (S-294, D5) creates it directly in
// TO DO (claimable) but only when the squad granted this agent
// can_prioritize; without the grant the call is a clean 403 and the
// backlog default stands.
func (s *Server) createMyTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SquadID     string `json:"squad_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Ready       bool   `json:"ready"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "title is required")
		return
	}
	principal := currentAgent(r.Context())
	if sq := strings.TrimSpace(req.SquadID); sq != "" && sq != principal.Agent.SquadID {
		writeError(w, http.StatusBadRequest, "bad_request", "agents create tasks on their own squad only")
		return
	}
	if req.Ready {
		// S-294 (ADR-0016 D5): ready=true is the leader path — the task
		// is created directly in TO DO (claimable). Requires the squad's
		// can_prioritize grant for this agent; without it the backlog
		// default stands and the call is rejected.
		squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		if !squad.BoardPolicy.CanPrioritize(principal.Agent.ID) {
			writeError(w, http.StatusForbidden, "leader_capability_required", "creating a task directly in TO DO requires the can_prioritize leader capability (ADR-0016 D5), which this agent has not been granted on this squad")
			return
		}
	}
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	board, err := s.store.GetBoard(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	status := domain.TaskBacklog
	var createMeta json.RawMessage
	if req.Ready {
		status = domain.TaskTodo
		createMeta, _ = json.Marshal(map[string]any{"ready": true, "prioritized_by_leader": true})
	}
	task := &domain.Task{
		BoardID:       board.ID,
		SquadID:       squad.ID,
		Title:         req.Title,
		Description:   req.Description,
		Status:        status,
		CreatedByType: "agent",
		CreatedByID:   principal.Agent.ID,
	}
	created, err := s.store.CreateTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.create", "task", "", squad.ID, createMeta), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// assignMyTask S-292 (ADR-0016 D1): the board.assign builtin — the
// agent sets a task's assignee. The task must live in the agent's own
// squad and the assignee must be a squad member. Assigning to ANOTHER
// agent requires the can_assign_others leader capability (S-294, D5);
// without it agents may only assign tasks to themselves (clean 403
// otherwise). The leader path reuses this same assignment + wake
// machinery — the delegate materialization flow funnels into the same
// syncAffectedAgentsFromTaskChange wake (D5/D7), no parallel mechanism.
// The wake path is the existing
// syncAffectedAgentsFromTaskChange (D7).
// taskAssignedThreadPrefix is the thread event line emitted when a task
// gains a new assignee (S1192: single definition, three call sites).
const taskAssignedThreadPrefix = "Task assigned to you: "

// validateAssignOtherAgent enforces the S-294 (ADR-0016 D5)
// can_assign_others leader capability and squad membership when an
// agent assigns a task to ANOTHER agent. The leader path reuses the
// same assignment machinery as the self-assign path — the same
// UpdateTask + thread event + syncAffectedAgentsFromTaskChange wake the
// delegate materialization funnels into (D5/D7) — no parallel
// mechanism. Writes the error response and returns false on reject.
func (s *Server) validateAssignOtherAgent(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, assignee string) bool {
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if !squad.BoardPolicy.CanAssignOthers(principal.Agent.ID) {
		writeError(w, http.StatusForbidden, "leader_capability_required", "assigning a task to another agent requires the can_assign_others leader capability (ADR-0016 D5), which this agent has not been granted on this squad")
		return false
	}
	target, err := s.store.GetAgent(r.Context(), assignee)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if target.SquadID != principal.Agent.SquadID {
		writeError(w, http.StatusForbidden, "assignee_not_squad_member", "the target agent is not a member of this agent's squad")
		return false
	}
	return true
}

func (s *Server) assignMyTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AssigneeAgentID string `json:"assignee_agent_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	assignee := strings.TrimSpace(req.AssigneeAgentID)
	if assignee == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "assignee_agent_id is required")
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.SquadID != principal.Agent.SquadID {
		writeError(w, http.StatusForbidden, "forbidden", "task is not in this agent's squad")
		return
	}
	if assignee != principal.Agent.ID {
		if !s.validateAssignOtherAgent(w, r, principal, assignee) {
			return
		}
	}
	previousAssignee := task.AssigneeAgentID
	task.AssigneeAgentID = assignee
	updated, err := s.store.UpdateTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.assign", "task", taskID, task.SquadID, nil), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// S-181/D6: the assignment thread event is suppressed while the
	// task sits in Backlog — it fires on the backlog→to-do move instead.
	if updated.AssigneeAgentID != "" && updated.AssigneeAgentID != previousAssignee && updated.Status != domain.TaskBacklog {
		s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageConsult, trimRunes(taskAssignedThreadPrefix+updated.Title, maxTaskThreadTurnChars))
	}
	if err := s.syncAffectedAgentsFromTaskChange(r.Context(), previousAssignee, updated.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// requestChangesOnMyTask S-292 (ADR-0016 D1): the board.request_changes
// builtin — the assignee returns its OWN reviewed card to the pool:
// in-review → to-do with the assignee cleared, so any (future) claimant
// picks it up fresh. Assignee-only (403), in-review-only (409), the
// comment is required and carried in the audit entry and the task
// thread. Leader-origin variants arrive with S-294; this is the
// assignee-side verb.
func (s *Server) requestChangesOnMyTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Comment string `json:"comment"`
	}
	if r.Body == nil || r.ContentLength == 0 {
		writeError(w, http.StatusBadRequest, "missing_body", "comment is required")
		return
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	comment := strings.TrimSpace(req.Comment)
	if comment == "" {
		writeError(w, http.StatusBadRequest, "request_changes_comment_required", "comment must not be empty")
		return
	}
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "not_assignee", "only the assigned agent can request changes on this task")
		return
	}
	if task.Status != domain.TaskInReview {
		writeError(w, http.StatusConflict, "request_changes_wrong_status", fmt.Sprintf("task is in %q; only in-review tasks can be returned for reassignment", task.Status))
		return
	}
	previousAssignee := task.AssigneeAgentID
	task.Status = domain.TaskTodo
	task.AssigneeAgentID = ""
	auditMeta, _ := json.Marshal(map[string]string{"comment": comment})
	updated, err := s.store.UpdateTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.request_changes", "task", taskID, task.SquadID, auditMeta), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAffectedAgentsFromTaskChange(r.Context(), previousAssignee, updated.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageReply, trimRunes("Returned this task for reassignment: "+comment, maxTaskThreadTurnChars))
	writeJSON(w, http.StatusOK, updated)
}

// approveTaskAsLeader S-294 (ADR-0016 D5/D8): the board.approve builtin —
// a leader-capable agent moves ANOTHER agent's in-review task to done.
// Two server-side knobs must both be open: the agent holds a leader grant
// on the squad (D5) AND the squad's board_policy.leader_approval_allowed
// is enabled (D8, default false — approval is strictly human). Self-
// approval is NOT reachable here: the assignee self-approves via
// board.complete(review_needed=false) under its own policy (D2), so this
// verb never bypasses the self-approval knobs. Every approval is audited
// as task.leader_approved with the comment (D2/D3 audit pattern).
// validateLeaderApproval checks the two server-side knobs of S-294
// (ADR-0016 D5/D8): the agent holds a leader grant on the squad AND
// the squad's board_policy.leader_approval_allowed is enabled
// (default false — approval is strictly human). Writes the error
// response and returns false on reject.
func (s *Server) validateLeaderApproval(w http.ResponseWriter, r *http.Request, principal *agentPrincipal) bool {
	squad, err := s.store.GetSquad(r.Context(), principal.Agent.SquadID)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if !squad.BoardPolicy.IsLeader(principal.Agent.ID) {
		writeError(w, http.StatusForbidden, "leader_capability_required", "approving another agent's task requires a leader capability grant on this squad (ADR-0016 D5)")
		return false
	}
	if !domain.EffectiveLeaderApproval(squad) {
		writeError(w, http.StatusForbidden, "leader_approval_disabled", "the squad's board_policy.leader_approval_allowed is off (default); in-review → done remains strictly human (ADR-0016 D8)")
		return false
	}
	return true
}

func (s *Server) approveTaskAsLeader(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Comment string `json:"comment"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	comment := trimRunes(strings.TrimSpace(req.Comment), maxAgentMemoryContentChars)
	principal := currentAgent(r.Context())
	taskID := chi.URLParam(r, "taskID")
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if task.SquadID != principal.Agent.SquadID {
		writeError(w, http.StatusForbidden, "forbidden", "task is not in this agent's squad")
		return
	}
	if task.AssigneeAgentID == principal.Agent.ID {
		writeError(w, http.StatusForbidden, "leader_approval_self_not_allowed", "board.approve is for OTHER agents' tasks; your own in-review card stays subject to human approval (self-approval happens at board.complete time, ADR-0016 D2)")
		return
	}
	if !s.validateLeaderApproval(w, r, principal) {
		return
	}
	if task.Status != domain.TaskInReview {
		writeError(w, http.StatusConflict, "approve_wrong_status", "only in-review tasks can be leader-approved")
		return
	}
	auditMeta, _ := json.Marshal(map[string]any{"leader_approved": true, "assignee_agent_id": task.AssigneeAgentID, "comment": comment})
	task.Status = domain.TaskDone
	updated, err := s.store.UpdateTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.leader_approved", "task", taskID, task.SquadID, auditMeta), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	threadText := "Leader-approved this task as done."
	if comment != "" {
		threadText = "Leader-approved this task as done: " + comment
	}
	s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageReply, trimRunes(threadText, maxTaskThreadTurnChars))
	if updated.AssigneeAgentID != "" {
		if err := s.syncAgentStatusFromPendingWork(r.Context(), updated.AssigneeAgentID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
			return
		}
	}
	// S-300: leader-approval satisfied this task's downstream edges —
	// re-sync agents holding tasks that depend on it.
	if err := s.syncDependentsFromTaskChange(r.Context(), updated.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) blockCurrentAgentTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Summary      string `json:"summary"`
		ExecutionID  string `json:"execution_id"`
		FencingToken string `json:"fencing_token"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	executionID, fencingToken, ok := requireExecutionFence(w, req.ExecutionID, req.FencingToken)
	if !ok {
		return
	}
	principal := currentAgent(r.Context())
	updated, err := s.store.CompleteTaskExecution(
		s.pendingAgentAuditCtx(r, principal.Agent.ID, "task.block", "task", chi.URLParam(r, "taskID"), principal.Agent.SquadID, nil),
		principal.Agent.ID,
		chi.URLParam(r, "taskID"),
		executionID,
		fencingToken,
		domain.TaskBlocked,
		trimRunes(strings.TrimSpace(req.Summary), maxAgentMemoryContentChars),
	)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	blockNote := strings.TrimSpace(req.Summary)
	if blockNote != "" {
		blockNote = ": " + blockNote
	}
	subject, body := taskNotifySubjectBody(updated, principal.Agent.Name, string(domain.TaskBlocked), strings.TrimSpace(req.Summary))
	s.notifySquadOwnerRich(r.Context(), ownerNotification{
		SquadID:     updated.SquadID,
		Kind:        domain.InboxActionRequired,
		FromAgentID: principal.Agent.ID,
		TaskID:      updated.ID,
		Message:     fmt.Sprintf("Agent %s blocked task %q%s", principal.Agent.Name, updated.Title, blockNote),
		Subject:     subject,
		Body:        body,
	})
	s.notifyDelegationBlocked(r.Context(), updated, principal.Agent)
	// S-193: a blocked task is also a bell notification — it awaits a
	// human decision/answer, distinct from the inbox copy.
	s.emitNotification(r.Context(), updated.SquadID, updated.ID, principal.Agent.ID,
		domain.NotificationTaskBlocked, domain.NotificationWarning,
		fmt.Sprintf("Task %s requires attention: blocked by agent %s%s", formatTaskRef(updated), principal.Agent.Name, blockNote))
	// S-181: the agent's block turn belongs in the thread too.
	blockedText := strings.TrimSpace(req.Summary)
	if blockedText == "" {
		blockedText = "Blocked this task without a reason."
	}
	s.appendTaskThreadEvent(r.Context(), updated, "agent", principal.Agent.ID, domain.MessageReply, blockedText)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) currentAgentHeartbeat(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	var req struct {
		Status       domain.AgentStatus `json:"status"`
		ExecutionID  string             `json:"execution_id"`
		FencingToken string             `json:"fencing_token"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	if req.Status == "" {
		req.Status = principal.Agent.Status
	}
	if req.Status != domain.AgentIdle && req.Status != domain.AgentBusy && req.Status != domain.AgentError {
		writeError(w, http.StatusBadRequest, "bad_request", msgStatusInvalid)
		return
	}
	if !s.heartbeatExecutionFence(w, r, principal, req.Status, req.ExecutionID, req.FencingToken) {
		return
	}
	status, ok := s.resolveHeartbeatStatus(r.Context(), w, principal.Agent.ID, req.Status)
	if !ok {
		return
	}
	previousStatus := principal.Agent.Status
	if err := s.setAgentStatusAndMirror(r.Context(), principal.Agent.ID, status); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	// S-193: a transition into error while the agent holds in-progress
	// work is a task_failed bell alert (transition-gated so a sticky-error
	// agent beating every interval cannot spam the owner).
	if status == domain.AgentError {
		s.notifyTaskFailedOnAgentError(r.Context(), principal.Agent, previousStatus)
	}
	agent, err := s.store.GetAgent(r.Context(), principal.Agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, agent)
}

// heartbeatExecutionFence renews the task execution lease when a busy
// heartbeat carries an execution id. On failure it writes the HTTP error and
// returns false.
func (s *Server) heartbeatExecutionFence(w http.ResponseWriter, r *http.Request, principal *agentPrincipal, status domain.AgentStatus, executionID, fencingToken string) bool {
	if status != domain.AgentBusy || strings.TrimSpace(executionID) == "" {
		return true
	}
	if strings.TrimSpace(fencingToken) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "fencing_token is required with execution_id")
		return false
	}
	if _, err := s.store.HeartbeatTaskExecution(r.Context(), principal.Agent.ID, strings.TrimSpace(executionID), strings.TrimSpace(fencingToken), defaultTaskExecutionLease); err != nil {
		writeStorageError(w, err)
		return false
	}
	return true
}

// resolveHeartbeatStatus re-derives an idle heartbeat: an agent that
// still has reachable work is busy, and one whose only remaining work is
// dependency-blocked is blocked rather than idle. On storage failure it
// writes the HTTP error and returns ok=false.
func (s *Server) resolveHeartbeatStatus(ctx context.Context, w http.ResponseWriter, agentID string, status domain.AgentStatus) (domain.AgentStatus, bool) {
	if status != domain.AgentIdle {
		return status, true
	}
	derived, err := s.deriveAgentStatusFromWork(ctx, agentID)
	if err != nil {
		writeStorageError(w, err)
		return status, false
	}
	if derived != domain.AgentIdle {
		return derived, true
	}
	return status, true
}

func (s *Server) updateCurrentAgentTaskStatus(w http.ResponseWriter, r *http.Request, taskStatus domain.TaskStatus, agentStatus domain.AgentStatus, action string) (*domain.Task, bool) {
	principal := currentAgent(r.Context())
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if task.AssigneeAgentID != principal.Agent.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgTaskNotAssigned)
		return nil, false
	}
	previousStatus := task.Status
	task.Status = taskStatus
	updated, err := s.store.UpdateTask(s.pendingAgentAuditCtx(r, principal.Agent.ID, action, "task", task.ID, task.SquadID, nil), task)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if agentStatus == domain.AgentIdle {
		if err := s.syncAgentStatusFromPendingWork(r.Context(), principal.Agent.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
			return nil, false
		}
	} else if err := s.setAgentStatusAndMirror(r.Context(), principal.Agent.ID, agentStatus); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return nil, false
	}
	// S-300: completing (or blocking) this task changes the claimability
	// of tasks that depend on it — re-sync their assignees.
	if previousStatus != updated.Status {
		if err := s.syncDependentsFromTaskChange(r.Context(), updated.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
			return nil, false
		}
	}
	return updated, true
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadAccessibleTask(w, r)
	if !ok {
		return
	}
	// S-PROMPT WP5 run-audit: attach the latest execution attempt so a
	// single task-detail query answers "what prompt sha did this run
	// use". FencingToken stays private to the claiming worker.
	if exec, err := s.store.GetLatestTaskExecution(r.Context(), task.ID); err == nil {
		task.ExecutionID = exec.ID
		task.WorkerID = exec.WorkerID
		task.LeaseExpiresAt = exec.LeaseExpiresAt
		task.PromptSHA = exec.PromptSHA
	}
	// S-278: blocked badge count for the task header.
	if blocking, err := s.store.UnsatisfiedDependencies(r.Context(), task.ID); err == nil {
		task.BlockedByCount = len(blocking)
	}
	// S-320 / WI-6: assignment to a blocked agent stays allowed (the
	// queue is legitimately visible ahead of a budget reset); surface
	// the assignee's budget-block state so the UI can badge it. Only a
	// confirmed block sets the flag — unverifiable is not "blocked".
	if task.AssigneeAgentID != "" && s.checkAgentBudget(r.Context(), task.AssigneeAgentID) == BudgetBlocked {
		task.BlockedBudget = true
	}
	writeJSON(w, http.StatusOK, task)
}

// filterHeldMessages (T-15) drops held task-thread messages from views
// the agent consumes (chat history, runtime context, chat-reset
// transcript). Held messages belong to tasks the agent has not claimed
// yet — ADR-0016 D6 — and are released to pending on claim. The task
// page thread intentionally still shows them (humans see the full card).
func filterHeldMessages(messages []*domain.Message) []*domain.Message {
	out := make([]*domain.Message, 0, len(messages))
	for _, msg := range messages {
		if msg.Status == domain.MessageHeld {
			continue
		}
		out = append(out, msg)
	}
	return out
}

func taskIDFromPayload(payload json.RawMessage) string {
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return ""
	}
	if id, ok := obj["task_id"].(string); ok {
		return id
	}
	return ""
}

// listTaskMessages returns the task-scoped thread: every message on the
// task's assignee whose payload carries this task's id. Reuses the agent
// history store so no new persistence surface is needed.
func (s *Server) listTaskMessages(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadAccessibleTask(w, r)
	if !ok {
		return
	}
	filtered := []*domain.Message{}
	if task.AssigneeAgentID == "" {
		writeJSON(w, http.StatusOK, filtered)
		return
	}
	messages, err := s.store.ListAgentMessageHistory(r.Context(), task.AssigneeAgentID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	for _, msg := range messages {
		if taskIDFromPayload(msg.Payload) == task.ID {
			filtered = append(filtered, msg)
		}
	}
	// S-235: resolve sender display names (current agent name / user
	// first name) so the thread never renders raw GUIDs.
	refs := make([]actorRef, 0, len(filtered))
	for _, msg := range filtered {
		refs = append(refs, actorRef{kind: msg.FromType, id: msg.FromID})
	}
	decorateMessages(filtered, s.resolveActorDisplays(r.Context(), refs))
	writeJSON(w, http.StatusOK, filtered)
}

// createTaskMessage is the task-page composer: a user message routed to the
// task's assignee with task_id forced into the payload so the thread stays
// scoped even if the caller omits it.
func (s *Server) createTaskMessage(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadOwnedTask(w, r)
	if !ok {
		return
	}
	if task.AssigneeAgentID == "" {
		writeError(w, http.StatusBadRequest, "no_assignee", "task has no assigned agent to receive this message")
		return
	}
	var req messageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeError(w, http.StatusBadRequest, "empty_message", msgMessageRequired)
		return
	}
	messageType := req.Type
	if messageType == "" {
		messageType = domain.MessageConsult
	}
	if !messageType.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", msgTypeInvalid)
		return
	}
	u := currentUser(r.Context())
	attachments, err := s.resolveUploadAttachments(r, task.SquadID, req.Attachments)
	if err != nil {
		s.writeAttachmentError(w, err)
		return
	}
	// S-320 / WI-4: same pre-create rejection as the chat send path —
	// the task-page composer is a user-facing message-creation path too.
	if rej := s.checkBudgetForSend(r.Context(), task.AssigneeAgentID); rej != nil {
		recordBudgetSendRejection(rej)
		writeBudgetSendRejection(w, rej)
		return
	}
	// T-15: while the task is unclaimed (Backlog or To-Do) its thread
	// messages are HELD, not pending — ADR-0016 D6 says a task is
	// invisible to the agent until it is claimed, so an image attached
	// at creation time (or a composer note on a to-do card) must not
	// appear in the agent's chat/inbox yet. The messages stay on the
	// task page thread and are released to pending when the assignee
	// claims/starts the task (releaseHeldTaskMessages).
	msgStatus := domain.MessagePending
	if task.Status == domain.TaskBacklog || task.Status == domain.TaskTodo {
		msgStatus = domain.MessageHeld
	}
	created, err := s.store.CreateMessage(s.pendingUserAuditCtx(r, "task.message", "task", task.ID, task.SquadID, nil), &domain.Message{
		FromType:      "user",
		FromID:        u.ID,
		ToAgentID:     task.AssigneeAgentID,
		SquadID:       task.SquadID,
		Type:          messageType,
		Payload:       withAttachments(withTaskID(messagePayload(req), task.ID), attachments),
		Status:        msgStatus,
		CorrelationID: strings.TrimSpace(req.CorrelationID),
		MaxAttempts:   req.MaxAttempts,
		ExpiresAt:     messageExpiresAt(req),
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.syncAgentStatusFromPendingWork(r.Context(), task.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateTargetAgentState)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadOwnedTask(w, r)
	if !ok {
		return
	}
	previousAssignee := task.AssigneeAgentID
	var req struct {
		Title           *string `json:"title"`
		Description     *string `json:"description"`
		AssigneeAgentID *string `json:"assignee_agent_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "title must not be empty")
			return
		}
		task.Title = title
	}
	if req.Description != nil {
		task.Description = *req.Description
	}
	if !s.applyTaskAssigneeChange(r.Context(), w, task, req.AssigneeAgentID) {
		return
	}

	updated, err := s.store.UpdateTask(s.pendingUserAuditCtx(r, "task.update", "task", task.ID, task.SquadID, nil), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// S-181: assigning a task later (board drag-drop / edit) is the moment
	// the agent joins — record it in the thread just like create-with-assignee.
	// ADR-0016 D6: suppressed while the task is in Backlog; the event is
	// deferred to the backlog→to-do move in moveTask.
	if updated.AssigneeAgentID != "" && updated.AssigneeAgentID != previousAssignee && updated.Status != domain.TaskBacklog {
		if u := currentUser(r.Context()); u != nil {
			s.appendTaskThreadEvent(r.Context(), updated, "user", u.ID, domain.MessageConsult, taskAssignedThreadPrefix+updated.Title)
		}
	}
	if err := s.syncAffectedAgentsFromTaskChange(r.Context(), previousAssignee, updated.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// applyTaskAssigneeChange validates and applies an assignee change to the
// task. A non-empty assignee must exist and belong to the task's squad. On
// failure it writes the HTTP error and returns false.
func (s *Server) applyTaskAssigneeChange(ctx context.Context, w http.ResponseWriter, task *domain.Task, assigneeAgentID *string) bool {
	if assigneeAgentID == nil {
		return true
	}
	if *assigneeAgentID != "" {
		agent, err := s.store.GetAgent(ctx, *assigneeAgentID)
		if err != nil {
			writeStorageError(w, err)
			return false
		}
		if agent.SquadID != task.SquadID {
			writeError(w, http.StatusBadRequest, "bad_request", "assignee_agent_id must belong to this squad")
			return false
		}
	}
	task.AssigneeAgentID = *assigneeAgentID
	return true
}

func (s *Server) moveTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadOwnedOrAdminTask(w, r)
	if !ok {
		return
	}
	var req struct {
		Status domain.TaskStatus `json:"status"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.Status.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", msgStatusInvalid)
		return
	}
	previousAssignee := task.AssigneeAgentID
	previousStatus := task.Status
	task.Status = req.Status
	updated, err := s.store.UpdateTask(s.pendingUserAuditCtx(r, "task.move", "task", task.ID, task.SquadID, nil), task)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// ADR-0016 D6: a human promoting a task from Backlog to To-Do is the
	// moment it becomes claimable — emit the assignment thread event then,
	// attributed to the human who moved it. Only for assigned tasks; this
	// handler is human-only (agents move tasks via their own status paths,
	// which never target to-do).
	if previousStatus == domain.TaskBacklog && updated.Status == domain.TaskTodo && updated.AssigneeAgentID != "" {
		if u := currentUser(r.Context()); u != nil {
			s.appendTaskThreadEvent(r.Context(), updated, "user", u.ID, domain.MessageConsult, taskAssignedThreadPrefix+updated.Title)
		}
	}
	if err := s.syncAffectedAgentsFromTaskChange(r.Context(), previousAssignee, updated.AssigneeAgentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	// S-300: a human status move can unblock (or re-block) dependent
	// tasks owned by other agents — re-sync their busy/idle state too.
	if previousStatus != updated.Status {
		if err := s.syncDependentsFromTaskChange(r.Context(), updated.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
			return
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

// reorderBoardColumn (S-304) persists the vertical order of one board
// column: body {"task_ids": ["<uuid>", ...]} becomes positions 1..n for
// the squad's tasks in the given status column. The reorder is the
// pickup priority — ClaimNextTask takes the lowest-positioned to-do, so
// the topmost card is worked first. Dependency blocking (S-278) is
// untouched: blocked tasks are skipped regardless of position.
// resyncAgentsAfterReorder re-evaluates the busy/idle mirror for every
// agent holding a task in the reordered column (S-304). Best-effort on
// the listing: the reorder itself has already succeeded, so a listing
// failure only skips the wake-ups.
func (s *Server) resyncAgentsAfterReorder(ctx context.Context, boardID string, status domain.TaskStatus) error {
	tasks, err := s.store.ListTasks(ctx, boardID, status)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, t := range tasks {
		if t.AssigneeAgentID == "" || seen[t.AssigneeAgentID] {
			continue
		}
		seen[t.AssigneeAgentID] = true
		if err := s.syncAgentStatusFromPendingWork(ctx, t.AssigneeAgentID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) reorderBoardColumn(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadAccessibleSquad(w, r)
	if !ok {
		return
	}
	status := domain.TaskStatus(chi.URLParam(r, "status"))
	if !status.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown column status")
		return
	}
	var req struct {
		TaskIDs []string `json:"task_ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.TaskIDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "task_ids must not be empty")
		return
	}
	board, err := s.store.GetBoard(r.Context(), squad.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if err := s.store.ReorderTasks(s.pendingUserAuditCtx(r, "task.reorder", "board", board.ID, squad.ID, nil), board.ID, status, req.TaskIDs); err != nil {
		writeStorageError(w, err)
		return
	}
	// The column order changed; agents' pickup queues follow it on the
	// next claim. Re-sync affected agents' busy/idle mirror so wake-ups
	// reflect the new priority immediately.
	if err := s.resyncAgentsAfterReorder(r.Context(), board.ID, status); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	task, ok := s.loadOwnedTask(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteTask(s.pendingUserAuditCtx(r, "task.delete", "task", task.ID, task.SquadID, nil), task.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	if task.AssigneeAgentID != "" {
		if err := s.syncAgentStatusFromPendingWork(r.Context(), task.AssigneeAgentID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", msgUpdateAssignedAgentState)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) loadOwnedOrAdminSquad(w http.ResponseWriter, r *http.Request) (*domain.Squad, bool) {
	squad, err := s.store.GetSquad(r.Context(), chi.URLParam(r, "squadID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	u := currentUser(r.Context())
	if squad.OwnerID == u.ID || u.Role == domain.RolePlatformAdmin {
		return squad, true
	}
	writeError(w, http.StatusForbidden, "forbidden", msgNotSquadOwner)
	return nil, false
}

func (s *Server) loadOwnedOrAdminAgent(w http.ResponseWriter, r *http.Request) (*domain.Agent, bool) {
	agent, err := s.store.GetAgent(r.Context(), chi.URLParam(r, "agentID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureOwnedOrAdminSquad(w, r, agent.SquadID); !ok {
		return nil, false
	}
	return agent, true
}

func (s *Server) loadOwnedSquad(w http.ResponseWriter, r *http.Request) (*domain.Squad, bool) {
	squad, ok := s.loadAccessibleSquad(w, r)
	if !ok {
		return nil, false
	}
	if squad.OwnerID != currentUser(r.Context()).ID {
		writeError(w, http.StatusForbidden, "forbidden", msgNotSquadOwner)
		return nil, false
	}
	return squad, true
}

func (s *Server) loadAccessibleSquad(w http.ResponseWriter, r *http.Request) (*domain.Squad, bool) {
	squad, err := s.store.GetSquad(r.Context(), chi.URLParam(r, "squadID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	u := currentUser(r.Context())
	if squad.OwnerID == u.ID || u.Role == domain.RolePlatformAdmin {
		return squad, true
	}
	ok, err := s.store.UserMayAccessSquad(r.Context(), u.ID, squad.ID, "read")
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if !ok {
		s.recordUserAudit(r, auditAccessDenied, "squad", squad.ID, squad.ID, nil)
		writeError(w, http.StatusForbidden, "forbidden", "you do not have access to this squad")
		return nil, false
	}
	return squad, true
}

func (s *Server) loadAccessibleAgent(w http.ResponseWriter, r *http.Request) (*domain.Agent, bool) {
	return s.loadAgentForAction(w, r, "read")
}

func (s *Server) loadAgentForAction(w http.ResponseWriter, r *http.Request, action string) (*domain.Agent, bool) {
	agent, err := s.store.GetAgent(r.Context(), chi.URLParam(r, "agentID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureSquadActionAccess(w, r, agent.SquadID, action, false); !ok {
		return nil, false
	}
	return agent, true
}

// loadAgentForSettingsRead lets the squad owner or a platform admin read
// an agent's owner-managed settings: built-in grants, resource grants,
// command access and effective tools. Changing them stays owner-only
// (loadOwnedAgent); squad members with read access do not see them.
func (s *Server) loadAgentForSettingsRead(w http.ResponseWriter, r *http.Request) (*domain.Agent, bool) {
	if u := currentUser(r.Context()); u != nil && u.Role == domain.RolePlatformAdmin {
		return s.loadAccessibleAgent(w, r)
	}
	return s.loadOwnedAgent(w, r)
}

func (s *Server) loadOwnedAgent(w http.ResponseWriter, r *http.Request) (*domain.Agent, bool) {
	agent, err := s.store.GetAgent(r.Context(), chi.URLParam(r, "agentID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureSquadAccess(w, r, agent.SquadID, true); !ok {
		return nil, false
	}
	return agent, true
}

func (s *Server) loadAccessibleTask(w http.ResponseWriter, r *http.Request) (*domain.Task, bool) {
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureSquadAccess(w, r, task.SquadID, false); !ok {
		return nil, false
	}
	return task, true
}

func (s *Server) loadOwnedTask(w http.ResponseWriter, r *http.Request) (*domain.Task, bool) {
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureSquadAccess(w, r, task.SquadID, true); !ok {
		return nil, false
	}
	return task, true
}

// loadOwnedOrAdminTask loads a task and admits the squad owner OR the
// platform admin (S-341): incident recovery sometimes needs a move or a
// dependency edit on a squad nobody owns — until now the only remaining
// path was direct database surgery. Used by the human move/dependency
// endpoints; the platform-admin audit trail records the override.
func (s *Server) loadOwnedOrAdminTask(w http.ResponseWriter, r *http.Request) (*domain.Task, bool) {
	task, err := s.store.GetTask(r.Context(), chi.URLParam(r, "taskID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if _, ok := s.ensureOwnedOrAdminSquad(w, r, task.SquadID); !ok {
		return nil, false
	}
	return task, true
}

func (s *Server) ensureSquadAccess(w http.ResponseWriter, r *http.Request, squadID string, ownerOnly bool) (*domain.Squad, bool) {
	return s.ensureSquadActionAccess(w, r, squadID, "read", ownerOnly)
}

func (s *Server) ensureSquadActionAccess(w http.ResponseWriter, r *http.Request, squadID string, action string, ownerOnly bool) (*domain.Squad, bool) {
	squad, err := s.store.GetSquad(r.Context(), squadID)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	u := currentUser(r.Context())
	if squad.OwnerID == u.ID || (!ownerOnly && u.Role == domain.RolePlatformAdmin) {
		return squad, true
	}
	if !ownerOnly {
		ok, err := s.store.UserMayAccessSquad(r.Context(), u.ID, squad.ID, action)
		if err != nil {
			writeStorageError(w, err)
			return nil, false
		}
		if ok {
			return squad, true
		}
	}
	if ownerOnly {
		s.recordUserAudit(r, auditAccessDenied, "squad", squad.ID, squad.ID, nil)
		writeError(w, http.StatusForbidden, "forbidden", msgNotSquadOwner)
	} else {
		s.recordUserAudit(r, auditAccessDenied, "squad", squad.ID, squad.ID, nil)
		writeError(w, http.StatusForbidden, "forbidden", "you do not have access to this squad")
	}
	return nil, false
}

func (s *Server) ensureOwnedOrAdminSquad(w http.ResponseWriter, r *http.Request, squadID string) (*domain.Squad, bool) {
	squad, err := s.store.GetSquad(r.Context(), squadID)
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	u := currentUser(r.Context())
	if squad.OwnerID == u.ID || u.Role == domain.RolePlatformAdmin {
		return squad, true
	}
	s.recordUserAudit(r, auditAccessDenied, "squad", squad.ID, squad.ID, nil)
	writeError(w, http.StatusForbidden, "forbidden", msgNotSquadOwner)
	return nil, false
}

// recordUserAudit writes an audit entry after the fact. Use it only for
// denials, observations and changes outside the database (S-456); a change
// stored in the database attaches its entry with pendingUserAuditCtx
// instead, so the two commit together.
func (s *Server) recordUserAudit(r *http.Request, action, resourceType, resourceID, squadID string, metadata json.RawMessage) {
	if err := s.recordUserAuditRequired(r, action, resourceType, resourceID, squadID, metadata); err != nil {
		noteAuditWriteFailure(action, resourceType, resourceID, err)
	}
}

// noteAuditWriteFailure makes a failed after-the-fact audit write visible
// (S-456): it is logged and counted in audit_write_failures_total rather
// than dropped.
func noteAuditWriteFailure(action, resourceType, resourceID string, err error) {
	metrics.AuditWriteFailures.WithLabelValues(action).Inc()
	slog.Error("audit write failed", "action", action, "resource_type", resourceType, "resource_id", resourceID, "err", err)
}

// pendingUserAuditCtx attaches a same-transaction audit entry to the
// request context (S-86). The next significant store mutation drains and
// writes it inside its transaction: a committed change always carries its
// audit record, and an audit-write failure rolls the mutation back.
func (s *Server) pendingUserAuditCtx(r *http.Request, action, resourceType, resourceID, squadID string, metadata json.RawMessage) context.Context {
	return storage.WithPendingAudit(r.Context(), s.userAuditEntry(r, action, resourceType, resourceID, squadID, metadata))
}

// userAuditEntry builds the audit entry pendingUserAuditCtx attaches, for
// handlers that commit more than one entry with a mutation.
func (s *Server) userAuditEntry(r *http.Request, action, resourceType, resourceID, squadID string, metadata json.RawMessage) *domain.AuditEntry {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	actorType, actorID := requestAuditActor(r)
	return &domain.AuditEntry{
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	}
}

// requestAuditActor is the audit actor of a request: the signed-in user,
// else the system.
func requestAuditActor(r *http.Request) (actorType, actorID string) {
	if u := currentUser(r.Context()); u != nil {
		return "user", u.ID
	}
	return "system", ""
}

// pendingAgentAuditCtx is the agent-actor counterpart of pendingUserAuditCtx
// (S-86): the audit entry commits with the next store mutation that drains it.
func (s *Server) pendingAgentAuditCtx(r *http.Request, agentID, action, resourceType, resourceID, squadID string, metadata json.RawMessage) context.Context {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	return storage.WithPendingAudit(r.Context(), &domain.AuditEntry{
		ActorType:    "agent",
		ActorID:      agentID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	})
}

func (s *Server) recordUserAuditRequired(r *http.Request, action, resourceType, resourceID, squadID string, metadata json.RawMessage) error {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	u := currentUser(r.Context())
	if u == nil {
		return nil
	}
	return s.store.RecordAudit(r.Context(), &domain.AuditEntry{
		ActorType:    "user",
		ActorID:      u.ID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	})
}

func (s *Server) recordAgentAudit(r *http.Request, agentID, action, resourceType, resourceID, squadID string, metadata json.RawMessage) {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	if err := s.store.RecordAudit(r.Context(), &domain.AuditEntry{
		ActorType:    "agent",
		ActorID:      agentID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	}); err != nil {
		noteAuditWriteFailure(action, resourceType, resourceID, err)
	}
}

func (s *Server) recordSystemAudit(ctx context.Context, action, resourceType, resourceID, squadID string, metadata json.RawMessage) error {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	err := s.store.RecordAudit(ctx, systemAuditEntry(action, resourceType, resourceID, squadID, metadata))
	if err != nil {
		noteAuditWriteFailure(action, resourceType, resourceID, err)
	}
	return err
}

// systemAuditEntry builds a system-actor audit entry, for
// recordSystemAudit and for pending (same-transaction) use.
func systemAuditEntry(action, resourceType, resourceID, squadID string, metadata json.RawMessage) *domain.AuditEntry {
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	return &domain.AuditEntry{
		ActorType:    "system",
		ActorID:      uuid.Nil.String(),
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		SquadID:      squadID,
		Metadata:     metadata,
	}
}

func (s *Server) syncAffectedAgentsFromTaskChange(ctx context.Context, beforeAgentID, afterAgentID string) error {
	if beforeAgentID != "" {
		if err := s.syncAgentStatusFromPendingWork(ctx, beforeAgentID); err != nil {
			return err
		}
	}
	if afterAgentID != "" && afterAgentID != beforeAgentID {
		if err := s.syncAgentStatusFromPendingWork(ctx, afterAgentID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) syncAgentStatusFromPendingWork(ctx context.Context, agentID string) error {
	derived, err := s.deriveAgentStatusFromWork(ctx, agentID)
	if err != nil {
		return err
	}
	return s.setAgentStatusAndMirror(ctx, agentID, derived)
}

// deriveAgentStatusFromWork S-300: single source of truth for what an
// agent's status should be given the work it owns.
//
//	in-progress task, a to-do with no unsatisfied dependency, or an
//	unread inbox message  -> busy   (there is something to do NOW)
//	every remaining to-do blocked upstream -> blocked (work exists but is
//	unclaimable — ClaimNextTask (S-278) will not pick it up)
//	nothing             -> idle
//
// Before this, any to-do counted as "pending", so an agent whose only
// work was dependency-blocked was held ghost-busy forever: the idle
// heartbeat kept upgrading to busy with no reachable work.
func (s *Server) deriveAgentStatusFromWork(ctx context.Context, agentID string) (domain.AgentStatus, error) {
	tasks, err := s.store.ListAgentTasks(ctx, agentID)
	if err != nil {
		return domain.AgentIdle, err
	}
	blockedWork := false
	for _, task := range tasks {
		switch task.Status {
		case domain.TaskInProgress:
			return domain.AgentBusy, nil
		case domain.TaskTodo:
			// S-300: a to-do whose upstream dependencies are not done is
			// WAITING, not pending — ClaimNextTask (S-278) will not pick it
			// up, so counting it here would hold the agent ghost-busy: the
			// idle heartbeat keeps upgrading to busy with no reachable work.
			blockers, err := s.store.UnsatisfiedDependencies(ctx, task.ID)
			if err != nil {
				return domain.AgentIdle, err
			}
			if len(blockers) == 0 {
				return domain.AgentBusy, nil
			}
			blockedWork = true
		}
	}
	hasMessages, err := s.store.HasPendingMessages(ctx, agentID)
	if err != nil {
		return domain.AgentIdle, err
	}
	if hasMessages {
		return domain.AgentBusy, nil
	}
	if blockedWork {
		return domain.AgentBlocked, nil
	}
	return domain.AgentIdle, nil
}

// syncDependentsFromTaskChange S-300: re-evaluate agents assigned to
// tasks that DEPEND on a task whose status just changed. Without this, a
// completed upstream task leaves downstream agents idle (pods possibly
// scaled to zero) until some unrelated event wakes them — the mirror in
// syncAgentStatusFromPendingWork only follows the changed task's own
// assignee. Idempotent; safe to call on any status transition.
func (s *Server) syncDependentsFromTaskChange(ctx context.Context, taskID string) error {
	deps, err := s.store.ListTaskDependencies(ctx, taskID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, dep := range deps.Dependents {
		if dep.AssigneeAgentID == "" || seen[dep.AssigneeAgentID] {
			continue
		}
		seen[dep.AssigneeAgentID] = true
		if err := s.syncAgentStatusFromPendingWork(ctx, dep.AssigneeAgentID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) setAgentStatusAndMirror(ctx context.Context, agentID string, status domain.AgentStatus) error {
	// S-203 WP3 / S-319 (fail closed): a budget-blocked owner's agents
	// never *start*, and a failed block check refuses the idle→busy
	// transition too. NEVER-INTERRUPT GUARDRAIL: an already-busy agent
	// passes through regardless of verdict — the pod is mid-turn and must
	// not be killed; it tears down at end of turn via the idle mirror
	// with the blocked idle-timeout override. The pass-through requires
	// positively confirming the current status is busy; if the status
	// cannot be read we refuse (fail closed) rather than assume.
	if status == domain.AgentBusy {
		if verdict := s.checkAgentBudget(ctx, agentID); verdict != BudgetAllowed {
			agent, err := s.store.GetAgent(ctx, agentID)
			if err != nil || agent.Status != domain.AgentBusy {
				log.Printf("budget-enforce: refused busy transition for agent %s (verdict %d, fail closed)", agentID, verdict)
				// S-321 / WI-9: confirmed blocks at the chokepoint
				// count as rejected turns (unverifiable is already in
				// budget_check_errors_total via checkAgentBudget).
				if verdict == BudgetBlocked {
					metrics.TurnsRejectedBudget.WithLabelValues(s.budgetBlockSourceForAgent(ctx, agentID), "chokepoint").Inc()
				}
				return nil
			}
		}
	}
	return s.store.SetAgentStatus(ctx, agentID, status)
}

func auditLimit(r *http.Request) int {
	return boundedIntQuery(r, "limit", 100, 500)
}

func boundedIntQuery(r *http.Request, key string, fallback int, maximum int) int {
	limit, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil || limit <= 0 {
		return fallback
	}
	if limit > maximum {
		return maximum
	}
	return limit
}

func durationSecondsQuery(r *http.Request, key string, fallback time.Duration, maximum time.Duration) time.Duration {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	seconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || seconds < 0 {
		return fallback
	}
	duration := time.Duration(seconds * float64(time.Second))
	if duration > maximum {
		return maximum
	}
	return duration
}

func boolAsInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func trimRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func defaultMeteringCurrency(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "USD"
	}
	return value
}

// orString returns value when non-empty, otherwise the fallback.
func orString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func writeStorageError(w http.ResponseWriter, err error) {
	// S-389: the store re-checks grant constraints under the resource row
	// lock; a ceiling narrowed since the handler's check lands here.
	var ceilingErr *storage.GrantCeilingError
	if errors.As(err, &ceilingErr) {
		writeViolations(w, codeGrantEscalation, msgGrantEscalation, ceilingErr.Violations)
		return
	}
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "resource already exists")
	default:
		slog.Error("unexpected storage error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal", "unexpected storage error")
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// defaultSearchProviders builds the production provider set from
// control-plane secrets (BT-2, ADR-0012 §3): duckduckgo is always
// available (keyless); brave/perplexity are registered only when their
// API key is present. A selected-but-absent provider maps to 502 at
// request time — keys never leave this process.
func defaultSearchProviders(cfg *config.Config) map[string]search.Provider {
	providers := map[string]search.Provider{
		"duckduckgo": search.NewDuckDuckGo(&http.Client{Timeout: 30 * time.Second}),
	}
	if cfg == nil {
		return providers
	}
	if cfg.SearchBraveAPIKey != "" {
		providers["brave"] = search.NewBrave(&http.Client{Timeout: 30 * time.Second}, cfg.SearchBraveAPIKey)
	}
	if cfg.SearchPerplexityAPIKey != "" {
		providers["perplexity"] = search.NewPerplexity(&http.Client{Timeout: 60 * time.Second}, cfg.SearchPerplexityAPIKey)
	}
	return providers
}

func generatedCredentialRef(namespace, agentID string) string {
	return fmt.Sprintf("k8s://%s/agent-%s-credential-%s", namespace, agentID, uuid.NewString()[:8])
}

func workerIDFromRequest(r *http.Request, agentID string) string {
	workerID := strings.TrimSpace(r.Header.Get("X-Skquad-Worker-ID"))
	if workerID == "" {
		return agentID
	}
	return workerID
}

func requireExecutionFence(w http.ResponseWriter, executionID string, fencingToken string) (string, string, bool) {
	executionID = strings.TrimSpace(executionID)
	fencingToken = strings.TrimSpace(fencingToken)
	if executionID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "execution_id is required")
		return "", "", false
	}
	if fencingToken == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "fencing_token is required")
		return "", "", false
	}
	return executionID, fencingToken, true
}

func generatedVirtualKeyRef(namespace, agentID string) string {
	return fmt.Sprintf("k8s://%s/agent-%s-virtual-key-%s", namespace, agentID, uuid.NewString()[:8])
}

func bearerToken(authorization string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(authorization, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(authorization, prefix))
}

// matchesAgentCredential verifies an agent bearer token against the stored
// credential hash in constant time. An identity without a hash never
// matches (S-362): legacy rows used to fall back to comparing the token
// with CredentialRef, but that reference is a predictable string returned
// in API responses, so the fallback let anyone who could read it
// impersonate the agent. Such identities must be rotated.
func matchesAgentCredential(token string, identity *domain.AgentIdentity) bool {
	if token == "" || identity == nil || identity.CredentialHash == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashCredential(token)), []byte(identity.CredentialHash)) == 1
}

func generateCredential() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func hashCredential(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawStdEncoding.EncodeToString(sum[:])
}
