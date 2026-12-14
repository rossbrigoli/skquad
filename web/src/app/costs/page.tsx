"use client";

// S-224 (S-203 WP2): Cost Management page. Renamed from "Costs" and
// rebuilt around the WP1 cost-summary + budget APIs.
//
// Tab "Cost" (everyone): running/total/MTD metric tiles, a daily cost
// stacked-bar chart switchable between squad / agent / model / provider
// groupings (reuses the dashboard BarChart + buildStackedChart), and a
// current-month-vs-my-budget bar. The backend scopes everything — the
// UI renders exactly what GET /costs/summary returns for the caller.
//
// Tab "Budget" (platform_admin only): platform knobs (default budget for
// new users, global max, optional platform-wide monthly limit) and a
// per-user budget editor with MTD spend. Non-admins never see the tab
// button and the content render is gated again as defence in depth
// (same pattern as Settings).
//
// S-400 (UI v3): money to 2 decimals; the daily chart lists every series
// beside it (idle ones too); Resource usage is a heatmap of calls per agent
// and resource with full names, plus a ranked table; the Budget tab has one
// Save.
//
// S-416 (Costs board): a date-range button beside the title drives the
// first card and the daily chart; three cards (the month or range so far,
// the month's projection at the last 7 days' rate, the platform limit or
// the caller's budget); the chart and its series list share one framed
// box; Resource usage explains the heatmap and ranks resources with a
// calls bar.

import { useCallback, useEffect, useMemo, useState } from "react";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { BarChart } from "../../components/BarChart";
import { SegmentedToggle } from "../../components/ChartToggles";
import { DateRangePicker, rangeIsValid, type DateRange } from "../../components/DateRangePicker";
import { EmptyState } from "../../components/EmptyState";
import { MetricTile } from "../../components/MetricTile";
import { AdminBudgetPanel } from "../../components/AdminBudgetPanel";
import { useAuth } from "../../lib/auth";
import { isPlatformAdmin } from "../../lib/aimodels";
import { apiGet } from "../../lib/api";
import { costRangeFor, formatCostRangeShort } from "../../lib/dashboard";
import { formatMoneyCents, orText } from "../../lib/format";
import { ResourceHeatmap } from "../../components/ResourceHeatmap";
import { buildStackedChart } from "../../lib/usage";
import {
  buildResourceHeatmap,
  listResourceMeteringPath,
  meteringWindowForRange,
  parseResourceAgentRows,
  parseResourceMeteringRows,
  rankResources,
  type RankedResource,
} from "../../lib/resourceMetering";
import { useApi } from "../../lib/useApi";
import {
  COST_GROUP_SOURCES,
  costCards,
  costGroupNoun,
  resolveCostTab,
  seriesForSource,
  type AdminBudgetsPayload,
  type CostCard,
  type CostGroupSource,
  type CostSummaryPayload,
} from "../../lib/costs";

const POLL_MS = 60_000;
const WINDOW_DAYS = 30;

// TabButton mirrors the Settings page tab control so both pages read as
// one app (S-126 styling).
function TabButton({ active, label, onClick }: { readonly active: boolean; readonly label: string; readonly onClick: () => void }) {
  return (
    <button type="button" className={active ? "active" : ""} onClick={onClick}>
      {label}
    </button>
  );
}

function CostCardTile({ card }: { readonly card: CostCard }) {
  return (
    <MetricTile
      label={card.label}
      value={card.value}
      attention={card.attention}
      sub={card.meter ? undefined : card.sub}
      action={card.aside ? <span className="metric-aside">{card.aside}</span> : undefined}
    >
      {card.meter ? (
        <div className={card.meter.over ? "metric-limit is-over" : "metric-limit"}>
          <div className="metric-limit-track" aria-hidden="true">
            <div className="metric-limit-fill" style={{ width: `${card.meter.pct}%` }} />
          </div>
          <span className="metric-sub">{card.sub}</span>
        </div>
      ) : null}
    </MetricTile>
  );
}

function CostTabContent({
  summary,
  range,
  source,
  onSourceChange,
  isAdmin,
  platform,
}: {
  readonly summary: CostSummaryPayload;
  readonly range: DateRange;
  readonly source: CostGroupSource;
  readonly onSourceChange: (source: CostGroupSource) => void;
  readonly isAdmin: boolean;
  readonly platform?: AdminBudgetsPayload["platform"] | null;
}) {
  const currency = summary.currency ?? "USD";
  const money = (n: number) => formatMoneyCents(n, currency);
  const series = seriesForSource(summary, source);
  const model = buildStackedChart(summary.days ?? [], series, "cost");
  const dayCount = summary.days?.length ?? 0;
  const cards = costCards({
    summary,
    range,
    today: new Date(),
    isAdmin,
    platform,
    money,
    shortRange: formatCostRangeShort,
  });

  return (
    <>
      <div className="metric-grid metric-grid-3">
        {cards.map((card) => (
          <CostCardTile key={card.label} card={card} />
        ))}
      </div>

      <section className="dashboard-section" aria-labelledby="costs-daily">
        <div className="dashboard-section-head">
          <h2 id="costs-daily">Daily cost</h2>
          <div className="chart-toggles">
            <SegmentedToggle label="Group by" value={source} options={COST_GROUP_SOURCES} onChange={onSourceChange} />
          </div>
        </div>
        <BarChart
          model={model}
          formatValue={money}
          legend="side"
          height={220}
          listHead={{
            title: `${series.length === 1 ? "" : "All "}${series.length} ${costGroupNoun(source, series.length)}`,
            note: `${dayCount} ${dayCount === 1 ? "day" : "days"}`,
          }}
        />
      </section>

      {isAdmin ? <ResourceMeteringSection range={range} /> : null}
    </>
  );
}

// windowStartIso: midnight UTC, WINDOW_DAYS - 1 days ago, so the window
// matches the chart's day axis and the request path stays stable all day.
function windowStartIso(now: Date): string {
  const start = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate() - (WINDOW_DAYS - 1)));
  return start.toISOString().replace(".000Z", "Z");
}

// billingLabel: "Not metered", or the per-call price the window's calls
// were billed at ("$0.02 / call"). A deleted resource's setting went with
// it.
function billingLabel(row: RankedResource, money: (n: number) => string): string {
  if (!row.name) return "—";
  if (!row.metered) return "Not metered";
  if (row.calls <= 0 || row.cost <= 0) return "Free";
  const price = row.cost / row.calls;
  return price < 0.01 ? `$${price.toFixed(4)} / call` : `${money(price)} / call`;
}

// meteringWindow (S-426): the page's date range as a metering window, or
// the last WINDOW_DAYS days while a custom range is incomplete.
function meteringWindow(range: DateRange, fallbackSince: string): { since: string; until?: string; label: string } {
  if (!rangeIsValid(range)) return { since: fallbackSince, label: `the last ${WINDOW_DAYS} days` };
  return { ...meteringWindowForRange(range.from, range.to), label: formatCostRangeShort(range.from, range.to) };
}

// ResourceMeteringSection (S-269, S-400, S-416): which agents call which
// resources, and what that costs. Platform-admin surface. Non-metered
// resources bill an explicit 0 for every call. S-426: it covers the page's
// date range, like the cards and the chart.
function ResourceMeteringSection({ range }: { readonly range: DateRange }) {
  const fallbackSince = useMemo(() => windowStartIso(new Date()), []);
  const span = meteringWindow(range, fallbackSince);
  const metering = useApi<unknown>(listResourceMeteringPath(span.since, undefined, true, span.until));
  const rows = parseResourceMeteringRows(metering.data);
  const agentRows = parseResourceAgentRows(metering.data);
  const heat = buildResourceHeatmap(rows, agentRows);
  const ranked = rankResources(rows, agentRows);
  const currency = orText(rows.find((r) => r.currency)?.currency, "USD");
  const money = (n: number) => formatMoneyCents(n, currency);
  const most = ranked.reduce((m, r) => Math.max(m, r.calls), 0);

  if (metering.loading && !metering.data) {
    return null;
  }
  return (
    <section className="dashboard-section" aria-labelledby="resource-usage-title">
      <div className="costs-section-intro">
        <h2 id="resource-usage-title">Resource usage</h2>
        <p>
          How many calls each agent made to each resource, {span.label}. Stronger shades mean more calls; empty cells
          mean none.
        </p>
      </div>
      {metering.error ? <div className="notice error">{metering.error}</div> : null}
      {rows.length === 0 ? (
        <EmptyState title="No resource usage" hint={`No registered resource was called in ${span.label}.`} />
      ) : (
        <>
          {heat.agents.length > 0 ? <ResourceHeatmap heat={heat} windowLabel={span.label} /> : null}
          <div className="table-frame">
            <table className="data-table resource-rank-table">
              <thead>
                <tr>
                  <th scope="col">Resource</th>
                  <th scope="col">Calls</th>
                  <th scope="col">Used by</th>
                  <th scope="col">Billing</th>
                  <th scope="col" className="num">
                    Cost
                  </th>
                </tr>
              </thead>
              <tbody>
                {ranked.map((row) => (
                  <tr key={row.resourceId}>
                    <th scope="row">
                      <span className="resource-rank-name">{row.name || "Deleted resource"}</span>
                      <span className="resource-rank-type">{row.typeName}</span>
                    </th>
                    <td>
                      <div className="calls-bar">
                        <div className="calls-bar-track" aria-hidden="true">
                          <div
                            className="calls-bar-fill"
                            style={{ width: `${most > 0 ? Math.max(1, (row.calls / most) * 100) : 0}%` }}
                          />
                        </div>
                        <span className="calls-bar-count">{row.calls.toLocaleString("en-US")}</span>
                      </div>
                    </td>
                    <td>{row.agents === 1 ? "1 agent" : `${row.agents} agents`}</td>
                    <td>{billingLabel(row, money)}</td>
                    <td className="num mono">{money(row.cost)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  );
}

export default function CostsPage() {
  const { token, authed, user } = useAuth();
  const isAdmin = isPlatformAdmin(user?.role);
  const [tab, setTab] = useState<"cost" | "budget">("cost");
  const activeTab = resolveCostTab(tab, isAdmin);
  const [summary, setSummary] = useState<CostSummaryPayload | null>(null);
  const [source, setSource] = useState<CostGroupSource>("squads");
  const [range, setRange] = useState<DateRange>(() => ({ preset: "this-month", ...costRangeFor("this-month", new Date()) }));
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  // The platform limit card (admins; the endpoint is admin-only too).
  const { data: budgets } = useApi<AdminBudgetsPayload>(isAdmin ? "/admin/budgets" : "", POLL_MS);
  const rangeQuery = rangeIsValid(range) ? `&from=${range.from}&to=${range.to}` : "";

  const load = useCallback(async () => {
    try {
      const data = await apiGet<CostSummaryPayload>(`/costs/summary?days=${WINDOW_DAYS}${rangeQuery}`, token);
      setSummary(data);
      setError("");
    } catch (err) {
      setError(err instanceof Error ? err.message : "cost summary fetch failed");
    } finally {
      setLoading(false);
    }
  }, [token, rangeQuery]);

  useEffect(() => {
    if (!authed) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setLoading(false);
      return;
    }
    let active = true;
    const tick = () => {
      if (active) load().catch(() => undefined);
    };
    load().catch(() => undefined);
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") tick();
    }, POLL_MS);
    return () => {
      active = false;
      window.clearInterval(timer);
    };
  }, [token, authed, load]);

  function renderTabContent() {
    if (activeTab !== "cost") {
      return isAdmin ? <AdminBudgetPanel token={token} /> : null;
    }
    if (loading && !summary) {
      return <EmptyState title="Crunching numbers…" hint="Aggregating metering across your squads." />;
    }
    return summary ? (
      <CostTabContent
        summary={summary}
        range={range}
        source={source}
        onSourceChange={setSource}
        isAdmin={isAdmin}
        platform={budgets?.platform}
      />
    ) : null;
  }

  return (
    <AuthGate>
      <AppShell>
        <div className="dashboard costs-page">
          <div className="costs-head">
            <div className="page-head">
              <h1 className="page-title">Cost management</h1>
              {activeTab === "cost" ? (
                <div className="page-head-actions">
                  <DateRangePicker range={range} onChange={setRange} label="Cost range" />
                </div>
              ) : null}
            </div>
            <div className="tabs">
              <TabButton active={activeTab === "cost"} label="Cost" onClick={() => setTab("cost")} />
              {isAdmin ? (
                <TabButton active={activeTab === "budget"} label="Budget" onClick={() => setTab("budget")} />
              ) : null}
            </div>
          </div>
          {error ? <div className="notice error">{error}</div> : null}
          {renderTabContent()}
        </div>
      </AppShell>
    </AuthGate>
  );
}
