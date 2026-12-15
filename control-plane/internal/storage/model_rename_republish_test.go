package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-458: the Agent CR carries the bound model's name, so renaming a model
// queues an upsert for every agent bound to it (either slot) in the same
// transaction; other updates and unbound agents queue nothing.
func TestModelRenameRepublishesBoundAgents(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		store := NewMemoryStore()
		ctx := context.Background()
		user, err := store.UpsertUser(ctx, &domain.User{Email: "s458@example.test", Name: "S458"})
		require.NoError(t, err)
		squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "s458", OwnerID: user.ID})
		require.NoError(t, err)
		bound, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "bound", Status: domain.AgentIdle})
		require.NoError(t, err)
		unbound, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "unbound", Status: domain.AgentIdle})
		require.NoError(t, err)
		runModelRenameRepublish(t, store, user.ID, bound, unbound)
	})
	t.Run("postgres", func(t *testing.T) {
		store := postgresTestStore(t)
		f := newPGFixture(t, store)
		unbound, err := store.CreateAgent(context.Background(), &domain.Agent{SquadID: f.squad.ID, Name: "unbound-" + f.agent.Name, Status: domain.AgentIdle})
		require.NoError(t, err)
		providerID, modelID := runModelRenameRepublish(t, store, f.user.ID, f.agent, unbound)
		ctx := context.Background()
		_, _ = store.pool.Exec(ctx, `UPDATE agents SET ai_model_id = NULL WHERE ai_model_id = $1`, modelID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM ai_models WHERE id = $1`, modelID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM providers WHERE id = $1`, providerID)
	})
}

func runModelRenameRepublish(t *testing.T, store Store, userID string, bound, unbound *domain.Agent) (providerID, modelID string) {
	t.Helper()
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	provider, err := store.CreateAIProvider(ctx, &domain.AIProvider{
		Name: "s458-prov-" + tag, Kind: "openai", BaseURL: "https://models.example.test",
		Status: domain.ResourceActive, RegisteredBy: userID,
	})
	require.NoError(t, err)
	model, err := store.CreateAIModel(ctx, &domain.AIModel{
		ProviderID: provider.ID, DisplayName: "S458", ModelName: "s458/before-" + tag,
		Status: domain.ResourceActive, RegisteredBy: userID,
	})
	require.NoError(t, err)
	bound.AIModelID = model.ID
	_, err = store.UpdateAgent(ctx, bound)
	require.NoError(t, err)

	// pending returns the ids of the agent's pending upserts. Postgres
	// coalesces them (a new event supersedes the pending one), so a
	// re-publish shows up as an id that was not there before.
	pending := func(agentID string) map[string]bool {
		events, err := store.ListKubernetesOutbox(ctx, domain.KubernetesOutboxPending, 10000)
		require.NoError(t, err)
		ids := map[string]bool{}
		for _, e := range events {
			if e.Operation == domain.KubernetesOpUpsertAgent && e.AggregateID == agentID {
				ids[e.ID] = true
			}
		}
		return ids
	}
	isNew := func(before, after map[string]bool) bool {
		for id := range after {
			if !before[id] {
				return true
			}
		}
		return false
	}

	before, unboundBefore := pending(bound.ID), pending(unbound.ID)
	model.DisplayName = "S458 relabelled"
	model, err = store.UpdateAIModel(ctx, model)
	require.NoError(t, err)
	require.False(t, isNew(before, pending(bound.ID)), "an update that keeps the name queues nothing")

	model.ModelName = "s458/after-" + tag
	_, err = store.UpdateAIModel(ctx, model)
	require.NoError(t, err)
	require.True(t, isNew(before, pending(bound.ID)), "a rename re-publishes the bound agent")
	require.False(t, isNew(unboundBefore, pending(unbound.ID)), "an unbound agent is left alone")
	return provider.ID, model.ID
}
