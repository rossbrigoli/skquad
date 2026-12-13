package httpapi

// S-399: the usage endpoints list every squad, agent, model and provider in
// scope, zero-filled, and the dashboard carries the Cost card's date range.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

func seriesByID(series []UsageSeries, id string) (UsageSeries, bool) {
	for _, s := range series {
		if s.ID == id {
			return s, true
		}
	}
	return UsageSeries{}, false
}

func requireZeroSeries(t *testing.T, s UsageSeries, days int) {
	t.Helper()
	require.Len(t, s.Points, days)
	for _, p := range s.Points {
		require.Zero(t, p.Tokens)
		require.Zero(t, p.Cost)
	}
}

func TestDashboardUsageListsIdleSquadsAndAgents(t *testing.T) {
	t.Parallel()
	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)

	busySquad, busyAgent := dashboardFixture(t, handler, "", "Busy", []string{"todo"}, 0, 0)
	idleSquad, idleAgent := dashboardFixture(t, handler, "", "Idle", []string{"todo"}, 0, 0)
	var quietAgent domain.Agent
	doJSONAuth(t, handler, "", http.MethodPost, pathSquadsPrefix+busySquad.ID+pathAgents,
		map[string]any{"name": "Quiet"}, http.StatusCreated, &quietAgent)
	meterNow(t, store, busySquad, busyAgent, "", "gpt-x", time.Hour, 100, 20, 0.5)

	var payload DashboardUsagePayload
	doJSON(t, handler, http.MethodGet, pathDashboardUsage, nil, http.StatusOK, &payload)

	require.Len(t, payload.BySquad, 2)
	require.Len(t, payload.ByAgent, 3)
	idle, ok := seriesByID(payload.BySquad, idleSquad.ID)
	require.True(t, ok, "a squad with no usage still has a series")
	require.Equal(t, "Idle", idle.Name)
	requireZeroSeries(t, idle, defaultUsageDays)

	for _, id := range []string{idleAgent.ID, quietAgent.ID} {
		s, ok := seriesByID(payload.ByAgent, id)
		require.True(t, ok, "an agent with no usage still has a series")
		requireZeroSeries(t, s, defaultUsageDays)
	}
	quiet, _ := seriesByID(payload.ByAgent, quietAgent.ID)
	require.Equal(t, busySquad.ID, quiet.SquadID)
	require.Equal(t, "Busy", quiet.SquadName)

	busy, _ := seriesByID(payload.ByAgent, busyAgent.ID)
	require.Equal(t, 120, busy.Points[len(busy.Points)-1].Tokens)
}

func TestDashboardUsageCostRange(t *testing.T) {
	t.Parallel()
	store := storage.NewMemoryStore()
	handler := New(testConfig(), store)
	squad, agent := dashboardFixture(t, handler, "", "Ranged", []string{"todo"}, 0, 0)
	meterNow(t, store, squad, agent, "", "gpt-x", time.Hour, 10, 1, 0.5)
	meterNow(t, store, squad, agent, "", "gpt-x", 40*24*time.Hour, 10, 1, 100)

	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	// Default: the current calendar month, first to last day.
	var payload DashboardUsagePayload
	doJSON(t, handler, http.MethodGet, pathDashboardUsage, nil, http.StatusOK, &payload)
	require.Equal(t, monthStart.Format(usageDayLayout), payload.Range.From)
	require.Equal(t, monthStart.AddDate(0, 1, -1).Format(usageDayLayout), payload.Range.To)
	require.InDelta(t, 0.5, payload.Range.Cost, 1e-9)

	// A range reaching back past the series window still counts older rows,
	// while the 30-day series stay unchanged.
	from := now.AddDate(0, 0, -45).Format(usageDayLayout)
	to := now.Format(usageDayLayout)
	var ranged DashboardUsagePayload
	doJSON(t, handler, http.MethodGet, pathDashboardUsage+"?from="+from+"&to="+to, nil, http.StatusOK, &ranged)
	require.Equal(t, from, ranged.Range.From)
	require.InDelta(t, 100.5, ranged.Range.Cost, 1e-9)
	require.Len(t, ranged.ByAgent[0].Points, defaultUsageDays)
	require.InDelta(t, 0.5, seriesCost(ranged.ByAgent, agent.ID), 1e-9)

	var bad map[string]map[string]string
	doJSON(t, handler, http.MethodGet, pathDashboardUsage+"?from="+from, nil, http.StatusBadRequest, &bad)
	doJSON(t, handler, http.MethodGet, pathDashboardUsage+"?from="+to+"&to="+from, nil, http.StatusBadRequest, &bad)
	doJSON(t, handler, http.MethodGet, pathDashboardUsage+"?from=2025-01-01&to=2026-06-01", nil, http.StatusBadRequest, &bad)
}

func TestCostSummaryListsIdleModelsAndProviders(t *testing.T) {
	handler, store := newCostFixture(t)
	ctx := context.Background()

	aliceSquad, aliceAgent := createSquadWithAgent(t, handler, authAlice, "Alice Squad", "AA")
	provUsed := seedBudgetProvider(t, store, "prov-used")
	provIdle := seedBudgetProvider(t, store, "prov-idle")
	idleModel, err := store.CreateAIModel(ctx, &domain.AIModel{
		ProviderID: provIdle, ModelName: "model-idle", Status: domain.ResourceActive,
	})
	require.NoError(t, err)
	retired, err := store.CreateAIModel(ctx, &domain.AIModel{
		ProviderID: provIdle, ModelName: "model-retired", Status: domain.ResourceDeprecated,
	})
	require.NoError(t, err)
	recordCost(t, store, aliceSquad.ID, aliceAgent.ID, provUsed, "model-used", 3, time.Now().UTC())

	// Admin: every active registry model and its provider appear, idle or not.
	var admin CostSummaryPayload
	doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/costs/summary", nil, http.StatusOK, &admin)
	require.ElementsMatch(t, []string{"model-idle", "model-used"}, seriesNames(admin.ByModel))
	require.ElementsMatch(t, []string{"prov-idle", "prov-used"}, seriesNames(admin.ByProvider))
	idle, ok := seriesByID(admin.ByModel, idleModel.ModelName)
	require.True(t, ok)
	requireZeroSeries(t, idle, len(admin.Days))
	require.NotContains(t, seriesNames(admin.ByModel), retired.ModelName)

	// Alice: only models bound to her agents; none bound, so only the used one.
	var alice CostSummaryPayload
	doJSONAuth(t, handler, authAlice, http.MethodGet, "/api/v1/costs/summary", nil, http.StatusOK, &alice)
	require.Equal(t, []string{"model-used"}, seriesNames(alice.ByModel))
	require.Equal(t, []string{"AA"}, seriesNames(alice.ByAgent))
}
