package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type grantRequestClearStore interface {
	GrantRequestStore
	CreateResource(ctx context.Context, r *domain.RegistryResource) (*domain.RegistryResource, error)
}

// runGrantApprovalClearContract: ClearOwnerApproval / ClearAdminApproval
// null the matching approval time (an approval undone because its grant
// write failed) and leave the other one alone.
func runGrantApprovalClearContract(t *testing.T, store grantRequestClearStore, userID, agentID string) {
	t.Helper()
	ctx := context.Background()
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: fmt.Sprintf("clear-git-%d", time.Now().UnixNano()), Status: domain.ResourceActive,
		RegisteredBy: userID, OwnerUserID: userID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	req, err := store.CreateGrantRequest(ctx, &domain.GrantRequest{
		ResourceID: res.ID, AgentID: agentID, RequesterUserID: userID,
		Tier: "high", State: domain.GrantRequestPendingOwner,
	})
	require.NoError(t, err)

	now := time.Now().UTC()
	_, err = store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestPendingOwner,
		GrantRequestUpdate{State: domain.GrantRequestPendingAdmin, ApprovedByOwnerAt: &now})
	require.NoError(t, err)
	_, err = store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestPendingAdmin,
		GrantRequestUpdate{State: domain.GrantRequestApproved, ApprovedByAdminAt: &now})
	require.NoError(t, err)

	got, err := store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestApproved,
		GrantRequestUpdate{State: domain.GrantRequestPendingAdmin, ClearAdminApproval: true})
	require.NoError(t, err)
	require.Equal(t, domain.GrantRequestPendingAdmin, got.State)
	require.Nil(t, got.ApprovedByAdminAt)
	require.NotNil(t, got.ApprovedByOwnerAt)

	got, err = store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestPendingAdmin,
		GrantRequestUpdate{State: domain.GrantRequestPendingOwner, ClearOwnerApproval: true})
	require.NoError(t, err)
	require.Nil(t, got.ApprovedByOwnerAt)
	require.Nil(t, got.ApprovedByAdminAt)

	// Without the flags the times are kept (COALESCE), as before.
	_, err = store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestPendingOwner,
		GrantRequestUpdate{State: domain.GrantRequestPendingAdmin, ApprovedByOwnerAt: &now})
	require.NoError(t, err)
	got, err = store.UpdateGrantRequestState(ctx, req.ID, domain.GrantRequestPendingAdmin,
		GrantRequestUpdate{State: domain.GrantRequestDenied, DeniedReason: "no"})
	require.NoError(t, err)
	require.NotNil(t, got.ApprovedByOwnerAt)
}

func TestMemoryGrantApprovalClear(t *testing.T) {
	store := NewMemoryStore()
	user, err := store.UpsertUser(context.Background(), &domain.User{Email: "clear@example.com", Name: "Owner"})
	require.NoError(t, err)
	runGrantApprovalClearContract(t, store, user.ID, "11111111-2222-3333-4444-555555555555")
}

func TestPostgresGrantApprovalClear(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	runGrantApprovalClearContract(t, store, f.user.ID, f.agent.ID)
}
