package httpapi

// Dashboard aggregation (S-116).
//
// GET /api/v1/dashboard returns everything the landing page needs in ONE
// request so the UI does not waterfall N+1 calls per squad/agent. Scoping:
//   - platform_admin → every squad ("all").
//   - everyone else  → owned squads + squads granted to them ("read" action,
//     the same grant semantics loadAccessibleSquad enforces). This closes the
//     S-121 gap for the dashboard: ListSquads filters by owner only, so we
//     enumerate all squads and keep the granted ones via UserMayAccessSquad.
//
// Provider health: the registry tracks lifecycle (active/deprecated), not
// health, and nothing in llm-gateway exposes a health cache. So each active
// provider gets the credential check Settings > AI Models runs (its model
// list with the stored key) with a short timeout, cached per provider for
// providerProbeTTL (S-427, S-429). A 401/403 is "auth_failed", not online.
// Deprecated providers are not checked.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// dashboardProbeTimeout bounds each provider liveness probe. It is a
// constant on purpose (S-373): it used to be a mutable package var that a
// t.Parallel() test overwrote and restored, which raced with probe
// goroutines of other parallel dashboard tests reading it. The probes
// themselves never outlive the request (probeProviders waits for all of
// them and each is bound to r.Context()), so nothing needs to shrink it.
const dashboardProbeTimeout = 2 * time.Second

// dashboardResourceTypes are the generic registry types surfaced in the
// resources overview. ai_provider is excluded — it has its own section.
var dashboardResourceTypes = []domain.ResourceType{
	domain.ResSkill,
	domain.ResTool,
	domain.ResAPI,
	domain.ResKnowledgeBase,
	domain.ResProjectWorkspace,
}

// DashboardCost mirrors the metering aggregate shape the UI already renders
// via MeteringSummary.
type DashboardCost struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Cost         float64 `json:"cost"`
	Currency     string  `json:"currency,omitempty"`
}

// DashboardAgentTask is the compact task reference shown on a squad's
// agent tiles (S-242): the task the agent is working on right now and/or
// the one it last touched. Ref is the human display reference the web UI
// renders elsewhere ("T-<task_number>"); omitted when the task predates
// numbering (task_number == 0).
type DashboardAgentTask struct {
	ID     string `json:"id"`
	Ref    string `json:"ref,omitempty"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type DashboardAgent struct {
	ID               string             `json:"id"`
	SquadID          string             `json:"squad_id"`
	Name             string             `json:"name"`
	Role             string             `json:"role,omitempty"`
	ReportsToAgentID string             `json:"reports_to_agent_id,omitempty"`
	Status           domain.AgentStatus `json:"status"`
	Cost             *DashboardCost     `json:"cost,omitempty"`
	// Model is the display label of the agent's bound AI model
	// (display_name, falling back to model_name). Omitted when the agent
	// has no bound model or the model row is missing.
	Model string `json:"model,omitempty"`
	// CurrentTask is the task the agent is actively working (status
	// "in-progress", most recently updated). Omitted when none.
	CurrentTask *DashboardAgentTask `json:"current_task,omitempty"`
	// LastTask is the agent's most recently completed ("done") task; if
	// it has none, the most recently updated "in-review"/"blocked" task.
	// Omitted when none.
	LastTask *DashboardAgentTask `json:"last_task,omitempty"`
	// Runtime is whether the agent's pod is up (S-473), as on the agent
	// API. Omitted when the cluster is not read or has no CR for it.
	Runtime *domain.AgentRuntime `json:"runtime,omitempty"`
}

type DashboardSquad struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Status     string           `json:"status,omitempty"`
	OwnerID    string           `json:"owner_id,omitempty"`
	OwnerName  string           `json:"owner_name,omitempty"`
	TaskCounts map[string]int   `json:"task_counts"`
	Cost       *DashboardCost   `json:"cost,omitempty"`
	Agents     []DashboardAgent `json:"agents"`
}

type DashboardProvider struct {
	ID      string                `json:"id"`
	Name    string                `json:"name"`
	Kind    string                `json:"kind,omitempty"`
	BaseURL string                `json:"base_url,omitempty"`
	Status  domain.ResourceStatus `json:"status"`
	// Online is true only when the health check passed (S-429: the
	// provider accepted its stored key; before, any answer counted).
	Online bool `json:"online"`
	// Health is the check's reason: connected, auth_failed, timeout,
	// unreachable or provider_error. Empty when no check ran (inactive,
	// or no base URL).
	Health    string `json:"health,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

type DashboardResource struct {
	ID     string                `json:"id"`
	Type   domain.ResourceType   `json:"type"`
	Name   string                `json:"name"`
	Status domain.ResourceStatus `json:"status"`
}

type DashboardPayload struct {
	// Scope is "all" for platform admins, "personal" otherwise.
	Scope     string              `json:"scope"`
	Squads    []DashboardSquad    `json:"squads"`
	Providers []DashboardProvider `json:"providers"`
	Resources []DashboardResource `json:"resources"`
}

func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	if u == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
		return
	}
	isAdmin := u.Role == domain.RolePlatformAdmin

	squads, err := s.dashboardSquads(r, u.ID, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	ownerNames := map[string]string{}
	// S-242: resolve model labels once per request (one ListAIModels
	// query) so per-agent model lookup never fans out into N+1 gets.
	modelLabels := s.dashboardModelLabels(r.Context())

	payload := DashboardPayload{Scope: "personal"}
	if isAdmin {
		payload.Scope = "all"
	}
	payload.Squads = make([]DashboardSquad, 0, len(squads))
	// S-473: one Agent CR read for every squad's agents.
	runtimes := s.agentRuntimes(r.Context())

	for _, squad := range squads {
		entry, err := s.dashboardSquadEntry(r.Context(), squad, ownerNames, modelLabels, runtimes)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		payload.Squads = append(payload.Squads, entry)
	}

	providers, err := s.store.ListAIProviders(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	payload.Providers = s.probeProviders(r, providers)

	resources, err := s.dashboardResources(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	payload.Resources = resources

	writeJSON(w, http.StatusOK, payload)
}

// dashboardOwnerName resolves a display name for a squad owner, caching
// lookups per request. Extracted from getDashboard for cognitive
// complexity (S-126 / S3776).
func (s *Server) dashboardOwnerName(ctx context.Context, cache map[string]string, ownerID string) string {
	if ownerID == "" {
		return ""
	}
	if name, ok := cache[ownerID]; ok {
		return name
	}
	name := ""
	if owner, err := s.store.GetUser(ctx, ownerID); err == nil && owner != nil {
		name = owner.Name
		if name == "" {
			name = owner.Email
		}
	}
	cache[ownerID] = name
	return name
}

// dashboardSquadEntry builds the dashboard row for one squad: task status
// counts, cost aggregate, and its agents with per-agent cost, bound model
// and current/last task (S-242). The per-agent task picks are computed
// from the squad's already-fetched task list — no extra queries per agent.
func (s *Server) dashboardSquadEntry(ctx context.Context, squad *domain.Squad, ownerNames map[string]string, modelLabels map[string]string, runtimes map[string]domain.AgentRuntime) (DashboardSquad, error) {
	entry := DashboardSquad{
		ID:         squad.ID,
		Name:       squad.Name,
		Status:     string(squad.Status),
		OwnerID:    squad.OwnerID,
		OwnerName:  s.dashboardOwnerName(ctx, ownerNames, squad.OwnerID),
		TaskCounts: map[string]int{},
		Agents:     []DashboardAgent{},
	}

	var squadTasks []*domain.Task
	if board, err := s.store.GetBoard(ctx, squad.ID); err == nil && board != nil {
		tasks, err := s.store.ListTasks(ctx, board.ID, "")
		if err != nil {
			return entry, err
		}
		squadTasks = tasks
		for _, t := range tasks {
			entry.TaskCounts[string(t.Status)]++
		}
	}

	if usage, err := s.store.SumMetering(ctx, squad.ID, "", time.Time{}); err == nil && usage != nil {
		entry.Cost = costFromMetering(usage)
	}

	agents, err := s.dashboardAgents(ctx, squad.ID, squadTasks, modelLabels, runtimes)
	if err != nil {
		return entry, err
	}
	entry.Agents = agents
	return entry, nil
}

// dashboardAgents builds the per-agent dashboard rows for a squad, using
// the squad's already-fetched task list for the current/last picks.
func (s *Server) dashboardAgents(ctx context.Context, squadID string, squadTasks []*domain.Task, modelLabels map[string]string, runtimes map[string]domain.AgentRuntime) ([]DashboardAgent, error) {
	agents, err := s.store.ListAgents(ctx, squadID)
	if err != nil {
		return nil, err
	}
	picks := pickAgentTasks(squadTasks)
	out := []DashboardAgent{}
	for _, agent := range agents {
		da := DashboardAgent{
			ID:               agent.ID,
			SquadID:          agent.SquadID,
			Name:             agent.Name,
			Role:             agent.Role,
			ReportsToAgentID: agent.ReportsToAgentID,
			Status:           agent.Status,
		}
		if agent.AIModelID != "" {
			da.Model = modelLabels[agent.AIModelID]
		}
		if rt, ok := runtimes[agent.ID]; ok {
			da.Runtime = &rt
		}
		if p, ok := picks[agent.ID]; ok {
			da.CurrentTask = toDashboardAgentTask(p.current)
			da.LastTask = toDashboardAgentTask(p.last)
		}
		if usage, err := s.store.SumMetering(ctx, "", agent.ID, time.Time{}); err == nil && usage != nil {
			da.Cost = costFromMetering(usage)
		}
		out = append(out, da)
	}
	return out, nil
}

// dashboardModelLabels maps AI model id -> display label for the whole
// registry in one query. Labels prefer display_name and fall back to
// model_name (matching the web model pickers). A registry read failure is
// non-fatal for the dashboard: agents simply render without a model.
func (s *Server) dashboardModelLabels(ctx context.Context) map[string]string {
	out := map[string]string{}
	models, err := s.store.ListAIModels(ctx, "")
	if err != nil {
		return out
	}
	for _, m := range models {
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = m.ModelName
		}
		out[m.ID] = label
	}
	return out
}

// agentTaskPick holds one agent's current/last task as selected from a
// bulk-fetched task list. `fallback` carries the latest in-review/blocked
// candidate; it surfaces as `last` only when the agent has no done task.
type agentTaskPick struct {
	current  *domain.Task
	last     *domain.Task
	fallback *domain.Task
}

// resolve folds the fallback candidate into last when nothing done exists.
func (p agentTaskPick) resolved() agentTaskPick {
	if p.last == nil {
		p.last = p.fallback
	}
	return p
}

// pickAgentTasks selects each agent's current and last task from an
// already-fetched task list, in a single pass (S-242: bulk, no per-agent
// queries). current = latest-updated in-progress task; last = latest-updated
// done task, falling back to the latest-updated in-review/blocked task
// when the agent has nothing done. Ties on updated_at break on created_at
// then task_number (higher = newer) so output is deterministic.
func pickAgentTasks(tasks []*domain.Task) map[string]agentTaskPick {
	picks := map[string]agentTaskPick{}
	for _, t := range tasks {
		if t.AssigneeAgentID == "" {
			continue
		}
		p := picks[t.AssigneeAgentID]
		picks[t.AssigneeAgentID] = applyTaskToPick(p, t)
	}
	for id, p := range picks {
		picks[id] = p.resolved()
	}
	return picks
}

// applyTaskToPick folds one task into the agent's pick according to its
// status (in-progress → current, done → last, in-review/blocked →
// fallback candidate).
func applyTaskToPick(p agentTaskPick, t *domain.Task) agentTaskPick {
	switch t.Status {
	case domain.TaskInProgress:
		if taskNewerThan(t, p.current) {
			p.current = t
		}
	case domain.TaskDone:
		if taskNewerThan(t, p.last) {
			p.last = t
		}
	case domain.TaskInReview, domain.TaskBlocked:
		if p.last == nil && taskNewerThan(t, p.fallback) {
			p.fallback = t
		}
	}
	return p
}

// taskNewerThan orders tasks by updated_at, breaking ties on created_at
// then task_number (higher = newer) so picks are deterministic even when
// timestamps collide.
func taskNewerThan(a, b *domain.Task) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.TaskNumber > b.TaskNumber
}

// toDashboardAgentTask maps a domain task to the compact tile shape.
func toDashboardAgentTask(t *domain.Task) *DashboardAgentTask {
	if t == nil {
		return nil
	}
	ref := ""
	if t.TaskNumber > 0 {
		ref = fmt.Sprintf("T-%d", t.TaskNumber)
	}
	return &DashboardAgentTask{
		ID:     t.ID,
		Ref:    ref,
		Title:  t.Title,
		Status: string(t.Status),
	}
}

// dashboardResources collects the generic registry resources surfaced in
// the resources overview. Extracted from getDashboard for cognitive
// complexity (S-126 / S3776).
func (s *Server) dashboardResources(ctx context.Context) ([]DashboardResource, error) {
	out := []DashboardResource{}
	for _, typ := range dashboardResourceTypes {
		resources, err := s.store.ListResources(ctx, typ)
		if err != nil {
			return nil, err
		}
		for _, res := range resources {
			out = append(out, DashboardResource{
				ID:     res.ID,
				Type:   res.Type,
				Name:   res.Name,
				Status: res.Status,
			})
		}
	}
	return out, nil
}

// dashboardSquads resolves the squads visible to the caller: everything for
// platform admins, owned + granted ("read") for everyone else.
func (s *Server) dashboardSquads(r *http.Request, userID string, isAdmin bool) ([]*domain.Squad, error) {
	if isAdmin {
		return s.store.ListSquads(r.Context(), "")
	}
	owned, err := s.store.ListSquads(r.Context(), userID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListSquads(r.Context(), "")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(owned))
	for _, sq := range owned {
		seen[sq.ID] = true
	}
	out := owned
	for _, sq := range all {
		if seen[sq.ID] {
			continue
		}
		ok, err := s.store.UserMayAccessSquad(r.Context(), userID, sq.ID, "read")
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, sq)
		}
	}
	return out, nil
}

func costFromMetering(ev *domain.MeteringEvent) *DashboardCost {
	if ev == nil {
		return nil
	}
	return &DashboardCost{
		InputTokens:  ev.InputTokens,
		OutputTokens: ev.OutputTokens,
		Cost:         ev.Cost,
		Currency:     ev.Currency,
	}
}

// ---------------------------------------------------------------------------
// S-190: dashboard usage series (daily histograms + MTD totals).
//
// GET /api/v1/dashboard/usage?days=30 powers the dashboard histograms.
// With ?from=&to= (S-426) the day axis is that range instead, stopping at
// today, so the histograms follow the dashboard's date range.
// Auth scoping mirrors getDashboard: platform admins get platform-wide
// series plus the `platform` block (total/MTD cost, user and agent
// counts); everyone else is scoped to owned + granted squads. The day
// axis is emitted server-side (UTC calendar days) so every series is
// zero-filled and aligned — the frontend never interpolates dates.
// ---------------------------------------------------------------------------

const (
	defaultUsageDays = 30
	maxUsageDays     = 90
	usageDayLayout   = "2006-01-02"
)

// UsagePoint is one day's aggregate for a series.
type UsagePoint struct {
	Day          string  `json:"day"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Tokens       int     `json:"tokens"`
	Cost         float64 `json:"cost"`
}

// UsageSeries is one histogram line: a squad (by_squad) or an agent
// (by_agent, with its squad for labeling). Points align 1:1 with the
// payload's Days axis.
type UsageSeries struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	SquadID   string       `json:"squad_id,omitempty"`
	SquadName string       `json:"squad_name,omitempty"`
	Points    []UsagePoint `json:"points"`
}

// ProviderModelUsage is one model's last-30-days usage under a provider
// (S-230: rolling window, not calendar month).
type ProviderModelUsage struct {
	Model  string  `json:"model"`
	Tokens int     `json:"tokens"`
	Cost   float64 `json:"cost"`
}

// ProviderUsage is a provider's last-30-days rollup plus per-model rows
// (S-230: the dashboard shows rolling 30-day cost, never calendar MTD,
// so the figure never blanks out at the start of a month).
type ProviderUsage struct {
	ProviderID   string               `json:"provider_id"`
	ProviderName string               `json:"provider_name"`
	Tokens       int                  `json:"tokens"`
	Cost         float64              `json:"cost"`
	Models       []ProviderModelUsage `json:"models"`
}

// PlatformUsage is platform-admin-only: whole-platform cost and counts.
type PlatformUsage struct {
	TotalCost float64 `json:"total_cost"`
	MTDCost   float64 `json:"mtd_cost"`
	Users     int     `json:"users"`
	Agents    int     `json:"agents"`
}

type DashboardUsagePayload struct {
	Scope    string   `json:"scope"`
	Days     []string `json:"days"`
	MTDStart string   `json:"mtd_start"`
	Currency string   `json:"currency,omitempty"`
	// SquadMTDCost is the month-to-date cost across the caller's visible
	// squads (platform-wide for admins — same scoping rule as the series).
	SquadMTDCost float64         `json:"squad_mtd_cost"`
	BySquad      []UsageSeries   `json:"by_squad"`
	ByAgent      []UsageSeries   `json:"by_agent"`
	Providers    []ProviderUsage `json:"providers"`
	// Platform is present only for platform admins.
	Platform *PlatformUsage `json:"platform,omitempty"`
	// Range is the cost over ?from=&to= (default: the current calendar
	// month), scoped like the series (S-399, dashboard Cost card).
	Range UsageRangeCost `json:"range"`
}

// usageDaysParam parses ?days= with a sane clamp so nobody asks for a year
// of buckets on a 30s poll.
func usageDaysParam(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("days"))
	if raw == "" {
		return defaultUsageDays
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return defaultUsageDays
	}
	if n > maxUsageDays {
		return maxUsageDays
	}
	return n
}

// usageDailyRows sums metering per day since from: every squad for an
// admin, else the visible squads. A non-admin with no visible squads has
// nothing to aggregate; the query is skipped so the empty allowlist is
// never mistaken for "all".
func (s *Server) usageDailyRows(ctx context.Context, from time.Time, squadIDs []string, isAdmin bool) ([]domain.MeteringDailyRow, error) {
	if isAdmin {
		return s.store.SumMeteringDaily(ctx, from, nil)
	}
	if len(squadIDs) == 0 {
		return nil, nil
	}
	return s.store.SumMeteringDaily(ctx, from, squadIDs)
}

func (s *Server) getDashboardUsage(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r.Context())
	if u == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing principal")
		return
	}
	isAdmin := u.Role == domain.RolePlatformAdmin

	now := time.Now().UTC()
	rangeFrom, rangeTo, ok := costRangeParams(w, r, now)
	if !ok {
		return
	}
	// S-426: with ?from=&to= the day axis (and so every series and the
	// provider rollup) follows the range, as /costs/summary does; without
	// them it is the last ?days= days.
	axis := costSummaryAxis(r, now, rangeFrom, rangeTo)
	since, err := time.Parse(usageDayLayout, axis[0])
	if err != nil { // unreachable: axis built from the same layout
		writeError(w, http.StatusInternalServerError, "bad_day_axis", err.Error())
		return
	}
	mtdStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	mtdDay := mtdStart.Format(usageDayLayout)

	squads, err := s.dashboardSquads(r, u.ID, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	squadIDs := make([]string, 0, len(squads))
	for _, sq := range squads {
		squadIDs = append(squadIDs, sq.ID)
	}
	scope, err := s.loadUsageScope(r.Context(), squads, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}

	payload := DashboardUsagePayload{
		Scope:     "personal",
		Days:      axis,
		MTDStart:  mtdDay,
		Currency:  "USD",
		BySquad:   []UsageSeries{},
		ByAgent:   []UsageSeries{},
		Providers: []ProviderUsage{},
		Range: UsageRangeCost{
			From: rangeFrom.Format(usageDayLayout),
			To:   rangeTo.Format(usageDayLayout),
		},
	}
	if isAdmin {
		payload.Scope = "all"
	}

	// One query covers the series window, the Cost range and the month
	// to date.
	rows, err := s.usageDailyRows(r.Context(), earliest(earliest(since, rangeFrom), mtdStart), squadIDs, isAdmin)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	payload.Range.Cost = sumRangeCost(rows, payload.Range.From, payload.Range.To)
	payload.SquadMTDCost = sumRangeCost(rows, mtdDay, now.Format(usageDayLayout))
	buildUsageSeries(&payload, rowsBetween(rows, axis[0], axis[len(axis)-1]), scope)

	if isAdmin {
		platform, err := s.platformUsage(r.Context(), mtdStart)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		payload.Platform = platform
	}

	writeJSON(w, http.StatusOK, payload)
}

// getOrCreateSeriesAcc returns the accumulator for id, creating it with
// the given metadata on first sight.
func getOrCreateSeriesAcc(acc map[string]*usageSeriesAcc, id string, meta UsageSeries) *usageSeriesAcc {
	a, ok := acc[id]
	if !ok {
		a = &usageSeriesAcc{meta: meta, byDay: map[string]*UsagePoint{}}
		acc[id] = a
	}
	return a
}

// accumulateProviderModel folds one daily row into the rolling-window
// provider and provider/model rollups.
func accumulateProviderModel(provAcc map[string]*ProviderUsage, modelAcc map[string]map[string]*ProviderModelUsage, row domain.MeteringDailyRow) {
	prov := provAcc[row.ProviderID]
	if prov == nil {
		name := row.ProviderName
		if name == "" {
			name = "unknown provider"
		}
		prov = &ProviderUsage{ProviderID: row.ProviderID, ProviderName: name, Models: []ProviderModelUsage{}}
		provAcc[row.ProviderID] = prov
		modelAcc[row.ProviderID] = map[string]*ProviderModelUsage{}
	}
	model := row.Model
	if model == "" {
		model = "unknown model"
	}
	mm := modelAcc[row.ProviderID]
	mu, ok := mm[model]
	if !ok {
		mu = &ProviderModelUsage{Model: model}
		mm[model] = mu
	}
	mu.Tokens += row.InputTokens + row.OutputTokens
	mu.Cost += row.Cost
	prov.Tokens += row.InputTokens + row.OutputTokens
	prov.Cost += row.Cost
}

// usageSeriesAcc accumulates one series' per-day points inside
// buildUsageSeries.
type usageSeriesAcc struct {
	meta  UsageSeries
	byDay map[string]*UsagePoint
}

// earliest returns the earlier of two times.
func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// rowsBetween keeps the rows whose day (YYYY-MM-DD) is in [first, last].
func rowsBetween(rows []domain.MeteringDailyRow, first, last string) []domain.MeteringDailyRow {
	out := make([]domain.MeteringDailyRow, 0, len(rows))
	for _, row := range rows {
		if row.Day >= first && row.Day <= last {
			out = append(out, row)
		}
	}
	return out
}

// buildUsageSeries folds daily rows into squad series, agent series and
// the provider/model rolling-30-day rollup. Series are sorted by name so
// chart colors stay stable between polls.
func buildUsageSeries(payload *DashboardUsagePayload, rows []domain.MeteringDailyRow, scope usageScope) {
	squadAcc := map[string]*usageSeriesAcc{}
	agentAcc := map[string]*usageSeriesAcc{}
	provAcc := map[string]*ProviderUsage{}
	modelAcc := map[string]map[string]*ProviderModelUsage{}
	// S-399: every squad and agent in scope gets a series, zero-filled.
	seedSquadSeries(squadAcc, scope)
	seedAgentSeries(agentAcc, scope)

	for _, row := range rows {
		if row.Currency != "" {
			payload.Currency = row.Currency
		}
		squad := getOrCreateSeriesAcc(squadAcc, row.SquadID, UsageSeries{ID: row.SquadID, Name: row.SquadName})
		accumulateUsagePoint(squad, row)

		agent := getOrCreateSeriesAcc(agentAcc, row.AgentID, UsageSeries{
			ID: row.AgentID, Name: row.AgentName, SquadID: row.SquadID, SquadName: row.SquadName,
		})
		accumulateUsagePoint(agent, row)

		// S-230: the provider/model rollup covers the FULL window of the
		// day axis (the last 30 days, or the ?from=&to= range since
		// S-426), not the calendar month. The old MTD-only filter
		// made every provider tile read "no usage this month" whenever the
		// current calendar month had no spend yet.
		accumulateProviderModel(provAcc, modelAcc, row)
	}

	payload.BySquad = finalizeUsageSeries(payload.Days, squadAcc)
	payload.ByAgent = finalizeUsageSeries(payload.Days, agentAcc)

	for pid, prov := range provAcc {
		models := make([]ProviderModelUsage, 0, len(modelAcc[pid]))
		for _, mu := range modelAcc[pid] {
			models = append(models, *mu)
		}
		slices.SortFunc(models, func(a, b ProviderModelUsage) int { return strings.Compare(a.Model, b.Model) })
		prov.Models = models
		payload.Providers = append(payload.Providers, *prov)
	}
	slices.SortFunc(payload.Providers, func(a, b ProviderUsage) int {
		if c := strings.Compare(a.ProviderName, b.ProviderName); c != 0 {
			return c
		}
		return strings.Compare(a.ProviderID, b.ProviderID)
	})
}

func accumulateUsagePoint(acc *usageSeriesAcc, row domain.MeteringDailyRow) {
	point, ok := acc.byDay[row.Day]
	if !ok {
		point = &UsagePoint{Day: row.Day}
		acc.byDay[row.Day] = point
	}
	point.InputTokens += row.InputTokens
	point.OutputTokens += row.OutputTokens
	point.Tokens += row.InputTokens + row.OutputTokens
	point.Cost += row.Cost
}

// finalizeUsageSeries flattens accumulators into name-sorted series whose
// points align 1:1 with the day axis, zero-filling missing days.
func finalizeUsageSeries(days []string, acc map[string]*usageSeriesAcc) []UsageSeries {
	out := make([]UsageSeries, 0, len(acc))
	for _, a := range acc {
		s := a.meta
		s.Points = make([]UsagePoint, 0, len(days))
		for _, day := range days {
			if point, ok := a.byDay[day]; ok {
				s.Points = append(s.Points, *point)
			} else {
				s.Points = append(s.Points, UsagePoint{Day: day})
			}
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b UsageSeries) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (s *Server) platformUsage(ctx context.Context, mtdStart time.Time) (*PlatformUsage, error) {
	total, err := s.store.SumMetering(ctx, "", "", time.Time{})
	if err != nil {
		return nil, err
	}
	mtd, err := s.store.SumMetering(ctx, "", "", mtdStart)
	if err != nil {
		return nil, err
	}
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	agents, err := s.store.ListAllAgents(ctx)
	if err != nil {
		return nil, err
	}
	out := &PlatformUsage{Users: len(users), Agents: len(agents)}
	if total != nil {
		out.TotalCost = total.Cost
	}
	if mtd != nil {
		out.MTDCost = mtd.Cost
	}
	return out, nil
}

// probeProviders reports each provider's endpoint liveness. Active
// providers are probed with an HTTP GET with a short timeout (any HTTP
// response counts as online), through the per-URL cache in
// provider_probe_cache.go (S-427), so a dashboard read waits only for a
// URL that was never probed. Inactive (deprecated) providers are reported
// offline without a probe.
func (s *Server) probeProviders(r *http.Request, providers []*domain.AIProvider) []DashboardProvider {
	out := make([]DashboardProvider, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		out[i] = DashboardProvider{
			ID:     p.ID,
			Name:   p.Name,
			Kind:   p.Kind,
			Status: p.Status,
		}
		if p.Status != domain.ResourceActive {
			out[i].Error = "not probed (inactive)"
			continue
		}
		baseURL := strings.TrimSpace(p.BaseURL)
		if baseURL == "" {
			out[i].Error = "no base_url registered"
			continue
		}
		out[i].BaseURL = baseURL
		wg.Add(1)
		go func(idx int, provider *domain.AIProvider) {
			defer wg.Done()
			res := s.providerHealth(r.Context(), provider)
			out[idx].Online = res.online
			out[idx].Health = res.reason
			out[idx].LatencyMS = res.latencyMS
			out[idx].Error = res.err
		}(i, p)
	}
	wg.Wait()
	return out
}

// providerHealth answers from the check cache. A Server built without
// buildServer (some unit tests) has no cache and checks directly.
func (s *Server) providerHealth(ctx context.Context, provider *domain.AIProvider) probeResult {
	check := func(ctx context.Context) probeResult { return s.checkProviderCredential(ctx, provider) }
	if s.providerProbes == nil {
		return check(ctx)
	}
	return s.providerProbes.get(ctx, providerProbeKey(provider.ID, provider.Kind, provider.BaseURL), check)
}

// dashboardProbeClient is the dashboard's own client: the checks are
// bounded by their context, and providerTestClient is swapped by tests.
var dashboardProbeClient = &http.Client{}

// checkProviderCredential is the dashboard's health check (S-429): the
// provider's model list with its stored key, the same request Settings >
// AI Models runs (POST /registry/ai-providers/test with provider_id). It
// spends no tokens. Healthy means the provider answered 2xx with a model
// list; a 401/403 is auth_failed, not online.
func (s *Server) checkProviderCredential(ctx context.Context, provider *domain.AIProvider) probeResult {
	ctx, cancel := context.WithTimeout(ctx, dashboardProbeTimeout)
	defer cancel()
	start := time.Now()
	key, err := s.resolveProviderKey(ctx, provider)
	if err != nil {
		return probeResult{reason: testReasonProviderErr, err: "could not read the stored API key",
			latencyMS: time.Since(start).Milliseconds()}
	}
	_, err = fetchProviderModels(ctx, dashboardProbeClient, provider.BaseURL, key, provider.Kind)
	latency := time.Since(start).Milliseconds()
	if err == nil {
		return probeResult{online: true, reason: testReasonConnected, latencyMS: latency}
	}
	reason, detail := classifyDashboardCheckError(err)
	return probeResult{reason: reason, err: detail, latencyMS: latency}
}

// classifyDashboardCheckError maps a model-list failure to a health reason
// and a short detail for the dashboard. Every signed-in user reads the
// detail, so it is one of a fixed set of texts: never a provider's own
// words, which can carry account or key hints.
func classifyDashboardCheckError(err error) (reason, detail string) {
	var status providerStatusError
	switch {
	case errors.Is(err, errProviderAuth):
		return testReasonAuthFailed, "provider rejected the API key"
	case errors.Is(err, context.DeadlineExceeded):
		return testReasonTimeout, fmt.Sprintf("no answer within %s", dashboardProbeTimeout)
	case errors.Is(err, errProviderUnreachable):
		return testReasonUnreachable, "unreachable"
	case errors.As(err, &status):
		return testReasonProviderErr, status.Error()
	default:
		return testReasonProviderErr, "the provider's model list could not be read"
	}
}
