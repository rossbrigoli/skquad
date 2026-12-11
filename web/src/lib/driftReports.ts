// S-353 (UI-6): artifact drift reports browse surface.
//
// The terminal-service drift CronJob runs `ansible-playbook --check`
// per ssh-resource host_group and POSTs reports to the control-plane;
// owners only ever got the daily digest inbox message. This lib wraps
// the platform-admin read endpoint GET /api/v1/admin/drift-reports:
// `latest` is the current status (one row per resource × host_group),
// `recent` the newest-first history (server-capped).

import { apiGet } from "./api";

export type DriftReportRow = {
  id: string;
  resource_id: string;
  resource_name: string;
  host_group: string;
  playbook: string;
  git_rev: string;
  checked_at: string;
  drifted_hosts: string[];
  in_sync: boolean;
};

export type DriftReportsResponse = {
  latest: DriftReportRow[];
  recent: DriftReportRow[];
  history_limit: number;
};

export const DRIFT_REPORTS_PATH = "/admin/drift-reports";

export async function fetchDriftReports(token: string): Promise<DriftReportsResponse> {
  return apiGet<DriftReportsResponse>(DRIFT_REPORTS_PATH, token);
}

// driftedRowCount counts current-status rows that are OFF the approved
// state — drives the section's summary line. Defensive against partial
// payloads (a mocked or degraded API may omit the arrays).
export function driftedRowCount(resp: DriftReportsResponse | null): number {
  if (!resp || !Array.isArray(resp.latest)) return 0;
  return resp.latest.filter((row) => !row.in_sync).length;
}

// shortRev shortens a 40-char git SHA for display.
export function shortRev(rev: string): string {
  return rev.length > 12 ? rev.slice(0, 7) : rev;
}
