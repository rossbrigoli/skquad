package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// allKeys lists every env var Load reads. clearEnv blanks them all via
// t.Setenv so the ambient process environment cannot leak into a test
// (Load treats empty/whitespace values as unset).
var allKeys = []string{
	"SKQUAD_TOOL_GATEWAY_ADDR",
	"SKQUAD_CP_BASE_URL",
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
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range allKeys {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, &Config{
		Addr:             ":8080",
		CPBaseURL:        "http://skquad-api-server.skquad-system.svc.cluster.local:8080",
		ProbeAgent:       "probe",
		PolicyTTL:        30 * time.Second,
		PolicyProbeGap:   10 * time.Second,
		PolicyTimeout:    5 * time.Second,
		Enabled:          true,
		BoundaryVerifier: "static",
		AuditSink:        "stdout",
	}, cfg)
	require.Empty(t, cfg.InternalToken, "internal token must default to empty (fail-closed)")
	require.Empty(t, cfg.BrowserInternalToken)
	require.Empty(t, cfg.TerminalServiceURL)
	require.Empty(t, cfg.TerminalServiceToken)
}

func TestLoadEnvOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_ADDR", ":9090")
	t.Setenv("SKQUAD_CP_BASE_URL", "http://cp.example:8080")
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

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, &Config{
		Addr:                 ":9090",
		CPBaseURL:            "http://cp.example:8080",
		ProbeAgent:           "agent-probe",
		PolicyTTL:            time.Minute,
		PolicyProbeGap:       250 * time.Millisecond,
		PolicyTimeout:        2 * time.Second,
		Enabled:              false,
		BoundaryVerifier:     "none",
		AuditSink:            "cp",
		InternalToken:        "test-internal-DO-NOT-USE",
		BrowserInternalToken: "test-browser-DO-NOT-USE",
		TerminalServiceURL:   "http://terminal.example:7000",
		TerminalServiceToken: "test-terminal-DO-NOT-USE",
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
	t.Setenv("SKQUAD_CP_BASE_URL", " \t ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_AGENT", " ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_ENABLED", "  ")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "  ")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, ":8080", cfg.Addr)
	require.Equal(t, "http://skquad-api-server.skquad-system.svc.cluster.local:8080", cfg.CPBaseURL)
	require.Equal(t, "probe", cfg.ProbeAgent)
	require.True(t, cfg.Enabled)
	require.Equal(t, 30*time.Second, cfg.PolicyTTL)
}

func TestLoadCPBaseURLTrailingSlashTrimmed(t *testing.T) {
	for _, in := range []string{"http://cp:8080/", "http://cp:8080///", " http://cp:8080/ "} {
		t.Run(in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_BASE_URL", in)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, "http://cp:8080", cfg.CPBaseURL)
		})
	}
}

func TestLoadCPBaseURLRequired(t *testing.T) {
	// The only way to end up with an empty CP base URL is a value made
	// entirely of slashes: envString returns it as-is, then TrimRight
	// strips it to "".
	for _, in := range []string{"/", "///"} {
		t.Run(in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_BASE_URL", in)
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), "SKQUAD_CP_BASE_URL is required")
		})
	}
}

func TestLoadBoundaryVerifierValidation(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "", want: "static"},
		{in: "static", want: "static"},
		{in: "none", want: "none"},
		{in: "netpol", wantErr: true},
		{in: "STATIC", wantErr: true}, // case-sensitive
		{in: "None", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER", tc.in)
			cfg, err := Load()
			if tc.wantErr {
				require.Error(t, err)
				require.Nil(t, cfg)
				require.Contains(t, err.Error(), "SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER must be one of: static, none")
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
		{"false", false},
		{"False", false},
		{"0", false},
		{"f", false},
		// Unparseable values silently fall back to the default (true);
		// Load does NOT return an error for them.
		{"yes", true},
		{"no", true},
		{"off", true},
		{"garbage", true},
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

func TestLoadInvalidDurationsFallBackToDefaults(t *testing.T) {
	clearEnv(t)
	// Bare integers have no unit and are rejected by time.ParseDuration.
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "30")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_GAP", "soon")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT", "5 seconds")

	cfg, err := Load()
	require.NoError(t, err, "invalid durations are ignored, not rejected")
	require.Equal(t, 30*time.Second, cfg.PolicyTTL)
	require.Equal(t, 10*time.Second, cfg.PolicyProbeGap)
	require.Equal(t, 5*time.Second, cfg.PolicyTimeout)
}

func TestLoadDurationEdgeValuesAccepted(t *testing.T) {
	// Documents current behaviour: zero and negative durations parse
	// successfully and are passed through unvalidated.
	clearEnv(t)
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TTL", "0s")
	t.Setenv("SKQUAD_TOOL_GATEWAY_PROBE_GAP", "-5s")
	t.Setenv("SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT", "1h30m")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, time.Duration(0), cfg.PolicyTTL)
	require.Equal(t, -5*time.Second, cfg.PolicyProbeGap)
	require.Equal(t, 90*time.Minute, cfg.PolicyTimeout)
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
		require.True(t, envBool(key, true))
		require.False(t, envBool(key, false))
		require.Equal(t, 7*time.Second, envDuration(key, 7*time.Second))
	})
	t.Run("set", func(t *testing.T) {
		t.Setenv(key, "false")
		require.Equal(t, "false", envString(key, "def"))
		require.False(t, envBool(key, true))
		// "false" is not a duration: default wins.
		require.Equal(t, 7*time.Second, envDuration(key, 7*time.Second))
	})
	t.Run("duration", func(t *testing.T) {
		t.Setenv(key, "3ms")
		require.Equal(t, 3*time.Millisecond, envDuration(key, time.Second))
		// "3ms" is not a bool: default wins in both directions.
		require.True(t, envBool(key, true))
		require.False(t, envBool(key, false))
	})
}
