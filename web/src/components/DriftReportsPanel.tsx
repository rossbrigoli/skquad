"use client";

// S-353 (UI-6): Configuration drift panel (platform settings, admin only).
//
// Shows the CURRENT drift status — one row per resource × host_group
// from the latest drift check — plus a refresh button and an empty
// state. Data comes from GET /api/v1/admin/drift-reports (see
// lib/driftReports.ts); the check lane itself (`ansible-playbook
// --check`) runs in the terminal-service and never mutates hosts.
// Convergence is via re-applying the approved playbook, so this panel
// is strictly read-only.

import { useApi } from "../lib/useApi";
import { formatRelativeTime } from "../lib/format";
import {
  DRIFT_REPORTS_PATH,
  type DriftReportRow,
  type DriftReportsResponse,
  driftedRowCount,
  shortRev,
} from "../lib/driftReports";
import { Loading } from "./Loading";

function DriftChip({ row }: { row: DriftReportRow }) {
  return row.in_sync ? (
    <span className="chip chip-idle">in sync</span>
  ) : (
    <span className="chip chip-error">drifted</span>
  );
}

export function DriftReportsPanel() {
  const { data, loading, error, refresh } = useApi<DriftReportsResponse>(DRIFT_REPORTS_PATH);
  // Defensive: a degraded/mocked payload may omit the arrays entirely.
  const latest = Array.isArray(data?.latest) ? data.latest : [];
  const recentCount = Array.isArray(data?.recent) ? data.recent.length : 0;
  const drifted = driftedRowCount(data ?? null);

  return (
    <div className="card" style={{ marginBottom: "var(--space-4, 16px)" }} aria-label="Configuration drift">
      <h3>Configuration drift</h3>
      <p className="field-hint">
        Periodic <code>ansible-playbook --check</code> results for artifact-enabled SSH resources
        (check mode — nothing is mutated). A host is drifted when the approved playbook revision no
        longer matches it; re-apply the approved playbook to converge. Owners also get a daily digest
        for drifted resources.
      </p>
      {error ? (
        <p className="notice error" role="alert">
          Drift reports unavailable: {error}
        </p>
      ) : null}
      {loading && !data ? <p className="entity-meta"><Loading>Loading drift reports…</Loading></p> : null}
      {!loading && !error && latest.length === 0 ? (
        <p className="entity-meta" data-testid="drift-empty-state">
          No drift reports yet — the drift checker has not reported for any resource.
        </p>
      ) : null}
      {latest.length > 0 ? (
        <>
          <p className="metric-chip-sub" data-testid="drift-summary">
            {drifted === 0
              ? `All ${latest.length} resource / host-group check(s) in sync.`
              : `${drifted} of ${latest.length} resource / host-group check(s) drifted.`}
          </p>
          <table className="data-table">
            <thead>
              <tr>
                <th>Resource</th>
                <th>Host group</th>
                <th>Status</th>
                <th>Drifted hosts</th>
                <th>Playbook @ rev</th>
                <th>Last check</th>
              </tr>
            </thead>
            <tbody>
              {latest.map((row) => (
                <tr key={row.id}>
                  <td>{row.resource_name}</td>
                  <td>{row.host_group}</td>
                  <td>
                    <DriftChip row={row} />
                  </td>
                  <td>
                    {row.in_sync || row.drifted_hosts.length === 0 ? (
                      <span className="entity-meta">—</span>
                    ) : (
                      <span title={row.drifted_hosts.join(", ")}>{row.drifted_hosts.join(", ")}</span>
                    )}
                  </td>
                  <td className="metric-chip-sub">
                    {`${row.playbook} @ ${shortRev(row.git_rev)}`}
                  </td>
                  <td className="entity-meta">{formatRelativeTime(row.checked_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {recentCount > latest.length ? (
            <p className="metric-chip-sub">
              {recentCount} recent check(s) in history (server cap {data?.history_limit}).
            </p>
          ) : null}
        </>
      ) : null}
      <div style={{ marginTop: "var(--space-3, 12px)" }}>
        <button type="button" className="btn" onClick={refresh} disabled={loading}>
          {loading && data ? <Loading>Refreshing…</Loading> : "Refresh"}
        </button>
      </div>
    </div>
  );
}
