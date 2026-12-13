package httpapi

// S-399: every series in scope, zero-filled.
//
// The usage endpoints (GET /dashboard/usage, GET /costs/summary) used to
// build their series only from metering rows, so a squad, agent, model or
// provider with no usage in the window had no series at all: the dashboard
// showed 5 of 12 agents. The scope below lists everything the caller can
// see, and the builders seed one (all-zero) series per entry before folding
// the metering rows in.
//
// Scope rules mirror dashboardSquads: platform admins see every squad,
// everyone else sees owned + granted squads. Agents are those squads'
// agents. Models are, for admins, every active registry model; for everyone
// else, the models (primary and fallback) bound to the agents in scope.
// Providers are the providers of those models.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type usageScope struct {
	squads    []*domain.Squad
	agents    []*domain.Agent
	models    []*domain.AIModel
	providers map[string]string // provider id -> name
}

// loadUsageScope lists the agents, models and providers behind the given
// (already scoped) squads.
func (s *Server) loadUsageScope(ctx context.Context, squads []*domain.Squad, isAdmin bool) (usageScope, error) {
	scope := usageScope{squads: squads, providers: map[string]string{}}
	for _, sq := range squads {
		agents, err := s.store.ListAgents(ctx, sq.ID)
		if err != nil {
			return scope, err
		}
		scope.agents = append(scope.agents, agents...)
	}

	models, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		return scope, err
	}
	scope.models = scopeModels(models, scope.agents, isAdmin)
	if len(scope.models) == 0 {
		return scope, nil
	}
	providers, err := s.store.ListAIProviders(ctx)
	if err != nil {
		return scope, err
	}
	names := make(map[string]string, len(providers))
	for _, p := range providers {
		names[p.ID] = p.Name
	}
	for _, m := range scope.models {
		if name, ok := names[m.ProviderID]; ok {
			scope.providers[m.ProviderID] = name
		}
	}
	return scope, nil
}

// scopeModels: the models bound to the agents in scope (primary or
// fallback), plus every active model for an admin.
func scopeModels(models []*domain.AIModel, agents []*domain.Agent, isAdmin bool) []*domain.AIModel {
	bound := map[string]bool{}
	for _, a := range agents {
		bound[a.AIModelID] = true
		bound[a.FallbackAIModelID] = true
	}
	var out []*domain.AIModel
	for _, m := range models {
		if (isAdmin && m.Status == domain.ResourceActive) || bound[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

// seedSquadSeries creates an empty series for every squad in scope.
func seedSquadSeries(acc map[string]*usageSeriesAcc, scope usageScope) {
	for _, sq := range scope.squads {
		getOrCreateSeriesAcc(acc, sq.ID, UsageSeries{ID: sq.ID, Name: sq.Name})
	}
}

// seedAgentSeries creates an empty series for every agent in scope,
// labelled with its squad.
func seedAgentSeries(acc map[string]*usageSeriesAcc, scope usageScope) {
	squadNames := make(map[string]string, len(scope.squads))
	for _, sq := range scope.squads {
		squadNames[sq.ID] = sq.Name
	}
	for _, a := range scope.agents {
		getOrCreateSeriesAcc(acc, a.ID, UsageSeries{
			ID: a.ID, Name: a.Name, SquadID: a.SquadID, SquadName: squadNames[a.SquadID],
		})
	}
}

// seedModelSeries creates an empty series per model in scope. Model series
// are keyed by model_name, the same key the metering rows carry.
func seedModelSeries(acc map[string]*usageSeriesAcc, scope usageScope) {
	for _, m := range scope.models {
		if m.ModelName == "" {
			continue
		}
		getOrCreateSeriesAcc(acc, m.ModelName, UsageSeries{ID: m.ModelName, Name: m.ModelName})
	}
}

// seedProviderSeries creates an empty series per provider in scope.
func seedProviderSeries(acc map[string]*usageSeriesAcc, scope usageScope) {
	for id, name := range scope.providers {
		getOrCreateSeriesAcc(acc, id, UsageSeries{ID: id, Name: name})
	}
}

// ---------------------------------------------------------------------------
// S-399: dashboard Cost card date range.
// ---------------------------------------------------------------------------

// maxCostRangeDays bounds ?from=&to= so a single request never scans more
// than about a year of metering.
const maxCostRangeDays = 366

// UsageRangeCost is the cost over the dashboard Cost card's date range,
// scoped like the series (whole platform for admins).
type UsageRangeCost struct {
	From string  `json:"from"`
	To   string  `json:"to"`
	Cost float64 `json:"cost"`
}

// costRangeParams parses ?from=&to= (YYYY-MM-DD, inclusive). Both absent
// means the current calendar month. ok=false means the error was written.
func costRangeParams(w http.ResponseWriter, r *http.Request, now time.Time) (from, to time.Time, ok bool) {
	rawFrom := strings.TrimSpace(r.URL.Query().Get("from"))
	rawTo := strings.TrimSpace(r.URL.Query().Get("to"))
	if rawFrom == "" && rawTo == "" {
		from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		return from, from.AddDate(0, 1, -1), true
	}
	var errFrom, errTo error
	from, errFrom = time.Parse(usageDayLayout, rawFrom)
	to, errTo = time.Parse(usageDayLayout, rawTo)
	switch {
	case errFrom != nil || errTo != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "from and to must both be dates (YYYY-MM-DD)")
		return from, to, false
	case to.Before(from):
		writeError(w, http.StatusBadRequest, "bad_request", "to must not be before from")
		return from, to, false
	case to.Sub(from) > maxCostRangeDays*24*time.Hour:
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("the range may cover at most %d days", maxCostRangeDays))
		return from, to, false
	}
	return from, to, true
}

// sumRangeCost adds up the cost of daily rows whose day falls in
// [from, to] (inclusive, YYYY-MM-DD strings compare chronologically).
func sumRangeCost(rows []domain.MeteringDailyRow, from, to string) float64 {
	total := 0.0
	for _, row := range rows {
		if row.Day >= from && row.Day <= to {
			total += row.Cost
		}
	}
	return total
}
