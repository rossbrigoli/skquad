// Agent-credential verification tests. Fake token values only.
package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

const testToken = "test-token-DO-NOT-USE"

// fakeLookup is a policy.Lookup that returns a canned snapshot/error and
// records the agent IDs it was asked for.
type fakeLookup struct {
	snap  *policy.Snapshot
	err   error
	calls []string
}

func (f *fakeLookup) Get(_ context.Context, agentID string) (*policy.Snapshot, error) {
	f.calls = append(f.calls, agentID)
	if f.err != nil {
		return nil, f.err
	}
	return f.snap, nil
}

func snapFor(agentID, token string) *policy.Snapshot {
	return &policy.Snapshot{AgentID: agentID, CredentialHash: HashCredential(token)}
}

func TestHashCredentialKnownVectors(t *testing.T) {
	// Fixed vectors computed out of band:
	//   printf 'abc' | openssl dgst -sha256 -binary | base64 | tr -d '='
	require.Equal(t, "ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0", HashCredential("abc"))
	require.Equal(t, "47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU", HashCredential(""))
}

func TestHashCredentialMatchesControlPlaneEncoding(t *testing.T) {
	// Independent re-derivation: StdEncoding with padding stripped must equal
	// RawStdEncoding (the CP's httpapi.hashCredential encoding).
	for _, tok := range []string{"a", testToken, "with spaces and ünïcode", strings.Repeat("x", 1000)} {
		sum := sha256.Sum256([]byte(tok))
		want := strings.TrimRight(base64.StdEncoding.EncodeToString(sum[:]), "=")
		got := HashCredential(tok)
		require.Equal(t, want, got, "token %q", tok)
		require.NotContains(t, got, "=", "must be unpadded")
		require.NotContains(t, got, "-", "must be std alphabet, not URL")
		require.NotContains(t, got, "_", "must be std alphabet, not URL")
		require.Len(t, got, 43, "32 bytes raw-std-encoded is 43 chars")
	}
}

func TestHashCredentialDeterministicAndDistinct(t *testing.T) {
	require.Equal(t, HashCredential(testToken), HashCredential(testToken))
	require.NotEqual(t, HashCredential("token-a"), HashCredential("token-b"))
	require.NotEqual(t, HashCredential("Token"), HashCredential("token"))
}

func TestMatchesCredential(t *testing.T) {
	good := snapFor("agent-1", testToken)
	cases := []struct {
		name  string
		token string
		snap  *policy.Snapshot
		want  bool
	}{
		{"valid", testToken, good, true},
		{"wrong token", "other-token", good, false},
		{"token differs by case", strings.ToUpper(testToken), good, false},
		{"token with trailing space", testToken + " ", good, false},
		{"empty token", "", good, false},
		{"nil snapshot", testToken, nil, false},
		{"empty credential hash", testToken, &policy.Snapshot{AgentID: "agent-1"}, false},
		// Fail-closed: even though HashCredential("") is a real hash, an empty
		// token must not match a snapshot whose hash is of the empty string.
		{"empty token vs hash of empty", "", &policy.Snapshot{CredentialHash: HashCredential("")}, false},
		// Plaintext must never be accepted as the hash (no CredentialRef fallback).
		{"plaintext stored as hash", testToken, &policy.Snapshot{CredentialHash: testToken}, false},
		// Padded std encoding is not byte-identical to the raw encoding.
		{"padded hash", testToken, &policy.Snapshot{CredentialHash: HashCredential(testToken) + "="}, false},
		{"truncated hash", testToken, &policy.Snapshot{CredentialHash: HashCredential(testToken)[:42]}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, MatchesCredential(tc.token, tc.snap))
		})
	}
}

func TestMatchesCredentialEmptyHashNeverMatches(t *testing.T) {
	empty := &policy.Snapshot{AgentID: "agent-1", CredentialHash: ""}
	for _, tok := range []string{"", " ", "a", testToken, HashCredential(""), HashCredential(testToken)} {
		require.False(t, MatchesCredential(tok, empty), "token %q must not match empty hash", tok)
	}
}

func TestBearerToken(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"canonical", "Bearer abc", "abc"},
		{"lowercase scheme", "bearer abc", "abc"},
		{"uppercase scheme", "BEARER abc", "abc"},
		{"mixed case scheme", "bEaReR abc", "abc"},
		{"empty", "", ""},
		{"scheme only no space", "Bearer", ""},
		{"scheme with space only", "Bearer ", ""},
		{"scheme with only whitespace token", "Bearer    ", ""},
		{"extra spaces before token trimmed", "Bearer    abc", "abc"},
		{"trailing whitespace trimmed", "Bearer abc  \t", "abc"},
		{"inner spaces preserved", "Bearer a b", "a b"},
		{"missing prefix", "abc", ""},
		{"basic scheme", "Basic dXNlcjpwYXNz", ""},
		{"token scheme", "Token abc", ""},
		{"tab separator not accepted", "Bearer\tabc", ""},
		{"no separator", "Bearerabc", ""},
		{"leading space before scheme", " Bearer abc", ""},
		{"short garbage", "Bear", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, BearerToken(tc.in))
		})
	}
}

func TestPrincipalRoundTrip(t *testing.T) {
	p := &AgentPrincipal{AgentID: "agent-1", Snapshot: snapFor("agent-1", testToken)}
	ctx := WithPrincipal(context.Background(), p)
	require.Same(t, p, Principal(ctx))
}

func TestPrincipalMissing(t *testing.T) {
	require.Nil(t, Principal(context.Background()))
}

func TestPrincipalIgnoresForeignKeys(t *testing.T) {
	type otherKey struct{}
	ctx := context.WithValue(context.Background(), otherKey{}, &AgentPrincipal{AgentID: "x"})
	require.Nil(t, Principal(ctx))
}

func TestPrincipalNilStored(t *testing.T) {
	ctx := WithPrincipal(context.Background(), nil)
	require.Nil(t, Principal(ctx))
}

func TestMiddlewareSuccess(t *testing.T) {
	snap := snapFor("agent-1", testToken)
	lk := &fakeLookup{snap: snap}
	p, err := Middleware(context.Background(), lk, "agent-1", "Bearer "+testToken)
	require.NoError(t, err)
	require.NotNil(t, p)
	require.Equal(t, "agent-1", p.AgentID)
	require.Same(t, snap, p.Snapshot, "principal must carry the looked-up snapshot")
	require.Equal(t, []string{"agent-1"}, lk.calls)
}

func TestMiddlewareTrimsAgentID(t *testing.T) {
	lk := &fakeLookup{snap: snapFor("agent-1", testToken)}
	p, err := Middleware(context.Background(), lk, "  agent-1\t", "Bearer "+testToken)
	require.NoError(t, err)
	require.Equal(t, "agent-1", p.AgentID)
	require.Equal(t, []string{"agent-1"}, lk.calls, "lookup must use trimmed agent id")
}

func TestMiddlewareErrors(t *testing.T) {
	lookupErr := errors.New("boom")
	cases := []struct {
		name       string
		lk         *fakeLookup
		agentID    string
		auth       string
		wantErr    error
		wantLookup bool
	}{
		{
			name:    "missing agent id",
			lk:      &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID: "",
			auth:    "Bearer " + testToken,
			wantErr: ErrMissingAgentID,
		},
		{
			name:    "whitespace agent id",
			lk:      &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID: "   ",
			auth:    "Bearer " + testToken,
			wantErr: ErrMissingAgentID,
		},
		{
			name:    "missing authorization",
			lk:      &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID: "agent-1",
			auth:    "",
			wantErr: ErrMissingToken,
		},
		{
			name:    "non-bearer authorization",
			lk:      &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID: "agent-1",
			auth:    "Basic " + testToken,
			wantErr: ErrMissingToken,
		},
		{
			name:    "bearer with blank token",
			lk:      &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID: "agent-1",
			auth:    "Bearer    ",
			wantErr: ErrMissingToken,
		},
		{
			name:       "policy unavailable propagated",
			lk:         &fakeLookup{err: policy.ErrPolicyUnavailable},
			agentID:    "agent-1",
			auth:       "Bearer " + testToken,
			wantErr:    policy.ErrPolicyUnavailable,
			wantLookup: true,
		},
		{
			name:       "arbitrary lookup error propagated",
			lk:         &fakeLookup{err: lookupErr},
			agentID:    "agent-1",
			auth:       "Bearer " + testToken,
			wantErr:    lookupErr,
			wantLookup: true,
		},
		{
			name:       "snapshot for different agent",
			lk:         &fakeLookup{snap: snapFor("agent-2", testToken)},
			agentID:    "agent-1",
			auth:       "Bearer " + testToken,
			wantErr:    policy.ErrPolicyUnavailable,
			wantLookup: true,
		},
		{
			name:       "wrong token",
			lk:         &fakeLookup{snap: snapFor("agent-1", testToken)},
			agentID:    "agent-1",
			auth:       "Bearer wrong-token",
			wantErr:    ErrBadCredential,
			wantLookup: true,
		},
		{
			name:       "empty credential hash",
			lk:         &fakeLookup{snap: &policy.Snapshot{AgentID: "agent-1"}},
			agentID:    "agent-1",
			auth:       "Bearer " + testToken,
			wantErr:    ErrBadCredential,
			wantLookup: true,
		},
		{
			name:       "another agent's token",
			lk:         &fakeLookup{snap: snapFor("agent-1", "agent-2-token")},
			agentID:    "agent-1",
			auth:       "Bearer " + testToken,
			wantErr:    ErrBadCredential,
			wantLookup: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Middleware(context.Background(), tc.lk, tc.agentID, tc.auth)
			require.Nil(t, p)
			require.ErrorIs(t, err, tc.wantErr)
			if tc.wantLookup {
				require.Len(t, tc.lk.calls, 1)
			} else {
				require.Empty(t, tc.lk.calls, "lookup must not be called before header validation passes")
			}
		})
	}
}

func TestMiddlewareWrappedPolicyErrorStillMatches(t *testing.T) {
	wrapped := errors.Join(policy.ErrPolicyUnavailable, errors.New("cp down"))
	_, err := Middleware(context.Background(), &fakeLookup{err: wrapped}, "agent-1", "Bearer "+testToken)
	require.ErrorIs(t, err, policy.ErrPolicyUnavailable)
}

func TestMiddlewarePassesContextToLookup(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	var seen any
	lk := lookupFunc(func(c context.Context, id string) (*policy.Snapshot, error) {
		seen = c.Value(ctxKey{})
		return snapFor(id, testToken), nil
	})
	_, err := Middleware(ctx, lk, "agent-1", "Bearer "+testToken)
	require.NoError(t, err)
	require.Equal(t, "marker", seen)
}

type lookupFunc func(context.Context, string) (*policy.Snapshot, error)

func (f lookupFunc) Get(ctx context.Context, id string) (*policy.Snapshot, error) { return f(ctx, id) }

func TestMiddlewareHandlerSuccess(t *testing.T) {
	snap := snapFor("agent-1", testToken)
	var called bool
	var got *AgentPrincipal
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		got = Principal(r.Context())
		w.WriteHeader(http.StatusTeapot)
	})
	h := MiddlewareHandler(&fakeLookup{snap: snap}, next)

	req := httptest.NewRequest(http.MethodPost, "/v1/tool", nil)
	req.Header.Set("X-Skquad-Agent-ID", "agent-1")
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.True(t, called)
	require.Equal(t, http.StatusTeapot, rec.Code, "next handler's response must pass through")
	require.NotNil(t, got)
	require.Equal(t, "agent-1", got.AgentID)
	require.Same(t, snap, got.Snapshot)
}

func TestMiddlewareHandlerFailures(t *testing.T) {
	const fixedPolicyMsg = "policy could not be resolved; failing closed"
	leaky := fmt.Errorf("%w: control plane unreachable: Get \"http://skquad-api-server.skquad-system.svc:80/internal/v1/policy\": dial tcp 10.43.12.7:80: connect: refused", policy.ErrPolicyUnavailable)
	cases := []struct {
		name       string
		lk         *fakeLookup
		agentID    string
		auth       string
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{"missing agent id", &fakeLookup{snap: snapFor("agent-1", testToken)}, "", "Bearer " + testToken, 401, "unauthorized", ErrMissingAgentID.Error()},
		{"missing token", &fakeLookup{snap: snapFor("agent-1", testToken)}, "agent-1", "", 401, "unauthorized", ErrMissingToken.Error()},
		{"bad credential", &fakeLookup{snap: snapFor("agent-1", testToken)}, "agent-1", "Bearer nope", 401, "unauthorized", ErrBadCredential.Error()},
		{"empty credential hash", &fakeLookup{snap: &policy.Snapshot{AgentID: "agent-1"}}, "agent-1", "Bearer " + testToken, 401, "unauthorized", ErrBadCredential.Error()},
		// S-367: policy failures are 502 (as in the main pipeline), with a
		// fixed message.
		{"policy unavailable", &fakeLookup{err: policy.ErrPolicyUnavailable}, "agent-1", "Bearer " + testToken, 502, "policy_unavailable", fixedPolicyMsg},
		{"policy error with internals", &fakeLookup{err: leaky}, "agent-1", "Bearer " + testToken, 502, "policy_unavailable", fixedPolicyMsg},
		{"unexpected error", &fakeLookup{err: errors.New("boom at 10.0.0.1")}, "agent-1", "Bearer " + testToken, 502, "policy_unavailable", fixedPolicyMsg},
		{"agent mismatch", &fakeLookup{snap: snapFor("agent-2", testToken)}, "agent-1", "Bearer " + testToken, 502, "policy_unavailable", fixedPolicyMsg},
		{"nil snapshot nil error", &fakeLookup{}, "agent-1", "Bearer " + testToken, 502, "policy_unavailable", fixedPolicyMsg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
			h := MiddlewareHandler(tc.lk, next)

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.agentID != "" {
				req.Header.Set("X-Skquad-Agent-ID", tc.agentID)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.False(t, called, "next must not be called on auth failure")
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, map[string]string{"error": tc.wantCode, "message": tc.wantMsg}, body)
			for _, secret := range []string{testToken, "10.43.12.7", "skquad-api-server", "10.0.0.1", "boom"} {
				require.NotContains(t, rec.Body.String(), secret, "internals must not be echoed")
			}
		})
	}
}

func TestMiddlewareNilSnapshotIsPolicyUnavailable(t *testing.T) {
	// S-367: (nil, nil) from the lookup used to panic on snap.AgentID.
	p, err := Middleware(context.Background(), &fakeLookup{}, "agent-1", "Bearer "+testToken)
	require.Nil(t, p)
	require.ErrorIs(t, err, policy.ErrPolicyUnavailable)
}

func TestClassify(t *testing.T) {
	for _, sentinel := range []error{ErrMissingAgentID, ErrMissingToken, ErrBadCredential} {
		status, code, msg := Classify(fmt.Errorf("wrapped: %w", sentinel))
		require.Equal(t, http.StatusUnauthorized, status)
		require.Equal(t, "unauthorized", code)
		require.Equal(t, sentinel.Error(), msg, "only the sentinel text, never the wrapper")
	}
	for _, e := range []error{policy.ErrPolicyUnavailable, errors.New("x"), nil} {
		status, code, msg := Classify(e)
		require.Equal(t, http.StatusBadGateway, status)
		require.Equal(t, "policy_unavailable", code)
		require.Equal(t, "policy could not be resolved; failing closed", msg)
	}
}

func TestMiddlewareHandlerDoesNotLeakPrincipalOnFailure(t *testing.T) {
	// A pre-existing principal in the inbound context must not be trusted:
	// the handler re-authenticates and rejects.
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("next must not run") })
	h := MiddlewareHandler(&fakeLookup{snap: snapFor("agent-1", testToken)}, next)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(WithPrincipal(req.Context(), &AgentPrincipal{AgentID: "agent-1"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}
