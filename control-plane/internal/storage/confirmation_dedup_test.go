package storage

// ADR-0025 D4.2/D4.3: CreateOrReusePendingConfirmation (dedup of
// /confirmation/check) and the display column (migration 0079), on the
// memory store and, with SKQUAD_TEST_DATABASE_URL, on Postgres.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const dedupArgsHash = "abababababababababababababababababababababababababababababababab"

type dedupStore interface {
	ConfirmationStore
	CreateResource(ctx context.Context, r *domain.RegistryResource) (*domain.RegistryResource, error)
}

// runDedupContract checks the dedup contract on one store. ownerID must
// be a user id, agentID an agent id the store accepts.
func runDedupContract(t *testing.T, store dedupStore, ownerID, agentID string) {
	t.Helper()
	ctx := context.Background()
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: fmt.Sprintf("dedup-git-%d", time.Now().UnixNano()), Status: domain.ResourceActive,
		RegisteredBy: ownerID, OwnerUserID: ownerID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	tool := "git_push#acme/api#refs/heads/main"
	req := func(hash, display string) *domain.PendingConfirmation {
		return &domain.PendingConfirmation{
			ResourceID: res.ID, AgentID: agentID, Tool: tool, ArgsHash: hash,
			State: domain.ConfirmationPending, RequestedBy: ownerID, Display: display,
		}
	}
	past := time.Now().Add(-time.Hour)

	first, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, "acme/api via \"x\":\nupdate refs/heads/main a..b"), past, past)
	require.NoError(t, err)
	require.Equal(t, ConfirmationCreated, outcome)
	require.Equal(t, domain.ConfirmationPending, first.State)
	require.Equal(t, "acme/api via \"x\":\nupdate refs/heads/main a..b", first.Display)

	// Same call: the same row, nothing new written.
	again, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, "other text"), past, past)
	require.NoError(t, err)
	require.Equal(t, ConfirmationReused, outcome)
	require.Equal(t, first.ID, again.ID)
	require.Equal(t, first.Display, again.Display)

	// Another args hash is another call.
	other, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(strings.Repeat("c", 64), ""), past, past)
	require.NoError(t, err)
	require.Equal(t, ConfirmationCreated, outcome)
	require.NotEqual(t, first.ID, other.ID)
	require.Empty(t, other.Display)
	got, err := store.GetPendingConfirmation(ctx, other.ID)
	require.NoError(t, err)
	require.Empty(t, got.Display)

	// A decided row is not reused.
	_, err = store.UpdateConfirmationState(ctx, other.ID, domain.ConfirmationPending, ConfirmationUpdate{State: domain.ConfirmationDenied, DeniedReason: "no"})
	require.NoError(t, err)
	afterDeny, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(strings.Repeat("c", 64), ""), past, past)
	require.NoError(t, err)
	require.Equal(t, ConfirmationCreated, outcome)
	require.NotEqual(t, other.ID, afterDeny.ID)

	// A pending row older than freshSince is expired and replaced.
	fresh, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, "new"), time.Now().Add(time.Hour), past)
	require.NoError(t, err)
	require.Equal(t, ConfirmationCreated, outcome)
	require.NotEqual(t, first.ID, fresh.ID)
	require.Equal(t, "new", fresh.Display)
	old, err := store.GetPendingConfirmation(ctx, first.ID)
	require.NoError(t, err)
	require.Equal(t, domain.ConfirmationExpired, old.State)

	// The list API reads display too.
	list, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{ResourceID: res.ID, State: string(domain.ConfirmationPending)})
	require.NoError(t, err)
	var displays []string
	for _, c := range list {
		displays = append(displays, c.Display)
	}
	require.Contains(t, displays, "new")

	// Re-send claim: a reused row with no inbox message, untouched since
	// before renotifyBefore, is claimed once; the claim bumps updated_at,
	// so the next check with the same cut-off only reuses it.
	future := time.Now().Add(time.Hour)
	claimed, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, ""), past, future)
	require.NoError(t, err)
	require.Equal(t, ConfirmationReclaimed, outcome)
	require.Equal(t, fresh.ID, claimed.ID)
	require.False(t, claimed.UpdatedAt.Before(fresh.UpdatedAt))
	_, outcome, err = store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, ""), past, claimed.UpdatedAt)
	require.NoError(t, err)
	require.Equal(t, ConfirmationReused, outcome)
	// Once the inbox message is recorded, the row is never claimed again.
	inboxID := "inbox-1"
	_, err = store.UpdateConfirmationState(ctx, fresh.ID, domain.ConfirmationPending, ConfirmationUpdate{State: domain.ConfirmationPending, InboxMessageID: &inboxID})
	require.NoError(t, err)
	_, outcome, err = store.CreateOrReusePendingConfirmation(ctx, req(dedupArgsHash, ""), past, future)
	require.NoError(t, err)
	require.Equal(t, ConfirmationReused, outcome)
}

func TestMemoryCreateOrReusePendingConfirmation(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	owner, err := store.UpsertUser(ctx, &domain.User{Email: "dedup-owner@example.com", Name: "Owner"})
	require.NoError(t, err)
	runDedupContract(t, store, owner.ID, "11111111-2222-3333-4444-555555555555")
}

func TestPostgresCreateOrReusePendingConfirmation(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	runDedupContract(t, store, f.user.ID, f.agent.ID)
}

// Two concurrent checks for one call share one row (advisory lock).
func TestPostgresCreateOrReusePendingConfirmationConcurrent(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: fmt.Sprintf("dedup-race-%d", time.Now().UnixNano()), Status: domain.ResourceActive,
		RegisteredBy: f.user.ID, OwnerUserID: f.user.ID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	const n = 8
	ids := make([]string, n)
	createdCount, senders := 0, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			row, outcome, err := store.CreateOrReusePendingConfirmation(ctx, &domain.PendingConfirmation{
				ResourceID: res.ID, AgentID: f.agent.ID, Tool: "git_push#a/b#refs/heads/main", ArgsHash: dedupArgsHash,
				RequestedBy: f.user.ID,
			}, time.Now().Add(-time.Hour), time.Now().Add(-time.Minute))
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			ids[i] = row.ID
			if outcome == ConfirmationCreated {
				createdCount++
			}
			if outcome != ConfirmationReused {
				senders++
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, 1, createdCount)
	require.Equal(t, 1, senders, "one inbox message for concurrent checks of one call")
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
}

// Concurrent checks of a row whose inbox message never went out: exactly
// one of them claims the re-send.
func TestPostgresCreateOrReusePendingConfirmationReclaimConcurrent(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: fmt.Sprintf("dedup-reclaim-%d", time.Now().UnixNano()), Status: domain.ResourceActive,
		RegisteredBy: f.user.ID, OwnerUserID: f.user.ID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	req := &domain.PendingConfirmation{
		ResourceID: res.ID, AgentID: f.agent.ID, Tool: "git_push#a/b#refs/heads/main", ArgsHash: dedupArgsHash, RequestedBy: f.user.ID,
	}
	row, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req, time.Now().Add(-time.Hour), time.Now().Add(-time.Minute))
	require.NoError(t, err)
	require.Equal(t, ConfirmationCreated, outcome)
	// The first send failed long ago: no inbox id, updated_at old.
	_, err = store.pool.Exec(ctx, `UPDATE pending_confirmations SET updated_at = now() - interval '10 minutes' WHERE id = $1`, row.ID)
	require.NoError(t, err)

	const n = 12
	var mu sync.Mutex
	var wg sync.WaitGroup
	claims := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, outcome, err := store.CreateOrReusePendingConfirmation(ctx, req, time.Now().Add(-time.Hour), time.Now().Add(-time.Minute))
			require.NoError(t, err)
			require.Equal(t, row.ID, got.ID)
			mu.Lock()
			defer mu.Unlock()
			if outcome == ConfirmationReclaimed {
				claims++
			}
		}()
	}
	wg.Wait()
	require.Equal(t, 1, claims)
}

// Migration 0079: the column is nullable text with a 2 KiB byte cap.
func TestPostgresConfirmationDisplayColumn(t *testing.T) {
	store := postgresTestStore(t)
	f := newPGFixture(t, store)
	ctx := context.Background()

	var applied bool
	require.NoError(t, store.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = '0079_confirmation_display.sql')`).Scan(&applied))
	require.True(t, applied)

	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResGit, Name: fmt.Sprintf("display-col-%d", time.Now().UnixNano()), Status: domain.ResourceActive,
		RegisteredBy: f.user.ID, OwnerUserID: f.user.ID, Manifest: []byte(`{}`),
	})
	require.NoError(t, err)
	insert := func(display any) error {
		_, err := store.pool.Exec(ctx, `
			INSERT INTO pending_confirmations (resource_id, agent_id, tool, args_hash, requested_by, display)
			VALUES ($1, $2, 't', 'h', $3, $4)`, res.ID, f.agent.ID, f.user.ID, display)
		return err
	}
	require.NoError(t, insert(nil))
	require.NoError(t, insert(strings.Repeat("x", 2048)))
	// 2048 bytes in 683 runes: the cap is bytes, not characters.
	require.Error(t, insert(strings.Repeat("é", 1025)))
	require.Error(t, insert(strings.Repeat("x", 2049)))

	// A row without display reads back as "".
	c, err := store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: res.ID, AgentID: f.agent.ID, Tool: "t", ArgsHash: "h2", RequestedBy: f.user.ID,
	})
	require.NoError(t, err)
	require.Empty(t, c.Display)
}
