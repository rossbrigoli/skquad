// S-348 (UI-1): client logic for the agent "Scheduled jobs" panel.
//
// Mirrors the S-174 dead-letter pattern: pure, browser-independent
// display helpers here + thin API wrappers over the shared api helpers
// (so the panel never hand-rolls fetch and the OIDC proxy path is
// honoured). The control-plane surface is
// GET/POST/DELETE /agents/{id}/scheduled-jobs[/{jobId}[/pause|resume]].

import { apiDelete, apiGet, apiPost } from "./api";

/** Mirrors control-plane domain.ScheduledJob JSON (migration 0057). */
export type ScheduledJob = {
  id: string;
  agent_id: string;
  squad_id: string;
  title?: string;
  message: string;
  schedule_kind: "at" | "every" | "cron";
  schedule_spec: {
    at?: string;
    interval_seconds?: number;
    expression?: string;
    timezone?: string;
  };
  enabled: boolean;
  next_run_at: string;
  last_run_at?: string;
  last_run_status?: string;
  fail_count: number;
  disabled_reason?: string;
  created_by_type: string;
  created_by_id: string;
  created_at: string;
};

export type ScheduledJobsResponse = { jobs?: ScheduledJob[] };

export function listScheduledJobs(token: string, agentId: string): Promise<ScheduledJobsResponse> {
  return apiGet<ScheduledJobsResponse>(`/agents/${agentId}/scheduled-jobs`, token);
}

export function pauseScheduledJob(token: string, agentId: string, jobId: string): Promise<ScheduledJob> {
  return apiPost<ScheduledJob>(`/agents/${agentId}/scheduled-jobs/${jobId}/pause`, token, {});
}

export function resumeScheduledJob(token: string, agentId: string, jobId: string): Promise<ScheduledJob> {
  return apiPost<ScheduledJob>(`/agents/${agentId}/scheduled-jobs/${jobId}/resume`, token, {});
}

export function deleteScheduledJob(token: string, agentId: string, jobId: string): Promise<void> {
  return apiDelete(`/agents/${agentId}/scheduled-jobs/${jobId}`, token);
}

// formatInterval renders an 'every' interval as the shortest honest
// unit: 90m -> "1h 30m", 3600 -> "1h", 86400 -> "1d".
export function formatInterval(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return `${seconds}s`;
  const units: [number, string][] = [
    [86400, "d"],
    [3600, "h"],
    [60, "m"],
    [1, "s"],
  ];
  const parts: string[] = [];
  let rest = Math.floor(seconds);
  for (const [size, label] of units) {
    if (rest >= size) {
      parts.push(`${Math.floor(rest / size)}${label}`);
      rest %= size;
    }
    if (rest === 0) break;
  }
  return parts.join(" ") || `${seconds}s`;
}

// scheduleLabel is the one-line human description of a job's schedule:
//   at    -> "one-shot · 21 Oct 2026, 19:30"
//   every -> "every 1h"
//   cron  -> "cron · 0 9 * * 1-5 (Australia/Adelaide)"
export function scheduleLabel(job: ScheduledJob): string {
  switch (job.schedule_kind) {
    case "at": {
      const at = job.schedule_spec?.at;
      if (!at) return "one-shot";
      const parsed = new Date(at);
      return `one-shot · ${Number.isNaN(parsed.getTime()) ? at : parsed.toLocaleString()}`;
    }
    case "every":
      return `every ${formatInterval(job.schedule_spec?.interval_seconds ?? 0)}`;
    case "cron": {
      const expr = job.schedule_spec?.expression ?? "?";
      const tz = job.schedule_spec?.timezone;
      return tz && tz !== "UTC" ? `cron · ${expr} (${tz})` : `cron · ${expr}`;
    }
    default:
      return String(job.schedule_kind);
  }
}

// jobStatus maps enabled/disabled_reason to the panel's three states.
// A disabled job with a reason was auto-disabled by the scheduler
// (failure cap); without a reason the owner paused it.
export function jobStatus(job: ScheduledJob): "active" | "paused" | "auto-disabled" {
  if (job.enabled) return "active";
  return job.disabled_reason ? "auto-disabled" : "paused";
}

export function scheduledJobsIsEmpty(data: ScheduledJobsResponse | null): boolean {
  return (data?.jobs ?? []).length === 0;
}

// lastFireLabel describes the most recent fire for the row's status
// line: "fired 21 Oct, 09:00 · ok" / "… · failed x2: <reason>".
export function lastFireLabel(job: ScheduledJob): string {
  if (!job.last_run_at) return "never fired";
  const parsed = new Date(job.last_run_at);
  const when = Number.isNaN(parsed.getTime()) ? job.last_run_at : parsed.toLocaleString();
  const failed = job.last_run_status && job.last_run_status !== "fired";
  const suffix = failed ? ` · ${job.last_run_status} (fail x${job.fail_count})` : " · ok";
  return `fired ${when}${suffix}`;
}
