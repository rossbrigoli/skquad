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
//
// S-416: laid out as the Dashboard board: the date range is a button in
// the page header (no Refresh button; the data polls), the chart controls
// are small segmented controls, each squad is its own section headed by
// its name, an agent count and "Open squad →", and AI providers are
// one-line cards.

import { useState } from "react";
import Link from "next/link";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { BarChart } from "../../components/BarChart";
import { EmptyState } from "../../components/EmptyState";
import { MetricTile } from "../../components/MetricTile";
import { AgentTile } from "../../components/AgentTiles";
import { ProviderTilesGrid } from "../../components/ProviderTiles";
import { ModeToggle, SourceToggle } from "../../components/ChartToggles";
import { DateRangePicker, rangeIsValid, type DateRange } from "../../components/DateRangePicker";
import { useApi } from "../../lib/useApi";
import { formatCompact, formatMoneyCents, plural } from "../../lib/format";
import {
  buildStackedChart,
  providerUsageMap,
  type ChartMode,
  type ChartSource,
  type DashboardUsagePayload,
  type UsageSeries,
} from "../../lib/usage";
import { activityBars, costCaption, seriesById, seriesTotalCost } from "../../lib/directory";
import type { AdminBudgetsPayload } from "../../lib/costs";
import {
  costRangeFor,
  dashboardTotals,
  formatCostRangeShort,
  rangeCaption,
  type DashboardPayload,
  type DashboardSquad,
  type DashboardTotals,
} from "../../lib/dashboard";

const POLL_MS = 30_000;

// S-189/S3776: helpers extracted from DashboardPage — identical
// behaviour, smaller cognitive surface in the page component.
function makeValueFormatter(mode: ChartMode, currency: string): (n: number) => string {
  return mode === "cost"
    ? (n: number) => formatMoneyCents(n, currency)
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

// usageLabels names the chart's series ("3 squads") and the shown range.
// S-426: the date range drives the whole page: the Cost card, the chart,
// the agent cards and the provider cards. The server's echo wins; while
// a custom range is incomplete the last request's range still shows.
function usageLabels(
  usage: DashboardUsagePayload | null | undefined,
  range: DateRange,
  source: ChartSource,
): { seriesNoun: string; rangeLabel: string; caption: string } {
  const seriesCount = (source === "agents" ? usage?.by_agent : usage?.by_squad)?.length ?? 0;
  const seriesNoun = plural(seriesCount, source === "agents" ? "agent" : "squad");
  const shownRange = usage?.range ?? (rangeIsValid(range) ? { from: range.from, to: range.to } : null);
  if (!shownRange) {
    return { seriesNoun, rangeLabel: "last 30 days", caption: costCaption(usage?.mtd_start) };
  }
  return {
    seriesNoun,
    rangeLabel: formatCostRangeShort(shownRange.from, shownRange.to),
    caption: rangeCaption(shownRange.from, shownRange.to),
  };
}

export default function DashboardPage() {
  const { data, loading, error } = useApi<DashboardPayload>("/dashboard", POLL_MS);
  const [range, setRange] = useState<DateRange>(() => ({ preset: "this-month", ...costRangeFor("this-month", new Date()) }));
  const rangeQuery = rangeIsValid(range) ? `&from=${range.from}&to=${range.to}` : "";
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
  // S-416: the platform monthly limit under the Cost card (admins only;
  // the endpoint is platform_admin-only on the server too).
  const { data: budgets } = useApi<AdminBudgetsPayload>(isAdmin ? "/admin/budgets" : "", POLL_MS);
  const { seriesNoun, rangeLabel, caption } = usageLabels(usage, range, source);

  return (
    <AuthGate>
      <AppShell>
        <div className="dashboard">
          <div className="page-head">
            <h1 className="page-title">Dashboard</h1>
            {data ? (
              <span className="page-head-sub">
                {isAdmin ? "Platform-wide · you are a platform admin" : "Your squads and the ones shared with you"}
              </span>
            ) : null}
            <div className="page-head-actions">
              <DateRangePicker range={range} onChange={setRange} label="Date range" />
            </div>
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
                platformBudget={budgets?.platform}
              />

              {/* S-429: provider health sits right under the metrics, a
                  one-line status strip, so a rejected key shows at a glance. */}
              <ProvidersSection providers={data?.providers} providerUsage={providerUsage} currency={currency} />

              {/* S-201: one chart, two controls: which series (Squads |
                  Agents) and which metric (Tokens | Cost). S-426: the
                  window is the header's date range. */}
              <section className="dashboard-section" aria-labelledby="dashboard-usage">
                <div className="dashboard-section-head">
                  <h2 id="dashboard-usage">Daily usage</h2>
                  <span className="dashboard-section-sub">
                    {rangeLabel} · {isAdmin ? `all ${seriesNoun}` : seriesNoun}
                  </span>
                  <div className="chart-toggles">
                    <SourceToggle source={source} onChange={setSource} />
                    <ModeToggle mode={mode} onChange={setMode} />
                  </div>
                </div>
                <div className="card chart-card">
                  <BarChart model={usageChart} formatValue={formatValue} />
                </div>
              </section>

              <SquadsSection squads={data?.squads} usage={usage} currency={currency} caption={caption} />
            </>
          )}
        </div>
      </AppShell>
    </AuthGate>
  );
}

// S-189/S3776: the list sections extracted from DashboardPage.
// S-230: each squad's agents are the SAME tiles used on the squad Overview
// screen (S-211), with the month's cost on every tile.
// S-416: each squad is its own section, headed by its name, an agent count
// and an "Open squad →" link, as on the Dashboard board.
function SquadsSection({
  squads,
  usage,
  currency,
  caption,
}: {
  readonly squads?: DashboardSquad[];
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly caption: string;
}) {
  const agentSeries = seriesById(usage?.by_agent);
  if ((squads?.length ?? 0) === 0) {
    return <EmptyState title="No squads yet" hint="Create a squad to see it here with its agents and costs." />;
  }
  return (
    <>
      {squads!.map((squad) => (
        <SquadBlock
          key={squad.id}
          squad={squad}
          usage={usage}
          agentSeries={agentSeries}
          currency={currency}
          caption={caption}
        />
      ))}
    </>
  );
}

function SquadBlock({
  squad,
  usage,
  agentSeries,
  currency,
  caption,
}: {
  readonly squad: DashboardSquad;
  readonly usage: DashboardUsagePayload | null;
  readonly agentSeries: ReadonlyMap<string, UsageSeries>;
  readonly currency: string;
  readonly caption: string;
}) {
  const agents = squad.agents ?? [];
  const headingId = `dashboard-squad-${squad.id}`;
  return (
    <section className="dashboard-section squad-block" aria-labelledby={headingId}>
      <div className="dashboard-section-head squad-block-header">
        <h2 id={headingId}>{squad.name}</h2>
        <span className="count-pill mono">{plural(agents.length, "agent")}</span>
        <Link href={`/squads/${squad.id}`} prefetch={false} className="dashboard-section-link" aria-label={`Open squad ${squad.name}`}>
          Open squad →
        </Link>
      </div>
      {agents.length > 0 ? (
        <div className="agent-tile-grid">
          {agents.map((agent) => {
            // S-426: the agent's cost over the date range (its series
            // spans the range) and its last 14 days of activity in it.
            const series = agentSeries.get(agent.id);
            return (
              <AgentTile
                key={agent.id}
                agent={agent}
                href={`/squads/${squad.id}/agents/${agent.id}`}
                costLabel={usage ? formatMoneyCents(seriesTotalCost(series), currency) : undefined}
                costCaption={caption}
                activity={usage ? activityBars(series, usage.days ?? []) : undefined}
                variant="dashboard"
              />
            );
          })}
        </div>
      ) : (
        <div className="entity-meta">No agents in this squad yet.</div>
      )}
    </section>
  );
}

// S-416: AI providers as one-line cards (status dot, name, latency · cost).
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
    <section className="dashboard-section" aria-labelledby="dashboard-providers">
      <div className="dashboard-section-head">
        <h2 id="dashboard-providers">AI providers</h2>
      </div>
      {(providers?.length ?? 0) === 0 ? (
        <EmptyState title="No providers registered" hint="Register providers in Settings → AI Models." />
      ) : (
        <ProviderTilesGrid providers={providers!} usageMap={providerUsage} currency={currency} />
      )}
    </section>
  );
}

// S-189/S3776: the tiles grid extracted from DashboardPage (cognitive
// complexity split).
function MetricGrid({
  totals,
  isAdmin,
  usage,
  currency,
  range,
  platformBudget,
}: {
  readonly totals: DashboardTotals;
  readonly isAdmin: boolean;
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly range: DateRange;
  readonly platformBudget?: AdminBudgetsPayload["platform"];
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
            <span className="is-running">
              <span className="metric-dot is-running" aria-hidden="true" />
              {totals.agentsRunning} running
            </span>
            <span className={totals.agentsError > 0 ? "is-error" : undefined}>
              <span className="metric-dot is-error" aria-hidden="true" />
              {totals.agentsError} in error
            </span>
          </span>
        }
      />
      <CostTile usage={usage} currency={currency} isAdmin={isAdmin} range={range} platformBudget={platformBudget} />
    </div>
  );
}

// CostTile: cost over the header's date range, which shows in the card's
// corner. Admins see the whole platform; the server applies the same scope
// as the rest of the dashboard.
function CostTile({
  usage,
  currency,
  isAdmin,
  range,
  platformBudget,
}: {
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly isAdmin: boolean;
  readonly range: DateRange;
  readonly platformBudget?: AdminBudgetsPayload["platform"];
}) {
  // A control plane older than S-399 sends no range; for "This month" its
  // month-to-date figure is the same number.
  const shown =
    usage?.range ??
    (usage && range.preset === "this-month" ? { from: range.from, to: range.to, cost: usage.squad_mtd_cost ?? 0 } : undefined);
  const from = shown?.from ?? range.from;
  const to = shown?.to ?? range.to;
  // The limit is monthly, so the bar shows only for "This month".
  const limit = range.preset === "this-month" ? platformBudget?.platform_monthly_limit_usd : null;
  const scope = isAdmin ? "whole platform" : "your squads";
  return (
    <MetricTile
      label="Cost"
      value={shown ? formatMoneyCents(shown.cost, currency) : "—"}
      sub={limit ? undefined : scope}
      action={from && to ? <span className="metric-aside">{formatCostRangeShort(from, to)}</span> : undefined}
    >
      {limit && platformBudget ? <PlatformLimitBar spent={platformBudget.platform_mtd_cost} limit={limit} /> : null}
    </MetricTile>
  );
}

// PlatformLimitBar: month-to-date spend against the platform monthly
// limit, "41% of the $1,000 platform limit" (Dashboard board).
function PlatformLimitBar({ spent, limit }: { readonly spent: number; readonly limit: number }) {
  const pct = Math.round((spent / limit) * 100);
  const amount = formatMoneyCents(limit).replace(/\.00$/, "");
  const over = spent > limit;
  return (
    <div className={over ? "metric-limit is-over" : "metric-limit"}>
      <div className="metric-limit-track" aria-hidden="true">
        <div className="metric-limit-fill" style={{ width: `${Math.min(100, pct)}%` }} />
      </div>
      <span className="metric-sub">
        {over ? `Over the ${amount} platform limit (${pct}%)` : `${pct}% of the ${amount} platform limit`}
      </span>
    </div>
  );
}

