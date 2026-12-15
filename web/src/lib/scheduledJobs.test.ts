// S-348: pure-helper tests for the scheduled-jobs client lib — status
// mapping and the API wrappers as passthroughs. S-442: the routine form
// helpers (schedules in words, validation, edit bodies, error wording);
// the S-348 label helpers went with the old row layout.
import { describe, expect, it } from "vitest";

import { ApiError } from "./api";
import {
  describeCron,
  emptyRoutineForm,
  formFromJob,
  jobStatus,
  routineBody,
  routineErrorText,
  routineSchedule,
  scheduleFromForm,
  scheduleUnchanged,
  splitInterval,
  validateRoutine,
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

describe("jobStatus", () => {
  it("maps enabled/reason to active/paused/auto-disabled", () => {
    expect(jobStatus(job())).toBe("active");
    expect(jobStatus(job({ enabled: false }))).toBe("paused");
    expect(jobStatus(job({ enabled: false, disabled_reason: "auto-disabled after 5 failures" }))).toBe(
      "auto-disabled",
    );
  });

  it("S-460: a one-off that ran is done, one missed while scheduling was off is missed", () => {
    expect(jobStatus(job({ enabled: false, disabled_reason: "one-shot job completed" }))).toBe("done");
    expect(jobStatus(job({ enabled: false, disabled_reason: "missed while scheduling was off" }))).toBe("missed");
  });
});

// Coverage completion (post-merge gate): exercise the API wrappers as
// passthroughs (paths + verbs) and the remaining label branches.
import { vi } from "vitest";
import * as api from "./api";

vi.mock("./api", async (importOriginal) => ({
  ApiError: (await importOriginal<typeof import("./api")>()).ApiError,
  apiGet: vi.fn(async () => ({ jobs: [] })),
  apiPost: vi.fn(async () => ({ ok: true })),
  apiPatch: vi.fn(async () => ({ ok: true })),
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
    const body = { message: "m", schedule: { kind: "every" as const, interval_seconds: 60 } };
    await lib.createScheduledJob("tok", "ag-1", body);
    expect(api.apiPost).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs", "tok", body);
    await lib.updateScheduledJob("tok", "ag-1", "j1", { title: "t" });
    expect(api.apiPatch).toHaveBeenCalledWith("/agents/ag-1/scheduled-jobs/j1", "tok", { title: "t" });
  });
});

import * as lib from "./scheduledJobs";

// --- S-442: routine form helpers -------------------------------------

describe("S-442 routine helpers", () => {
  const now = new Date("2026-12-15T10:20:00");
  const base: ScheduledJob = {
    id: "j1",
    agent_id: "a1",
    squad_id: "s1",
    title: "Nightly",
    message: "do it",
    schedule_kind: "every",
    schedule_spec: { interval_seconds: 7200 },
    enabled: true,
    next_run_at: "2026-12-15T12:00:00Z",
    fail_count: 0,
    created_by_type: "agent",
    created_by_id: "a1",
    created_at: "2026-12-01T00:00:00Z",
  };

  it("splits intervals into the largest exact unit", () => {
    expect(splitInterval(86400 * 3)).toEqual({ count: 3, unit: "days" });
    expect(splitInterval(7200)).toEqual({ count: 2, unit: "hours" });
    expect(splitInterval(5400)).toEqual({ count: 90, unit: "minutes" });
  });

  it("describes common cron shapes in words and leaves the rest alone", () => {
    expect(describeCron("0 9 * * 1-5")).toBe("Weekdays at 09:00");
    expect(describeCron("30 7 * * *")).toBe("Every day at 07:30");
    expect(describeCron("0 9 * * 1")).toBe("Every Monday at 09:00");
    expect(describeCron("0 9 * * 7")).toBe("Every Sunday at 09:00");
    expect(describeCron("0 18 * * 0,6")).toBe("Weekends at 18:00");
    expect(describeCron("0 9 1 * *")).toBe("Day 1 of every month at 09:00");
    expect(describeCron("15 * * * *")).toBe("Every hour at 15 past");
    expect(describeCron("*/5 * * * *")).toBeNull();
    expect(describeCron("0 9 * 1 *")).toBeNull();
    expect(describeCron("0 9 * *")).toBeNull();
  });

  // S-462: describeCron splits into a weekly and a monthly half; the same
  // shapes stay in words and the mixed ones stay null.
  it("leaves mixed day-of-month and day-of-week shapes alone", () => {
    expect(describeCron("0 9 1 * 1")).toBeNull();
    expect(describeCron("0 9 * * 1,3")).toBeNull();
    expect(describeCron("0 9 * * 8")).toBeNull();
    expect(describeCron("0 9 32 * *")).toBeNull();
    expect(describeCron("0 9 0 * *")).toBeNull();
    expect(describeCron("0 9 1-5 * *")).toBeNull();
    expect(describeCron("0 9 31 * *")).toBe("Day 31 of every month at 09:00");
    expect(describeCron("0 9 * * 6,0")).toBe("Weekends at 09:00");
    expect(describeCron("0 9 * * 0")).toBe("Every Sunday at 09:00");
    expect(describeCron("0 24 * * *")).toBeNull();
  });

  it("falls back to UTC for an empty timezone, as for a missing one", () => {
    const cron = (timezone?: string) => ({
      ...base,
      schedule_kind: "cron" as const,
      schedule_spec: { expression: "0 9 * * *", timezone },
    });
    expect(routineSchedule(cron("")).detail).toBe("0 9 * * * · UTC");
    expect(routineSchedule(cron(undefined)).detail).toBe("0 9 * * * · UTC");
    expect(routineSchedule(cron("Australia/Adelaide")).detail).toBe("0 9 * * * · Australia/Adelaide");
    expect(formFromJob(cron(""), now).timezone).toBe("UTC");
    expect(formFromJob(cron("Australia/Adelaide"), now).timezone).toBe("Australia/Adelaide");
  });

  it("words the schedule line for each kind", () => {
    expect(routineSchedule(base).text).toBe("Every 2 hours");
    expect(routineSchedule({ ...base, schedule_spec: { interval_seconds: 60 } }).text).toBe("Every minute");
    expect(
      routineSchedule({ ...base, schedule_kind: "cron", schedule_spec: { expression: "0 9 * * 1-5", timezone: "UTC" } }),
    ).toEqual({ text: "Weekdays at 09:00", detail: "0 9 * * 1-5 · UTC" });
    expect(
      routineSchedule({ ...base, schedule_kind: "cron", schedule_spec: { expression: "*/5 * * * *" } }),
    ).toEqual({ text: "*/5 * * * *", detail: "UTC" });
    expect(routineSchedule({ ...base, schedule_kind: "at", schedule_spec: { at: "2026-12-20T09:00:00Z" } }).text).toMatch(
      /^Once, /,
    );
  });

  it("validates the schedule in the form", () => {
    const form = emptyRoutineForm(now);
    expect(form.at).toBe("2026-12-15T11:00");
    expect(scheduleFromForm({ ...form, kind: "every", everyCount: "0" }, now).error).toMatch(/whole number/);
    expect(scheduleFromForm({ ...form, kind: "every", everyCount: "1.5" }, now).error).toMatch(/whole number/);
    expect(scheduleFromForm({ ...form, kind: "every", everyCount: "91", everyUnit: "days" }, now).error).toMatch(/90 days/);
    expect(scheduleFromForm({ ...form, kind: "every", everyCount: "15", everyUnit: "minutes" }, now).schedule).toEqual({
      kind: "every",
      interval_seconds: 900,
    });
    expect(scheduleFromForm({ ...form, kind: "at", at: "2026-12-15T09:00" }, now).error).toMatch(/future/);
    expect(scheduleFromForm({ ...form, kind: "at", at: "" }, now).error).toMatch(/Pick a date/);
    expect(scheduleFromForm({ ...form, kind: "cron", expression: "  0  9 * *   1 ", timezone: "UTC" }, now).schedule).toEqual({
      kind: "cron",
      expression: "0 9 * * 1",
      timezone: "UTC",
    });
    expect(validateRoutine({ ...form, message: "  " }, undefined, now)).toBe("Tell the agent what to do.");
    expect(validateRoutine({ ...form, message: "x".repeat(10001) }, undefined, now)).toMatch(/limited to 10,000/);
  });

  it("sends only the changed fields for an edit", () => {
    const form = formFromJob(base, now);
    expect(form.everyCount).toBe("2");
    expect(form.everyUnit).toBe("hours");
    expect(routineBody(form, base, now)).toEqual({});
    expect(routineBody({ ...form, title: " Nightly v2 " }, base, now)).toEqual({ title: "Nightly v2" });
    expect(routineBody({ ...form, everyCount: "120", everyUnit: "minutes" }, base, now)).toEqual({});
    expect(routineBody({ ...form, everyCount: "3" }, base, now)).toEqual({
      schedule: { kind: "every", interval_seconds: 10800 },
    });
    expect(routineBody({ ...form, title: "" }, base, now)).toEqual({ title: "" });
  });

  it("treats an unchanged past one-off as valid in an edit", () => {
    const once: ScheduledJob = { ...base, enabled: false, schedule_kind: "at", schedule_spec: { at: "2020-01-01T00:00:00Z" } };
    const form = formFromJob(once, now);
    expect(scheduleUnchanged(form, once, now)).toBe(true);
    expect(validateRoutine(form, once, now)).toBe("");
    expect(validateRoutine(form, undefined, now)).toMatch(/future/);
  });

  it("loads cron and one-off jobs into the form", () => {
    const cron = formFromJob({ ...base, schedule_kind: "cron", schedule_spec: { expression: "0 9 * * 1" } }, now);
    expect(cron.kind).toBe("cron");
    expect(cron.expression).toBe("0 9 * * 1");
    expect(cron.timezone).toBe("UTC");
    const noExpr = formFromJob({ ...base, schedule_kind: "cron", schedule_spec: { timezone: "Asia/Tokyo" } }, now);
    expect(noExpr.expression).toBe("0 9 * * 1-5");
    expect(noExpr.timezone).toBe("Asia/Tokyo");
    const badAt = formFromJob({ ...base, title: undefined, schedule_kind: "at", schedule_spec: { at: "not-a-date" } }, now);
    expect(badAt.at).toBe(emptyRoutineForm(now).at);
    expect(badAt.title).toBe("");
  });

  it("compares schedules across kinds and fields", () => {
    const cronJob: ScheduledJob = {
      ...base,
      schedule_kind: "cron",
      schedule_spec: { expression: "0 9 * * 1-5", timezone: "Australia/Adelaide" },
    };
    const form = formFromJob(cronJob, now);
    expect(scheduleUnchanged(form, cronJob, now)).toBe(true);
    expect(scheduleUnchanged({ ...form, expression: " 0  9 * * 1-5 " }, cronJob, now)).toBe(true);
    expect(scheduleUnchanged({ ...form, timezone: "UTC" }, cronJob, now)).toBe(false);
    expect(scheduleUnchanged({ ...form, expression: "0 10 * * 1-5" }, cronJob, now)).toBe(false);
    expect(scheduleUnchanged({ ...form, kind: "every" }, cronJob, now)).toBe(false);
    const odd = { ...cronJob, schedule_kind: "weird" as ScheduledJob["schedule_kind"] };
    expect(scheduleUnchanged({ ...form, kind: "weird" as ScheduledJob["schedule_kind"] }, odd, now)).toBe(false);
    expect(scheduleFromForm({ ...form, kind: "weird" as ScheduledJob["schedule_kind"] }, now).error).toMatch(/how often/);
    expect(scheduleFromForm({ ...form, timezone: "" }, now).schedule).toEqual({
      kind: "cron",
      expression: "0 9 * * 1-5",
      timezone: "UTC",
    });
  });

  it("covers the remaining cron and schedule wordings", () => {
    expect(describeCron("* * * * *")).toBe("Every minute");
    expect(describeCron("* 9 * * *")).toBeNull();
    expect(describeCron("75 9 * * *")).toBeNull();
    expect(describeCron("0 25 * * *")).toBeNull();
    expect(describeCron("0 9 32 * *")).toBeNull();
    expect(describeCron("0 9 1,15 * *")).toBeNull();
    expect(routineSchedule({ ...base, schedule_spec: {} }).text).toBe("Repeats");
    expect(routineSchedule({ ...base, schedule_spec: { interval_seconds: 86400 } }).text).toBe("Every day");
    expect(routineSchedule({ ...base, schedule_spec: { interval_seconds: 172800 } }).text).toBe("Every 2 days");
    expect(routineSchedule({ ...base, schedule_kind: "at", schedule_spec: {} }).text).toBe("Once");
    expect(routineSchedule({ ...base, schedule_kind: "at", schedule_spec: { at: "soon" } }).text).toBe("Once, soon");
    expect(routineSchedule({ ...base, schedule_kind: "cron", schedule_spec: {} })).toEqual({ text: "Cron", detail: "UTC" });
    expect(routineSchedule({ ...base, schedule_kind: "weird" as ScheduledJob["schedule_kind"] }).text).toBe("weird");
  });

  it("falls back to a generic refusal without a message", () => {
    expect(routineErrorText(new ApiError(500, "", { error: { code: "internal" } }))).toMatch(/Could not save/);
    expect(routineErrorText(new ApiError(500, "plain"))).toBe("plain");
  });

  it("words API refusals", () => {
    const err = (code: string, message = "m") => new ApiError(400, message, { error: { code, message } });
    expect(routineErrorText(err("cron_disabled"))).toMatch(/switched off/);
    expect(routineErrorText(err("too_many_active_jobs"))).toMatch(/Pause or delete one first/);
    expect(routineErrorText(err("invalid_schedule", "bad cron"))).toBe("The schedule was not accepted: bad cron");
    expect(routineErrorText(err("internal", "boom"))).toBe("boom");
    expect(routineErrorText(new Error("x"))).toMatch(/Could not save/);
  });
});
