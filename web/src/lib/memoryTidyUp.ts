// S-461: memory tidy-up ("compaction") on the agent's Memory tab.
//
// The owner, or a platform admin, asks the agent to tidy up its memory.
// The agent reads its memories in a task and proposes a plan: memories
// to remove and groups to merge into one shorter entry. Nothing changes
// until the owner reviews the plan and applies it; every change can be
// unticked first.
//
//   GET  /api/v1/agents/{id}/memory/compactions             plans, newest first
//   POST /api/v1/agents/{id}/memory/compactions             start a tidy-up
//   GET  /api/v1/agents/{id}/memory/compactions/{plan}      a plan with its sources
//   POST /api/v1/agents/{id}/memory/compactions/{plan}/apply    {skip: [opId]}
//   POST /api/v1/agents/{id}/memory/compactions/{plan}/discard
//
// The memory list says `compaction_supported: true` when the control
// plane has these routes; without it the UI shows nothing.

import { apiPost } from "./api";

export type TidyUpStatus = "planning" | "ready" | "applied" | "discarded" | "expired" | "failed";

export type TidyUpOp = {
  id: string;
  kind: "drop" | "merge";
  ids: string[];
  content?: string;
  reason?: string;
};

export type TidyUpResult = {
  applied_ops: number;
  removed_entries: number;
  created_entries: number;
  unticked?: string[];
  skipped?: { op_id: string; reason: string }[];
};

export type TidyUpPlan = {
  id: string;
  agent_id: string;
  squad_id?: string;
  task_id?: string;
  status: TidyUpStatus;
  ops: TidyUpOp[] | null;
  tokens_before: number;
  tokens_after: number;
  failure_reason?: string;
  result?: TidyUpResult;
  created_at: string;
  updated_at: string;
  expires_at: string;
  applied_at?: string;
};

export type TidyUpSource = { content: string; provenance: string; created_at: string };

export type TidyUpPlanView = TidyUpPlan & { sources?: Record<string, TidyUpSource> };

export type TidyUpList = { plans: TidyUpPlan[] };

// While the agent is still planning, the card checks back this often.
export const TIDY_UP_POLL_MS = 5000;

// A failed or expired tidy-up stays on the card this long.
export const TIDY_UP_FAILURE_SHOWN_MS = 24 * 60 * 60 * 1000;

export function tidyUpListPath(agentId: string): string {
  return `/agents/${agentId}/memory/compactions`;
}

export function tidyUpPlanPath(agentId: string, planId: string): string {
  return `${tidyUpListPath(agentId)}/${encodeURIComponent(planId)}`;
}

export function startTidyUp(agentId: string, token: string): Promise<TidyUpPlan> {
  return apiPost<TidyUpPlan>(tidyUpListPath(agentId), token, {});
}

export function applyTidyUp(agentId: string, planId: string, skip: string[], token: string): Promise<TidyUpPlan> {
  return apiPost<TidyUpPlan>(`${tidyUpPlanPath(agentId, planId)}/apply`, token, { skip });
}

export function discardTidyUp(agentId: string, planId: string, token: string): Promise<TidyUpPlan> {
  return apiPost<TidyUpPlan>(`${tidyUpPlanPath(agentId, planId)}/discard`, token, {});
}

export type TidyUpCard =
  | { kind: "idle" }
  | { kind: "planning"; plan: TidyUpPlan }
  | { kind: "ready"; plan: TidyUpPlan }
  | { kind: "failed"; plan: TidyUpPlan };

// tidyUpCard picks what the card shows from the newest plan: an open
// plan, a recent failure the owner has not dismissed, or nothing.
export function tidyUpCard(plans: readonly TidyUpPlan[], now: number, dismissed: string): TidyUpCard {
  const newest = plans[0];
  if (!newest) return { kind: "idle" };
  if (newest.status === "planning" || newest.status === "ready") return { kind: newest.status, plan: newest };
  if (newest.status !== "failed" && newest.status !== "expired") return { kind: "idle" };
  if (newest.id === dismissed) return { kind: "idle" };
  const ended = Date.parse(newest.updated_at);
  if (Number.isNaN(ended) || now - ended > TIDY_UP_FAILURE_SHOWN_MS) return { kind: "idle" };
  return { kind: "failed", plan: newest };
}

export type TidyUpCounts = { removals: number; merges: number; removed: number; added: number };

// tidyUpCounts: how many changes of each kind, and how many memories go
// and come. A merge removes its sources and adds one entry.
export function tidyUpCounts(ops: readonly TidyUpOp[]): TidyUpCounts {
  const counts: TidyUpCounts = { removals: 0, merges: 0, removed: 0, added: 0 };
  for (const op of ops) {
    counts.removed += op.ids.length;
    if (op.kind === "merge") {
      counts.merges += 1;
      counts.added += 1;
    } else {
      counts.removals += 1;
    }
  }
  return counts;
}

// tokenSaving describes the size estimate, or "" when there is none.
export function tokenSaving(before: number, after: number): string {
  if (before <= 0 || after >= before) return "";
  const percent = Math.round(((before - after) / before) * 100);
  return `About ${before.toLocaleString()} → ${after.toLocaleString()} tokens (${percent}% smaller)`;
}

// planHeadline: the one-line summary of a ready plan.
export function planHeadline(ops: readonly TidyUpOp[]): string {
  const counts = tidyUpCounts(ops);
  if (counts.removals + counts.merges === 0) return "The agent found nothing worth changing.";
  const parts: string[] = [];
  if (counts.removals > 0) parts.push(`remove ${counts.removals} ${counts.removals === 1 ? "memory" : "memories"}`);
  if (counts.merges > 0) parts.push(`merge ${counts.removed - counts.removals} into ${counts.merges}`);
  return `The agent proposes to ${parts.join(" and ")}.`;
}

// opIsStale: a memory the op names is gone or changed since the plan was
// made; apply would skip it, so the review cannot tick it.
export function opIsStale(op: TidyUpOp, sources: Record<string, TidyUpSource> | undefined): boolean {
  return op.ids.some((id) => !sources?.[id]);
}

// failureText explains why a tidy-up did not finish.
export function failureText(plan: TidyUpPlan): string {
  if (plan.status === "expired") return "The last tidy-up plan expired before it was applied.";
  const reason = plan.failure_reason?.trim();
  return reason ? `The last tidy-up did not finish: ${reason}.` : "The last tidy-up did not finish.";
}

// appliedNote: the note after Apply, from the plan's result.
export function appliedNote(plan: TidyUpPlan): string {
  const result = plan.result;
  if (!result) return "Memory tidied up.";
  const parts = [`removed ${result.removed_entries} ${result.removed_entries === 1 ? "memory" : "memories"}`];
  if (result.created_entries > 0) {
    parts.push(`added ${result.created_entries} merged ${result.created_entries === 1 ? "one" : "ones"}`);
  }
  let note = `Memory tidied up: ${parts.join(" and ")}.`;
  const skipped = result.skipped?.length ?? 0;
  if (skipped > 0) {
    note += ` ${skipped} ${skipped === 1 ? "change was" : "changes were"} skipped because ${skipped === 1 ? "its memories" : "their memories"} changed.`;
  }
  return note;
}
