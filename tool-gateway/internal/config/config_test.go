package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// allKeys lists every env var Load reads, plus SKQUAD_CP_BASE_URL (no
// longer read since S-359 release N+1, blanked so a test that sets it
// proves it is ignored). clearEnv blanks them all via t.Setenv so the
// ambient process environment cannot leak into a test (Load treats
// empty/whitespace values as unset).
var allKeys = []string{
	"SKQUAD_TOOL_GATEWAY_ADDR",
	"SKQUAD_CP_BASE_URL",
	"SKQUAD_CP_INTERNAL_URL",
	"SKQUAD_CP_TOKEN_FILE",
	"SKQUAD_TOOL_GATEWAY_PROBE_AGENT",
	"SKQUAD_TOOL_GATEWAY_POLICY_TTL",
	"SKQUAD_TOOL_GATEWAY_PROBE_GAP",
	"SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT",
	"SKQUAD_TOOL_GATEWAY_ENABLED",
	"SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER",
	"SKQUAD_TOOL_GATEWAY_AUDIT_SINK",
	"SKQUAD_GATEWAY_INTERNAL_TOKEN",
	"SKQUAD_BROWSER_INTERNAL_TOKEN",
	"SKQUAD_TERMINAL_SERVICE_URL",
	"SKQUAD_TERMINAL_INTERNAL_TOKEN",
	"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY",
	"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL",
	"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT",
	"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED",
	"SKQUAD_BROWSER_PER_AGENT",
	"SKQUAD_BROWSER_NAMESPACE",
	"SKQUAD_BROWSER_NAME_PREFIX",
	"SKQUAD_BROWSER_PORT",
	"SKQUAD_BROWSER_TOKEN_KEY",
	"SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS",
}

// testInternalCPURL is the CP internal listener URL clearEnv sets.
const testInternalCPURL = "http://skquad-api-server-internal.skquad-system.svc.cluster.local:8081"

// clearEnv blanks every key, then sets the two required CP settings
// (S-359: SKQUAD_CP_INTERNAL_URL and a readable SKQUAD_CP_TOKEN_FILE) to
// valid values, so every other test loads a minimal valid config. It
// returns the token file path. Tests of the CP settings override or
// blank them.
func clearEnv(t *testing.T) string {
	t.Helper()
	for _, k := range allKeys {
		t.Setenv(k, "")
	}
	tokenFile := filepath.Join(t.TempDir(), "cp-token")
	if err := os.WriteFile(tokenFile, []byte("projected.jwt.token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SKQUAD_CP_INTERNAL_URL", testInternalCPURL)
	t.Setenv("SKQUAD_CP_TOKEN_FILE", tokenFile)
	return tokenFile
}

func TestLoadDefaults(t *testing.T) {
	tokenFile := clearEnv(t)

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, &Config{
		Addr:                  ":8080",
		CPInternalURL:         testInternalCPURL,
		CPTokenFile:           tokenFile,
		ProbeAgent:            "probe",
		PolicyTTL:             30 * time.Second,
		PolicyProbeGap:        10 * time.Second,
		PolicyTimeout:         5 * time.Second,
		Enabled:               true,
		BoundaryVerifier:      "probe",
		BoundaryCanary:        "kubernetes.default.svc:443",
		BoundaryProbeInterval: 10 * time.Second,
		BoundaryProbeTimeout:  2 * time.Second,
		BoundaryProbeRequired: 3,
		AuditSink:             "stdout",
	}, cfg)
	require.Empty(t, cfg.InternalToken, "internal token must default to empty (fail-closed)")
	require.Empty(t, cfg.BrowserInternalToken)
	require.Empty(t, cfg.TerminalServiceURL)
	require.Empty(t, cfg.TerminalServiceToken)
}

func TestLoadEnvOverrides(t *testing.T) {
	tokenFile := clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_ADDR", ":9090")
	t.Setenv("SKQUAD_CP_INTERNAL_URL", "http://cp.example:8081")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_AGENT", "agent-probe")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "1m")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_GAP", "250ms")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT", "2s")
	t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", "false")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", "none")
	t.Setenv("SKQUAD_TOOL_GATEWAY_AUDIT_SINK", "cp")
	t.Setenv("SKQUAD_GATEWAY_INTERNAL_TOKEN", "test-internal-DO-NOT-USE")
	t.Setenv("SKQUAD_BROWSER_INTERNAL_TOKEN", "test-browser-DO-NOT-USE")
	t.Setenv("SKQUAD_TERMINAL_SERVICE_URL", "http://terminal.example:7000")
	t.Setenv("SKQUAD_TERMINAL_INTERNAL_TOKEN", "test-terminal-DO-NOT-USE")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "10.43.0.1:443")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL", "20s")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT", "1s")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED", "5")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, &Config{
		Addr:                  ":9090",
		CPInternalURL:         "http://cp.example:8081",
		CPTokenFile:           tokenFile,
		ProbeAgent:            "agent-probe",
		PolicyTTL:             time.Minute,
		PolicyProbeGap:        250 * time.Millisecond,
		PolicyTimeout:         2 * time.Second,
		Enabled:               false,
		BoundaryVerifier:      "none",
		BoundaryCanary:        "10.43.0.1:443",
		BoundaryProbeInterval: 20 * time.Second,
		BoundaryProbeTimeout:  time.Second,
		BoundaryProbeRequired: 5,
		AuditSink:             "cp",
		InternalToken:         "test-internal-DO-NOT-USE",
		BrowserInternalToken:  "test-browser-DO-NOT-USE",
		TerminalServiceURL:    "http://terminal.example:7000",
		TerminalServiceToken:  "test-terminal-DO-NOT-USE",
	}, cfg)
}

func TestLoadTrimsWhitespace(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_ADDR", "  :7070\t")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", " 45s ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", " 0 ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", " none ")
	t.Setenv("SKQUAD_GATEWAY_INTERNAL_TOKEN", "  tok-internal \n")
	t.Setenv("SKQUAD_BROWSER_INTERNAL_TOKEN", "\ttok-browser ")
	t.Setenv("SKQUAD_TERMINAL_SERVICE_URL", " http://term:1 ")
	t.Setenv("SKQUAD_TERMINAL_INTERNAL_TOKEN", " tok-term ")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, ":7070", cfg.Addr)
	require.Equal(t, 45*time.Second, cfg.PolicyTTL)
	require.False(t, cfg.Enabled)
	require.Equal(t, "none", cfg.BoundaryVerifier)
	require.Equal(t, "tok-internal", cfg.InternalToken)
	require.Equal(t, "tok-browser", cfg.BrowserInternalToken)
	require.Equal(t, "http://term:1", cfg.TerminalServiceURL)
	require.Equal(t, "tok-term", cfg.TerminalServiceToken)
}

func TestLoadWhitespaceOnlyFallsBackToDefault(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_ADDR", "   ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_AGENT", " ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", "  ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "  ")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, ":8080", cfg.Addr)
	require.Equal(t, "probe", cfg.ProbeAgent)
	require.True(t, cfg.Enabled)
	require.Equal(t, 30*time.Second, cfg.PolicyTTL)
}

func TestLoadCPInternalURLTrailingSlashTrimmed(t *testing.T) {
	for _, in := range []string{"http://cp:8081/", "http://cp:8081///", " http://cp:8081/ "} {
		t.Run(in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_INTERNAL_URL", in)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, "http://cp:8081", cfg.CPInternalURL)
		})
	}
}

func TestLoadCPInternalURLValidation(t *testing.T) {
	// S-369: the URL must be absolute http(s) with a host.
	cases := []struct {
		in   string
		want string // error substring
	}{
		{"/", "SKQUAD_CP_INTERNAL_URL is required"},
		{"///", "SKQUAD_CP_INTERNAL_URL is required"},
		{"skquad-api-server-internal:8081", "absolute http(s) URL"},
		{"skquad-api-server-internal.skquad-system.svc", "absolute http(s) URL"},
		{"ftp://cp:21", "absolute http(s) URL"},
		{"http://", "absolute http(s) URL"},
		{"http:///policy", "absolute http(s) URL"},
		{"://cp", "absolute http(s) URL"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_INTERNAL_URL", tc.in)
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), tc.want)
		})
	}
	for _, ok := range []string{"http://cp:8081", "https://cp.example", "http://10.43.0.10:8081"} {
		t.Run("ok "+ok, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_INTERNAL_URL", ok)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, ok, cfg.CPInternalURL)
		})
	}
}

func TestLoadBoundaryVerifierValidation(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "", want: "probe"}, // S-364: probe is the default
		{in: "probe", want: "probe"},
		{in: "static", want: "static"},
		{in: "none", want: "none"},
		{in: "netpol", wantErr: true},
		{in: "STATIC", wantErr: true}, // case-sensitive
		{in: "None", wantErr: true},
		{in: "Probe", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", tc.in)
			cfg, err := Load()
			if tc.wantErr {
				require.Error(t, err)
				require.Nil(t, cfg)
				require.Contains(t, err.Error(), "SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER must be one of: probe, static, none")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.BoundaryVerifier)
		})
	}
}

func TestLoadEnabledParsing(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"true", true},
		{"TRUE", true},
		{"1", true},
		{"t", true},
		{"yes", true},
		{"Y", true},
		{"on", true},
		{"false", false},
		{"False", false},
		{"0", false},
		{"f", false},
		{"no", false},
		{"n", false},
		// S-366: "off" used to fall back to the default (true), leaving
		// the gateway enabled when the operator meant to kill it.
		{"off", false},
		{"OFF", false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", tc.in)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Enabled)
		})
	}
}

func TestLoadEnabledRejectsUnknownValues(t *testing.T) {
	// S-366: an unrecognised kill-switch value fails startup instead of
	// silently keeping the gateway enabled.
	for _, in := range []string{"garbage", "disabled", "enable", "2", "-1", "nope"} {
		t.Run(in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", in)
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), "SKQUAD_TOOL_GATEWAY_ENABLED")
			require.Contains(t, err.Error(), "is not a boolean")
		})
	}
}

func TestLoadRejectsUnparseableDurations(t *testing.T) {
	// S-369: bare integers have no unit and are rejected by
	// time.ParseDuration; these used to fall back to defaults silently.
	cases := map[string]string{
		"SKQUAD_TOOL_GATEWAY_POLICY_TTL":     "30",
		"SKQUAD_TOOL_GATEWAY_PROBE_GAP":      "soon",
		"SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT": "5 seconds",
	}
	for key, val := range cases {
		t.Run(key, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(key, val)
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), key)
			require.Contains(t, err.Error(), "is not a duration")
		})
	}
}

func TestLoadRejectsNonPositiveDurations(t *testing.T) {
	// S-369: a zero TTL would disable the policy cache and a zero or
	// negative probe gap or timeout would remove backoff or bounds.
	for _, key := range []string{
		"SKQUAD_TOOL_GATEWAY_POLICY_TTL",
		"SKQUAD_TOOL_GATEWAY_PROBE_GAP",
		"SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT",
	} {
		for _, val := range []string{"0s", "0", "-5s", "-1ns"} {
			t.Run(key+"="+val, func(t *testing.T) {
				clearEnv(t)
				t.Setenv(key, val)
				cfg, err := Load()
				require.Error(t, err)
				require.Nil(t, cfg)
				require.Contains(t, err.Error(), key)
				require.Contains(t, err.Error(), "must be positive")
			})
		}
	}
}

func TestLoadDurationEdgeValuesAccepted(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "1ns")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_GAP", "250ms")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT", "1h30m")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, time.Nanosecond, cfg.PolicyTTL)
	require.Equal(t, 250*time.Millisecond, cfg.PolicyProbeGap)
	require.Equal(t, 90*time.Minute, cfg.PolicyTimeout)
}

func TestLoadReportsEveryProblem(t *testing.T) {
	// Startup lists all bad settings at once, not just the first.
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", "off-ish")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "0s")
	t.Setenv("SKQUAD_CP_INTERNAL_URL", "cp:8081")
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", "netpol")

	cfg, err := Load()
	require.Error(t, err)
	require.Nil(t, cfg)
	for _, want := range []string{
		"SKQUAD_TOOL_GATEWAY_ENABLED",
		"SKQUAD_TOOL_GATEWAY_POLICY_TTL",
		"SKQUAD_CP_INTERNAL_URL",
		"SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER",
	} {
		require.Contains(t, err.Error(), want)
	}
}

func TestLoadBoundaryProbeSettingsValidation(t *testing.T) {
	cases := []struct {
		key, val, want string
	}{
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "kubernetes.default.svc", "must be host:port"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "10.43.0.1:", "must be host:port"},
		// S-364 step 1: comma-separated list validation.
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "a:80,", "must be host:port or a comma-separated list"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "a:80,b", "must be host:port or a comma-separated list"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "a:80,a:80", "duplicate canary"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "a:1,b:2,c:3,d:4,e:5", "at most 4 canaries"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL", "0s", "must be positive"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT", "fast", "is not a duration"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED", "0", "must be a positive integer"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED", "-3", "must be a positive integer"},
		{"SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED", "three", "must be a positive integer"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(tc.key, tc.val)
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), tc.key)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestLoadBoundaryCanaryList(t *testing.T) {
	// S-364 step 1: the chart's fence canary renders two targets; Load
	// normalises the list (whitespace trimmed) and keeps the order.
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY",
		" skquad-fence-canary.skquad-system.svc:80 , skquad-fence-canary.skquad-system.svc:443 ")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t,
		"skquad-fence-canary.skquad-system.svc:80,skquad-fence-canary.skquad-system.svc:443",
		cfg.BoundaryCanary)

	// A single value is the pre-list behaviour, unchanged.
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY", "kubernetes.default.svc:443")
	cfg, err = Load()
	require.NoError(t, err)
	require.Equal(t, "kubernetes.default.svc:443", cfg.BoundaryCanary)
}

func TestLoadReturnsFreshConfig(t *testing.T) {
	clearEnv(t)
	a, err := Load()
	require.NoError(t, err)
	b, err := Load()
	require.NoError(t, err)
	require.NotSame(t, a, b)
	a.Addr = ":1"
	require.Equal(t, ":8080", b.Addr)
}

func TestEnvHelpers(t *testing.T) {
	const key = "SKQUAD_TOOL_GATEWAY_TEST_HELPER_KEY"

	t.Run("unset", func(t *testing.T) {
		t.Setenv(key, "")
		require.Equal(t, "def", envString(key, "def"))
		b, err := envBool(key, true)
		require.NoError(t, err)
		require.True(t, b)
		b, err = envBool(key, false)
		require.NoError(t, err)
		require.False(t, b)
		d, err := envDuration(key, 7*time.Second)
		require.NoError(t, err)
		require.Equal(t, 7*time.Second, d)
	})
	t.Run("bool set", func(t *testing.T) {
		t.Setenv(key, "false")
		require.Equal(t, "false", envString(key, "def"))
		b, err := envBool(key, true)
		require.NoError(t, err)
		require.False(t, b)
		// "false" is not a duration: error, default returned.
		d, err := envDuration(key, 7*time.Second)
		require.Error(t, err)
		require.Equal(t, 7*time.Second, d)
	})
	t.Run("duration set", func(t *testing.T) {
		t.Setenv(key, "3ms")
		d, err := envDuration(key, time.Second)
		require.NoError(t, err)
		require.Equal(t, 3*time.Millisecond, d)
		// "3ms" is not a bool: error, default returned.
		b, err := envBool(key, true)
		require.Error(t, err)
		require.True(t, b)
	})
}

// S-375: per-agent browser routing is off unless SKQUAD_BROWSER_PER_AGENT
// is true; the other browser keys are ignored while it is off.
func TestLoadBrowserPerAgent(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_BROWSER_NAMESPACE", "ignored")
	t.Setenv("SKQUAD_BROWSER_TOKEN_KEY", "ignored-while-off")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, BrowserPerAgent{}, cfg.Browser)

	t.Setenv("SKQUAD_BROWSER_PER_AGENT", "true")
	t.Setenv("SKQUAD_BROWSER_NAMESPACE", "")
	t.Setenv("SKQUAD_BROWSER_TOKEN_KEY", " k-with-spaces-is-kept-verbatim ")
	t.Setenv("SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS", "prev")
	cfg, err = Load()
	require.NoError(t, err)
	require.Equal(t, BrowserPerAgent{
		Enabled:     true,
		Namespace:   "skquad-browser",
		NamePrefix:  "browser-",
		Port:        8090,
		Key:         []byte(" k-with-spaces-is-kept-verbatim "),
		PreviousKey: []byte("prev"),
	}, cfg.Browser)

	// ADR-0030: the per-agent namespace mode.
	t.Setenv("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "browser")
	cfg, err = Load()
	require.NoError(t, err)
	require.False(t, cfg.Browser.InSquadNamespace)
	t.Setenv("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "squad")
	cfg, err = Load()
	require.NoError(t, err)
	require.True(t, cfg.Browser.InSquadNamespace)
	t.Setenv("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "Squad")
	_, err = Load()
	require.ErrorContains(t, err, "SKQUAD_BROWSER_PER_AGENT_NAMESPACE")
	t.Setenv("SKQUAD_BROWSER_PER_AGENT_NAMESPACE", "")

	t.Setenv("SKQUAD_BROWSER_PER_AGENT", "maybe")
	_, err = Load()
	require.ErrorContains(t, err, "SKQUAD_BROWSER_PER_AGENT")

	t.Setenv("SKQUAD_BROWSER_PER_AGENT", "true")
	t.Setenv("SKQUAD_BROWSER_PORT", "0")
	_, err = Load()
	require.ErrorContains(t, err, "SKQUAD_BROWSER_PORT")
}
