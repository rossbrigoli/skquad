package storage

// S-431: users' last-seen stamps and the storage measurement, against the
// memory store and (when SKQUAD_TEST_DATABASE_URL is set) Postgres.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type lastSeenStore interface {
	UpsertUser(ctx context.Context, u *domain.User) (*domain.User, error)
	PlatformHealthStore
}

func TestMemoryUserLastSeen(t *testing.T) {
	t.Parallel()
	runUserLastSeenContract(t, NewMemoryStore())
}

func TestPostgresUserLastSeen(t *testing.T) {
	baseDSN := os.Getenv("SKQUAD_TEST_DATABASE_URL")
	if baseDSN == "" {
		baseDSN = os.Getenv("DATABASE_URL")
	}
	if baseDSN == "" {
		t.Skip("SKQUAD_TEST_DATABASE_URL (or DATABASE_URL) is required for Postgres store tests")
	}
	// A throwaway database: the active count must see only this test's
	// users.
	dsn := createThrowawayDB(t, baseDSN)
	t.Cleanup(func() { dropThrowawayDB(baseDSN, dsn) })
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	store, err := NewPostgresStore(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	runUserLastSeenContract(t, store)

	stats, err := store.PlatformStorage(context.Background())
	require.NoError(t, err)
	require.True(t, stats.Measured)
	require.Positive(t, stats.DatabaseBytes)
	require.Positive(t, stats.MemoryBytes, "agent_memory has at least its indexes")
	require.GreaterOrEqual(t, stats.Memories, int64(0))
}

func runUserLastSeenContract(t *testing.T, store lastSeenStore) {
	t.Helper()
	ctx := context.Background()
	newUser := func() string {
		u, err := store.UpsertUser(ctx, &domain.User{
			OIDCIssuer: "https://issuer.skquad.test", OIDCSubject: "s431-" + uuid.NewString(),
			Email: uuid.NewString() + "@example.test", Name: "Ada", Role: domain.RoleUser,
		})
		require.NoError(t, err)
		return u.ID
	}
	// Far in the future, so other tests' users never count as active.
	now := time.Date(2099, 3, 1, 12, 0, 0, 0, time.UTC)
	seen, idle := newUser(), newUser()

	totalBefore, active, err := store.CountUsersSeen(ctx, now.Add(-15*time.Minute))
	require.NoError(t, err)
	require.Zero(t, active)
	require.GreaterOrEqual(t, totalBefore, 2)

	require.NoError(t, store.TouchUserSeen(ctx, seen, now.Add(-20*time.Minute), 5*time.Minute))
	_, active, err = store.CountUsersSeen(ctx, now.Add(-15*time.Minute))
	require.NoError(t, err)
	require.Zero(t, active, "seen 20 minutes ago is not active")

	// Within the gap nothing is written; after it the stamp moves.
	require.NoError(t, store.TouchUserSeen(ctx, seen, now.Add(-17*time.Minute), 5*time.Minute))
	_, active, err = store.CountUsersSeen(ctx, now.Add(-18*time.Minute))
	require.NoError(t, err)
	require.Zero(t, active, "a touch inside the gap does not write")
	require.NoError(t, store.TouchUserSeen(ctx, seen, now.Add(-time.Minute), 5*time.Minute))
	_, active, err = store.CountUsersSeen(ctx, now.Add(-15*time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, active)

	// An unknown user is ignored, not an error.
	require.NoError(t, store.TouchUserSeen(ctx, uuid.NewString(), now, 5*time.Minute))
	_ = idle
}
