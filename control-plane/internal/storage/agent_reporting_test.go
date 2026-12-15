package storage

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func TestPostgresAgentReporting(t *testing.T) {
	store := postgresTestStore(t)
	fx := newPGFixture(t, store)
	other := newPGFixture(t, store)
	ctx := t.Context()

	report, err := store.CreateAgent(ctx, &domain.Agent{
		SquadID: fx.squad.ID, Name: "engineer", ReportsToAgentID: fx.agent.ID,
	})
	require.NoError(t, err)
	require.Equal(t, fx.agent.ID, report.ReportsToAgentID)
	found, err := store.GetAgentByNameForOwner(ctx, fx.user.ID, report.Name)
	require.NoError(t, err)
	require.Equal(t, fx.agent.ID, found.ReportsToAgentID)

	fx.agent.ReportsToAgentID = report.ID
	_, err = store.UpdateAgent(ctx, fx.agent)
	require.ErrorIs(t, err, ErrAgentReportingCycle)
	report.ReportsToAgentID = other.agent.ID
	_, err = store.UpdateAgent(ctx, report)
	require.ErrorIs(t, err, ErrInvalidAgentManager)
	require.NoError(t, store.DeleteAgent(ctx, fx.agent.ID))
	detached, err := store.GetAgent(ctx, report.ID)
	require.NoError(t, err)
	require.Empty(t, detached.ReportsToAgentID)
}

func TestAgentReportingConcurrentLinks(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		store := NewMemoryStore()
		squad := mustCreateMemoryTestSquad(t, t.Context(), store)
		testConcurrentReportingLinks(t, store, mustCreateMemoryTestAgent(t, t.Context(), store, squad.ID))
	})
	t.Run("postgres", func(t *testing.T) {
		store := postgresTestStore(t)
		testConcurrentReportingLinks(t, store, newPGFixture(t, store).agent)
	})
}

func testConcurrentReportingLinks(t *testing.T, store AgentStore, a *domain.Agent) {
	t.Helper()
	ctx := t.Context()
	b, err := store.CreateAgent(ctx, &domain.Agent{SquadID: a.SquadID, Name: "second"})
	require.NoError(t, err)
	a.ReportsToAgentID, b.ReportsToAgentID = b.ID, a.ID
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, agent := range []*domain.Agent{a, b} {
		go func() {
			<-start
			_, err := store.UpdateAgent(ctx, agent)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, ErrAgentReportingCycle)
}
