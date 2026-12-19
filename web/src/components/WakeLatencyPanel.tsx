"use client";

// S-354: compact wake-latency view on the squad overview.
//
// Shows the latest wake sample per agent ("worker — 4.2s · 12 min ago")
// plus the SLO summary line (p95 vs the 20s target). Read-only, initial
// load only (no polling) with a manual refresh affordance. The endpoint
// is owner/admin-only, so a 403 degrades to a quiet note.

import { Loading } from "./Loading";
import { EmptyState } from "./EmptyState";
import { useApi } from "../lib/useApi";
import { formatRelativeTime } from "../lib/format";
import {
  formatDurationMs,
  latestWakePerAgent,
  wakeLatencyPath,
  type WakeLatencyResponse,
} from "../lib/wakeLatency";

// What the panel shows instead of the list: loading, no access, or no data.
function WakePlaceholder({ loading, failed }: { readonly loading: boolean; readonly failed: boolean }) {
  if (loading || failed) {
    return (
      <p className="entity-meta" style={{ margin: 0 }}>
        {loading ? <Loading>Loading…</Loading> : "Wake latency unavailable — owner and platform admins only."}
      </p>
    );
  }
  return (
    <EmptyState
      title="No wakes recorded yet"
      hint="Wake samples appear here after an agent container starts for a task or chat turn."
    />
  );
}

export function WakeLatencyPanel({
  squadId,
  agentName,
}: {
  readonly squadId: string;
  readonly agentName: (id?: string) => string;
}) {
  const wake = useApi<WakeLatencyResponse>(wakeLatencyPath(squadId));

  const summary = wake.data?.summary;
  const rows = latestWakePerAgent(wake.data?.events ?? []);

  return (
    <section style={{ marginTop: "var(--space-5)" }}>
      <div className="section-head">
        <h2>Wake latency</h2>
        <button
          type="button"
          className="btn btn-sm"
          onClick={() => wake.refresh()}
          disabled={wake.loading}
        >
          Refresh
        </button>
      </div>
      {wake.loading || Boolean(wake.error) || rows.length === 0 ? (
        <WakePlaceholder loading={wake.loading} failed={Boolean(wake.error)} />
      ) : (
        <>
          <div className="entity-list">
            {rows.map((event) => (
              <div key={event.id} className="entity-row">
                <div className="entity-main">
                  <span className="entity-title">{agentName(event.agent_id)}</span>
                  <span className="entity-meta">
                    {formatDurationMs(event.e2e_ms)}
                    {event.cold_start ? " · cold start" : " · warm"} ·{" "}
                    {formatRelativeTime(event.claimed_at)}
                  </span>
                </div>
              </div>
            ))}
          </div>
          {summary ? (
            <p className="entity-meta" style={{ margin: "var(--space-3) 0 0" }}>
              p95 {formatDurationMs(summary.p95_e2e_ms)} of{" "}
              {formatDurationMs(summary.slo_target_ms)} target · {summary.count} wakes ·{" "}
              {summary.cold_starts} cold · SLO {summary.slo_met ? "met" : "missed"}
            </p>
          ) : null}
        </>
      )}
    </section>
  );
}
