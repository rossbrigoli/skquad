package config

// S-359 (ADR-0021 release N): the gateway's optional workload-identity
// path to the CP's internal listener.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const internalCPURL = "http://skquad-api-server-internal.skquad-system.svc.cluster.local:8081"

func writeTokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cp-token")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestLoadCPWorkloadIdentityUnsetByDefault(t *testing.T) {
	clearEnv(t)
	cfg, err := Load()
	require.NoError(t, err)
	require.Empty(t, cfg.CPInternalURL)
	require.Empty(t, cfg.CPTokenFile)
}

func TestLoadCPWorkloadIdentityBothSet(t *testing.T) {
	clearEnv(t)
	tokenFile := writeTokenFile(t, "projected.jwt.token\n")
	t.Setenv("SKQUAD_CP_INTERNAL_URL", internalCPURL+"/")
	t.Setenv("SKQUAD_CP_TOKEN_FILE", tokenFile)

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, internalCPURL, cfg.CPInternalURL, "trailing slash trimmed")
	require.Equal(t, tokenFile, cfg.CPTokenFile)
}

func TestLoadCPWorkloadIdentityHalfConfigFailsStartup(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"url only":   {"SKQUAD_CP_INTERNAL_URL": internalCPURL},
		"token only": {"SKQUAD_CP_TOKEN_FILE": "/var/run/secrets/skquad/cp/token"},
	} {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			_, err := Load()
			require.Error(t, err)
			require.Contains(t, err.Error(), "must be set together")
		})
	}
}

func TestLoadCPWorkloadIdentityBadValuesFailStartup(t *testing.T) {
	cases := map[string]struct {
		url, file string
		want      string
	}{
		"relative url":       {url: "skquad-api-server-internal:8081", file: "ok", want: "SKQUAD_CP_INTERNAL_URL must be an absolute http(s) URL"},
		"missing token file": {url: internalCPURL, file: "/nonexistent/skquad/cp-token", want: "SKQUAD_CP_TOKEN_FILE"},
		"empty token file":   {url: internalCPURL, file: "empty", want: "is empty"},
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
	t.Setenv("SKQUAD_CP_INTERNAL_URL", internalCPURL)
	t.Setenv("SKQUAD_CP_TOKEN_FILE", writeTokenFile(t, big))
	_, err := Load()
	require.Error(t, err)
	require.NotContains(t, err.Error(), big[:64])
}
