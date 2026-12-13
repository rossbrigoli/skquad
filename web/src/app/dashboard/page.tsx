"use client";

// Dashboard (S-116) — landing page. One aggregated GET /dashboard call
// powers squads + agents, costs, provider liveness and the resource
// overview. Platform admins see everything (scope "all"); everyone else
// sees owned + granted squads.
//
// S-190 adds GET /dashboard/usage: daily stacked-bar histograms per squad
// and per agent with a tokens/cost toggle, and cost + token counts per
// provider and per model in the AI Providers section.
//
// S-399 (UI v3): four metric cards (Users for admins, Squads, Agents with
// running and error counts, Cost over a date range that defaults to this
// month and covers the whole platform for admins). Every agent in scope is
// in the usage series; the Resources section is gone (Settings → Resources
// lists them).

import { useState } from "react";
import Link from "next/link";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { BarChart } from "../../components/BarChart";
import { EmptyState } from "../../components/EmptyState";
import { MetricTile } from "../../components/MetricTile";
import { StatusChip } from "../../components/StatusChip";
import { AgentTile } from "../../components/AgentTiles";
import { ProviderTilesGrid } from "../../components/ProviderTiles";
import { useApi } from "../../lib/useApi";
import { formatCompact, formatMoney, formatMoneyCents } from "../../lib/format";
import { agentStatus } from "../../lib/status";
import {
  buildStackedChart,
  costBySquad,
  providerUsageMap,
  type ChartMode,
  type ChartSource,
  type DashboardUsagePayload,
  type UsageSeries,
} from "../../lib/usage";
import { agentCardFigures, costCaption, seriesById } from "../../lib/directory";
import {
  COST_RANGE_PRESETS,
  costRangeFor,
  dashboardTotals,
  formatCostRange,
  taskCount,
  type CostRangePreset,
  type DashboardPayload,
  type DashboardSquad,
  type DashboardTotals,
} from "../../lib/dashboard";

const POLL_MS = 30_000;

// S-189/S3776: helpers extracted from DashboardPage — identical
// behaviour, smaller cognitive surface in the page component.
function makeValueFormatter(mode: ChartMode, currency: string): (n: number) => string {
  return mode === "cost"
    ? (n: number) => formatMoney(n, currency)
    : (n: number) => formatCompact(n);
}

interface UsageCharts {
  readonly squads: ReturnType<typeof buildStackedChart>;
  readonly agents: ReturnType<typeof buildStackedChart>;
}

function buildUsageCharts(usage: DashboardUsagePayload | null, mode: ChartMode): UsageCharts {
  const days = usage?.days ?? [];
  return {
    squads: buildStackedChart(days, usage?.by_squad ?? [], mode),
    agents: buildStackedChart(days, usage?.by_agent ?? [], mode),
  };
}

type CostRange = { preset: CostRangePreset; from: string; to: string };

export default function DashboardPage() {
  const { data, loading, error, refresh } = useApi<DashboardPayload>("/dashboard", POLL_MS);
  const [range, setRange] = useState<CostRange>(() => ({ preset: "this-month", ...costRangeFor("this-month", new Date()) }));
  const rangeQuery = range.from && range.to && range.from <= range.to ? `&from=${range.from}&to=${range.to}` : "";
  const { data: usage, error: usageError } = useApi<DashboardUsagePayload>(`/dashboard/usage?days=30${rangeQuery}`, POLL_MS);
  const [mode, setMode] = useState<ChartMode>("tokens");
  const [source, setSource] = useState<ChartSource>("squads");
  const totals = dashboardTotals(data);
  const isAdmin = data?.scope === "all";
  const currency = usage?.currency ?? "USD";
  const formatValue = makeValueFormatter(mode, currency);
  const charts = buildUsageCharts(usage, mode);
  const usageChart = source === "agents" ? charts.agents : charts.squads;
  const providerUsage = providerUsageMap(usage?.providers);

  return (
    <AuthGate>
      <AppShell>
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline" }}>
          <h1 className="page-title">Dashboard</h1>
          <button type="button" className="btn" onClick={refresh}>
            Refresh
          </button>
        </div>
        {error ? <div className="notice error">{error}</div> : null}
        {usageError ? <div className="notice error">Usage series unavailable: {usageError}</div> : null}
        {loading && !data ? (
          <EmptyState title="Loading your dashboard…" hint="Aggregating squads, agents, costs and providers." />
        ) : (
          <>
            <MetricGrid
              totals={totals}
              isAdmin={isAdmin}
              usage={usage}
              currency={currency}
              range={range}
              onRangeChange={setRange}
            />

            {/* S-201: the old per-squad + per-agent histograms are now ONE
                chart with two sliding toggles: which series (Squads |
                Agents) and which metric (Tokens | Cost $). The window is
                the last 30 days. */}
            <div className="chart-header">
              <h2 className="section-title">Daily usage</h2>
              <div className="chart-toggles">
                <SourceToggle source={source} onChange={setSource} />
                <ModeToggle mode={mode} onChange={setMode} />
              </div>
            </div>
            <div className="card chart-card">
              <BarChart model={usageChart} formatValue={formatValue} />
            </div>

            <SquadsSection squads={data?.squads} usage={usage} currency={currency} />

            <ProvidersSection providers={data?.providers} providerUsage={providerUsage} currency={currency} />
          </>
        )}
      </AppShell>
    </AuthGate>
  );
}

// S-189/S3776: the three list sections extracted from DashboardPage.
// S-230: the Squads section renders each squad as a block whose agents
// are the SAME tiles used on the squad Overview screen (S-211), now with
// the rolling 30-day cost on every tile. The squad header carries a
// "running" chip whenever at least one of its agents is running.
function SquadsSection({
  squads,
  usage,
  currency,
}: {
  readonly squads?: DashboardSquad[];
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
}) {
  const squadCost = costBySquad(usage);
  const agentSeries = seriesById(usage?.by_agent);
  return (
    <>
      <h2 className="section-title">Squads</h2>
      {(squads?.length ?? 0) === 0 ? (
        <EmptyState title="No squads yet" hint="Create a squad to see it here with its task counts and costs." />
      ) : (
        squads!.map((squad) => (
          <SquadBlock
            key={squad.id}
            squad={squad}
            squadCost30d={squadCost.get(squad.id) ?? 0}
            usage={usage}
            agentSeries={agentSeries}
            currency={currency}
          />
        ))
      )}
    </>
  );
}

function SquadBlock({
  squad,
  squadCost30d,
  usage,
  agentSeries,
  currency,
}: {
  readonly squad: DashboardSquad;
  readonly squadCost30d: number;
  readonly usage: DashboardUsagePayload | null;
  readonly agentSeries: ReadonlyMap<string, UsageSeries>;
  readonly currency: string;
}) {
  const caption = costCaption(usage?.mtd_start);
  const anyRunning = (squad.agents ?? []).some((agent) => agentStatusOf(agent) === "running");
  const agentCount = squad.agents?.length ?? 0;
  return (
    <section className="squad-block">
      <div className="squad-block-header">
        <Link href={`/squads/${squad.id}`} className="entity-title">
          {squad.name}
        </Link>
        <span className="page-count">{agentCount === 1 ? "1 agent" : `${agentCount} agents`}</span>
        {anyRunning ? <StatusChip status="running" /> : null}
        <span className="squad-block-cost mono">{formatMoney(squadCost30d, currency)}</span>
      </div>
      <div className="entity-meta">
        {taskCount(squad, "todo")} todo · {taskCount(squad, "in-progress")} in progress
        {squad.owner_name ? ` · owner: ${squad.owner_name}` : ""}
      </div>
      {(squad.agents?.length ?? 0) > 0 ? (
        <div className="agent-tile-grid" style={{ marginTop: "var(--space-2)" }}>
          {squad.agents!.map((agent) => {
            const figures = agentCardFigures(agent.id, usage, agentSeries);
            return (
              <AgentTile
                key={agent.id}
                agent={agent}
                href={`/squads/${squad.id}/agents/${agent.id}`}
                costLabel={usage ? formatMoneyCents(figures.cost, currency) : undefined}
                costCaption={caption}
                activity={usage ? figures.bars : undefined}
                variant="dashboard"
              />
            );
          })}
        </div>
      ) : (
        <div className="entity-meta" style={{ marginTop: "var(--space-2)" }}>
          no agents in this squad
        </div>
      )}
    </section>
  );
}

// S-230: providers render as tiles (same anatomy as the agent tiles)
// with a green ONLINE indicator and the aggregated last-30-days cost
// across all of the provider's AI models.
function ProvidersSection({
  providers,
  providerUsage,
  currency,
}: {
  readonly providers?: DashboardPayload["providers"];
  readonly providerUsage: ReturnType<typeof providerUsageMap>;
  readonly currency: string;
}) {
  return (
    <>
      <h2 className="section-title">AI Providers</h2>
      {(providers?.length ?? 0) === 0 ? (
        <EmptyState title="No providers registered" hint="Register providers in Settings → AI Models." />
      ) : (
        <ProviderTilesGrid providers={providers!} usageMap={providerUsage} currency={currency} />
      )}
    </>
  );
}

// S-189/S3776: the tiles grid extracted from DashboardPage (cognitive
// complexity split). Behaviour is unchanged from the inline version.
function MetricGrid({
  totals,
  isAdmin,
  usage,
  currency,
  range,
  onRangeChange,
}: {
  readonly totals: DashboardTotals;
  readonly isAdmin: boolean;
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly range: CostRange;
  readonly onRangeChange: (range: CostRange) => void;
}) {
  return (
    <div className="metric-grid">
      {isAdmin && usage?.platform ? <MetricTile label="Users" value={usage.platform.users} sub="on the platform" /> : null}
      <MetricTile label="Squads" value={totals.squads} sub={isAdmin ? "all squads" : "owned and shared with you"} />
      <MetricTile
        label="Agents"
        value={totals.agents}
        attention={totals.agentsError > 0}
        sub={
          <span className="metric-counts">
            <span>
              <span className="metric-dot is-running" aria-hidden="true" />
              {totals.agentsRunning} running
            </span>
            <span>
              <span className="metric-dot is-error" aria-hidden="true" />
              {totals.agentsError} in error
            </span>
          </span>
        }
      />
      <CostTile usage={usage} currency={currency} isAdmin={isAdmin} range={range} onRangeChange={onRangeChange} />
    </div>
  );
}

// CostTile: cost over the chosen range. Admins see the whole platform; the
// server applies the same scope as the rest of the dashboard.
function CostTile({
  usage,
  currency,
  isAdmin,
  range,
  onRangeChange,
}: {
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly isAdmin: boolean;
  readonly range: CostRange;
  readonly onRangeChange: (range: CostRange) => void;
}) {
  // A control plane older than S-399 sends no range; for "This month" its
  // month-to-date figure is the same number.
  const shown =
    usage?.range ??
    (usage && range.preset === "this-month" ? { from: range.from, to: range.to, cost: usage.squad_mtd_cost ?? 0 } : undefined);
  const invalid = range.preset === "custom" && (!range.from || !range.to || range.from > range.to);
  const label = formatCostRange(shown?.from ?? range.from, shown?.to ?? range.to);
  return (
    <MetricTile
      label="Cost"
      value={shown ? formatMoneyCents(shown.cost, currency) : "—"}
      sub={`${label} · ${isAdmin ? "whole platform" : "your squads"}`}
      action={
        <select
          className="metric-select"
          aria-label="Cost range"
          value={range.preset}
          onChange={(e) => {
            const preset = e.target.value as CostRangePreset;
            onRangeChange(preset === "custom" ? { ...range, preset } : { preset, ...costRangeFor(preset, new Date()) });
          }}
        >
          {COST_RANGE_PRESETS.map((p) => (
            <option key={p.id} value={p.id}>
              {p.label}
            </option>
          ))}
        </select>
      }
    >
      {range.preset === "custom" ? (
        <div className="metric-range">
          <input
            type="date"
            aria-label="From"
            value={range.from}
            max={range.to || undefined}
            onChange={(e) => onRangeChange({ ...range, from: e.target.value })}
          />
          <span aria-hidden="true">–</span>
          <input
            type="date"
            aria-label="To"
            value={range.to}
            min={range.from || undefined}
            onChange={(e) => onRangeChange({ ...range, to: e.target.value })}
          />
          {invalid ? <span className="field-error">Pick a start on or before the end.</span> : null}
        </div>
      ) : null}
    </MetricTile>
  );
}

// SlideSwitch is the shared iOS-style sliding switch (S-195 pattern,
// generalized in S-201 so the chart can carry two of them). The knob
// slides behind the active label; both labels stay visible.
export function SlideSwitch({
  leftLabel,
  rightLabel,
  isRight,
  onChange,
  ariaLabel,
}: {
  readonly leftLabel: string;
  readonly rightLabel: string;
  readonly isRight: boolean;
  readonly onChange: (right: boolean) => void;
  readonly ariaLabel: string;
}) {
  const toggle = () => onChange(!isRight);
  return (
    <div
      className="switch-toggle"
      role="switch"
      aria-checked={isRight}
      aria-label={ariaLabel}
      tabIndex={0}
      onClick={toggle}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          toggle();
        }
      }}
    >
      <span className="switch-labels">
        <span className={isRight ? undefined : "switch-label-active"}>{leftLabel}</span>
        <span className={isRight ? "switch-label-active" : undefined}>{rightLabel}</span>
      </span>
      <span className="switch-knob" aria-hidden="true" />
    </div>
  );
}

// ModeToggle flips the chart between the token and dollar series with the
// iOS-style sliding switch (S-195: replaces the old two-button control).
export function ModeToggle({ mode, onChange }: { readonly mode: ChartMode; readonly onChange: (mode: ChartMode) => void }) {
  return (
    <SlideSwitch
      leftLabel="Tokens"
      rightLabel="Cost ($)"
      isRight={mode === "cost"}
      onChange={(right) => onChange(right ? "cost" : "tokens")}
      ariaLabel={mode === "cost" ? "Chart metric: cost" : "Chart metric: tokens"}
    />
  );
}

// SourceToggle (S-201) switches the single Daily Usage chart between the
// per-squad and per-agent series — the second sliding switch beside the
// tokens/cost control.
export function SourceToggle({
  source,
  onChange,
}: {
  readonly source: ChartSource;
  readonly onChange: (source: ChartSource) => void;
}) {
  return (
    <SlideSwitch
      leftLabel="Squads"
      rightLabel="Agents"
      isRight={source === "agents"}
      onChange={(right) => onChange(right ? "agents" : "squads")}
      ariaLabel={source === "agents" ? "Chart series: agents" : "Chart series: squads"}
    />
  );
}

// agentStatusOf mirrors lib/status.agentStatus for dashboard agent rows
// (the API shape here is DashboardAgent, not the full Agent type).
function agentStatusOf(agent: { status?: string }) {
  return agentStatus({ id: "", squad_id: "", name: "", status: agent.status });
}
