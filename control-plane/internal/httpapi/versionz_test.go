package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// R2: /api/v1/versionz is unauthenticated and reports SKQUAD_VERSION /
// SKQUAD_COMMIT, defaulting to "dev"/"unknown" when the env is unset.

func TestVersionzDefaults(t *testing.T) {
	t.Setenv("SKQUAD_VERSION", "")
	t.Setenv("SKQUAD_COMMIT", "")

	handler := New(testConfig(), storage.NewMemoryStore())
	rec := doRaw(t, handler, http.MethodGet, "/api/v1/versionz", "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "dev", body["version"])
	require.Equal(t, "unknown", body["commit"])
}

func TestVersionzEnvOverride(t *testing.T) {
	t.Setenv("SKQUAD_VERSION", "1.2.3")
	t.Setenv("SKQUAD_COMMIT", "abcdef123456")

	handler := New(testConfig(), storage.NewMemoryStore())
	rec := doRaw(t, handler, http.MethodGet, "/api/v1/versionz", "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "1.2.3", body["version"])
	require.Equal(t, "abcdef123456", body["commit"])
}

// With no SKQUAD_COMMIT in the env, /versionz falls back to the config's
// resolved commit (chart git.commit), so it never disagrees with About.
func TestVersionzFallsBackToConfigCommit(t *testing.T) {
	t.Setenv("SKQUAD_COMMIT", "")
	cfg := testConfig()
	cfg.GitCommit = "4ae923c5226229165b919d422f8ca056b39496b0"

	handler := New(cfg, storage.NewMemoryStore())
	rec := doRaw(t, handler, http.MethodGet, "/api/v1/versionz", "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, cfg.GitCommit, body["commit"])
}
