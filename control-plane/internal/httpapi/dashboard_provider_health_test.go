package httpapi

// S-429: the dashboard's provider health is the credential check, and it
// agrees with Settings > AI Models: a Recheck of the stored provider
// replaces the cached result, and an edit forgets it.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func TestDashboardProviderHealthFollowsRecheckAndEdit(t *testing.T) {
	t.Parallel()

	// A provider whose key starts out rejected and is then fixed upstream.
	var accept atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !accept.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	t.Cleanup(upstream.Close)
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(rejecting.Close)

	handler := New(testConfig(), storage.NewMemoryStore())
	var created struct {
		ID string `json:"id"`
	}
	doJSON(t, handler, http.MethodPost, "/api/v1/registry/ai-providers", map[string]any{
		"name": "Flaky Key", "kind": "openai", "base_url": upstream.URL,
	}, http.StatusCreated, &created)

	health := func() DashboardProvider {
		t.Helper()
		var payload DashboardPayload
		doJSON(t, handler, http.MethodGet, pathDashboard, nil, http.StatusOK, &payload)
		require.Len(t, payload.Providers, 1)
		return payload.Providers[0]
	}

	first := health()
	require.False(t, first.Online)
	require.Equal(t, testReasonAuthFailed, first.Health)

	// Fixed upstream: the cached result holds within the TTL...
	accept.Store(true)
	require.Equal(t, testReasonAuthFailed, health().Health)

	// ...until Settings rechecks the stored provider.
	var result testResult
	doJSON(t, handler, http.MethodPost, "/api/v1/registry/ai-providers/test", map[string]any{
		"provider_id": created.ID,
	}, http.StatusOK, &result)
	require.True(t, result.OK)
	after := health()
	require.True(t, after.Online)
	require.Equal(t, testReasonConnected, after.Health)

	// A test of unsaved form values leaves the dashboard alone.
	doJSON(t, handler, http.MethodPost, "/api/v1/registry/ai-providers/test", map[string]any{
		"provider_id": created.ID, "base_url": rejecting.URL,
	}, http.StatusOK, &result)
	require.False(t, result.OK)
	require.Equal(t, testReasonConnected, health().Health)

	// Saving the edit forgets the cached result; the next read rechecks.
	doJSON(t, handler, http.MethodPatch, "/api/v1/registry/ai-providers/"+created.ID, map[string]any{
		"base_url": rejecting.URL,
	}, http.StatusOK, &map[string]any{})
	edited := health()
	require.False(t, edited.Online)
	require.Equal(t, testReasonAuthFailed, edited.Health)
}

// Every signed-in user reads the dashboard's detail, so it never carries
// the provider's own words.
func TestClassifyDashboardCheckErrorUsesFixedTexts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err    error
		reason string
		detail string
	}{
		{errProviderAuth, testReasonAuthFailed, "provider rejected the API key"},
		{errProviderUnreachable, testReasonUnreachable, "unreachable"},
		{providerStatusError{code: 503}, testReasonProviderErr, "provider returned HTTP 503"},
		{errors.New("account acct_123 suspended for key sk-abc"), testReasonProviderErr, "the provider's model list could not be read"},
	}
	for _, tc := range cases {
		reason, detail := classifyDashboardCheckError(tc.err)
		require.Equal(t, tc.reason, reason)
		require.Equal(t, tc.detail, detail)
	}
}
