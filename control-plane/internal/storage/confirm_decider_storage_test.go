package storage

// ADR-0028 D5 (S-457, migration 0091): who answered a confirmation and
// when, and the agent's newest confirmations for its chat. MemoryStore
// and Postgres alike.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func exerciseConfirmationDecider(t *testing.T, store execConfirmStoreUnderTest, agentID, ownerID, deciderID string) {
	t.Helper()
	ctx := context.Background()
	mk := func(tool string) *domain.PendingConfirmation {
		c, err := store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
			ResourceID: SystemExecResourceID, AgentID: agentID, Tool: tool, ArgsHash: "h-" + tool, RequestedBy: ownerID,
			InboxMessageID: agentID + "/" + tool,
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	once, denied, standing, legacy := mk("exec#a"), mk("exec#b"), mk("exec#c"), mk("exec#d")
	if once.DecidedBy != "" || once.DecidedAt != nil {
		t.Fatalf("undecided row has a decider: %+v", once)
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	got, err := store.UpdateConfirmationState(ctx, once.ID, domain.ConfirmationPending, ConfirmationUpdate{
		State: domain.ConfirmationApprovedOnce, ApprovedAt: &at, DecidedBy: deciderID, DecidedAt: &at,
	})
	if err != nil || got.DecidedBy != deciderID || got.DecidedAt == nil || !got.DecidedAt.Equal(at) {
		t.Fatalf("approve once: %+v %v", got, err)
	}
	got, err = store.UpdateConfirmationState(ctx, denied.ID, domain.ConfirmationPending, ConfirmationUpdate{
		State: domain.ConfirmationDenied, DeniedReason: "no", DecidedBy: deciderID, DecidedAt: &at,
	})
	if err != nil || got.DecidedBy != deciderID || got.DecidedAt == nil || got.ApprovedAt != nil {
		t.Fatalf("deny: %+v %v", got, err)
	}
	got, _, err = store.ApproveConfirmationStanding(ctx, standing.ID, at, &domain.StandingGrant{
		ResourceID: SystemExecResourceID, AgentID: agentID, Tool: "exec=c", ExpiresAt: at.Add(time.Hour), CreatedBy: deciderID,
	})
	if err != nil || got.DecidedBy != deciderID || got.DecidedAt == nil || !got.DecidedAt.Equal(at) {
		t.Fatalf("approve standing: %+v %v", got, err)
	}
	// A row approved before 0091 has approved_at only: it reads as the
	// decision time.
	got, err = store.UpdateConfirmationState(ctx, legacy.ID, domain.ConfirmationPending, ConfirmationUpdate{
		State: domain.ConfirmationApprovedOnce, ApprovedAt: &at,
	})
	if err != nil || got.DecidedBy != "" || got.DecidedAt == nil || !got.DecidedAt.Equal(at) {
		t.Fatalf("legacy approval: %+v %v", got, err)
	}
	// A later move (consume) keeps the decider.
	consumed := at.Add(time.Second)
	got, err = store.UpdateConfirmationState(ctx, once.ID, domain.ConfirmationApprovedOnce, ConfirmationUpdate{
		State: domain.ConfirmationApprovedOnce, ConsumedAt: &consumed,
	})
	if err != nil || got.DecidedBy != deciderID {
		t.Fatalf("consume dropped the decider: %+v %v", got, err)
	}

	// The chat's query: newest first, after an instant, limited.
	all, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: agentID})
	if err != nil || len(all) < 4 {
		t.Fatalf("all: %d %v", len(all), err)
	}
	newest, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: agentID, Limit: 2})
	if err != nil || len(newest) != 2 || newest[0].ID != all[0].ID || newest[1].ID != all[1].ID {
		t.Fatalf("limit: %+v %v", newest, err)
	}
	after := all[1].CreatedAt
	recent, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: agentID, CreatedAfter: &after})
	if err != nil || len(recent) != 1 || recent[0].ID != all[0].ID {
		t.Fatalf("created after: %+v %v", recent, err)
	}

	// The Inbox card's query: one message's confirmation, in any state.
	byMsg, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{InboxMessageID: once.InboxMessageID})
	if err != nil || len(byMsg) != 1 || byMsg[0].ID != once.ID || byMsg[0].DecidedBy != deciderID {
		t.Fatalf("inbox message: %+v %v", byMsg, err)
	}
}

func TestMemoryConfirmationDecider(t *testing.T) {
	t.Parallel()
	store, agent := memoryAgentForGrants(t)
	if err := store.SeedSystemExec(context.Background()); err != nil {
		t.Fatal(err)
	}
	squad, err := store.GetSquad(context.Background(), agent.SquadID)
	if err != nil {
		t.Fatal(err)
	}
	// Distinct created_at values for the ordering checks.
	exerciseConfirmationDecider(t, &spacedConfirmations{MemoryStore: store}, agent.ID, squad.OwnerID, squad.OwnerID)
}

// spacedConfirmations waits a moment after each create so rows made in a
// row never share a created_at.
type spacedConfirmations struct{ *MemoryStore }

func (s *spacedConfirmations) CreatePendingConfirmation(ctx context.Context, c *domain.PendingConfirmation) (*domain.PendingConfirmation, error) {
	defer time.Sleep(2 * time.Millisecond)
	return s.MemoryStore.CreatePendingConfirmation(ctx, c)
}

func TestPostgresConfirmationDecider(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	decider, err := store.UpsertUser(ctx, &domain.User{
		OIDCIssuer: "https://issuer.skquad.test", OIDCSubject: "decider-" + tag,
		Email: "decider-" + tag + "@example.test", Name: "Decider",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM standing_grants WHERE agent_id = $1`, fx.agent.ID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM pending_confirmations WHERE agent_id = $1`, fx.agent.ID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, decider.ID)
	})
	exerciseConfirmationDecider(t, store, fx.agent.ID, fx.user.ID, decider.ID)

	// Deleting the decider keeps the outcome and drops only the name.
	if _, err := store.pool.Exec(ctx, `DELETE FROM standing_grants WHERE created_by = $1`, decider.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, decider.ID); err != nil {
		t.Fatalf("delete decider: %v", err)
	}
	rows, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: fx.agent.ID, State: string(domain.ConfirmationDenied)})
	if err != nil || len(rows) != 1 || rows[0].DecidedBy != "" || rows[0].DecidedAt == nil {
		t.Fatalf("after deleting the decider: %+v %v", rows, err)
	}
}
