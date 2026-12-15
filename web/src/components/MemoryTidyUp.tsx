"use client";

// S-461: "Tidy up memory" on the agent's Memory tab.
//
// The card has four states, taken from the newest tidy-up plan:
//
//   idle     — what a tidy-up does, and "Tidy up" (asks first: it runs a
//              task on the agent's board, with the agent's model).
//   planning — the agent is reading its memories; the card checks back
//              every few seconds. "Stop" discards the plan.
//   ready    — the proposal in one line and its size saving; "Review"
//              opens the plan, where each change can be unticked before
//              Apply. "Discard" throws the plan away.
//   failed   — why the last one did not finish (for a day), with
//              "Try again" and "Dismiss".
//
// Nothing changes in memory until Apply. The server checks every change
// again then and skips any whose memories changed since.

import { useEffect, useState } from "react";
import Link from "next/link";
import { ApiError } from "../lib/api";
import { formatRelativeTime } from "../lib/format";
import { useApi } from "../lib/useApi";
import {
  appliedNote,
  applyTidyUp,
  discardTidyUp,
  failureText,
  opIsStale,
  planHeadline,
  startTidyUp,
  TIDY_UP_POLL_MS,
  tidyUpCard,
  tidyUpCounts,
  tidyUpListPath,
  tidyUpPlanPath,
  tokenSaving,
  type TidyUpList,
  type TidyUpOp,
  type TidyUpPlan,
  type TidyUpPlanView,
  type TidyUpSource,
} from "../lib/memoryTidyUp";
import { Modal } from "./Modal";

function actionError(err: unknown, what: string): string {
  return err instanceof ApiError ? `${what} failed: ${err.message}` : `${what} failed.`;
}

function excerpt(content: string, max = 400): string {
  const flat = content.replaceAll(/\s+/g, " ").trim();
  return flat.length > max ? `${flat.slice(0, max).trimEnd()}…` : flat;
}

function TaskLink({ plan }: { readonly plan: TidyUpPlan }) {
  if (!plan.task_id || !plan.squad_id) return null;
  return (
    <Link className="memory-task-link" href={`/squads/${plan.squad_id}/tasks/${plan.task_id}`}>
      Open the task
    </Link>
  );
}

function StartDialog({
  agentId,
  token,
  onClose,
  onStarted,
}: {
  readonly agentId: string;
  readonly token: string;
  readonly onClose: () => void;
  readonly onStarted: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function start() {
    setBusy(true);
    setError("");
    try {
      await startTidyUp(agentId, token);
      onStarted();
    } catch (err) {
      setError(actionError(err, "Starting the tidy-up"));
      setBusy(false);
    }
  }
  const footer = (
    <>
      <button type="button" className="btn" onClick={onClose} disabled={busy}>
        Cancel
      </button>
      <button type="button" className="btn btn-primary" onClick={() => void start()} disabled={busy}>
        {busy ? "Starting…" : "Start tidy-up"}
      </button>
    </>
  );
  return (
    <Modal title="Tidy up memory?" onClose={onClose} footer={footer}>
      <p>
        The agent reads its memories and proposes which to remove (noise, duplicates, things out of date) and which to merge
        into one shorter entry.
      </p>
      <p className="field-hint">
        It runs as a task on the agent&apos;s board and uses the agent&apos;s model. Nothing changes until you review the
        plan and apply it.
      </p>
      {error ? (
        <p className="notice error" role="alert">
          {error}
        </p>
      ) : null}
    </Modal>
  );
}

function SourceQuote({ source }: { readonly source: TidyUpSource | undefined }) {
  return (
    <blockquote className={source ? "tidy-op-old" : "tidy-op-old tidy-op-gone"}>
      {source ? excerpt(source.content) : "No longer in memory."}
    </blockquote>
  );
}

function OpRow({
  op,
  sources,
  ticked,
  onToggle,
}: {
  readonly op: TidyUpOp;
  readonly sources: Record<string, TidyUpSource> | undefined;
  readonly ticked: boolean;
  readonly onToggle: () => void;
}) {
  const stale = opIsStale(op, sources);
  const merge = op.kind === "merge";
  const title = merge ? `Merge ${op.ids.length} memories` : "Remove";
  const subject = merge ? (op.content ?? "") : (sources?.[op.ids[0]]?.content ?? "");
  return (
    <li className={`tidy-op tidy-op-${op.kind}`}>
      <label className="tidy-op-check">
        <input
          type="checkbox"
          checked={ticked && !stale}
          disabled={stale}
          onChange={onToggle}
          aria-label={`Apply: ${title.toLowerCase()}: ${excerpt(subject, 60) || "a memory that is no longer there"}`}
        />
        <span className="tidy-op-kind">{title}</span>
      </label>
      {op.reason ? <p className="tidy-op-reason">Why: {op.reason}</p> : null}
      {merge ? (
        <>
          <blockquote className="tidy-op-new">{op.content}</blockquote>
          <details className="tidy-op-sources">
            <summary>Replaces {op.ids.length} memories</summary>
            {op.ids.map((id) => (
              <SourceQuote key={id} source={sources?.[id]} />
            ))}
          </details>
        </>
      ) : (
        <SourceQuote source={sources?.[op.ids[0]]} />
      )}
      {stale ? (
        <p className="field-hint tidy-op-stale">Its memories changed since the plan was made, so it will be skipped.</p>
      ) : null}
    </li>
  );
}

function ReviewDialog({
  agentId,
  planId,
  token,
  onClose,
  onApplied,
  onDiscarded,
}: {
  readonly agentId: string;
  readonly planId: string;
  readonly token: string;
  readonly onClose: () => void;
  readonly onApplied: (plan: TidyUpPlan) => void;
  readonly onDiscarded: () => void;
}) {
  const view = useApi<TidyUpPlanView>(tidyUpPlanPath(agentId, planId));
  const [unticked, setUnticked] = useState<ReadonlySet<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const plan = view.data;
  const ops = plan?.ops ?? [];
  const live = ops.filter((op) => !opIsStale(op, plan?.sources));
  const chosen = live.filter((op) => !unticked.has(op.id));

  function toggle(id: string) {
    setUnticked((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  async function act(what: string, run: () => Promise<void>) {
    setBusy(true);
    setError("");
    try {
      await run();
    } catch (err) {
      setError(actionError(err, what));
      setBusy(false);
    }
  }

  const apply = () =>
    act("Apply", async () => {
      const skip = live.filter((op) => unticked.has(op.id)).map((op) => op.id);
      onApplied(await applyTidyUp(agentId, planId, skip, token));
    });
  const discard = () =>
    act("Discard", async () => {
      await discardTidyUp(agentId, planId, token);
      onDiscarded();
    });

  const changeNoun = chosen.length === 1 ? "change" : "changes";
  const footer = (
    <>
      <button type="button" className="btn btn-ghost tidy-review-discard" onClick={() => void discard()} disabled={busy || !plan}>
        Discard plan
      </button>
      <button type="button" className="btn" onClick={onClose} disabled={busy}>
        Cancel
      </button>
      <button
        type="button"
        className="btn btn-primary"
        onClick={() => void apply()}
        disabled={busy || plan?.status !== "ready" || chosen.length === 0}
      >
        {busy ? "Working…" : `Apply ${chosen.length} ${changeNoun}`}
      </button>
    </>
  );

  let body;
  if (view.error) {
    body = <p className="notice error">Plan unavailable: {view.error}</p>;
  } else if (!plan) {
    body = <p className="field-hint">Loading the plan…</p>;
  } else {
    const saving = tokenSaving(plan.tokens_before, plan.tokens_after);
    body = (
      <>
        <p className="tidy-review-head">
          {planHeadline(ops)}
          {saving ? <span className="field-hint"> {saving}.</span> : null}
        </p>
        <p className="field-hint">Untick anything you want to keep as it is. Nothing changes until you apply.</p>
        {live.length > 1 ? (
          <div className="tidy-review-bulk">
            <button type="button" className="btn btn-sm" onClick={() => setUnticked(new Set())}>
              Tick all
            </button>
            <button type="button" className="btn btn-sm" onClick={() => setUnticked(new Set(live.map((op) => op.id)))}>
              Untick all
            </button>
          </div>
        ) : null}
        <ul className="tidy-op-list">
          {ops.map((op) => (
            <OpRow key={op.id} op={op} sources={plan.sources} ticked={!unticked.has(op.id)} onToggle={() => toggle(op.id)} />
          ))}
        </ul>
      </>
    );
  }

  return (
    <Modal title="Review the tidy-up" onClose={onClose} footer={footer} wide>
      {body}
      {error ? (
        <p className="notice error" role="alert">
          {error}
        </p>
      ) : null}
    </Modal>
  );
}

function ReadyText({ plan }: { readonly plan: TidyUpPlan }) {
  const counts = tidyUpCounts(plan.ops ?? []);
  const saving = tokenSaving(plan.tokens_before, plan.tokens_after);
  const changes = counts.removals + counts.merges;
  return (
    <p className="memory-tidy-text">
      <strong>The plan is ready.</strong> {planHeadline(plan.ops ?? [])}
      {saving ? ` ${saving}.` : ""}
      {changes > 0 ? " Review it to choose what to apply." : ""}
    </p>
  );
}

export function MemoryTidyUp({
  agentId,
  token,
  supported,
  memoryCount,
  onApplied,
}: {
  readonly agentId: string;
  readonly token: string;
  // compaction_supported from the memory list: older control planes
  // have no tidy-up routes, and the card stays hidden.
  readonly supported: boolean;
  readonly memoryCount: number;
  readonly onApplied: (note: string) => void;
}) {
  const [poll, setPoll] = useState(0);
  const plans = useApi<TidyUpList>(supported ? tidyUpListPath(agentId) : "", poll);
  const [dismissed, setDismissed] = useState("");
  const [starting, setStarting] = useState(false);
  const [reviewing, setReviewing] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const card = tidyUpCard(plans.data?.plans ?? [], Date.now(), dismissed);
  const wantPoll = card.kind === "planning" ? TIDY_UP_POLL_MS : 0;
  useEffect(() => setPoll(wantPoll), [wantPoll]);

  if (!supported || (card.kind === "idle" && memoryCount < 2)) return null;

  async function discard(planId: string) {
    setBusy(true);
    setError("");
    try {
      await discardTidyUp(agentId, planId, token);
      plans.refresh();
    } catch (err) {
      setError(actionError(err, "Stopping the tidy-up"));
    } finally {
      setBusy(false);
    }
  }

  function startButton(label: string) {
    return (
      <button type="button" className="btn" onClick={() => setStarting(true)}>
        {label}
      </button>
    );
  }

  let text;
  let actions;
  switch (card.kind) {
    case "planning":
      text = (
        <p className="memory-tidy-text">
          <strong>Tidying up…</strong> The agent is reading its memories and writing a plan. Started{" "}
          {formatRelativeTime(card.plan.created_at)}.
        </p>
      );
      actions = (
        <>
          <TaskLink plan={card.plan} />
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void discard(card.plan.id)}>
            Stop
          </button>
        </>
      );
      break;
    case "ready":
      text = <ReadyText plan={card.plan} />;
      actions = (
        <>
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void discard(card.plan.id)}>
            Discard
          </button>
          <button type="button" className="btn btn-primary" onClick={() => setReviewing(card.plan.id)}>
            Review
          </button>
        </>
      );
      break;
    case "failed":
      text = <p className="memory-tidy-text">{failureText(card.plan)}</p>;
      actions = (
        <>
          <button type="button" className="btn btn-ghost" onClick={() => setDismissed(card.plan.id)}>
            Dismiss
          </button>
          {startButton("Try again")}
        </>
      );
      break;
    default:
      text = (
        <p className="memory-tidy-text">
          <strong>Tidy up memory.</strong> The agent proposes which memories to remove or merge, to cut noise and size. You
          review the plan before anything changes.
        </p>
      );
      actions = startButton("Tidy up");
  }

  return (
    <section className={`memory-tidy memory-tidy-${card.kind}`} aria-label="Tidy up memory">
      {text}
      <span className="memory-tidy-actions">{actions}</span>
      {error ? (
        <p className="notice error memory-tidy-error" role="alert">
          {error}
        </p>
      ) : null}
      {starting ? (
        <StartDialog
          agentId={agentId}
          token={token}
          onClose={() => setStarting(false)}
          onStarted={() => {
            setStarting(false);
            setError("");
            plans.refresh();
          }}
        />
      ) : null}
      {reviewing ? (
        <ReviewDialog
          agentId={agentId}
          planId={reviewing}
          token={token}
          onClose={() => setReviewing("")}
          onApplied={(plan) => {
            setReviewing("");
            plans.refresh();
            onApplied(appliedNote(plan));
          }}
          onDiscarded={() => {
            setReviewing("");
            plans.refresh();
          }}
        />
      ) : null}
    </section>
  );
}
