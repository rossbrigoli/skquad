package policy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
)

// S-359 (ADR-0021 release N): in workload-identity mode the policy fetch
// goes to the internal URL with the projected token and without the
// shared internal token.
func TestPolicyFetchWorkloadIdentity(t *testing.T) {
	var auth, shared string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, shared = r.Header.Get("Authorization"), r.Header.Get(cpclient.InternalTokenHeader)
		_ = json.NewEncoder(w).Encode(Snapshot{AgentID: "agent-1", CredentialHash: "h"})
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

	c := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL, tokenFile), 0, 2*time.Second)
	_, err := c.Get(context.Background(), "agent-1")
	require.NoError(t, err)
	require.Equal(t, "Bearer sa-FAKE", auth)
	require.Empty(t, shared)
}

// S-359 (ADR-0021 release N-b): the CP's internal listener refusing the
// gateway's identity for a configuration reason is not "reachable" for
// readiness: a broken cut-over (TokenReview RBAC missing, audience
// mismatch, SA not mapped, CP without TokenReview) must keep new gateway
// pods NotReady. A transient refusal (TokenReview unavailable) leaves the
// previous value; the subtests start reachable, so it stays true. Any
// other HTTP answer still counts as reachable, as before.
func TestPolicyIdentityRejectionIsNotReachable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		reachable bool
	}{
		{"token missing", http.StatusUnauthorized, `{"error":{"code":"workload_token_missing","message":"m"}}`, false},
		{"token invalid", http.StatusUnauthorized, `{"error":{"code":"workload_token_invalid","message":"m"}}`, false},
		{"not authorized", http.StatusForbidden, `{"error":{"code":"workload_not_authorized","message":"m"}}`, false},
		{"tokenreview unconfigured", http.StatusServiceUnavailable, `{"error":{"code":"internal_auth_unconfigured","message":"m"}}`, false},
		// Transient: readiness unchanged (here: still reachable).
		{"tokenreview unavailable", http.StatusServiceUnavailable, `{"error":{"code":"internal_auth_unavailable","message":"m"}}`, true},
		// Not identity rejections: the CP answered and the gateway's
		// identity was accepted (or this is the legacy listener).
		{"unknown agent", http.StatusNotFound, `{"error":{"code":"not_found","message":"m"}}`, true},
		{"other 503", http.StatusServiceUnavailable, `{"error":{"code":"database_unavailable","message":"m"}}`, true},
		{"legacy token 401", http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"m"}}`, true},
		{"code on the wrong status", http.StatusForbidden, `{"error":{"code":"internal_auth_unavailable","message":"m"}}`, true},
		{"non-JSON 503", http.StatusServiceUnavailable, `upstream connect error`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			tokenFile := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

			c := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL, tokenFile), time.Minute, 2*time.Second)
			c.setReachable(true)
			s, err := c.Get(context.Background(), "agent-1")
			require.ErrorIs(t, err, ErrPolicyUnavailable)
			require.Nil(t, s)
			require.Equal(t, tc.reachable, c.Reachable())
		})
	}
}

// A transient refusal never makes a pod reachable that was not: a new
// gateway pod stays NotReady until the CP has accepted its identity once.
func TestPolicyTransientIdentityRejectionKeepsNotReachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"internal_auth_unavailable","message":"m"}}`))
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("sa-FAKE"), 0o600))

	c := NewEndpointClient(cpclient.SelectEndpoint("http://legacy.invalid", "tok-FAKE", srv.URL, tokenFile), time.Minute, 2*time.Second)
	require.False(t, c.Reachable())
	s, err := c.Get(context.Background(), "agent-1")
	require.ErrorIs(t, err, ErrPolicyUnavailable)
	require.Nil(t, s)
	require.False(t, c.Reachable())
}
