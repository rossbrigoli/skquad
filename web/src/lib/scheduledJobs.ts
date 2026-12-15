// S-348 (UI-1): client logic for the agent "Scheduled jobs" panel.
//
// Mirrors the S-174 dead-letter pattern: pure, browser-independent
// display helpers here + thin API wrappers over the shared api helpers
// (so the panel never hand-rolls fetch and the OIDC proxy path is
// honoured). The control-plane surface is
// GET/POST/DELETE /agents/{id}/scheduled-jobs[/{jobId}[/pause|resume]],
// plus PATCH /agents/{id}/scheduled-jobs/{jobId} (S-442: the owner
// creates and edits routines too).

import { ApiError, apiDelete, apiGet, apiPatch, apiPost } from "./api";
import { orText } from "./format";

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

// S-460: scheduling_enabled is the platform cron switch; while it is off
// no routine runs, whatever its own state.
export type ScheduledJobsResponse = { jobs?: ScheduledJob[]; scheduling_enabled?: boolean };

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

// jobStatus maps enabled/disabled_reason to the panel's three states.
// A disabled job with a reason was auto-disabled by the scheduler
// (failure cap); without a reason the owner paused it.
// The scheduler's disabled_reason values that are not failures.
export const ONE_SHOT_DONE_REASON = "one-shot job completed";
export const MISSED_REASON = "missed while scheduling was off"; // S-460

export type RoutineStatus = "active" | "paused" | "done" | "missed" | "auto-disabled";

// jobStatus: a disabled routine is paused (by a person or the agent),
// done (a one-off that ran), missed (S-460: a one-off whose time passed
// while scheduling was off) or stopped by the scheduler after failures.
export function jobStatus(job: ScheduledJob): RoutineStatus {
  if (job.enabled) return "active";
  if (!job.disabled_reason) return "paused";
  if (job.disabled_reason === ONE_SHOT_DONE_REASON) return "done";
  if (job.disabled_reason === MISSED_REASON) return "missed";
  return "auto-disabled";
}

// --- S-442: create and edit routines ---------------------------------

/** Server limits, mirrored from control-plane domain/scheduled_jobs.go. */
export const ROUTINE_MESSAGE_MAX = 10000;
export const ROUTINE_TITLE_MAX = 200;
export const ROUTINE_MIN_EVERY_SECONDS = 60;
export const ROUTINE_MAX_EVERY_SECONDS = 90 * 24 * 60 * 60;

export type ScheduleInput =
  | { kind: "at"; at: string }
  | { kind: "every"; interval_seconds: number }
  | { kind: "cron"; expression: string; timezone: string };

export type RoutineBody = { title?: string; message?: string; schedule?: ScheduleInput };

export function createScheduledJob(token: string, agentId: string, body: RoutineBody): Promise<ScheduledJob> {
  return apiPost<ScheduledJob>(`/agents/${agentId}/scheduled-jobs`, token, body);
}

export function updateScheduledJob(token: string, agentId: string, jobId: string, body: RoutineBody): Promise<ScheduledJob> {
  return apiPatch<ScheduledJob>(`/agents/${agentId}/scheduled-jobs/${jobId}`, token, body);
}

export type EveryUnit = "minutes" | "hours" | "days";
export const EVERY_UNIT_SECONDS: Record<EveryUnit, number> = { minutes: 60, hours: 3600, days: 86400 };

/** The dialog's editable state; every field is a string as typed. */
export type RoutineForm = {
  title: string;
  message: string;
  kind: ScheduledJob["schedule_kind"];
  at: string; // datetime-local value, the browser's time
  everyCount: string;
  everyUnit: EveryUnit;
  expression: string;
  timezone: string;
};

export function browserTimezone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

function pad(n: number): string {
  return String(n).padStart(2, "0");
}

/** toLocalInput formats a time for an <input type="datetime-local">. */
export function toLocalInput(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/** splitInterval picks the largest unit that divides the interval exactly. */
export function splitInterval(seconds: number): { count: number; unit: EveryUnit } {
  if (seconds > 0 && seconds % 86400 === 0) return { count: seconds / 86400, unit: "days" };
  if (seconds > 0 && seconds % 3600 === 0) return { count: seconds / 3600, unit: "hours" };
  return { count: Math.max(1, Math.round(seconds / 60)), unit: "minutes" };
}

export function emptyRoutineForm(now: Date = new Date()): RoutineForm {
  const inAnHour = new Date(now.getTime() + 60 * 60 * 1000);
  inAnHour.setMinutes(0, 0, 0);
  return {
    title: "",
    message: "",
    kind: "every",
    at: toLocalInput(inAnHour),
    everyCount: "1",
    everyUnit: "days",
    expression: "0 9 * * 1-5",
    timezone: browserTimezone(),
  };
}

export function formFromJob(job: ScheduledJob, now: Date = new Date()): RoutineForm {
  const form = emptyRoutineForm(now);
  form.title = job.title ?? "";
  form.message = job.message;
  form.kind = job.schedule_kind;
  const spec = job.schedule_spec;
  if (job.schedule_kind === "at" && spec.at) {
    const parsed = new Date(spec.at);
    if (!Number.isNaN(parsed.getTime())) form.at = toLocalInput(parsed);
  }
  if (job.schedule_kind === "every" && spec.interval_seconds) {
    const { count, unit } = splitInterval(spec.interval_seconds);
    form.everyCount = String(count);
    form.everyUnit = unit;
  }
  if (job.schedule_kind === "cron") {
    form.expression = spec.expression ?? form.expression;
    form.timezone = orText(spec.timezone, "UTC");
  }
  return form;
}

/** scheduleFromForm builds the API schedule, or the first problem. */
export function scheduleFromForm(form: RoutineForm, now: Date = new Date()): { schedule?: ScheduleInput; error?: string } {
  switch (form.kind) {
    case "at": {
      const when = new Date(form.at);
      if (!form.at || Number.isNaN(when.getTime())) return { error: "Pick a date and time." };
      if (when.getTime() <= now.getTime()) return { error: "Pick a time in the future." };
      return { schedule: { kind: "at", at: when.toISOString() } };
    }
    case "every": {
      const count = Number(form.everyCount);
      if (!Number.isInteger(count) || count < 1) return { error: "Repeat every needs a whole number, 1 or more." };
      // The smallest unit is a minute, so ROUTINE_MIN_EVERY_SECONDS holds.
      const seconds = count * EVERY_UNIT_SECONDS[form.everyUnit];
      if (seconds > ROUTINE_MAX_EVERY_SECONDS) return { error: "Routines repeat at least every 90 days." };
      return { schedule: { kind: "every", interval_seconds: seconds } };
    }
    case "cron": {
      const expression = form.expression.trim().replaceAll(/\s+/g, " ");
      if (expression.split(" ").length !== 5) {
        return { error: "A cron expression has five fields: minute, hour, day of month, month, day of week." };
      }
      return { schedule: { kind: "cron", expression, timezone: form.timezone || "UTC" } };
    }
    default:
      return { error: "Pick how often the routine runs." };
  }
}

/**
 * scheduleUnchanged reports whether an edit leaves the job's schedule
 * as it was (compared as the form shows it), so a one-off whose time has
 * passed can still be renamed without its time being checked again.
 */
export function scheduleUnchanged(form: RoutineForm, job: ScheduledJob, now: Date = new Date()): boolean {
  const before = formFromJob(job, now);
  if (form.kind !== before.kind) return false;
  switch (form.kind) {
    case "at":
      return form.at === before.at;
    case "every":
      return Number(form.everyCount) * EVERY_UNIT_SECONDS[form.everyUnit] === job.schedule_spec?.interval_seconds;
    case "cron":
      return form.expression.trim().replaceAll(/\s+/g, " ") === before.expression && form.timezone === before.timezone;
    default:
      return false;
  }
}

/** validateRoutine returns the first problem with the form, or "". */
export function validateRoutine(form: RoutineForm, job?: ScheduledJob, now: Date = new Date()): string {
  const message = form.message.trim();
  if (!message) return "Tell the agent what to do.";
  if (message.length > ROUTINE_MESSAGE_MAX) return `Instructions are limited to ${ROUTINE_MESSAGE_MAX.toLocaleString()} characters.`;
  if (job && scheduleUnchanged(form, job, now)) return "";
  return scheduleFromForm(form, now).error ?? "";
}

/**
 * routineBody turns the form into the request. For an edit only the
 * fields that changed are sent, so a one-shot that already fired can
 * still get a new name or message without its past time being refused.
 */
export function routineBody(form: RoutineForm, job?: ScheduledJob, now: Date = new Date()): RoutineBody {
  const title = form.title.trim();
  const message = form.message.trim();
  const { schedule } = scheduleFromForm(form, now);
  if (!job) return { ...(title ? { title } : {}), message, schedule };
  const body: RoutineBody = {};
  if (title !== (job.title ?? "")) body.title = title;
  if (message !== job.message) body.message = message;
  if (schedule && !scheduleUnchanged(form, job, now)) body.schedule = schedule;
  return body;
}

const DAY_NAMES = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

function clock(minute: string, hour: string): string | null {
  if (!/^\d{1,2}$/.test(minute) || !/^\d{1,2}$/.test(hour)) return null;
  const m = Number(minute);
  const h = Number(hour);
  if (m > 59 || h > 23) return null;
  return `${pad(h)}:${pad(m)}`;
}

/** describeCron says the common shapes in words; null for the rest. */
export function describeCron(expression: string): string | null {
  const fields = expression.trim().split(/\s+/);
  if (fields.length !== 5) return null;
  const [minute, hour, dom, month, dow] = fields;
  if (minute === "*" && hour === "*" && dom === "*" && month === "*" && dow === "*") return "Every minute";
  if (/^\d{1,2}$/.test(minute) && hour === "*" && dom === "*" && month === "*" && dow === "*") {
    return `Every hour at ${pad(Number(minute))} past`;
  }
  const at = clock(minute, hour);
  if (!at || month !== "*") return null;
  return dom === "*" ? describeWeekly(dow, at) : describeMonthly(dom, dow, at);
}

// describeWeekly words a daily or day-of-week cron (day of month is *).
function describeWeekly(dow: string, at: string): string | null {
  if (dow === "*") return `Every day at ${at}`;
  if (dow === "1-5") return `Weekdays at ${at}`;
  if (dow === "0,6" || dow === "6,0") return `Weekends at ${at}`;
  if (/^[0-7]$/.test(dow)) return `Every ${DAY_NAMES[Number(dow) % 7]} at ${at}`;
  return null;
}

// describeMonthly words a cron on one day of the month, any weekday.
function describeMonthly(dom: string, dow: string, at: string): string | null {
  if (dow === "*" && /^\d{1,2}$/.test(dom) && Number(dom) >= 1 && Number(dom) <= 31) {
    return `Day ${Number(dom)} of every month at ${at}`;
  }
  return null;
}

export const CRON_PRESETS: readonly { label: string; expression: string }[] = [
  { label: "Weekdays 09:00", expression: "0 9 * * 1-5" },
  { label: "Every day 09:00", expression: "0 9 * * *" },
  { label: "Mondays 09:00", expression: "0 9 * * 1" },
  { label: "Monthly, 1st 09:00", expression: "0 9 1 * *" },
  { label: "Every hour", expression: "0 * * * *" },
];

function plural(n: number, unit: string): string {
  return `${n} ${unit}${n === 1 ? "" : "s"}`;
}

/** routineSchedule is the card's schedule line, in words where it can be. */
export function routineSchedule(job: ScheduledJob): { text: string; detail?: string } {
  const spec = job.schedule_spec;
  switch (job.schedule_kind) {
    case "at": {
      const parsed = spec.at ? new Date(spec.at) : null;
      const when = parsed && !Number.isNaN(parsed.getTime()) ? parsed.toLocaleString() : (spec.at ?? "");
      return { text: when ? `Once, ${when}` : "Once" };
    }
    case "every": {
      const seconds = spec.interval_seconds ?? 0;
      const { count, unit } = splitInterval(seconds);
      if (seconds <= 0) return { text: "Repeats" };
      const word = unit.slice(0, -1);
      return { text: count === 1 ? `Every ${word}` : `Every ${plural(count, word)}` };
    }
    case "cron": {
      const expression = spec.expression ?? "";
      const tz = orText(spec.timezone, "UTC");
      const words = describeCron(expression);
      return words ? { text: words, detail: `${expression} · ${tz}` } : { text: expression || "Cron", detail: tz };
    }
    default:
      return { text: String(job.schedule_kind) };
  }
}

/** routineErrorText words a failed create or edit for the dialog. */
export function routineErrorText(err: unknown): string {
  if (!(err instanceof ApiError)) return "Could not save the routine. Try again.";
  const code = (err.body as { error?: { code?: string } } | undefined)?.error?.code;
  switch (code) {
    case "cron_disabled":
      return "Routines are switched off on this platform. A platform admin can turn the Cron tool back on in Settings.";
    case "too_many_active_jobs":
      return "This agent already has as many active routines as it may. Pause or delete one first.";
    case "invalid_schedule":
      return `The schedule was not accepted: ${err.message}`;
    default:
      return err.message || "Could not save the routine. Try again.";
  }
}
