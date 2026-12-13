package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// S-362: agent bearer tokens are verified only against credential_hash.
// The legacy fallback compared the token with credential_ref, a Secret
// reference returned in API responses, so it must never authenticate.

func TestMatchesAgentCredentialRequiresHash(t *testing.T) {
	const token = "s3cret-token"
	hashed := &domain.AgentIdentity{CredentialRef: "k8s://ns/agent-a-credential-1", CredentialHash: hashCredential(token)}
	legacy := &domain.AgentIdentity{CredentialRef: "k8s://ns/agent-a-credential-1"}

	require.True(t, matchesAgentCredential(token, hashed), "valid token must match its hash")
	require.False(t, matchesAgentCredential("wrong", hashed), "wrong token must not match")
	require.False(t, matchesAgentCredential("", hashed), "empty token must not match")
	require.False(t, matchesAgentCredential(token, nil), "nil identity must not match")
	require.False(t, matchesAgentCredential(legacy.CredentialRef, legacy), "credential_ref must not authenticate an unhashed identity")
	require.False(t, matchesAgentCredential(token, legacy), "nothing authenticates an unhashed identity")
}

func TestAuthenticateAgentRejectsUnhashedIdentity(t *testing.T) {
	store := storage.NewMemoryStore()
	fw := &fakeCRWriter{}
	handler := newServer(testConfig(), store, serverDeps{crWriter: fw})

	agentID, token := agentWithCredential(t, handler, fw, "s362-squad", "s362-agent")

	ok := httptest.NewRecorder()
	handler.ServeHTTP(ok, newAgentRequest(agentID, token, http.MethodGet, "/api/v1/agents/me/tasks", nil))
	require.Equal(t, http.StatusOK, ok.Code, "a hashed identity authenticates with its token")

	// Simulate a legacy row created before credential hashing existed.
	identity, err := store.GetAgentIdentity(context.Background(), agentID)
	require.NoError(t, err)
	_, err = store.RotateAgentIdentity(context.Background(), agentID, identity.CredentialRef, "", identity.VirtualKeyRef)
	require.NoError(t, err)

	for name, bearer := range map[string]string{"credential_ref": identity.CredentialRef, "old token": token} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newAgentRequest(agentID, bearer, http.MethodGet, "/api/v1/agents/me/tasks", nil))
		require.Equalf(t, http.StatusUnauthorized, rec.Code, "unhashed identity must reject %s", name)
	}
}
