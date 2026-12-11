// S-348: pure-helper tests for the scheduled-jobs client lib —
// interval formatting, per-kind schedule labels, status mapping and
// last-fire labels. API wrappers are thin apiGet/apiPost passthroughs
// covered by the panel jsdom test.
import { describe, expect, it } from "vitest";

import {
  formatInterval,
  jobStatus,
  lastFireLabel,
  scheduleLabel,
  scheduledJobsIsEmpty,
  type ScheduledJob,
} from "./scheduledJobs";

function job(overrides: Partial<ScheduledJob> = {}): ScheduledJob {
  const base: ScheduledJob = {
    id: "job-00000001",
    agent_id: "ag-1",
    squad_id: "sq-1",
    message: "run the nightly report",
    schedule_kind: "every",
    schedule_spec: { interval_seconds: 3600 },
    enabled: true,
    next_run_at: "2026-12-11T03:00:00Z",
    fail_count: 0,
    created_by_type: "agent",
    created_by_id: "ag-1",
    created_at: "2026-12-10T01:00:00Z",
  };
  return Object.assign(base, overrides);
}

describe("formatInterval", () => {
  it("renders the shortest honest units", () => {
    expect(formatInterval(3600)).toBe("1h");
    expect(formatInterval(5400)).toBe("1h 30m");
    expect(formatInterval(86400)).toBe("1d");
    expect(formatInterval(90)).toBe("1m 30s");
    expect(formatInterval(45)).toBe("45s");
  });

  it("passes through nonsense", () => {
    expect(formatInterval(0)).toBe("0s");
    expect(formatInterval(-3)).toBe("-3s");
  });
});

describe("scheduleLabel", () => {
  it("labels every/cron/at schedules", () => {
    expect(scheduleLabel(job())).toBe("every 1h");
    expect(
      scheduleLabel(
        job({ schedule_kind: "cron", schedule_spec: { expression: "0 9 * * 1-5", timezone: "Australia/Adelaide" } }),
      ),
    ).toBe("cron · 0 9 * * 1-5 (Australia/Adelaide)");
    expect(
      scheduleLabel(job({ schedule_kind: "cron", schedule_spec: { expression: "0 9 * * *", timezone: "UTC" } })),
    ).toBe("cron · 0 9 * * *");
    const at = job({ schedule_kind: "at", schedule_spec: { at: "2026-10-21T19:30:00+10:30" } });
    expect(scheduleLabel(at)).toMatch(/^one-shot · /);
    expect(scheduleLabel(job({ schedule_kind: "at", schedule_spec: {} }))).toBe("one-shot");
  });
});

describe("jobStatus", () => {
  it("maps enabled/reason to active/paused/auto-disabled", () => {
    expect(jobStatus(job())).toBe("active");
    expect(jobStatus(job({ enabled: false }))).toBe("paused");
    expect(jobStatus(job({ enabled: false, disabled_reason: "auto-disabled after 5 failures" }))).toBe(
      "auto-disabled",
    );
  });
});

describe("lastFireLabel", () => {
  it("covers never-fired, ok and failed outcomes", () => {
    expect(lastFireLabel(job())).toBe("never fired");
    expect(lastFireLabel(job({ last_run_at: "2026-12-11T02:00:00Z", last_run_status: "fired" }))).toMatch(
      /fired .* · ok/,
    );
    expect(
      lastFireLabel(job({ last_run_at: "2026-12-11T02:00:00Z", last_run_status: "error", fail_count: 2 })),
    ).toMatch(/· error \(fail x2\)/);
  });
});

describe("scheduledJobsIsEmpty", () => {
  it("treats null and empty lists as empty", () => {
    expect(scheduledJobsIsEmpty(null)).toBe(true);
    expect(scheduledJobsIsEmpty({})).toBe(true);
    expect(scheduledJobsIsEmpty({ jobs: [] })).toBe(true);
    expect(scheduledJobsIsEmpty({ jobs: [job()] })).toBe(false);
  });
});

// Coverage completion (post-merge gate): exercise the API wrappers as
// passthroughs (paths + verbs) and the remaining label branches.
import { vi } from "vitest";
import * as api from "./api";

vi.mock("./api", () => ({
  apiGet: vi.fn(async () => ({ jobs: [] })),
  apiPost: vi.fn(async () => ({ ok: true })),
  apiDelete: vi.fn(async () => undefined),
}));

describe("api wrappers", () => {
  it("hits the documented user-auth paths", async () => {
    await lib.listScheduledJobs("tok", "ag-1");
    expect(api.apiGet).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs", "tok");
    await lib.pauseScheduledJob("tok", "ag-1", "j1");
    expect(api.apiPost).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs/j1/pause", "tok", {});
    await lib.resumeScheduledJob("tok", "ag-1", "j1");
    expect(api.apiPost).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs/j1/resume", "tok", {});
    await lib.deleteScheduledJob("tok", "ag-1", "j1");
    expect(api.apiDelete).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs/j1", "tok");
  });
});

import * as lib from "./scheduledJobs";

describe("scheduleLabel branches", () => {
  it("keeps UTC cron bare and non-UTC cron annotated", () => {
    expect(
      lib.scheduleLabel(job({ schedule_kind: "cron", schedule_spec: { expression: "0 9 * * 1-5", timezone: "UTC" } })),
    ).toBe("cron · 0 9 * * 1-5");
    expect(
      lib.scheduleLabel(job({ schedule_kind: "cron", schedule_spec: { expression: "0 9 * * 1-5", timezone: "Australia/Adelaide" } })),
    ).toBe("cron · 0 9 * * 1-5 (Australia/Adelaide)");
  });

  it("falls back for missing spec pieces and unknown kinds", () => {
    expect(lib.scheduleLabel(job({ schedule_kind: "at", schedule_spec: {} }))).toBe("one-shot");
    expect(lib.scheduleLabel(job({ schedule_kind: "at", schedule_spec: { at: "not-a-date" } }))).toContain("not-a-date");
    expect(lib.scheduleLabel(job({ schedule_kind: "every", schedule_spec: {} }))).toBe("every 0s");
    expect(lib.scheduleLabel(job({ schedule_kind: "weird" as ScheduledJob["schedule_kind"] }))).toBe("weird");
  });
});
