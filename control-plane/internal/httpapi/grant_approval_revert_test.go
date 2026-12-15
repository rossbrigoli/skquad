// S-389 follow-up: when the grant write fails after a grant request was
// set to approved (for example a ceiling narrowed between the check and
// the write), the request goes back to the pending state it came from,
// so it reads as it is and can still be denied or approved again.

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// failingGrantStore refuses GrantAgentPermission while fail is set.
type failingGrantStore struct {
	*storage.MemoryStore
	fail atomic.Bool
}

func (s *failingGrantStore) GrantAgentPermission(ctx context.Context, p *domain.AgentPermission) error {
	if s.fail.Load() {
		return errors.New("forced grant write failure (test)")
	}
	return s.MemoryStore.GrantAgentPermission(ctx, p)
}

func failingGrantHarness(t *testing.T) (http.Handler, *failingGrantStore) {
	t.Helper()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := &failingGrantStore{MemoryStore: storage.NewMemoryStore()}
	handler := NewWithGrantLinter(cfg, store, headerOIDC{
		authAdmin: {Email: "admin@example.com", Name: "Admin"},
		authAlice: {Email: aliceEmail, Name: "Alice"},
		authBob:   {Email: "bob@example.com", Name: "Bob"},
	}, nil)
	promoteAdmin(t, store.MemoryStore, handler, authAdmin)
	return handler, store
}

func getGrantRequest(t *testing.T, store *failingGrantStore, id string) *domain.GrantRequest {
	t.Helper()
	req, err := store.GetGrantRequest(context.Background(), id)
	require.NoError(t, err)
	return req
}

func TestOwnerApprovalRevertsWhenTheGrantWriteFails(t *testing.T) {
	t.Parallel()
	handler, store := failingGrantHarness(t)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedResource(t, handler, "revert-owner", "medium", alice)
	agent := createAgentOf(t, handler, authBob, "revert-owner-squad")

	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id": res.ID, "agent_id": agent.ID,
	}, http.StatusCreated, &created)
	require.Equal(t, domain.GrantRequestPendingOwner, created.State)

	store.fail.Store(true)
	code, _ := postGrantAction(t, handler, authAlice, created.ID, "approve-owner")
	require.Equal(t, http.StatusInternalServerError, code)
	got := getGrantRequest(t, store, created.ID)
	require.Equal(t, domain.GrantRequestPendingOwner, got.State, "back to pending, not approved without a grant")
	require.Nil(t, got.ApprovedByOwnerAt)
	require.False(t, hasGrant(t, store.MemoryStore, agent.ID, res.ID))

	// Still decidable: a retry approves and writes the grant.
	store.fail.Store(false)
	code, _ = postGrantAction(t, handler, authAlice, created.ID, "approve-owner")
	require.Equal(t, http.StatusOK, code)
	got = getGrantRequest(t, store, created.ID)
	require.Equal(t, domain.GrantRequestApproved, got.State)
	require.NotNil(t, got.ApprovedByOwnerAt)
	require.True(t, hasGrant(t, store.MemoryStore, agent.ID, res.ID))
}

func TestAdminApprovalRevertsWhenTheGrantWriteFails(t *testing.T) {
	t.Parallel()
	handler, store := failingGrantHarness(t)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedResource(t, handler, "revert-admin", "high", alice)
	agent := createAgentOf(t, handler, authBob, "revert-admin-squad")

	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id": res.ID, "agent_id": agent.ID,
	}, http.StatusCreated, &created)
	code, _ := postGrantAction(t, handler, authAlice, created.ID, "approve-owner")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, domain.GrantRequestPendingAdmin, getGrantRequest(t, store, created.ID).State)

	store.fail.Store(true)
	code, _ = postGrantAction(t, handler, authAdmin, created.ID, "approve-admin")
	require.Equal(t, http.StatusInternalServerError, code)
	got := getGrantRequest(t, store, created.ID)
	require.Equal(t, domain.GrantRequestPendingAdmin, got.State)
	require.Nil(t, got.ApprovedByAdminAt)
	require.NotNil(t, got.ApprovedByOwnerAt, "the owner's earlier approval stands")
	require.False(t, hasGrant(t, store.MemoryStore, agent.ID, res.ID))

	// Still decidable: the admin can deny it.
	var denied domain.GrantRequest
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathGrantRequests+"/"+created.ID+"/deny",
		map[string]any{"reason": "grant write failed"}, http.StatusOK, &denied)
	require.Equal(t, domain.GrantRequestDenied, denied.State)
}
