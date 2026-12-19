"use client";

// The dashboard response scopes the team and metrics to the caller.
// Only cost and usage follow the date range. Health and team status are live.

import { useState } from "react";
import Link from "next/link";
import { modelGuidance, useAgentModelAccess } from "../../components/AgentModelSetup";
import { BarChart } from "../../components/BarChart";
import { Loading } from "../../components/Loading";
import { MetricTile } from "../../components/MetricTile";
import { IconBoard, IconCalendar, IconCloud, IconRobot, IconSquads, IconUser } from "../../components/icons";
import { ProviderTilesGrid } from "../../components/ProviderTiles";
import { NeedsAttention, PlatformServices, RecentErrors, StorageCard } from "../../components/PlatformHealth";
import { ModeToggle, SourceToggle } from "../../components/ChartToggles";
import { DateRangePicker, rangeIsValid, type DateRange } from "../../components/DateRangePicker";
import { useApi } from "../../lib/useApi";
import { useAuth } from "../../lib/auth";
import { TeamOverview } from "./TeamOverview";
import styles from "./Dashboard.module.css";
import { formatCompact, formatMoneyCents, plural } from "../../lib/format";
import {
  buildStackedChart,
  providerUsageMap,
  type ChartMode,
  type ChartSource,
  type DashboardUsagePayload,
} from "../../lib/usage";
import type { AdminBudgetsPayload } from "../../lib/costs";
import {
  attentionTiles,
  blockedTaskCount,
  monthPace,
  nearLimit,
  type DashboardHealthPayload,
} from "../../lib/dashboardHealth";
import {
  costRangeFor,
  dashboardTotals,
  formatCostRangeShort,
  type DashboardPayload,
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
// S-426: the date range drives the whole page: the Cost card, the chart
// and the provider cards. The server's echo wins; while
// a custom range is incomplete the last request's range still shows.
function usageLabels(
  usage: DashboardUsagePayload | null | undefined,
  range: DateRange,
  source: ChartSource,
): { seriesNoun: string; rangeLabel: string } {
  const seriesCount = (source === "agents" ? usage?.by_agent : usage?.by_squad)?.length ?? 0;
  const seriesNoun = plural(seriesCount, source === "agents" ? "agent" : "squad");
  const shownRange = usage?.range ?? (rangeIsValid(range) ? { from: range.from, to: range.to } : null);
  if (!shownRange) {
    return { seriesNoun, rangeLabel: "last 30 days" };
  }
  return { seriesNoun, rangeLabel: formatCostRangeShort(shownRange.from, shownRange.to) };
}

// budgetsNearLimit counts the budgets at or over 80% used: an admin's
// every user's, a member their own (0 or 1).
function budgetsNearLimit(
  isAdmin: boolean,
  adminUsers: AdminBudgetsPayload["users"] | undefined,
  ownBudget: DashboardHealthPayload["budget"],
): number {
  if (isAdmin) return (adminUsers ?? []).filter((b) => nearLimit(b)).length;
  return nearLimit(ownBudget) ? 1 : 0;
}

export default function DashboardPage() {
  const { data, loading, error } = useApi<DashboardPayload>("/dashboard", POLL_MS);
  const [range, setRange] = useState<DateRange>(() => ({ preset: "this-month", ...costRangeFor("this-month", new Date()) }));
  const rangeQuery = rangeIsValid(range) ? `&from=${range.from}&to=${range.to}` : "";
  const { data: usage, error: usageError } = useApi<DashboardUsagePayload>(`/dashboard/usage?days=30${rangeQuery}`, POLL_MS);
  // S-431: platform health. An older API answers 404: the new sections
  // stay hidden and no error shows.
  const { data: health, error: healthError, errorStatus: healthStatus } = useApi<DashboardHealthPayload>("/dashboard/health", POLL_MS);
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
  const { data: budgets, error: budgetError } = useApi<AdminBudgetsPayload>(isAdmin ? "/admin/budgets" : "", POLL_MS);
  const missingBudget = isAdmin && !budgets;
  const { seriesNoun, rangeLabel } = usageLabels(usage, range, source);
  // Rendered on every poll, so relative times stay current.
  // eslint-disable-next-line react-hooks/purity -- intentional: the poll re-render is what ages the times.
  const now = Date.now();
  const tiles = attentionTiles({
    isAdmin,
    blockedTasks: blockedTaskCount(data?.squads),
    agentsInError: totals.agentsError,
    health: health ?? null,
    budgetsNearLimit: budgetsNearLimit(isAdmin, budgets?.users, health?.budget),
  }).filter((tile) => !missingBudget || tile.id !== "budget");

  return (
    <div className={`dashboard ${styles.dashboard}`}>
      <div className="page-head">
        <h1 className="page-title">Dashboard</h1>
        {data ? (
          <span className="page-head-sub">
            {isAdmin ? "Platform admin" : "Your squads and the ones shared with you"}
          </span>
        ) : null}
        <div className="page-head-actions">
          <DateRangePicker range={range} onChange={setRange} label="Date range" />
        </div>
      </div>
      {error ? <div className="notice error">{error}</div> : null}
      {usageError ? <div className="notice error">Usage series unavailable: {usageError}</div> : null}
      {healthError && healthStatus !== 404 ? <div className="notice error">Platform health unavailable. {healthError}</div> : null}
      {budgetError ? <div className="notice error">Budget check unavailable. {budgetError}</div> : null}
      {loading && !data ? (
        <Loading block hint="Checking services, squads, costs and providers.">Loading your dashboard…</Loading>
      ) : data ? (
        <>
          {totals.agents === 0 ? <FirstAgentSetup dashboard={data} /> : null}
          {totals.agents > 0 && data.providers.length === 0 ? (
            <ProviderSetup isAdmin={isAdmin} agents={totals.agents} />
          ) : null}
          <MetricGrid
            totals={totals}
            isAdmin={isAdmin}
            usage={usage}
            currency={currency}
            range={range}
            platformBudget={budgets?.platform}
            health={health}
          />

          {health ? (
            <NeedsAttention
              tiles={tiles}
              checksIncomplete={missingBudget}
              scopeNote={isAdmin ? undefined : "In your squads"}
            />
          ) : null}
          {data.providers.length > 0 ? (
            <section className="dashboard-section" aria-labelledby="dashboard-providers">
              <div className="dashboard-section-head">
                <h2 id="dashboard-providers">AI providers</h2>
                {isAdmin ? <Link className="dashboard-section-link" href="/settings?tab=ai-models">Manage providers →</Link> : null}
              </div>
              <ProviderTilesGrid providers={data.providers} usageMap={providerUsage} currency={currency} />
            </section>
          ) : null}
          <div className={styles.pair}>
            {data.squads.length > 0 ? <TeamOverview squads={data.squads} /> : null}
            <section className={`card ${styles.usage}`} aria-labelledby="dashboard-usage">
              <div className="dashboard-section-head">
                <h2 id="dashboard-usage">Daily usage</h2>
                <span className="dashboard-section-sub">
                  {rangeLabel}{usageChart.hasData ? ` · ${seriesNoun}` : ""}
                </span>
              </div>
              <div className="chart-toggles">
                <SourceToggle source={source} onChange={setSource} />
                <ModeToggle mode={mode} onChange={setMode} />
              </div>
              <UsagePlot
                model={usageChart}
                mode={mode}
                formatValue={formatValue}
                available={!!usage}
                error={!!usageError}
                caption={`${usageChart.all.length === 1 ? usageChart.all[0].name : seriesNoun} · ${rangeLabel}`}
              />
            </section>
          </div>

          {health ? (
            <>
              <PlatformServices services={health.services} checkedAt={health.checked_at} now={now} />
              <div className={styles.pair}>
                {health.storage ? <StorageCard storage={health.storage} /> : null}
                <RecentErrors errors={health.recent_errors} showAuditLink={isAdmin} now={now} />
              </div>
            </>
          ) : null}
        </>
      ) : null}
    </div>
  );
}

function FirstAgentSetup({ dashboard }: { readonly dashboard: DashboardPayload }) {
  const { user } = useAuth();
  const owned = dashboard.squads.filter((squad) => user && squad.owner_id === user.id);
  const access = useAgentModelAccess();
  const guidance = modelGuidance(access);
  const first = owned.length === 1 ? owned[0] : null;
  const agentLink = first ? `/squads/${first.id}?newAgent=1` : "/squads";
  const modelLink = first ? `/squads/${first.id}?newAgent=model` : access.status === "grant" ? "/settings?tab=users" : "/settings?tab=ai-models";
  const hint = first ? `Add an agent to ${first.name}. You can connect AI now or later.` : "Choose which squad will own your first agent.";
  const steps = [
    { label: "Create a squad", done: owned.length > 0 },
    { label: "Add an agent", done: false },
    { label: "Connect AI for chat and tasks", done: false },
  ];
  const current = steps.findIndex((step) => !step.done);
  return (
    <section className={`card ${styles.setup}`} aria-labelledby="setup-title">
      <div>
        <h2 id="setup-title">Set up your first agent</h2>
        <ol className={styles.steps}>
          {steps.map((step, index) => (
            <li key={step.label} aria-current={current === index ? "step" : undefined} className={step.done ? styles.done : undefined}>
              <span aria-hidden="true">{step.done ? "✓" : index + 1}</span>
              {step.done ? <span className="sr-only">Completed </span> : null}
              {step.label}
            </li>
          ))}
        </ol>
        <p role="status">{owned.length ? hint : "Give your team a name and a shared goal."}</p>
      </div>
      <div className={styles.actions}>
        {owned.length ? (
          <Link className="btn btn-primary" href={agentLink}>{first ? "Add first agent" : "Choose a squad"}</Link>
        ) : (
          <Link className="btn btn-primary" href="/squads?newSquad=1">Create squad</Link>
        )}
        {owned.length > 0 && guidance?.label ? (
          guidance.retry ? (
            <button className="btn" type="button" onClick={access.refresh} disabled={access.checkState === "checking"}>
              {access.checkState === "checking" ? <Loading>{guidance.label}</Loading> : guidance.label}
            </button>
          ) : <Link className="btn" href={modelLink}>{guidance.label}</Link>
        ) : null}
      </div>
    </section>
  );
}

function ProviderSetup({ isAdmin, agents }: { readonly isAdmin: boolean; readonly agents: number }) {
  const who = agents === 1 ? "your agent" : `each of your ${agents} agents`;
  return (
    <section className={`card ${styles.providerSetup}`} aria-labelledby="dashboard-providers">
      <span className={styles.cloud}><IconCloud size={20} /></span>
      <div>
        <h2 id="dashboard-providers">No AI provider connected</h2>
        <p>{isAdmin
          ? `To start running tasks, connect a provider and choose a model for ${who}.`
          : "Ask a platform admin to connect a provider and grant you access to a model."}</p>
      </div>
      {isAdmin ? (
        <Link className="btn btn-primary" href="/settings?tab=ai-models">
          Connect provider <span aria-hidden="true">→</span>
        </Link>
      ) : null}
    </section>
  );
}

function UsagePlot({
  model,
  mode,
  formatValue,
  available,
  error,
  caption,
}: {
  readonly model: UsageCharts["agents"];
  readonly mode: ChartMode;
  readonly formatValue: (n: number) => string;
  readonly available: boolean;
  readonly error: boolean;
  readonly caption: string;
}) {
  if (model.hasData) {
    return (
      <div className={styles.plot}>
        <BarChart model={model} formatValue={formatValue} height={190} maxDayLabels={4} />
      </div>
    );
  }
  if (!available) {
    return <div className={styles.noUsage}>{error ? "Usage unavailable" : <Loading>Loading usage…</Loading>}</div>;
  }
  return (
    <div className={styles.noUsage} role="status">
      <IconBoard size={20} />
      <strong>{mode === "tokens" ? "No token usage recorded" : "No costs recorded"}</strong>
      <span>{caption}</span>
    </div>
  );
}

// Active users come from health. Older servers only send the platform total.
function MetricGrid({
  totals,
  isAdmin,
  usage,
  currency,
  range,
  platformBudget,
  health,
}: {
  readonly totals: DashboardTotals;
  readonly isAdmin: boolean;
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly range: DateRange;
  readonly platformBudget?: AdminBudgetsPayload["platform"];
  readonly health: DashboardHealthPayload | null;
}) {
  const users = health?.users;
  const userCount = users?.total ?? usage?.platform?.users;
  return (
    <div className="metric-grid">
      <MetricTile
        label="Agents"
        action={<IconRobot />}
        value={totals.agents}
        attention={totals.agentsError > 0}
        sub={
          <span className="metric-counts">
            {totals.agentsIdle > 0 ? <span>{totals.agentsIdle} idle · </span> : null}
            <span className={totals.agentsRunning > 0 ? "is-running" : undefined}>{totals.agentsRunning} running</span>
            {totals.agentsError > 0 ? <span className="is-error"> · {totals.agentsError} in error</span> : null}
          </span>
        }
      />
      <MetricTile
        label="Squads"
        action={<IconSquads />}
        value={totals.squads}
        sub={totals.tasks > 0 ? plural(totals.tasks, "task") : "No tasks yet"}
      />
      {isAdmin && userCount !== undefined ? (
        <MetricTile
          label="Users"
          action={<IconUser />}
          value={userCount}
          sub={users ? `${users.active} active in the last ${users.window_minutes} min` : "On the platform"}
        />
      ) : null}
      <CostTile
        usage={usage}
        currency={currency}
        isAdmin={isAdmin}
        range={range}
        platformBudget={platformBudget}
        ownBudget={health?.budget ?? undefined}
      />
    </div>
  );
}

// CostTile: cost over the header's date range. Admins see the whole
// platform. The server applies the same scope
// as the rest of the dashboard. For "This month" the bar shows the monthly
// limit (the platform's for admins, the member's own budget otherwise) and
// S-431 adds where the month is heading at the current pace.
function CostTile({
  usage,
  currency,
  isAdmin,
  range,
  platformBudget,
  ownBudget,
}: {
  readonly usage: DashboardUsagePayload | null;
  readonly currency: string;
  readonly isAdmin: boolean;
  readonly range: DateRange;
  readonly platformBudget?: AdminBudgetsPayload["platform"];
  readonly ownBudget?: DashboardHealthPayload["budget"];
}) {
  // A control plane older than S-399 sends no range; for "This month" its
  // month-to-date figure is the same number.
  const shown =
    usage?.range ??
    (usage && range.preset === "this-month" ? { from: range.from, to: range.to, cost: usage.squad_mtd_cost ?? 0 } : undefined);
  const from = shown?.from ?? range.from;
  const to = shown?.to ?? range.to;
  // The limit is monthly, so the bar shows only for "This month".
  const thisMonth = range.preset === "this-month";
  const limitBar = thisMonth ? costLimit(isAdmin, platformBudget, ownBudget) : null;
  return (
    <MetricTile
      label="Cost"
      value={shown ? formatMoneyCents(shown.cost, currency) : "—"}
      sub={from && to ? <span className="metric-aside">{formatCostRangeShort(from, to)}</span> : undefined}
      action={<IconCalendar size={16} />}
    >
      {limitBar ? <LimitBar {...limitBar} /> : null}
    </MetricTile>
  );
}

type LimitBarProps = { readonly spent: number; readonly limit: number; readonly noun: string };

// costLimit picks the Cost card's monthly limit: the platform limit for
// admins, the member's own budget otherwise. Null when none is set.
function costLimit(
  isAdmin: boolean,
  platformBudget?: AdminBudgetsPayload["platform"],
  ownBudget?: DashboardHealthPayload["budget"],
): LimitBarProps | null {
  if (isAdmin) {
    const limit = platformBudget?.platform_monthly_limit_usd;
    return limit && platformBudget ? { spent: platformBudget.platform_mtd_cost, limit, noun: "platform limit" } : null;
  }
  const limit = ownBudget?.monthly_budget_usd;
  return limit && ownBudget ? { spent: ownBudget.mtd_cost, limit, noun: "monthly budget" } : null;
}

// LimitBar: month-to-date spend against a monthly limit, "41% of the
// $1,000 platform limit · on pace for $918" (Dashboard board). The pace
// turns amber when it would pass the limit.
function LimitBar({ spent, limit, noun }: LimitBarProps) {
  const pct = Math.round((spent / limit) * 100);
  const amount = formatMoneyCents(limit).replace(/\.00$/, "");
  const over = spent > limit;
  const pace = monthPace(spent, new Date());
  const paceOver = pace > limit;
  const paceText = `on pace for ${formatMoneyCents(pace).replace(/\.00$/, "")}`;
  const whose = noun === "platform limit" ? "the" : "your";
  return (
    <div className={over ? "metric-limit is-over" : "metric-limit"}>
      <div className="metric-limit-track" aria-hidden="true">
        <div className="metric-limit-fill" style={{ width: `${Math.min(100, pct)}%` }} />
      </div>
      <span className="metric-sub">
        {over ? `Over ${whose} ${amount} ${noun} (${pct}%)` : `${pct}% of ${whose} ${amount} ${noun}`}
        {" · "}
        <span className={paceOver ? "metric-pace is-over" : "metric-pace"}>{paceText}</span>
      </span>
    </div>
  );
}
