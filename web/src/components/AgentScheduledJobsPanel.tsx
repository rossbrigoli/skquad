"use client";

// S-348 (UI-1): agent "Scheduled jobs" tab — the owner-facing view of
// the S-281 cron jobs this agent scheduled. Lists every job (enabled or
// not) with its schedule, status, next fire and last fire outcome, and
// lets the squad owner (or a platform admin) pause / resume / delete
// them. Read + manage, never create: creating cron jobs stays the
// agent's own `cron` builtin's job.

import { useState } from "react";
import { ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import { orText } from "../lib/format";
import {
  deleteScheduledJob,
  jobStatus,
  lastFireLabel,
  pauseScheduledJob,
  resumeScheduledJob,
  scheduleLabel,
  scheduledJobsIsEmpty,
  type ScheduledJob,
  type ScheduledJobsResponse,
} from "../lib/scheduledJobs";
import { Loading } from "./Loading";
import { ConfirmDialog } from "./ConfirmDialog";

function shortId(id: string): string {
  return id.length > 8 ? `${id.slice(0, 8)}…` : id;
}

function formatTime(value?: string): string {
  if (!value) return "—";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? value : parsed.toLocaleString();
}

function messageExcerpt(job: ScheduledJob): string {
  const raw = (job.message ?? "").trim();
  if (!raw) return "(no prompt)";
  return raw.length > 120 ? `${raw.slice(0, 120)}…` : raw;
}

function JobRow({
  job,
  busyId,
  onPause,
  onResume,
  onDelete,
}: {
  readonly job: ScheduledJob;
  readonly busyId: string;
  readonly onPause: (job: ScheduledJob) => void;
  readonly onResume: (job: ScheduledJob) => void;
  readonly onDelete: (job: ScheduledJob) => void;
}) {
  const status = jobStatus(job);
  const busy = busyId === job.id;
  return (
    <div className={`inbox-row inbox-${status === "active" ? "pending" : "dead"}`}>
      <div className="inbox-main">
        <div className="inbox-subject">
          <span className="inbox-type">{orText(job.title, "scheduled task")}</span>
          <span className="inbox-from">{scheduleLabel(job)}</span>
          <span className="inbox-id mono">{shortId(job.id)}</span>
        </div>
        <div className="inbox-excerpt">{messageExcerpt(job)}</div>
        <div className="inbox-status">
          {status === "active" ? <>active · next fire {formatTime(job.next_run_at)}</> : null}
          {status === "paused" ? <>paused by owner</> : null}
          {status === "auto-disabled" ? <>auto-disabled · {job.disabled_reason}</> : null}
          {" · "}
          <span>{lastFireLabel(job)}</span>
        </div>
      </div>
      <div className="inbox-side">
        {status === "active" ? (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onPause(job)}>
            {busy ? <Loading>Pausing…</Loading> : "Pause"}
          </button>
        ) : (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onResume(job)}>
            {busy ? <Loading>Resuming…</Loading> : "Resume"}
          </button>
        )}
        <button type="button" className="btn btn-sm btn-danger" disabled={busy} onClick={() => onDelete(job)}>
          Delete
        </button>
      </div>
    </div>
  );
}

export function AgentScheduledJobsPanel({ agentId }: { readonly agentId: string }) {
  const { token, mode } = useAuth();
  const jobs = useApi<ScheduledJobsResponse>(`/agents/${agentId}/scheduled-jobs`, 15000);
  const [busyId, setBusyId] = useState("");
  const [note, setNote] = useState("");
  const [pendingDelete, setPendingDelete] = useState<ScheduledJob | null>(null);

  const authedToken = mode === "oidc" ? "" : token;

  function errNote(err: unknown, verb: string): string {
    return err instanceof ApiError ? `${verb} failed: ${err.message}` : `${verb} failed.`;
  }

  async function run(job: ScheduledJob, doneLabel: string, errVerb: string, fn: () => Promise<unknown>) {
    setBusyId(job.id);
    setNote("");
    try {
      await fn();
      setNote(`${doneLabel} ${orText(job.title, shortId(job.id))}.`);
      jobs.refresh();
    } catch (err) {
      setNote(errNote(err, errVerb));
      jobs.refresh();
    } finally {
      setBusyId("");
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
  if (scheduledJobsIsEmpty(jobs.data)) {
    return (
      <p className="field-hint">
        No routines yet. This agent has not scheduled any recurring or future work with its cron tool.
      </p>
    );
  }

  return (
    <section className="inbox-panel" style={{ marginTop: "var(--space-4, 16px)" }}>
      {note ? <p className="field-hint">{note}</p> : null}
      <div className="section-head">
        <h3>
          {/* S-398: the tab and its jobs are called Routines in the UI. */}
          Routines <span className="metric-chip-sub">({jobs.data?.jobs?.length ?? 0})</span>
        </h3>
      </div>
      <div className="inbox-list">
        {(jobs.data?.jobs ?? []).map((job) => (
          <JobRow
            key={job.id}
            job={job}
            busyId={busyId}
            onPause={pause}
            onResume={resume}
            onDelete={(j) => setPendingDelete(j)}
          />
        ))}
      </div>
      {pendingDelete ? (
        <ConfirmDialog
          title="Delete routine"
          body={`Delete "${orText(pendingDelete.title, shortId(pendingDelete.id))}"? The routine will stop running and cannot be recovered.`}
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
