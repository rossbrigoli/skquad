package storage

import (
	"context"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-439: chat_max_tool_steps round-trips through create, update, get and
// the by-name lookup; NULL is "no override".
func TestPostgresAgentChatMaxToolSteps(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()

	if fx.agent.ChatMaxToolSteps != nil {
		t.Fatalf("new agent chat steps = %v, want nil", *fx.agent.ChatMaxToolSteps)
	}

	steps := 24
	agent := *fx.agent
	agent.ChatMaxToolSteps = &steps
	updated, err := store.UpdateAgent(ctx, &agent)
	if err != nil {
		t.Fatalf("update agent: %v", err)
	}
	if updated.ChatMaxToolSteps == nil || *updated.ChatMaxToolSteps != 24 {
		t.Fatalf("updated chat steps = %v, want 24", updated.ChatMaxToolSteps)
	}

	got, err := store.GetAgent(ctx, fx.agent.ID)
	if err != nil {
		t.Fatalf("get agent: %v", err)
	}
	if got.ChatMaxToolSteps == nil || *got.ChatMaxToolSteps != 24 {
		t.Fatalf("read chat steps = %v, want 24", got.ChatMaxToolSteps)
	}

	got.ChatMaxToolSteps = nil
	cleared, err := store.UpdateAgent(ctx, got)
	if err != nil {
		t.Fatalf("clear chat steps: %v", err)
	}
	if cleared.ChatMaxToolSteps != nil {
		t.Fatalf("cleared chat steps = %v, want nil", *cleared.ChatMaxToolSteps)
	}

	bad := 1
	cleared.ChatMaxToolSteps = &bad
	if _, err := store.UpdateAgent(ctx, cleared); err == nil {
		t.Fatal("chat steps below 2 must be rejected by the column check")
	}
}

// S-439: the by-name lookup used to select fewer columns than scanAgent
// reads, so finding an existing agent failed and a duplicate-name create
// answered 500 instead of 409.
func TestPostgresGetAgentByNameForOwnerScansExisting(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	ctx := context.Background()

	steps := 40
	created, err := store.CreateAgent(ctx, &domain.Agent{
		SquadID:          fx.squad.ID,
		Name:             "named-" + fx.agent.ID[:8],
		Status:           domain.AgentIdle,
		ChatMaxToolSteps: &steps,
	})
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	found, err := store.GetAgentByNameForOwner(ctx, fx.user.ID, created.Name)
	if err != nil {
		t.Fatalf("by-name lookup: %v", err)
	}
	if found.ID != created.ID || found.Flavor != created.Flavor || found.WorkspacePVCName != created.WorkspacePVCName {
		t.Fatalf("by-name lookup = %+v, want the created agent %+v", found, created)
	}
	if found.ChatMaxToolSteps == nil || *found.ChatMaxToolSteps != 40 {
		t.Fatalf("by-name chat steps = %v, want 40", found.ChatMaxToolSteps)
	}
}
