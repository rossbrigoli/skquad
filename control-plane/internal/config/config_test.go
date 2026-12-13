package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

const (
	loadErrFormat      = "Load: %v"
	platformAdminGroup = "ross-private-cloud:platform"
	testAudience       = "skquad-api"
	testGatewayURL     = "https://gateway.skquad.test"
)

// clearEnv removes every SKQUAD_* variable so Load() starts from defaults,
// then sets the one variable with no default, SKQUAD_AUTH_MODE (S-361), to
// dev. Tests of the auth mode itself override or clear it.
// t.Setenv is used for the overrides so each test restores the environment.
func clearEnv(t *testing.T) {
	t.Helper()

	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "SKQUAD_") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("SKQUAD_AUTH_MODE", "dev")
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if cfg.Addr != ":8080" {
		t.Fatalf("Addr = %q, want :8080", cfg.Addr)
	}
	if cfg.AuthMode != AuthDev {
		t.Fatalf("AuthMode = %q, want %q", cfg.AuthMode, AuthDev)
	}
	if cfg.DevEmail != "dev@skquad.local" || cfg.DevName != "Dev Admin" {
		t.Fatalf("dev principal = %q/%q", cfg.DevEmail, cfg.DevName)
	}
	if cfg.DevAuthAllowRemote {
		t.Fatal("DevAuthAllowRemote default = true, want false (dev mode is loopback-only)")
	}
	if cfg.DatabaseURL != "" {
		t.Fatalf("DatabaseURL = %q, want empty", cfg.DatabaseURL)
	}
	if cfg.K8sEnabled {
		t.Fatal("K8sEnabled default = true, want false")
	}
	if cfg.K8sAPIBase != "https://kubernetes.default.svc" || cfg.K8sNamespace != "skquad-system" || cfg.K8sGroupVersion != "skquad.io/v1" {
		t.Fatalf("k8s defaults = %q/%q/%q", cfg.K8sAPIBase, cfg.K8sNamespace, cfg.K8sGroupVersion)
	}
	if cfg.K8sInsecure {
		t.Fatal("K8sInsecure default = true, want false")
	}
	if cfg.AgentImage != "skquad/agent-runtime:0.1.0" {
		t.Fatalf("AgentImage = %q", cfg.AgentImage)
	}
	if cfg.DefaultIdleTimeout != 15*time.Minute {
		t.Fatalf("DefaultIdleTimeout = %s, want 15m", cfg.DefaultIdleTimeout)
	}
	if cfg.ReaperInterval != 30*time.Second {
		t.Fatalf("ReaperInterval = %s, want 30s", cfg.ReaperInterval)
	}
	if cfg.ReaperGrace != 120*time.Second {
		t.Fatalf("ReaperGrace = %s, want 120s", cfg.ReaperGrace)
	}
	if cfg.MemoryEmbeddingsEnabled {
		t.Fatal("MemoryEmbeddingsEnabled default = true, want false")
	}
}

func TestLoadOverrides(t *testing.T) {
	clearEnv(t)
	setOverrideEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	assertOverrideCore(t, cfg)
	assertOverrideGatewayAndMemory(t, cfg)
}

// setOverrideEnv sets every SKQUAD_* environment variable that Load honours.
func setOverrideEnv(t *testing.T) {
	t.Helper()
	t.Setenv("SKQUAD_ADDR", ":9999")
	t.Setenv("SKQUAD_AUTH_MODE", "oidc")
	t.Setenv("SKQUAD_OIDC_ISSUER", "https://idp.example.test/realms/skquad")
	t.Setenv("SKQUAD_OIDC_AUDIENCE", testAudience)
	t.Setenv("SKQUAD_DATABASE_URL", "postgres://example/db")
	t.Setenv("SKQUAD_K8S_ENABLED", "true")
	t.Setenv("SKQUAD_K8S_INSECURE", "true")
	t.Setenv("SKQUAD_K8S_NAMESPACE", "skquad-dev")
	t.Setenv("SKQUAD_AGENT_IMAGE", "registry.example.test/agent:1.2.3")
	t.Setenv("SKQUAD_CONTROL_PLANE_URL", "https://api.skquad.test")
	t.Setenv("SKQUAD_LLM_GATEWAY_URL", testGatewayURL)
	t.Setenv("SKQUAD_LITELLM_ADMIN_URL", "https://admin.skquad.test")
	t.Setenv("SKQUAD_LITELLM_MASTER_KEY", "master-key")
	t.Setenv("SKQUAD_GATEWAY_CALLBACK_TOKEN", "callback-token")
	t.Setenv("SKQUAD_MEMORY_EMBEDDINGS_ENABLED", "true")
	t.Setenv("SKQUAD_MEMORY_EMBEDDING_MODEL", "bge-m3")
	t.Setenv("SKQUAD_DEFAULT_IDLE_TIMEOUT", "90s")
	t.Setenv("SKQUAD_REAPER_INTERVAL_SECONDS", "45")
	t.Setenv("SKQUAD_REAPER_GRACE_SECONDS", "180")
}

// assertOverrideCore checks the core/identity/k8s overrides.
func assertOverrideCore(t *testing.T, cfg *Config) {
	t.Helper()
	if cfg.Addr != ":9999" || cfg.AuthMode != AuthOIDC {
		t.Fatalf("addr/auth = %q/%q", cfg.Addr, cfg.AuthMode)
	}
	if cfg.IssuerURL != "https://idp.example.test/realms/skquad" || cfg.Audience != testAudience {
		t.Fatalf("oidc settings = %q/%q", cfg.IssuerURL, cfg.Audience)
	}
	if cfg.DatabaseURL != "postgres://example/db" {
		t.Fatalf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if !cfg.K8sEnabled || !cfg.K8sInsecure || cfg.K8sNamespace != "skquad-dev" {
		t.Fatalf("k8s settings = %+v", cfg)
	}
	if cfg.AgentImage != "registry.example.test/agent:1.2.3" || cfg.ControlPlaneURL != "https://api.skquad.test" {
		t.Fatalf("agent/control-plane = %q/%q", cfg.AgentImage, cfg.ControlPlaneURL)
	}
}

// assertOverrideGatewayAndMemory checks the gateway, memory, and reaper
// overrides.
func assertOverrideGatewayAndMemory(t *testing.T, cfg *Config) {
	t.Helper()
	if cfg.LiteLLMAdminURL != "https://admin.skquad.test" {
		t.Fatalf("LiteLLMAdminURL = %q, want explicit admin URL", cfg.LiteLLMAdminURL)
	}
	if cfg.LiteLLMMasterKey != "master-key" || cfg.GatewayCallbackToken != "callback-token" {
		t.Fatalf("gateway credentials not loaded")
	}
	if !cfg.MemoryEmbeddingsEnabled || cfg.MemoryEmbeddingModel != "bge-m3" {
		t.Fatalf("memory settings = %v/%q", cfg.MemoryEmbeddingsEnabled, cfg.MemoryEmbeddingModel)
	}
	if cfg.DefaultIdleTimeout != 90*time.Second {
		t.Fatalf("DefaultIdleTimeout = %s, want 90s", cfg.DefaultIdleTimeout)
	}
	if cfg.ReaperInterval != 45*time.Second || cfg.ReaperGrace != 180*time.Second {
		t.Fatalf("reaper settings = %s/%s", cfg.ReaperInterval, cfg.ReaperGrace)
	}
}

func TestLoadLiteLLMAdminURLFallsBackToGateway(t *testing.T) {
	clearEnv(t)

	t.Setenv("SKQUAD_LLM_GATEWAY_URL", testGatewayURL)

	cfg, err := Load()
	if err != nil {
		t.Fatalf(loadErrFormat, err)
	}
	if cfg.LiteLLMAdminURL != testGatewayURL {
		t.Fatalf("LiteLLMAdminURL = %q, want gateway fallback", cfg.LiteLLMAdminURL)
	}
}

// S-361: SKQUAD_AUTH_MODE has no default. Unset, blank, or unknown values
// are a config error, so the API server refuses to start.
func TestLoadRequiresAuthMode(t *testing.T) {
	for _, tc := range []struct {
		name, value, want string
	}{
		{"unset", "", "SKQUAD_AUTH_MODE is required"},
		{"blank", "   ", "SKQUAD_AUTH_MODE is required"},
		{"unknown", "magic", "unknown SKQUAD_AUTH_MODE"},
		{"wrong case", "DEV", "unknown SKQUAD_AUTH_MODE"},
		{"none", "none", "unknown SKQUAD_AUTH_MODE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_AUTH_MODE", tc.value)
			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load succeeded with SKQUAD_AUTH_MODE=%q (auth_mode=%q), want an error", tc.value, cfg.AuthMode)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// LoadWithoutAuth (embed-backfill: no HTTP API) starts without an auth
// mode but still validates everything else.
func TestLoadWithoutAuthSkipsOnlyTheAuthChecks(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_AUTH_MODE", "")
	t.Setenv("SKQUAD_DATABASE_URL", "postgres://example/db")
	cfg, err := LoadWithoutAuth()
	if err != nil {
		t.Fatalf("LoadWithoutAuth: %v", err)
	}
	if cfg.AuthMode != "" || cfg.DatabaseURL != "postgres://example/db" {
		t.Fatalf("cfg = auth %q db %q", cfg.AuthMode, cfg.DatabaseURL)
	}
	if _, err := Load(); err == nil {
		t.Fatal("Load without SKQUAD_AUTH_MODE succeeded, want an error")
	}

	t.Setenv("SKQUAD_MAX_AGENT_STORAGE", "lots")
	if _, err := LoadWithoutAuth(); err == nil || !strings.Contains(err.Error(), "SKQUAD_MAX_AGENT_STORAGE") {
		t.Fatalf("LoadWithoutAuth error = %v, want the storage-size rejection", err)
	}
}

func TestLoadAcceptsExplicitAuthModes(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_AUTH_MODE", "dev")
	cfg, err := Load()
	if err != nil || cfg.AuthMode != AuthDev {
		t.Fatalf("dev: cfg=%v err=%v", cfg, err)
	}

	t.Setenv("SKQUAD_AUTH_MODE", "oidc")
	t.Setenv("SKQUAD_OIDC_ISSUER", "https://idp.example.test")
	t.Setenv("SKQUAD_OIDC_AUDIENCE", testAudience)
	cfg, err = Load()
	if err != nil || cfg.AuthMode != AuthOIDC {
		t.Fatalf("oidc: cfg=%v err=%v", cfg, err)
	}
}

func TestLoadDevAuthAllowRemote(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"", false},
		{"false", false},
		{"not-a-bool", false}, // unparseable stays closed
		{"true", true},
		{"1", true},
	} {
		t.Run("value="+tc.value, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_DEV_AUTH_ALLOW_REMOTE", tc.value)
			cfg, err := Load()
			if err != nil {
				t.Fatalf(loadErrFormat, err)
			}
			if cfg.DevAuthAllowRemote != tc.want {
				t.Fatalf("DevAuthAllowRemote = %v, want %v", cfg.DevAuthAllowRemote, tc.want)
			}
		})
	}
}

func TestDevAuthWarnings(t *testing.T) {
	if got := (&Config{AuthMode: AuthOIDC, DevAuthAllowRemote: true}).DevAuthWarnings(); len(got) != 0 {
		t.Fatalf("oidc warnings = %v, want none", got)
	}
	local := (&Config{AuthMode: AuthDev}).DevAuthWarnings()
	if len(local) != 1 || !strings.Contains(local[0], "loopback") {
		t.Fatalf("dev warnings = %v, want one loopback warning", local)
	}
	remote := (&Config{AuthMode: AuthDev, DevAuthAllowRemote: true}).DevAuthWarnings()
	if len(remote) != 1 || !strings.Contains(remote[0], "SKQUAD_DEV_AUTH_ALLOW_REMOTE=true") ||
		!strings.Contains(remote[0], "platform admin") {
		t.Fatalf("dev remote warnings = %v, want the allow-remote warning", remote)
	}
}

func TestLoadRejectsBadAuthMode(t *testing.T) {
	clearEnv(t)

	t.Setenv("SKQUAD_AUTH_MODE", "magic")

	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SKQUAD_AUTH_MODE") {
		t.Fatalf("Load error = %v, want SKQUAD_AUTH_MODE rejection", err)
	}
}

func TestLoadOIDCRequiresIssuerAndAudience(t *testing.T) {
	clearEnv(t)

	t.Setenv("SKQUAD_AUTH_MODE", "oidc")

	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SKQUAD_OIDC_ISSUER") {
		t.Fatalf("Load error = %v, want issuer requirement", err)
	}

	t.Setenv("SKQUAD_OIDC_ISSUER", "https://idp.example.test")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "SKQUAD_OIDC_AUDIENCE") {
		t.Fatalf("Load error = %v, want audience requirement", err)
	}

	t.Setenv("SKQUAD_OIDC_AUDIENCE", testAudience)
	if _, err := Load(); err != nil {
		t.Fatalf("Load with complete oidc settings: %v", err)
	}
}

func TestEnvBool(t *testing.T) {
	clearEnv(t)

	// SKQUAD_K8S_ENABLED defaults to false, so empty and invalid values must
	// both resolve to false rather than turning the CR writer on by accident.
	cases := []struct {
		value string
		want  bool
	}{
		{value: "", want: false},
		{value: "true", want: true},
		{value: "TRUE", want: true},
		{value: "1", want: true},
		{value: "false", want: false},
		{value: "0", want: false},
		{value: "not-a-bool", want: false},
	}
	for _, tc := range cases {
		t.Setenv("SKQUAD_K8S_ENABLED", tc.value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load(%q): %v", tc.value, err)
		}
		if cfg.K8sEnabled != tc.want {
			t.Fatalf("SKQUAD_K8S_ENABLED=%q → %v, want %v", tc.value, cfg.K8sEnabled, tc.want)
		}
	}
}

func TestEnvDurationAndSeconds(t *testing.T) {
	clearEnv(t)

	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "unset", value: "", want: 15 * time.Minute},
		{name: "parsed", value: "45s", want: 45 * time.Second},
		{name: "minutes", value: "2m", want: 2 * time.Minute},
		{name: "invalid", value: "soon", want: 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Setenv("SKQUAD_DEFAULT_IDLE_TIMEOUT", tc.value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("%s: Load: %v", tc.name, err)
		}
		if cfg.DefaultIdleTimeout != tc.want {
			t.Fatalf("%s: DefaultIdleTimeout = %s, want %s", tc.name, cfg.DefaultIdleTimeout, tc.want)
		}
	}

	seconds := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "unset", value: "", want: 30 * time.Second},
		{name: "parsed", value: "75", want: 75 * time.Second},
		{name: "zero is respected", value: "0", want: 0},
		{name: "negative falls back", value: "-5", want: 30 * time.Second},
		{name: "invalid falls back", value: "thirty", want: 30 * time.Second},
	}
	for _, tc := range seconds {
		t.Setenv("SKQUAD_REAPER_INTERVAL_SECONDS", tc.value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("%s: Load: %v", tc.name, err)
		}
		if cfg.ReaperInterval != tc.want {
			t.Fatalf("%s: ReaperInterval = %s, want %s", tc.name, cfg.ReaperInterval, tc.want)
		}
	}
}

func TestAdminGroupMatched(t *testing.T) {
	c := &Config{OIDCAdminGroups: []string{platformAdminGroup, " Other Admins "}}

	if !c.AdminGroupMatched([]string{"ross-private-cloud:limited", platformAdminGroup}) {
		t.Fatal("expected a matching bound group to grant admin")
	}
	// Case-insensitive on both sides.
	if !c.AdminGroupMatched([]string{"ROSS-PRIVATE-CLOUD:PLATFORM"}) {
		t.Fatal("expected case-insensitive match")
	}
	if c.AdminGroupMatched([]string{"ross-private-cloud:limited"}) {
		t.Fatal("unbound group must not grant admin")
	}
	if c.AdminGroupMatched(nil) {
		t.Fatal("no groups must not grant admin")
	}
	// No bindings configured => nobody is admin via groups.
	none := &Config{}
	if none.AdminGroupMatched([]string{platformAdminGroup}) {
		t.Fatal("empty admin-group config must not grant admin")
	}
}

func TestEnvListParsesCommaSeparatedGroups(t *testing.T) {
	t.Setenv("SKQUAD_OIDC_ADMIN_GROUPS", " a:admin , b:admin ,, ")
	got := envList("SKQUAD_OIDC_ADMIN_GROUPS")
	want := []string{"a:admin", "b:admin"}
	if len(got) != len(want) {
		t.Fatalf("envList = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("envList[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if envList("SKQUAD_OIDC_ADMIN_GROUPS_UNSET_XYZ") != nil {
		t.Fatal("unset envList should be nil")
	}
}
