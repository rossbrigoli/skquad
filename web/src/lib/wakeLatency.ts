// S-354: squad wake-latency client logic.
//
// Read-only client for GET /squads/{id}/wake-latency (control-plane S-87
// surface). The endpoint returns wake-path samples newest-first plus a
// nearest-rank percentile summary over e2e_ms (SLO: p95 < 20s). Access is
// squad-owner / platform-admin only (loadOwnedSquad), so the UI must
// degrade gracefully for plain members (403 → quiet note, not a crash).

import { apiGet } from "./api";

export type WakeLatencyEvent = {
  id: string;
  agent_id: string;
  squad_id: string;
  task_id?: string;
  wake_requested_at: string;
  cr_applied_at: string;
  container_started_at: string;
  claimed_at: string;
  queue_ms: number;
  scaleup_ms: number;
  claim_delay_ms: number;
  e2e_ms: number;
  cold_start: boolean;
};

export type WakeLatencySummary = {
  count: number;
  cold_starts: number;
  p50_e2e_ms: number;
  p95_e2e_ms: number;
  p99_e2e_ms: number;
  max_e2e_ms: number;
  p95_queue_ms: number;
  p95_scaleup_ms: number;
  p95_claim_delay_ms: number;
  slo_target_ms: number;
  slo_met: boolean;
};

export type WakeLatencyResponse = {
  since: string;
  events: WakeLatencyEvent[];
  summary: WakeLatencySummary;
};

// WakeLatencyPath is the apiGet-relative path for a squad's samples.
// limit=50 keeps the payload compact — the overview only renders the
// latest wake per agent plus the summary line.
export function wakeLatencyPath(squadId: string): string {
  return `/squads/${squadId}/wake-latency?limit=50`;
}

export function fetchWakeLatency(squadId: string, token: string): Promise<WakeLatencyResponse> {
  return apiGet<WakeLatencyResponse>(wakeLatencyPath(squadId), token);
}

// formatDurationMs renders a latency in a human scale:
// 850 → "850ms", 4200 → "4.2s", 75_500 → "1m 16s".
export function formatDurationMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) {
    return "—";
  }
  if (ms < 1000) {
    return `${Math.round(ms)}ms`;
  }
  if (ms < 60_000) {
    return `${(ms / 1000).toFixed(1)}s`;
  }
  const minutes = Math.floor(ms / 60_000);
  const seconds = Math.round((ms % 60_000) / 1000);
  return seconds > 0 ? `${minutes}m ${seconds}s` : `${minutes}m`;
}

// latestWakePerAgent reduces newest-first events to one row per agent —
// the most recent wake sample each agent produced. Input order is
// preserved (server returns newest-first), so rows read as "last wake".
export function latestWakePerAgent(
  events: readonly WakeLatencyEvent[],
): WakeLatencyEvent[] {
  const seen = new Set<string>();
  const rows: WakeLatencyEvent[] = [];
  for (const event of events) {
    if (seen.has(event.agent_id)) {
      continue;
    }
    seen.add(event.agent_id);
    rows.push(event);
  }
  return rows;
}
