package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-447: the Postgres delete removes only the agent's own row and commits
// the pending audit with it; a miss is ErrNotFound with no audit.
func TestPostgresDeleteAgentMemoryDrainsPendingAudit(t *testing.T) {
	store := postgresTestStore(t)
	ctx := context.Background()
	f := newPGFixture(t, store)
	squad, agent := f.squad, f.agent
	other := newPGFixture(t, store).agent

	mine, err := store.CreateAgentMemory(ctx, &domain.AgentMemory{AgentID: agent.ID, SquadID: squad.ID, Content: "forget me"})
	require.NoError(t, err)
	theirs, err := store.CreateAgentMemory(ctx, &domain.AgentMemory{AgentID: other.ID, SquadID: other.SquadID, Content: "not yours"})
	require.NoError(t, err)

	got, err := store.GetAgentMemory(ctx, agent.ID, mine.ID)
	require.NoError(t, err)
	require.Equal(t, "forget me", got.Content)
	_, err = store.GetAgentMemory(ctx, agent.ID, theirs.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = store.GetAgentMemory(ctx, agent.ID, "not-a-uuid")
	require.ErrorIs(t, err, ErrNotFound)

	audit := func() context.Context {
		return WithPendingAudit(ctx, NewAuditEntry("user", f.user.ID, "memory.delete", "agent", agent.ID, squad.ID, []byte(`{"memory_id":"x"}`)))
	}
	countAudits := func() int {
		entries, err := store.ListAudit(ctx, squad.ID, 500)
		require.NoError(t, err)
		n := 0
		for _, e := range entries {
			if e.Action == "memory.delete" {
				n++
			}
		}
		return n
	}

	// Another agent's memory, an unknown id and a malformed id: no delete, no audit.
	require.ErrorIs(t, store.DeleteAgentMemory(audit(), agent.ID, theirs.ID), ErrNotFound)
	require.ErrorIs(t, store.DeleteAgentMemory(audit(), agent.ID, "00000000-0000-0000-0000-000000000000"), ErrNotFound)
	require.ErrorIs(t, store.DeleteAgentMemory(audit(), agent.ID, "bad"), ErrNotFound)
	require.Equal(t, 0, countAudits())

	require.NoError(t, store.DeleteAgentMemory(audit(), agent.ID, mine.ID))
	require.Equal(t, 1, countAudits())
	_, err = store.GetAgentMemory(ctx, agent.ID, mine.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = store.GetAgentMemory(ctx, other.ID, theirs.ID)
	require.NoError(t, err)
}
