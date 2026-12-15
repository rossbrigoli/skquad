"use client";

// S-348 (UI-1): agent "Routines" tab — the owner-facing view of the
// S-281 scheduled jobs. S-442: the owner (or a platform admin) can now
// create and edit routines here too, not only pause, resume and delete
// the ones the agent made with its `cron` tool. Each routine is a card:
// what it does, when it runs in plain words, its state, and next/last
// run. The dialog covers all three schedule kinds (once, repeat every,
// cron with a time zone).

import { useMemo, useState } from "react";
import { ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import {
  CRON_PRESETS,
  createScheduledJob,
  deleteScheduledJob,
  describeCron,
  emptyRoutineForm,
  formFromJob,
  jobStatus,
  pauseScheduledJob,
  resumeScheduledJob,
  ROUTINE_MESSAGE_MAX,
  ROUTINE_TITLE_MAX,
  routineBody,
  routineErrorText,
  routineSchedule,
  scheduleFromForm,
  scheduleUnchanged,
  updateScheduledJob,
  validateRoutine,
  type EveryUnit,
  type RoutineForm,
  type ScheduledJob,
  type ScheduledJobsResponse,
} from "../lib/scheduledJobs";
import { Loading } from "./Loading";
import { ConfirmDialog } from "./ConfirmDialog";
import { IconPlus, IconRepeat } from "./icons";
import { Modal, ModalForm } from "./Modal";
import { Select } from "./Select";

function formatTime(value?: string): string {
  if (!value) return "—";
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime()) || parsed.getFullYear() < 2000) return "—";
  return parsed.toLocaleString();
}

/** routineName is the card heading: the title, else the message's first line. */
function routineName(job: ScheduledJob): string {
  if (job.title?.trim()) return job.title.trim();
  const first = job.message.trim().split("\n")[0];
  if (!first) return "Untitled routine";
  return first.length > 80 ? `${first.slice(0, 80)}…` : first;
}

/**
 * messageExcerpt is the card's instructions preview. An untitled routine
 * is already named by its first line, so the preview starts after it.
 */
function messageExcerpt(job: ScheduledJob): string {
  let raw = job.message.trim();
  if (!job.title?.trim()) raw = raw.split("\n").slice(1).join("\n").trim();
  return raw.length > 240 ? `${raw.slice(0, 240)}…` : raw;
}

/** failureReason drops the scheduler's "auto-disabled after N …:" prefix. */
function failureReason(job: ScheduledJob): string {
  return (job.disabled_reason ?? "").replace(/^auto-disabled after \d+ consecutive failures:\s*/i, "").trim();
}

const STATUS_CHIP: Record<ReturnType<typeof jobStatus>, { cls: string; label: string }> = {
  active: { cls: "chip-running", label: "Active" },
  paused: { cls: "chip-paused", label: "Paused" },
  "auto-disabled": { cls: "chip-error", label: "Stopped" },
};

function lastRun(job: ScheduledJob): string {
  if (!job.last_run_at || formatTime(job.last_run_at) === "—") return "Not yet";
  const when = formatTime(job.last_run_at);
  if (job.last_run_status === "failed") return `${when} · failed`;
  if (job.last_run_status === "running") return `${when} · starting`;
  return when;
}

function RoutineCard({
  job,
  busyId,
  onEdit,
  onPause,
  onResume,
  onDelete,
}: {
  readonly job: ScheduledJob;
  readonly busyId: string;
  readonly onEdit: (job: ScheduledJob) => void;
  readonly onPause: (job: ScheduledJob) => void;
  readonly onResume: (job: ScheduledJob) => void;
  readonly onDelete: (job: ScheduledJob) => void;
}) {
  const status = jobStatus(job);
  const chip = STATUS_CHIP[status];
  const busy = busyId === job.id;
  const schedule = routineSchedule(job);
  const name = routineName(job);
  const excerpt = messageExcerpt(job);
  const reason = failureReason(job);
  return (
    <article className={`routine-card is-${status}`} data-testid="routine" aria-label={name}>
      <div className="routine-glyph" aria-hidden="true">
        <IconRepeat size={18} />
      </div>
      <div className="routine-main">
        <div className="routine-head">
          <h4 className="routine-name">{name}</h4>
          <span className={`chip ${chip.cls}`}>{chip.label}</span>
        </div>
        <div className="routine-when">
          <span className="routine-when-text">{schedule.text}</span>
          {schedule.detail ? <span className="routine-when-detail mono">{schedule.detail}</span> : null}
        </div>
        {excerpt ? <p className="routine-message">{excerpt}</p> : null}
        <dl className="routine-meta">
          <div>
            <dt>Next run</dt>
            <dd>{status === "active" ? formatTime(job.next_run_at) : "—"}</dd>
          </div>
          <div>
            <dt>Last run</dt>
            <dd>{lastRun(job)}</dd>
          </div>
          <div>
            <dt>Set up by</dt>
            <dd>{job.created_by_type === "user" ? "A person" : "The agent"}</dd>
          </div>
        </dl>
        {status === "auto-disabled" ? (
          <div className="notice warn routine-stopped">
            Stopped after {job.fail_count} failed {job.fail_count === 1 ? "run" : "runs"}.
            {reason ? <> Last error: {reason}.</> : null} Resume it to try again; edit it first if the instructions or
            schedule need fixing.
          </div>
        ) : null}
      </div>
      <div className="routine-actions">
        <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onEdit(job)} aria-label={`Edit ${name}`}>
          Edit
        </button>
        {status === "active" ? (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onPause(job)} aria-label={`Pause ${name}`}>
            {busy ? <Loading>Pausing…</Loading> : "Pause"}
          </button>
        ) : (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onResume(job)} aria-label={`Resume ${name}`}>
            {busy ? <Loading>Resuming…</Loading> : "Resume"}
          </button>
        )}
        <button
          type="button"
          className="btn btn-sm btn-danger"
          disabled={busy}
          onClick={() => onDelete(job)}
          aria-label={`Delete ${name}`}
        >
          Delete
        </button>
      </div>
    </article>
  );
}

const KIND_OPTIONS: readonly { id: RoutineForm["kind"]; label: string }[] = [
  { id: "every", label: "Repeat" },
  { id: "cron", label: "On a schedule" },
  { id: "at", label: "Once" },
];

const UNIT_OPTIONS: readonly { value: EveryUnit; label: string }[] = [
  { value: "minutes", label: "minutes" },
  { value: "hours", label: "hours" },
  { value: "days", label: "days" },
];

function timezoneOptions(current: string): { value: string; label: string }[] {
  const intl = Intl as unknown as { supportedValuesOf?: (key: string) => string[] };
  let zones: string[] = [];
  try {
    zones = intl.supportedValuesOf?.("timeZone") ?? [];
  } catch {
    zones = [];
  }
  const all = new Set(["UTC", ...zones]);
  if (current) all.add(current);
  return [...all].map((z) => ({ value: z, label: z }));
}

/** schedulePreview is the dialog's "Runs:" line for the current form. */
function schedulePreview(form: RoutineForm): { text: string; error: boolean } {
  const { schedule, error } = scheduleFromForm(form);
  if (!schedule) return { text: error ?? "", error: true };
  if (schedule.kind === "cron") {
    return { text: `${describeCron(schedule.expression) ?? schedule.expression} (${schedule.timezone})`, error: false };
  }
  const job = { schedule_kind: schedule.kind, schedule_spec: schedule } as unknown as ScheduledJob;
  return { text: routineSchedule(job).text, error: false };
}

function RoutineDialog({
  agentId,
  token,
  job,
  onClose,
  onSaved,
}: {
  readonly agentId: string;
  readonly token: string;
  readonly job: ScheduledJob | null;
  readonly onClose: () => void;
  readonly onSaved: (saved: ScheduledJob, created: boolean) => void;
}) {
  const [form, setForm] = useState<RoutineForm>(() => (job ? formFromJob(job) : emptyRoutineForm()));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [touched, setTouched] = useState(false);
  const zones = useMemo(() => timezoneOptions(form.timezone), [form.timezone]);
  const set = <K extends keyof RoutineForm>(key: K, value: RoutineForm[K]) => setForm((f) => ({ ...f, [key]: value }));
  const keepsSchedule = job !== null && scheduleUnchanged(form, job);
  const formPreview = schedulePreview(form);
  // A one-off whose time has passed is still fine to keep in an edit.
  const preview = keepsSchedule && formPreview.error ? { text: routineSchedule(job).text, error: false } : formPreview;
  const problem = validateRoutine(form, job ?? undefined);

  async function submit() {
    setTouched(true);
    if (problem) {
      setError(problem);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const body = routineBody(form, job ?? undefined);
      if (job && Object.keys(body).length === 0) {
        onClose();
        return;
      }
      const saved = job ? await updateScheduledJob(token, agentId, job.id, body) : await createScheduledJob(token, agentId, body);
      onSaved(saved, !job);
    } catch (err) {
      setError(routineErrorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title={job ? "Edit routine" : "New routine"} onClose={onClose} wider>
      <ModalForm
        onSubmit={submit}
        onCancel={onClose}
        busy={busy}
        error={error}
        submitLabel={job ? "Save changes" : "Create routine"}
      >
        <div className="field">
          <label className="field-label" htmlFor="routine-title">
            Name
          </label>
          <input
            id="routine-title"
            value={form.title}
            maxLength={ROUTINE_TITLE_MAX}
            onChange={(e) => set("title", e.target.value)}
            placeholder="e.g. Morning summary"
            aria-describedby="routine-title-hint"
            autoFocus
          />
          <small id="routine-title-hint" className="field-hint">
            Optional. Each run adds a task with this title to the board.
          </small>
        </div>
        <div className="field">
          <label className="field-label" htmlFor="routine-message">
            Instructions
          </label>
          <textarea
            id="routine-message"
            rows={5}
            value={form.message}
            onChange={(e) => set("message", e.target.value)}
            placeholder="What should the agent do each time? e.g. Summarise yesterday's finished tasks and post the summary to the squad inbox."
            aria-invalid={touched && !form.message.trim() ? true : undefined}
          />
          <small className="field-hint routine-count" aria-live="off">
            {form.message.trim().length.toLocaleString()} / {ROUTINE_MESSAGE_MAX.toLocaleString()}
          </small>
        </div>
        <fieldset className="field routine-schedule-field">
          <legend>When it runs</legend>
          <fieldset className="segmented" aria-label="Schedule type">
            {KIND_OPTIONS.map((k) => (
              <button
                key={k.id}
                type="button"
                className={form.kind === k.id ? "segmented-btn active" : "segmented-btn"}
                aria-pressed={form.kind === k.id}
                onClick={() => set("kind", k.id)}
              >
                {k.label}
              </button>
            ))}
          </fieldset>
          {form.kind === "every" ? (
            <div className="routine-every">
              <span>Every</span>
              <input
                type="number"
                min={1}
                step={1}
                inputMode="numeric"
                aria-label="Repeat every"
                value={form.everyCount}
                onChange={(e) => set("everyCount", e.target.value)}
              />
              <Select
                aria-label="Unit"
                value={form.everyUnit}
                onChange={(v) => set("everyUnit", v as EveryUnit)}
                options={UNIT_OPTIONS}
              />
            </div>
          ) : null}
          {form.kind === "cron" ? (
            <div className="routine-cron">
              <fieldset className="routine-presets" aria-label="Common schedules">
                {CRON_PRESETS.map((p) => (
                  <button
                    key={p.expression}
                    type="button"
                    className={form.expression.trim() === p.expression ? "btn btn-sm routine-preset active" : "btn btn-sm routine-preset"}
                    onClick={() => set("expression", p.expression)}
                  >
                    {p.label}
                  </button>
                ))}
              </fieldset>
              <div className="routine-cron-row">
                <label className="field">
                  <span>Cron expression</span>
                  <input
                    className="mono"
                    value={form.expression}
                    onChange={(e) => set("expression", e.target.value)}
                    placeholder="0 9 * * 1-5"
                    spellCheck={false}
                  />
                </label>
                <label className="field">
                  <span>Time zone</span>
                  <Select aria-label="Time zone" value={form.timezone} onChange={(v) => set("timezone", v)} options={zones} />
                </label>
              </div>
              <small className="field-hint">Minute, hour, day of month, month, day of week. Example: 30 8 * * 1 runs Mondays at 08:30.</small>
            </div>
          ) : null}
          {form.kind === "at" ? (
            <div className="field routine-at">
              <label className="field-label" htmlFor="routine-at">
                Date and time
              </label>
              <input
                id="routine-at"
                type="datetime-local"
                value={form.at}
                onChange={(e) => set("at", e.target.value)}
                aria-describedby="routine-at-hint"
              />
              <small id="routine-at-hint" className="field-hint">
                Your local time. The routine runs once, then stays in the list until you delete it.
              </small>
            </div>
          ) : null}
          <p className={preview.error ? "routine-preview is-error" : "routine-preview"} aria-live="polite">
            {preview.error ? preview.text : <>Runs: {preview.text}</>}
          </p>
        </fieldset>
        {job && jobStatus(job) !== "active" ? (
          <p className="field-hint">Saving does not resume a paused or stopped routine. Use Resume on its card.</p>
        ) : null}
      </ModalForm>
    </Modal>
  );
}

function EmptyRoutines({ onNew }: { readonly onNew: () => void }) {
  return (
    <div className="empty-state routines-empty">
      <span className="routines-empty-glyph" aria-hidden="true">
        <IconRepeat size={28} />
      </span>
      <div className="empty-title">No routines yet</div>
      <p>
        A routine gives this agent work on a schedule: a morning summary, a weekly check, a one-off reminder. Each run adds a
        task to the board. The agent can also set up its own with its cron tool.
      </p>
      <button type="button" className="btn btn-primary" onClick={onNew}>
        <IconPlus /> New routine
      </button>
    </div>
  );
}

export function AgentScheduledJobsPanel({ agentId }: { readonly agentId: string }) {
  const { token, mode } = useAuth();
  const jobs = useApi<ScheduledJobsResponse>(`/agents/${agentId}/scheduled-jobs`, 15000);
  const [busyId, setBusyId] = useState("");
  const [note, setNote] = useState<{ text: string; error: boolean } | null>(null);
  const [pendingDelete, setPendingDelete] = useState<ScheduledJob | null>(null);
  const [editing, setEditing] = useState<ScheduledJob | "new" | null>(null);

  const authedToken = mode === "oidc" ? "" : token;

  function errNote(err: unknown, verb: string): string {
    if (err instanceof ApiError) {
      const code = (err.body as { error?: { code?: string } } | undefined)?.error?.code;
      if (code === "cron_disabled" || code === "too_many_active_jobs") return `${verb} failed. ${routineErrorText(err)}`;
      return `${verb} failed: ${err.message}`;
    }
    return `${verb} failed.`;
  }

  async function run(job: ScheduledJob, doneLabel: string, errVerb: string, fn: () => Promise<unknown>) {
    setBusyId(job.id);
    setNote(null);
    try {
      await fn();
      setNote({ text: `${doneLabel} ${routineName(job)}.`, error: false });
    } catch (err) {
      setNote({ text: errNote(err, errVerb), error: true });
    } finally {
      setBusyId("");
      jobs.refresh();
    }
  }

  const pause = (job: ScheduledJob) =>
    void run(job, "Paused", "Pause", () => pauseScheduledJob(authedToken, agentId, job.id));
  const resume = (job: ScheduledJob) =>
    void run(job, "Resumed", "Resume", () => resumeScheduledJob(authedToken, agentId, job.id));
  const remove = (job: ScheduledJob) =>
    void run(job, "Deleted", "Delete", () => deleteScheduledJob(authedToken, agentId, job.id));

  if (jobs.error) {
    return <p className="field-hint">Routines unavailable: {jobs.error}</p>;
  }
  if (jobs.loading && !jobs.data) return <Loading>Loading routines…</Loading>;

  const list = jobs.data?.jobs ?? [];
  const active = list.filter((j) => j.enabled).length;
  const openNew = () => setEditing("new");

  return (
    <section className="routines-panel">
      <div className="section-head routines-head">
        <div>
          <h3>
            {/* S-398: the tab and its jobs are called Routines in the UI. */}
            Routines <span className="metric-chip-sub">({list.length})</span>
          </h3>
          {list.length > 0 ? (
            <p className="field-hint">
              {active} active · each run adds a task for this agent to the board.
            </p>
          ) : null}
        </div>
        {list.length > 0 ? (
          <button type="button" className="btn btn-primary" onClick={openNew}>
            <IconPlus /> New routine
          </button>
        ) : null}
      </div>
      {note ? (
        <output className={note.error ? "notice error" : "notice success"} aria-live="polite">
          {note.text}
        </output>
      ) : null}
      {!jobs.loading && list.length === 0 ? <EmptyRoutines onNew={openNew} /> : null}
      <div className="routines-list">
        {list.map((job) => (
          <RoutineCard
            key={job.id}
            job={job}
            busyId={busyId}
            onEdit={(j) => setEditing(j)}
            onPause={pause}
            onResume={resume}
            onDelete={(j) => setPendingDelete(j)}
          />
        ))}
      </div>
      {editing ? (
        <RoutineDialog
          agentId={agentId}
          token={authedToken}
          job={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={(saved, created) => {
            setEditing(null);
            setNote({ text: `${created ? "Created" : "Saved"} ${routineName(saved)}.`, error: false });
            jobs.refresh();
          }}
        />
      ) : null}
      {pendingDelete ? (
        <ConfirmDialog
          title="Delete routine"
          body={`Delete "${routineName(pendingDelete)}"? It stops running and cannot be recovered. Tasks it already created stay on the board.`}
          confirmLabel="Delete"
          onClose={() => setPendingDelete(null)}
          onConfirm={() => {
            const job = pendingDelete;
            setPendingDelete(null);
            remove(job);
          }}
        />
      ) : null}
    </section>
  );
}
