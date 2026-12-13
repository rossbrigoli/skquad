package config

// S-359 (ADR-0021): the gateway's workload identity towards the CP's
// internal listener is REQUIRED since release N+1 (no legacy path).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeTokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cp-token")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestLoadCPWorkloadIdentityBothSet(t *testing.T) {
	clearEnv(t)
	tokenFile := writeTokenFile(t, "projected.jwt.token\n")
	t.Setenv("SKQUAD_CP_INTERNAL_URL", testInternalCPURL+"/")
	t.Setenv("SKQUAD_CP_TOKEN_FILE", tokenFile)

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, testInternalCPURL, cfg.CPInternalURL, "trailing slash trimmed")
	require.Equal(t, tokenFile, cfg.CPTokenFile)
}

// TestLoadCPWorkloadIdentityRequired: without the internal URL or the
// token file the gateway refuses to start with a message that names the
// missing setting and why, instead of falling back to the removed
// legacy path.
func TestLoadCPWorkloadIdentityRequired(t *testing.T) {
	cases := map[string]struct {
		unset []string
		want  string
	}{
		"neither":    {unset: []string{"SKQUAD_CP_INTERNAL_URL", "SKQUAD_CP_TOKEN_FILE"}, want: "SKQUAD_CP_INTERNAL_URL and SKQUAD_CP_TOKEN_FILE are required"},
		"url only":   {unset: []string{"SKQUAD_CP_TOKEN_FILE"}, want: "SKQUAD_CP_TOKEN_FILE is required"},
		"token only": {unset: []string{"SKQUAD_CP_INTERNAL_URL"}, want: "SKQUAD_CP_INTERNAL_URL is required"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			for _, k := range tc.unset {
				t.Setenv(k, "")
			}
			// A leftover legacy setting does not stand in for them.
			t.Setenv("SKQUAD_CP_BASE_URL", "http://skquad-api-server.skquad-system.svc.cluster.local")
			cfg, err := Load()
			require.Error(t, err)
			require.Nil(t, cfg)
			require.Contains(t, err.Error(), tc.want)
			require.Contains(t, err.Error(), "projected ServiceAccount token")
		})
	}
}

// TestLoadIgnoresLegacyCPBaseURL: an older chart (or values file) that
// still sets SKQUAD_CP_BASE_URL, even to a value the old validation
// rejected, does not stop the gateway, and the value is not used.
func TestLoadIgnoresLegacyCPBaseURL(t *testing.T) {
	for _, v := range []string{"http://skquad-api-server.skquad-system.svc.cluster.local", "cp:80", "ftp://nope"} {
		t.Run(v, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("SKQUAD_CP_BASE_URL", v)
			cfg, err := Load()
			require.NoError(t, err)
			require.Equal(t, testInternalCPURL, cfg.CPInternalURL)
		})
	}
}

func TestLoadCPWorkloadIdentityBadValuesFailStartup(t *testing.T) {
	cases := map[string]struct {
		url, file string
		want      string
	}{
		"relative url":       {url: "skquad-api-server-internal:8081", file: "ok", want: "SKQUAD_CP_INTERNAL_URL must be an absolute http(s) URL"},
		"missing token file": {url: testInternalCPURL, file: "/nonexistent/skquad/cp-token", want: "SKQUAD_CP_TOKEN_FILE"},
		"empty token file":   {url: testInternalCPURL, file: "empty", want: "is empty"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			file := tc.file
			switch file {
			case "ok":
				file = writeTokenFile(t, "tok")
			case "empty":
				file = writeTokenFile(t, " \n")
			}
			t.Setenv("SKQUAD_CP_INTERNAL_URL", tc.url)
			t.Setenv("SKQUAD_CP_TOKEN_FILE", file)
			_, err := Load()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestLoadCPWorkloadIdentityErrorNeverContainsToken(t *testing.T) {
	clearEnv(t)
	big := strings.Repeat("s", 70<<10)
	t.Setenv("SKQUAD_CP_INTERNAL_URL", testInternalCPURL)
	t.Setenv("SKQUAD_CP_TOKEN_FILE", writeTokenFile(t, big))
	_, err := Load()
	require.Error(t, err)
	require.NotContains(t, err.Error(), big[:64])
}
