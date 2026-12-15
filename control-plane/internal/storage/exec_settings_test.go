package storage

// S-457 (ADR-0028): per-agent exec settings — MemoryStore and Postgres
// share one contract.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type execSettingsStoreUnderTest interface {
	ExecSettingsStore
	BuiltinGrantStore
	AuditStore
}

func exerciseExecSettings(t *testing.T, store execSettingsStoreUnderTest, agentID, userID string) {
	t.Helper()
	ctx := context.Background()

	got, err := store.GetAgentExecSettings(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tier != domain.ExecTierLow || len(got.AllowedCommands) != 0 || got.AllowedCommands == nil {
		t.Fatalf("default = %+v, want tier low and an empty (non-nil) list", got)
	}
	if _, err := store.GetAgentExecSettings(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent: err = %v, want ErrNotFound", err)
	}

	etag := domain.ExecSettingsETag(got)
	next := domain.ExecSettings{Tier: domain.ExecTierHigh, AllowedCommands: []string{"git status", "go test *"}}
	if err := store.SetAgentExecSettings(ctx, agentID, next, "stale", userID); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("stale etag: err = %v, want ErrPreconditionFailed", err)
	}
	meta, _ := json.Marshal(map[string]any{"tier": next.Tier})
	auditCtx := WithPendingAudit(ctx, &domain.AuditEntry{
		ActorType: "user", ActorID: userID, Action: "agent_exec_settings.set",
		ResourceType: "agent", ResourceID: agentID, Metadata: meta,
	})
	if err := store.SetAgentExecSettings(auditCtx, agentID, next, etag, userID); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetAgentExecSettings(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tier != domain.ExecTierHigh || !slices.Equal(got.AllowedCommands, next.AllowedCommands) {
		t.Fatalf("after set = %+v", got)
	}
	if err := store.SetAgentExecSettings(ctx, agentID, next, etag, userID); !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("reused etag: err = %v, want ErrPreconditionFailed", err)
	}

	// The audit entry was written with the change.
	entries, err := store.ListAudit(ctx, "", 500)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range entries {
		if e.Action == "agent_exec_settings.set" && e.ResourceID == agentID {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("audit entries = %d, want 1", found)
	}

	// Revoking every built-in grant keeps the settings.
	grants, err := store.ListAgentBuiltinGrants(ctx, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetAgentBuiltinGrants(ctx, agentID, []string{}, domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(grants)), userID); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetAgentExecSettings(ctx, agentID); got.Tier != domain.ExecTierHigh {
		t.Fatalf("after revoking grants tier = %q, want high", got.Tier)
	}
}

func TestMemoryExecSettings(t *testing.T) {
	t.Parallel()
	store, agent := memoryAgentForGrants(t)
	squad, err := store.GetSquad(context.Background(), agent.SquadID)
	if err != nil {
		t.Fatal(err)
	}
	exerciseExecSettings(t, store, agent.ID, squad.OwnerID)
	if err := store.DeleteAgent(context.Background(), agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.execSettings[agent.ID]; ok {
		t.Fatal("deleting the agent must drop its exec settings")
	}
}

func TestPostgresExecSettings(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	exerciseExecSettings(t, store, fx.agent.ID, fx.user.ID)
}
