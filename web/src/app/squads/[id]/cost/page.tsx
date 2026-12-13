"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { AuthGate } from "../../../../components/AuthGate";
import { AppShell } from "../../../../components/AppShell";
import { MetricTile } from "../../../../components/MetricTile";
import { useApi } from "../../../../lib/useApi";
import { formatCost, formatTokens } from "../../../../lib/format";
import type { MeteringSummary } from "../../../../lib/api";

export default function SquadCostPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const metering = useApi<MeteringSummary>(`/squads/${squadId}/metering`, 30000);

  return (
    <AuthGate>
      <AppShell>
        {/* S-416: the squad header (name, tabs) comes from AppShell. */}
        <h2 className="sr-only">Cost</h2>
        {metering.error ? (
          <div className="notice error">{metering.error}</div>
        ) : (
          <div className="metric-grid">
            <MetricTile label="Squad spend" value={metering.loading ? "…" : formatCost(metering.data)} sub="lifetime" />
            <MetricTile label="Tokens" value={metering.loading ? "…" : formatTokens(metering.data)} sub="input · output" />
          </div>
        )}
        <p className="field-hint">
          Per-agent spend, the daily breakdown and budgets are in{" "}
          <Link href="/costs">Cost Management</Link>.
        </p>
      </AppShell>
    </AuthGate>
  );
}
