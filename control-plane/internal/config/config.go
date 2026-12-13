// Package config loads control-plane configuration from environment variables.
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/breakglass"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// AuthMode selects how the API authenticates human users.
type AuthMode string

// SKQUAD_AUTH_MODE has no default (S-361): an unset or unknown value is a
// config error and the API server refuses to start.
const (
	// AuthDev disables authN and uses a fixed platform-admin principal.
	// Development only: by default it serves only loopback callers (see
	// DevAuthAllowRemote) and never callers that present agent credentials.
	AuthDev AuthMode = "dev"
	// AuthOIDC validates Bearer JWTs against the configured OIDC issuer.
	AuthOIDC AuthMode = "oidc"
)

// Config holds all control-plane settings.
type Config struct {
	// HTTP
	Addr string // listen address, e.g. ":8080"
	// InternalAddr / MetricsAddr are the S-359 (ADR-0021 release N)
	// second and third listeners: the internal API for workload callers
	// (projected ServiceAccount token + TokenReview) and the Prometheus
	// scrape endpoint. See internal_api.go.
	InternalAddr string // SKQUAD_INTERNAL_ADDR, default ":8081"
	MetricsAddr  string // SKQUAD_METRICS_ADDR, default ":9091"

	// AuthN
	AuthMode  AuthMode
	IssuerURL string // OIDC issuer (AuthMode=oidc)
	Audience  string // expected JWT audience
	// OIDCAdminGroups binds IdP group claims to platform_admin. Without it every
	// OIDC principal lands as RoleUser and the admin UI is unreachable.
	OIDCAdminGroups []string
	// BreakGlass* configure an OIDC-independent admin path (see
	// internal/breakglass). Everything here is ConfigMap-safe EXCEPT the two
	// secrets, which must come from a SealedSecret:
	// SKQUAD_BREAKGLASS_PASSWORD_HASH and SKQUAD_BREAKGLASS_JWT_KEY.
	// The on/off switch is deliberately a plain ConfigMap value so it can be
	// flipped without re-sealing anything.
	BreakGlassEnabled      bool          // SKQUAD_BREAKGLASS_ENABLED (default false)
	BreakGlassUsername     string        // SKQUAD_BREAKGLASS_USERNAME
	BreakGlassPasswordHash string        // SKQUAD_BREAKGLASS_PASSWORD_HASH (argon2id PHC) - SECRET
	BreakGlassJWTKey       string        // SKQUAD_BREAKGLASS_JWT_KEY - SECRET
	BreakGlassAllowedCIDRs []string      // SKQUAD_BREAKGLASS_ALLOWED_CIDRS (comma-separated)
	BreakGlassTokenTTL     time.Duration // SKQUAD_BREAKGLASS_TOKEN_TTL (default 60m)
	BreakGlassMaxAttempts  int           // SKQUAD_BREAKGLASS_MAX_ATTEMPTS (default 5)
	BreakGlassWindow       time.Duration // SKQUAD_BREAKGLASS_WINDOW (default 15m)
	DevEmail               string        // fixed principal email (AuthMode=dev)
	DevName                string        // fixed principal name (AuthMode=dev)
	// DevAuthAllowRemote (S-361) lets AuthMode=dev serve the dev principal to
	// non-loopback callers. Default false: dev mode answers only requests
	// whose TCP peer is 127.0.0.0/8 or ::1. SKQUAD_DEV_AUTH_ALLOW_REMOTE.
	DevAuthAllowRemote bool

	// Storage
	DatabaseURL string // Postgres DSN

	// Kubernetes (CR writer)
	K8sEnabled      bool
	K8sAPIBase      string // e.g. https://kubernetes.default.svc
	K8sNamespace    string // namespace where Squad/Agent CRs live
	K8sTokenFile    string // path to service-account token
	K8sCAFile       string // PEM of trusted CAs for the API (default: in-cluster SA CA)
	K8sGroupVersion string // e.g. skquad.io/v1
	K8sInsecure     bool   // skip TLS verification (dev)
	AgentImage      string // image written into Agent CR specs
	ControlPlaneURL string // URL written into Agent CR specs for runtime callbacks
	LLMGatewayURL   string // URL written into Agent CR specs for LLM gateway calls
	// BrowserPerAgent (S-375, docs/browser-per-agent.md): when true the
	// CR writer emits spec.browser for agents that hold an active browser
	// grant, so the operator runs a dedicated browser pod per agent, and
	// the agent API reports that pod's state. Default false: the shared
	// browser-service keeps serving every agent.
	BrowserPerAgent bool // SKQUAD_BROWSER_PER_AGENT, default false

	// LiteLLM gateway management
	LiteLLMAdminURL      string // URL used by the API server for LiteLLM key management
	LiteLLMMasterKey     string // LiteLLM proxy admin key used for virtual-key provisioning
	GatewayCallbackToken string // internal bearer token for gateway callbacks into the API
	// LLMGatewayDeployment is the K8s Deployment name of the LiteLLM
	// gateway (S-GWREG). The control plane rollout-restarts it after any
	// gateway model-deployment change because the litellm router only
	// picks up DB-persisted models on pod restart (docs/llm-gateway.md).
	LLMGatewayDeployment string // SKQUAD_LLM_GATEWAY_DEPLOYMENT, default skquad-llm-gateway

	// TG-3: governed egress gateway façade. When WebFetchViaGateway is
	// true AND ToolGatewayURL is set, POST /api/v1/tools/web_fetch is
	// forwarded to the tool gateway (/v1/web/fetch) with the agent's
	// credential headers passed through; the runtime contract is
	// unchanged. Empty ToolGatewayURL (default) keeps the legacy CP-side
	// fetch path — a safe rollback for deployments without a gateway.
	ToolGatewayURL     string // SKQUAD_TOOL_GATEWAY_URL, e.g. http://tool-gateway.skquad-system.svc.cluster.local:8080
	WebFetchViaGateway bool   // SKQUAD_WEBFETCH_VIA_GATEWAY, default true

	// TG-5 slice B2a: CP→gateway trusted-internal shared secret used for
	// the reverse (control-plane-initiated) direction, e.g. MCP tool
	// enumeration at registration (POST /internal/mcp/enumerate with
	// X-Skquad-Internal-Token). Mirrors the gateway's env var of the
	// same name. SECRET: never logged, never echoed.
	//
	// S-359 PR-1c (interim): the CP also REQUIRES this token, in the
	// same header, on every gateway-facing /internal/v1 route
	// (requireInternalToken). Empty ⇒ those routes answer 503
	// internal_auth_unconfigured (fail closed). ADR-0021 PR-2
	// (projected SA token + TokenReview) deletes this inbound check;
	// the CP will never accept both credentials side by side.
	GatewayInternalToken string // SKQUAD_GATEWAY_INTERNAL_TOKEN - SECRET

	// TG-11 slice D: bearer token accepted on the CP internal drift
	// surface (POST /internal/v1/drift-reports, GET
	// /internal/v1/artifact-resources) by the terminal-service drift
	// runner. Direction-scoped to drift ingest — separate from the
	// gateway/browser/terminal tokens. Empty = surface unconfigured (503).
	// SECRET: never logged, never echoed.
	DriftIngestToken string // SKQUAD_DRIFT_INGEST_TOKEN - SECRET

	// S-359 PR-1b: legacy source-IP guard on the /internal/v1 routes
	// served on the public listener (:8080). The guard admits a request
	// only when its TCP source IP (r.RemoteAddr — X-Forwarded-For is
	// never consulted) belongs to a Running pod in the control-plane's
	// own namespace (K8sNamespace) matching InternalIPGuardSelector.
	// The drift routes are exempt (bearer-token protected, cross-
	// namespace caller).
	//
	// InternalIPGuard is "" (auto: on iff K8sEnabled), "enabled" or
	// "disabled". "enabled" without K8sEnabled is a startup error (the
	// guard cannot list pods); "disabled" is an explicit escape hatch
	// and is logged loudly at startup.
	InternalIPGuard         string        // SKQUAD_INTERNAL_IP_GUARD
	InternalIPGuardTTL      time.Duration // SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS (default 5s, 1..10)
	InternalIPGuardSelector string        // SKQUAD_INTERNAL_IP_GUARD_SELECTOR (default app.kubernetes.io/component=tool-gateway)

	// S-359 (ADR-0021 release N): workload identity on the internal
	// listener (InternalAddr). InternalAudience is the audience the
	// callers' projected ServiceAccount tokens carry and the CP passes
	// to TokenReview; empty ⇒ the internal listener's workload-guarded
	// routes answer 503 (fail closed). InternalWorkloadRoles maps an
	// exact ServiceAccount username to its role (no wildcards).
	InternalAudience      string            // SKQUAD_INTERNAL_AUDIENCE
	InternalWorkloadRoles map[string]string // SKQUAD_INTERNAL_WORKLOAD_ROLES ("username=role,...")

	// Built-in web_search providers (BT-2, ADR-0012 §3). SECRETS: they
	// must come from a SealedSecret on the control-plane deployment and
	// never cross to the agent runtime. Empty key = provider unavailable
	// (selected provider without a key → 502 at request time).
	SearchBraveAPIKey      string // SKQUAD_SEARCH_BRAVE_API_KEY - SECRET
	SearchPerplexityAPIKey string // SKQUAD_SEARCH_PERPLEXITY_API_KEY - SECRET

	// Memory
	MemoryEmbeddingsEnabled bool   // semantic memory retrieval uses embeddings only when true
	MemoryEmbeddingModel    string // embedding model name for generated vectors
	// MemoryEmbedderURL overrides the in-cluster embedder endpoint used
	// for gateway registration (S-212). Empty → the chart-standard
	// skquad-embedder.<release-ns>.svc:8080/v1.
	MemoryEmbedderURL string

	// Behaviour
	DefaultIdleTimeout        time.Duration
	ReaperInterval            time.Duration // how often the execution reaper runs
	ReaperGrace               time.Duration // extra time beyond the lease before an execution is declared dead
	ConsultSweepInterval      time.Duration // S-173: how often the consult-timeout sweeper runs
	ConsultTimeout            time.Duration // S-173: default reply deadline for agent consults
	StuckScanInterval         time.Duration // S-197: how often the stuck-task scanner sweeps
	TaskStuckThreshold        time.Duration // S-197: silence (thread + heartbeat) before a task_stuck alert fires; also the per-task dedupe window
	MCPDriftScanInterval      time.Duration // TG-5 slice B2b: how often the MCP upstream drift scanner re-enumerates (default 1h)
	NotificationSweepInterval time.Duration // S-198: how often the notification retention sweep runs (SKQUAD_NOTIFICATION_SWEEP_INTERVAL_SECONDS)
	NotificationRetention     time.Duration // S-198: age past which READ notifications are purged (SKQUAD_NOTIFICATION_RETENTION_DAYS, default 90d)

	// Agent workspace storage (S-138). Platform-admin knobs only: squad
	// owners pick a size within [0, MaxAgentStorage]; the StorageClass is
	// never tenant-selectable (portability rule, mirrors S-135).
	DefaultAgentStorageSize string // SKQUAD_DEFAULT_AGENT_STORAGE_SIZE (default "2Gi")
	MaxAgentStorage         string // SKQUAD_MAX_AGENT_STORAGE (default "10Gi")
	StorageClass            string // SKQUAD_STORAGE_CLASS ("" = cluster default, omitted from PVC)

	// AgentFlavors (S-294) maps a flavor NAME to the admin-approved image
	// ref (pin by digest) written into the Agent CR when an agent selects
	// that flavor. SKQUAD_AGENT_FLAVORS is a JSON object, e.g.
	// {"node-dev":"ghcr.io/acme/agent-node@sha256:..."}. The "base"
	// flavor needs no entry: it always resolves to AgentImage. The map is
	// ALSO the tenant-facing allowlist — an agent may only select a
	// flavor listed here (plus "base").
	AgentFlavors map[string]string // SKQUAD_AGENT_FLAVORS (JSON, default {})

	// AgentFlavorResources (GP-0) maps a flavor NAME to a pod resource
	// class (requests/limits tier). SKQUAD_AGENT_FLAVOR_RESOURCES is a
	// JSON object, e.g.
	// {"full":{"cpuRequest":"250m","memoryRequest":"1Gi","cpuLimit":"2","memoryLimit":"2Gi"}}
	// A flavor with no entry gets the operator's platform default tier
	// (ConfigMap override → operator env → built-in, S-287 chain).
	// The toolchain in a flavor changes capability, never authorization;
	// the resource class only sizes the pod that capability needs.
	AgentFlavorResources map[string]FlavorResources // SKQUAD_AGENT_FLAVOR_RESOURCES (JSON, default {})

	// AgentDefaultFlavor (GP-0) is the flavor an agent gets when it has
	// none set explicitly (agents created before S-294 included).
	// SKQUAD_AGENT_DEFAULT_FLAVOR, default "base". Must be "base" or a
	// key of AgentFlavors — validated at boot, fail closed.
	AgentDefaultFlavor string // SKQUAD_AGENT_DEFAULT_FLAVOR

	// Component versions (S-130 About page). The Helm chart supplies these
	// from the image tags it actually deploys, so the About page reflects
	// the running release. "unknown" when unset (e.g. bare `go run`).
	APIServerVersion    string // SKQUAD_VERSION
	OperatorVersion     string // SKQUAD_OPERATOR_VERSION
	AgentRuntimeVersion string // SKQUAD_AGENT_RUNTIME_VERSION
	LLMGatewayVersion   string // SKQUAD_LLM_GATEWAY_VERSION
	WebUIVersion        string // SKQUAD_WEB_UI_VERSION
	// GitCommit (S-141) is the commit the release was built from, shown next to
	// the semantic version on the About page.
	// SKQUAD_GIT_COMMIT (chart git.commit) wins when set to something other
	// than "unknown"; otherwise SKQUAD_COMMIT, which the image bakes in at
	// build time from the CI build arg; otherwise "unknown".
	GitCommit string
}

// Load reads configuration from the environment, applying defaults. It is
// for the API server: SKQUAD_AUTH_MODE is required (S-361).
func Load() (*Config, error) {
	return load(true)
}

// LoadWithoutAuth is Load for binaries that serve no HTTP API and so
// authenticate nobody (cmd/embed-backfill). It skips the auth-mode checks,
// so a Job that does not carry SKQUAD_AUTH_MODE still starts. Every other
// setting is read and validated exactly as in Load. Never use it for a
// process that serves requests.
func LoadWithoutAuth() (*Config, error) {
	return load(false)
}

func load(checkAuth bool) (*Config, error) {
	agentFlavors, err := parseAgentFlavors(os.Getenv("SKQUAD_AGENT_FLAVORS"))
	if err != nil {
		return nil, err
	}
	agentFlavorResources, err := parseAgentFlavorResources(os.Getenv("SKQUAD_AGENT_FLAVOR_RESOURCES"))
	if err != nil {
		return nil, err
	}
	agentDefaultFlavor, err := parseAgentDefaultFlavor(os.Getenv("SKQUAD_AGENT_DEFAULT_FLAVOR"), agentFlavors)
	if err != nil {
		return nil, err
	}
	workloadRoles, err := ParseWorkloadRoles(os.Getenv("SKQUAD_INTERNAL_WORKLOAD_ROLES"))
	if err != nil {
		return nil, err
	}
	c := &Config{
		Addr:                      envOr("SKQUAD_ADDR", ":8080"),
		InternalAddr:              envOr("SKQUAD_INTERNAL_ADDR", DefaultInternalAddr),
		MetricsAddr:               envOr("SKQUAD_METRICS_ADDR", DefaultMetricsAddr),
		InternalAudience:          strings.TrimSpace(os.Getenv("SKQUAD_INTERNAL_AUDIENCE")),
		InternalWorkloadRoles:     workloadRoles,
		AuthMode:                  AuthMode(strings.TrimSpace(os.Getenv("SKQUAD_AUTH_MODE"))),
		IssuerURL:                 os.Getenv("SKQUAD_OIDC_ISSUER"),
		Audience:                  os.Getenv("SKQUAD_OIDC_AUDIENCE"),
		OIDCAdminGroups:           envList("SKQUAD_OIDC_ADMIN_GROUPS"),
		BreakGlassEnabled:         envBool("SKQUAD_BREAKGLASS_ENABLED", false),
		BreakGlassUsername:        strings.TrimSpace(os.Getenv("SKQUAD_BREAKGLASS_USERNAME")),
		BreakGlassPasswordHash:    strings.TrimSpace(os.Getenv("SKQUAD_BREAKGLASS_PASSWORD_HASH")),
		BreakGlassJWTKey:          strings.TrimSpace(os.Getenv("SKQUAD_BREAKGLASS_JWT_KEY")),
		BreakGlassAllowedCIDRs:    envList("SKQUAD_BREAKGLASS_ALLOWED_CIDRS"),
		BreakGlassTokenTTL:        envDuration("SKQUAD_BREAKGLASS_TOKEN_TTL", 60*time.Minute),
		BreakGlassMaxAttempts:     envInt("SKQUAD_BREAKGLASS_MAX_ATTEMPTS", 5),
		BreakGlassWindow:          envDuration("SKQUAD_BREAKGLASS_WINDOW", 15*time.Minute),
		DevEmail:                  envOr("SKQUAD_DEV_EMAIL", "dev@skquad.local"),
		DevName:                   envOr("SKQUAD_DEV_NAME", "Dev Admin"),
		DevAuthAllowRemote:        envBool("SKQUAD_DEV_AUTH_ALLOW_REMOTE", false),
		DatabaseURL:               os.Getenv("SKQUAD_DATABASE_URL"),
		K8sEnabled:                envBool("SKQUAD_K8S_ENABLED", false),
		K8sAPIBase:                envOr("SKQUAD_K8S_API_BASE", "https://kubernetes.default.svc"),
		K8sNamespace:              envOr("SKQUAD_K8S_NAMESPACE", "skquad-system"),
		K8sTokenFile:              envOr("SKQUAD_K8S_TOKEN_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/token"),
		K8sCAFile:                 envOr("SKQUAD_K8S_CA_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"),
		K8sGroupVersion:           envOr("SKQUAD_K8S_GROUP_VERSION", "skquad.io/v1"),
		K8sInsecure:               envBool("SKQUAD_K8S_INSECURE", false),
		AgentImage:                envOr("SKQUAD_AGENT_IMAGE", "skquad/agent-runtime:0.1.0"),
		ControlPlaneURL:           os.Getenv("SKQUAD_CONTROL_PLANE_URL"),
		LLMGatewayURL:             os.Getenv("SKQUAD_LLM_GATEWAY_URL"),
		BrowserPerAgent:           envBool("SKQUAD_BROWSER_PER_AGENT", false),
		LiteLLMAdminURL:           os.Getenv("SKQUAD_LITELLM_ADMIN_URL"),
		LiteLLMMasterKey:          os.Getenv("SKQUAD_LITELLM_MASTER_KEY"),
		GatewayCallbackToken:      os.Getenv("SKQUAD_GATEWAY_CALLBACK_TOKEN"),
		LLMGatewayDeployment:      envOr("SKQUAD_LLM_GATEWAY_DEPLOYMENT", "skquad-llm-gateway"),
		ToolGatewayURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("SKQUAD_TOOL_GATEWAY_URL")), "/"),
		WebFetchViaGateway:        envBool("SKQUAD_WEBFETCH_VIA_GATEWAY", true),
		GatewayInternalToken:      strings.TrimSpace(os.Getenv("SKQUAD_GATEWAY_INTERNAL_TOKEN")),
		DriftIngestToken:          strings.TrimSpace(os.Getenv("SKQUAD_DRIFT_INGEST_TOKEN")),
		InternalIPGuard:           strings.ToLower(strings.TrimSpace(os.Getenv("SKQUAD_INTERNAL_IP_GUARD"))),
		InternalIPGuardTTL:        envSeconds("SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS", DefaultInternalIPGuardTTLSeconds),
		InternalIPGuardSelector:   envOr("SKQUAD_INTERNAL_IP_GUARD_SELECTOR", DefaultInternalIPGuardSelector),
		SearchBraveAPIKey:         strings.TrimSpace(os.Getenv("SKQUAD_SEARCH_BRAVE_API_KEY")),
		SearchPerplexityAPIKey:    strings.TrimSpace(os.Getenv("SKQUAD_SEARCH_PERPLEXITY_API_KEY")),
		MemoryEmbeddingsEnabled:   envBool("SKQUAD_MEMORY_EMBEDDINGS_ENABLED", false),
		MemoryEmbeddingModel:      os.Getenv("SKQUAD_MEMORY_EMBEDDING_MODEL"),
		MemoryEmbedderURL:         os.Getenv("SKQUAD_MEMORY_EMBEDDER_URL"),
		DefaultIdleTimeout:        envDuration("SKQUAD_DEFAULT_IDLE_TIMEOUT", 15*time.Minute),
		ReaperInterval:            envSeconds("SKQUAD_REAPER_INTERVAL_SECONDS", 30),
		ReaperGrace:               envSeconds("SKQUAD_REAPER_GRACE_SECONDS", 120),
		ConsultSweepInterval:      envSeconds("SKQUAD_CONSULT_SWEEP_INTERVAL_SECONDS", 60),
		ConsultTimeout:            envSeconds("SKQUAD_CONSULT_TIMEOUT_SECONDS", 900),
		StuckScanInterval:         envSeconds("SKQUAD_STUCK_SCAN_INTERVAL_SECONDS", 300),
		TaskStuckThreshold:        envSeconds("SKQUAD_TASK_STUCK_THRESHOLD_SECONDS", 86400),
		MCPDriftScanInterval:      envSeconds("SKQUAD_MCP_DRIFT_SCAN_INTERVAL_SECONDS", 3600),
		NotificationSweepInterval: envSeconds("SKQUAD_NOTIFICATION_SWEEP_INTERVAL_SECONDS", 3600),
		NotificationRetention:     envDays("SKQUAD_NOTIFICATION_RETENTION_DAYS", 90),
		DefaultAgentStorageSize:   envOr("SKQUAD_DEFAULT_AGENT_STORAGE_SIZE", "2Gi"),
		MaxAgentStorage:           envOr("SKQUAD_MAX_AGENT_STORAGE", "10Gi"),
		StorageClass:              strings.TrimSpace(os.Getenv("SKQUAD_STORAGE_CLASS")),
		AgentFlavors:              agentFlavors,
		AgentFlavorResources:      agentFlavorResources,
		AgentDefaultFlavor:        agentDefaultFlavor,
		APIServerVersion:          envOr("SKQUAD_VERSION", "unknown"),
		OperatorVersion:           envOr("SKQUAD_OPERATOR_VERSION", "unknown"),
		AgentRuntimeVersion:       envOr("SKQUAD_AGENT_RUNTIME_VERSION", "unknown"),
		LLMGatewayVersion:         envOr("SKQUAD_LLM_GATEWAY_VERSION", "unknown"),
		WebUIVersion:              envOr("SKQUAD_WEB_UI_VERSION", "unknown"),
		GitCommit:                 gitCommit(),
	}
	if c.LiteLLMAdminURL == "" {
		c.LiteLLMAdminURL = c.LLMGatewayURL
	}

	if checkAuth {
		if err := c.validateAuth(); err != nil {
			return nil, err
		}
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validateAuth() error {
	switch c.AuthMode {
	case AuthDev, AuthOIDC:
	case "":
		// S-361: no default. Falling back to dev made every unauthenticated
		// caller a platform admin.
		return fmt.Errorf("config: SKQUAD_AUTH_MODE is required: set %q (with SKQUAD_OIDC_ISSUER and SKQUAD_OIDC_AUDIENCE), or %q for local development only (every caller becomes a platform admin)",
			AuthOIDC, AuthDev)
	default:
		return fmt.Errorf("config: unknown SKQUAD_AUTH_MODE %q (want %q or %q)",
			c.AuthMode, AuthDev, AuthOIDC)
	}
	if c.AuthMode == AuthOIDC && c.IssuerURL == "" {
		return fmt.Errorf("config: SKQUAD_OIDC_ISSUER is required when SKQUAD_AUTH_MODE=oidc")
	}
	if c.AuthMode == AuthOIDC && c.Audience == "" {
		return fmt.Errorf("config: SKQUAD_OIDC_AUDIENCE is required when SKQUAD_AUTH_MODE=oidc")
	}
	return nil
}

func (c *Config) validate() error {
	if err := c.validateInternalIPGuard(); err != nil {
		return err
	}
	if err := c.validateListeners(); err != nil {
		return err
	}
	if err := c.validateInternalAudience(); err != nil {
		return err
	}
	if _, err := domain.ParseStorageSize(c.DefaultAgentStorageSize); err != nil {
		return fmt.Errorf("config: SKQUAD_DEFAULT_AGENT_STORAGE_SIZE: %w", err)
	}
	if _, err := domain.ParseStorageSize(c.MaxAgentStorage); err != nil {
		return fmt.Errorf("config: SKQUAD_MAX_AGENT_STORAGE: %w", err)
	}
	return nil
}

// S-359 PR-1b internal source-IP guard settings.
const (
	// InternalIPGuardEnabled / InternalIPGuardDisabled are the explicit
	// SKQUAD_INTERNAL_IP_GUARD values; empty means auto (on iff K8s).
	InternalIPGuardEnabled  = "enabled"
	InternalIPGuardDisabled = "disabled"
	// DefaultInternalIPGuardTTLSeconds is how long the allowed gateway
	// pod-IP set is cached between Kubernetes pod lists.
	DefaultInternalIPGuardTTLSeconds = 5
	// DefaultInternalIPGuardSelector matches the tool-gateway pods the
	// chart renders (charts/skquad/templates/tool-gateway-deployment.yaml:
	// app.kubernetes.io/component=tool-gateway). The list is always
	// scoped to the control-plane's own namespace (K8sNamespace).
	DefaultInternalIPGuardSelector = "app.kubernetes.io/component=tool-gateway"

	// maxInternalIPGuardTTL caps the cache (S-359 PR-1c). A deleted
	// gateway pod's IP stays admitted until the next list, i.e. for up
	// to TTL + kube-apiserver status lag; if the CNI hands that IP to
	// another pod in the meantime, the new pod inherits the admission.
	// The internal token (requireInternalToken) is the control that
	// still applies in that window; the cap keeps the window short.
	maxInternalIPGuardTTL = 10 * time.Second
)

// InternalIPGuardActive reports whether the S-359 PR-1b source-IP
// guard is on: explicitly enabled, or auto (unset) with Kubernetes
// enabled. Explicitly disabled, or auto without Kubernetes (dev /
// memory mode), leaves the /internal/v1 routes unguarded.
func (c *Config) InternalIPGuardActive() bool {
	switch c.InternalIPGuard {
	case InternalIPGuardEnabled:
		return true
	case InternalIPGuardDisabled:
		return false
	default:
		return c.K8sEnabled
	}
}

// validateInternalIPGuard fails startup on an unknown guard mode, an
// explicit "enabled" that cannot work (no Kubernetes to list pods), an
// out-of-range cache TTL or an empty selector. Fail closed at boot
// rather than silently serving the internal API unguarded.
func (c *Config) validateInternalIPGuard() error {
	switch c.InternalIPGuard {
	case "", InternalIPGuardEnabled, InternalIPGuardDisabled:
	default:
		return fmt.Errorf("config: unknown SKQUAD_INTERNAL_IP_GUARD %q (want %q or %q)",
			c.InternalIPGuard, InternalIPGuardEnabled, InternalIPGuardDisabled)
	}
	if c.InternalIPGuard == InternalIPGuardEnabled && !c.K8sEnabled {
		return fmt.Errorf("config: SKQUAD_INTERNAL_IP_GUARD=enabled requires SKQUAD_K8S_ENABLED=true (the guard lists tool-gateway pods)")
	}
	if !c.InternalIPGuardActive() {
		return nil
	}
	if c.InternalIPGuardTTL < time.Second || c.InternalIPGuardTTL > maxInternalIPGuardTTL {
		return fmt.Errorf("config: SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS must be between 1 and %d", int(maxInternalIPGuardTTL/time.Second))
	}
	if strings.TrimSpace(c.InternalIPGuardSelector) == "" {
		return fmt.Errorf("config: SKQUAD_INTERNAL_IP_GUARD_SELECTOR must not be empty")
	}
	return nil
}

// FlavorResources (GP-0) is a pod resource class for one agent flavor:
// plain Kubernetes quantity strings, resolved by the CR writer into the
// Agent CR and consumed by the operator (which falls back down the
// S-287 chain for any value it cannot parse). All fields optional.
type FlavorResources struct {
	CPURequest    string `json:"cpuRequest,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	CPULimit      string `json:"cpuLimit,omitempty"`
	MemoryLimit   string `json:"memoryLimit,omitempty"`
}

// parseAgentFlavors reads the S-294 flavor→image map from a JSON env
// value. Empty/"{}" means "no extra flavors": every agent resolves to
// the base flavor's default image. Keys must be valid flavor names and
// values non-empty image refs; anything else fails the config load
// (fail closed at boot rather than at agent-create time).
func parseAgentFlavors(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("config: SKQUAD_AGENT_FLAVORS must be a JSON object of flavorName=image: %w", err)
	}
	out := make(map[string]string, len(parsed))
	for name, image := range parsed {
		norm := domain.NormalizeAgentFlavor(name)
		if !domain.IsValidAgentFlavorName(norm) {
			return nil, fmt.Errorf("config: SKQUAD_AGENT_FLAVORS: invalid flavor name %q (want lowercase letters, digits and inner hyphens)", name)
		}
		if norm == domain.DefaultAgentFlavor {
			// base is reserved: it always means SKQUAD_AGENT_IMAGE so the
			// chart cannot silently fork the default image from the base
			// flavor. Drop the entry (with no error) to stay forgiving.
			continue
		}
		image = strings.TrimSpace(image)
		if image == "" {
			return nil, fmt.Errorf("config: SKQUAD_AGENT_FLAVORS: flavor %q has an empty image", norm)
		}
		out[norm] = image
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// parseAgentFlavorResources reads the GP-0 flavor→resource-class map from
// a JSON env value. Empty/"{}" means "no per-flavor tiers": flavored pods
// keep the operator's platform default resources. Keys must be valid
// flavor names; "base" is accepted (unlike the image map) because a
// default-tier entry for base pods is meaningful. Quantity strings are
// NOT parsed here — the operator validates and falls back gracefully
// (S-287 posture: a bad value must never wedge scheduling).
func parseAgentFlavorResources(raw string) (map[string]FlavorResources, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var parsed map[string]FlavorResources
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("config: SKQUAD_AGENT_FLAVOR_RESOURCES must be a JSON object of flavorName={cpuRequest,memoryRequest,cpuLimit,memoryLimit}: %w", err)
	}
	out := make(map[string]FlavorResources, len(parsed))
	for name, res := range parsed {
		norm := domain.NormalizeAgentFlavor(name)
		if !domain.IsValidAgentFlavorName(norm) {
			return nil, fmt.Errorf("config: SKQUAD_AGENT_FLAVOR_RESOURCES: invalid flavor name %q", name)
		}
		out[norm] = res
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// parseAgentDefaultFlavor validates SKQUAD_AGENT_DEFAULT_FLAVOR: empty
// means "base"; anything else must be a flavor present in the image map
// (the map IS the allowlist, S-294). Fail closed at boot.
func parseAgentDefaultFlavor(raw string, flavors map[string]string) (string, error) {
	f := domain.NormalizeAgentFlavor(raw)
	if f == domain.DefaultAgentFlavor {
		return domain.DefaultAgentFlavor, nil
	}
	if _, ok := flavors[f]; !ok {
		return "", fmt.Errorf("config: SKQUAD_AGENT_DEFAULT_FLAVOR %q is not \"base\" and has no entry in SKQUAD_AGENT_FLAVORS", raw)
	}
	return f, nil
}

// gitCommit resolves the build commit: an explicit chart value
// (SKQUAD_GIT_COMMIT), else the one baked into the image (SKQUAD_COMMIT),
// else "unknown". The chart renders SKQUAD_GIT_COMMIT="unknown" when
// git.commit is empty, so "unknown" there means "not set".
func gitCommit() string {
	for _, key := range []string{"SKQUAD_GIT_COMMIT", "SKQUAD_COMMIT"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" && v != "unknown" {
			return v
		}
	}
	return "unknown"
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envList parses a comma-separated env var into a trimmed, non-empty slice.
func envList(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// DevAuthWarnings returns the startup warnings for the configured auth mode
// (S-361). Dev mode always warns; dev mode with remote callers allowed warns
// louder. OIDC returns none. cmd/api logs each at WARN.
func (c *Config) DevAuthWarnings() []string {
	if c.AuthMode != AuthDev {
		return nil
	}
	if c.DevAuthAllowRemote {
		return []string{"SKQUAD_AUTH_MODE=dev with SKQUAD_DEV_AUTH_ALLOW_REMOTE=true: ANY caller that can reach this API over the network is a platform admin with no login. Development only; never expose this API"}
	}
	return []string{"SKQUAD_AUTH_MODE=dev: callers on loopback (127.0.0.1, ::1) are a platform admin with no login; remote callers get 401. Development only"}
}

// AdminGroupMatched reports whether any of the caller's IdP groups is bound to
// platform_admin through SKQUAD_OIDC_ADMIN_GROUPS. Matching is case-insensitive
// on both sides.
func (c *Config) AdminGroupMatched(groups []string) bool {
	if len(c.OIDCAdminGroups) == 0 || len(groups) == 0 {
		return false
	}
	wanted := make(map[string]struct{}, len(c.OIDCAdminGroups))
	for _, g := range c.OIDCAdminGroups {
		if k := strings.ToLower(strings.TrimSpace(g)); k != "" {
			wanted[k] = struct{}{}
		}
	}
	for _, g := range groups {
		if _, ok := wanted[strings.ToLower(strings.TrimSpace(g))]; ok {
			return true
		}
	}
	return false
}

// BreakGlassConfig converts the flat env-derived settings into a breakglass.Config,
// parsing the CIDR allowlist. Returns an error rather than a half-built config so
// a typo in an allowlist entry fails loudly at startup instead of silently
// widening or closing access at request time.
func (c *Config) BreakGlassConfig() (*breakglass.Config, error) {
	bg := &breakglass.Config{
		Enabled:      c.BreakGlassEnabled,
		Username:     c.BreakGlassUsername,
		PasswordHash: c.BreakGlassPasswordHash,
		JWTKey:       []byte(c.BreakGlassJWTKey),
		TokenTTL:     c.BreakGlassTokenTTL,
		MaxAttempts:  c.BreakGlassMaxAttempts,
		Window:       c.BreakGlassWindow,
	}
	for _, raw := range c.BreakGlassAllowedCIDRs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "/") {
			// Bare IP: treat as a single-host prefix.
			if strings.Contains(raw, ":") {
				raw += "/128"
			} else {
				raw += "/32"
			}
		}
		_, netBlock, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("SKQUAD_BREAKGLASS_ALLOWED_CIDRS: invalid CIDR %q", raw)
		}
		bg.AllowedCIDRs = append(bg.AllowedCIDRs, netBlock)
	}
	return bg, nil
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}

func envSeconds(key string, def int) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return time.Duration(def) * time.Second
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return time.Duration(def) * time.Second
	}
	return time.Duration(n) * time.Second
}

// envDays reads an integer-day setting (S-198 retention window) with the
// same tolerance as envSeconds: unset/invalid falls back to the default.
func envDays(key string, def int) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return time.Duration(def) * 24 * time.Hour
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return time.Duration(def) * 24 * time.Hour
	}
	return time.Duration(n) * 24 * time.Hour
}
