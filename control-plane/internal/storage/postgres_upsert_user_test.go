package storage

// S-427: UpsertUser runs on every authenticated request. With an unchanged
// profile it must not write: the row version (xmin) stays the same. Gated
// on SKQUAD_TEST_DATABASE_URL like the rest of the Postgres suite.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func userRowVersion(t *testing.T, store *PostgresStore, id string) string {
	t.Helper()
	var xmin string
	require.NoError(t, store.pool.QueryRow(context.Background(),
		`SELECT xmin::text FROM users WHERE id = $1`, id).Scan(&xmin))
	return xmin
}

func TestPostgresUpsertUserWritesOnlyOnProfileChange(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	profile := func(email, name string) *domain.User {
		return &domain.User{
			OIDCIssuer: "https://issuer.skquad.test", OIDCSubject: "s427-upsert",
			Email: email, EmailVerified: true, Name: name, Role: domain.RoleUser,
		}
	}

	created, err := store.UpsertUser(ctx, profile("s427@example.test", "Ada"))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, created.ID)
	})
	version := userRowVersion(t, store, created.ID)

	// Same profile (email case aside): the stored row comes back, unwritten.
	again, err := store.UpsertUser(ctx, profile("S427@Example.test", "Ada"))
	require.NoError(t, err)
	require.Equal(t, created.ID, again.ID)
	require.Equal(t, "s427@example.test", again.Email)
	require.Equal(t, version, userRowVersion(t, store, created.ID), "unchanged profile must not write")

	// The role stays app-managed: a promotion survives the next request.
	require.NoError(t, store.SetUserRole(ctx, created.ID, domain.RolePlatformAdmin))
	version = userRowVersion(t, store, created.ID)
	promoted, err := store.UpsertUser(ctx, profile("s427@example.test", "Ada"))
	require.NoError(t, err)
	require.Equal(t, domain.RolePlatformAdmin, promoted.Role)
	require.Equal(t, version, userRowVersion(t, store, created.ID))

	// A changed name is written, and the role is kept.
	renamed, err := store.UpsertUser(ctx, profile("s427@example.test", "Ada L."))
	require.NoError(t, err)
	require.Equal(t, created.ID, renamed.ID)
	require.Equal(t, "Ada L.", renamed.Name)
	require.Equal(t, domain.RolePlatformAdmin, renamed.Role)
	require.NotEqual(t, version, userRowVersion(t, store, created.ID))
}
