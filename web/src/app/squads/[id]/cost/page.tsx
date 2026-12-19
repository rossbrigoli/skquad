"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { Loading } from "../../../../components/Loading";
import { MetricTile } from "../../../../components/MetricTile";
import { useApi } from "../../../../lib/useApi";
import { formatCost, formatTokens } from "../../../../lib/format";
import type { MeteringSummary } from "../../../../lib/api";

export default function SquadCostPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const metering = useApi<MeteringSummary>(`/squads/${squadId}/metering`, 30000);

  return (
    <>
      {/* S-416: the squad header (name, tabs) comes from AppShell. */}
      <h2 className="sr-only">Cost</h2>
      {metering.error ? (
        <div className="notice error">{metering.error}</div>
      ) : metering.loading && !metering.data ? (
        <Loading block>Loading squad usage…</Loading>
      ) : (
        <div className="metric-grid">
          <MetricTile label="Squad spend" value={formatCost(metering.data)} sub="lifetime" />
          <MetricTile label="Tokens" value={formatTokens(metering.data)} sub="input · output" />
        </div>
      )}
      <p className="field-hint">
        Per-agent spend, the daily breakdown and budgets are in{" "}
        <Link href="/costs">Cost management</Link>.
      </p>
    </>
  );
}
