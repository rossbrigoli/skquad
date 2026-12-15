package storage

// S-457 (ADR-0028 D3): the system-exec resource and exec confirmations,
// MemoryStore and Postgres alike.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type execConfirmStoreUnderTest interface {
	RegistryStore
	ConfirmationStore
}

func requireSystemExecResource(t *testing.T, store execConfirmStoreUnderTest) {
	t.Helper()
	res, err := store.GetResourceByID(context.Background(), SystemExecResourceID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Type != domain.ResExec || res.Name != SystemExecResourceName || res.Status != domain.ResourceActive ||
		res.RiskTier != "high" || res.EgressClass != "internal" || res.RegisteredBy != SystemWebUserID || res.OwnerUserID != "" {
		t.Fatalf("system-exec = %+v", res)
	}
}

func exerciseExecConfirmations(t *testing.T, store execConfirmStoreUnderTest, agentID, ownerID string) {
	t.Helper()
	ctx := context.Background()
	requireSystemExecResource(t, store)

	argv := []string{"git", "push", "origin", "main"}
	hash := domain.ExecArgsHash(argv)
	created, err := store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: SystemExecResourceID, AgentID: agentID, Tool: domain.ExecConfirmTool(argv),
		ArgsHash: hash, RequestedBy: ownerID, Display: "Run: git push origin main", ExecArgv: argv,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.GetPendingConfirmation(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ExecArgv, argv) || got.Tool != "exec#git" {
		t.Fatalf("round trip = %+v", got)
	}

	// CreateOrReuse keeps the argv on a new row and reuses the pending one.
	now := time.Now().UTC()
	other := []string{"rm", "-rf", "build"}
	row, outcome, err := store.CreateOrReusePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: SystemExecResourceID, AgentID: agentID, Tool: domain.ExecConfirmTool(other),
		ArgsHash: domain.ExecArgsHash(other), RequestedBy: ownerID, ExecArgv: other,
	}, now.Add(-time.Hour), now.Add(-time.Minute))
	if err != nil || outcome != ConfirmationCreated || !slices.Equal(row.ExecArgv, other) {
		t.Fatalf("create-or-reuse: %+v %v %v", row, outcome, err)
	}
	again, outcome, err := store.CreateOrReusePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: SystemExecResourceID, AgentID: agentID, Tool: domain.ExecConfirmTool(other),
		ArgsHash: domain.ExecArgsHash(other), RequestedBy: ownerID, ExecArgv: other,
	}, now.Add(-time.Hour), now.Add(-time.Minute))
	if err != nil || outcome == ConfirmationCreated || again.ID != row.ID {
		t.Fatalf("reuse: %+v %v %v", again, outcome, err)
	}

	// Filters by agent and argv hash.
	list, err := store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: agentID, ResourceID: SystemExecResourceID})
	if err != nil || len(list) != 2 {
		t.Fatalf("by agent: %d %v", len(list), err)
	}
	list, err = store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: agentID, ArgsHash: hash})
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("by hash: %+v %v", list, err)
	}
	list, err = store.ListPendingConfirmations(ctx, ConfirmationFilter{AgentID: "00000000-0000-4000-8000-000000000000"})
	if err != nil || len(list) != 0 {
		t.Fatalf("other agent: %+v %v", list, err)
	}

	// Other confirmations carry no argv.
	plain, err := store.CreatePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID: SystemExecResourceID, AgentID: agentID, Tool: "x", ArgsHash: "h", RequestedBy: ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetPendingConfirmation(ctx, plain.ID); got.ExecArgv != nil {
		t.Fatalf("argv on a plain confirmation: %q", got.ExecArgv)
	}
}

func TestMemoryExecConfirmations(t *testing.T) {
	t.Parallel()
	store, agent := memoryAgentForGrants(t)
	if err := store.SeedSystemExec(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedSystemExec(context.Background()); err != nil {
		t.Fatal("seed must be idempotent:", err)
	}
	squad, err := store.GetSquad(context.Background(), agent.SquadID)
	if err != nil {
		t.Fatal(err)
	}
	exerciseExecConfirmations(t, store, agent.ID, squad.OwnerID)

	// The clone is deep: changing a returned argv never changes the store.
	list, _ := store.ListPendingConfirmations(context.Background(), ConfirmationFilter{AgentID: agent.ID})
	for _, c := range list {
		if c.ExecArgv != nil {
			c.ExecArgv[0] = "changed"
		}
	}
	for _, c := range store.pendingConfirms {
		if len(c.ExecArgv) > 0 && c.ExecArgv[0] == "changed" {
			t.Fatal("stored argv shares memory with a returned copy")
		}
	}
}

func TestPostgresExecConfirmations(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	// Runs before the fixture's own cleanup (LIFO): the rows reference the
	// fixture user.
	t.Cleanup(func() {
		_, _ = store.pool.Exec(context.Background(), `DELETE FROM pending_confirmations WHERE agent_id = $1`, fx.agent.ID)
	})
	exerciseExecConfirmations(t, store, fx.agent.ID, fx.user.ID)

	// Migration 0090: nothing can grant the exec type to an agent.
	_, err := store.pool.Exec(context.Background(), `
		INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
		VALUES ($1, 'exec', $2, $3, '{}')`, fx.agent.ID, SystemExecResourceID, fx.user.ID)
	if err == nil {
		t.Fatal("an agent_permissions row of type exec was accepted")
	}
}
