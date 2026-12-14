// S-417 / ADR-0024 D7: what the task page shows for the tool calls the
// agent reported. Pure helpers; the page renders them.
import type { TaskToolEvents, ToolEvent, ToolEventsExecution, ToolEventsStatus } from "./api";

export type ToolEventsBadge = {
  readonly label: string;
  readonly chip: string;
  readonly title: string;
};

// A worse status wins the badge. A gap is the finding the badge exists
// for; "not recorded" says the record is absent, which is worse than one
// still being written.
const RANK: Record<ToolEventsStatus, number> = { gap: 3, not_reported: 2, pending: 1, complete: 0 };

// worstExecution is the execution whose status the badge shows: the worst
// across all of the task's executions, the latest (first) on a tie. Null
// when the task has never run.
export function worstExecution(executions: readonly ToolEventsExecution[]): ToolEventsExecution | null {
  let worst: ToolEventsExecution | null = null;
  for (const x of executions) {
    if (!worst || (RANK[x.tool_events_status] ?? 0) > (RANK[worst.tool_events_status] ?? 0)) worst = x;
  }
  return worst;
}

export function missingCount(ranges: readonly { from: number; to: number }[]): number {
  return ranges.reduce((n, r) => n + Math.max(0, r.to - r.from + 1), 0);
}

function plural(n: number, word: string): string {
  return `${n} ${word}${n === 1 ? "" : "s"}`;
}

const REASON_TEXT: Record<string, string> = {
  missing_close: "Gap: runtime stopped before the close",
  post_close_activity: "Gap: activity after the close",
  seq_cap: "Gap: more calls than the record holds",
};

// gapLabel names the first reason the check gave; the badge title lists
// them all.
function gapLabel(read: Pick<TaskToolEvents, "reasons" | "missing_ranges">): string {
  const first = read.reasons[0] ?? "";
  if (first === "missing_seq") {
    const n = missingCount(read.missing_ranges);
    return n > 0 ? `Gap: ${n} missing` : "Gap: events missing";
  }
  return REASON_TEXT[first] ?? "Gap in the record";
}

function reasonSentence(reason: string, read: Pick<TaskToolEvents, "missing_ranges">): string {
  if (reason === "missing_seq") {
    const ranges = read.missing_ranges.map((r) => (r.from === r.to ? `${r.from}` : `${r.from}–${r.to}`)).join(", ");
    return ranges ? `events ${ranges} never arrived` : "some events never arrived";
  }
  if (reason === "missing_close") return "the runtime stopped before it closed the record";
  if (reason === "post_close_activity") return "tool calls arrived after the record was closed";
  if (reason === "seq_cap") return "the task made more calls than the record holds";
  return reason.replace(/_/g, " ");
}

// toolEventsBadge describes the execution `read` holds. `earlier` is true
// when that execution is not the task's latest attempt.
export function toolEventsBadge(read: TaskToolEvents, earlier: boolean): ToolEventsBadge {
  const suffix = earlier ? " (earlier attempt)" : "";
  const source = "Reported by the agent's runtime.";
  switch (read.status) {
    case "complete":
      return {
        label: `${plural(read.calls, "tool call")} recorded${suffix}`,
        chip: "chip-done",
        title: `Every tool call the agent reported arrived. ${source}`,
      };
    case "gap":
      return {
        label: `${gapLabel(read)}${suffix}`,
        chip: "chip-error",
        title: `The tool-call record has a gap: ${read.reasons.map((r) => reasonSentence(r, read)).join("; ")}. ${source}`,
      };
    case "pending":
      return {
        label: `${plural(read.calls, "tool call")} so far${suffix}`,
        chip: "chip-pending",
        title: `The task is still running or not yet checked. ${source}`,
      };
    default:
      return {
        label: `Not recorded (older runtime or recording off)${suffix}`,
        chip: "chip-idle",
        title: "The agent's runtime sent no tool-call record for this attempt.",
      };
  }
}

// eventSummary is one list row: what ran, where, how it went, and the
// allowlisted fields the control plane kept (never arguments or output).
export function eventSummary(e: ToolEvent): { title: string; meta: string } {
  const title = e.tool ? `${e.kind} · ${e.tool}` : e.kind;
  const parts: string[] = [];
  if (e.origin) parts.push(e.origin.replace(/_/g, " "));
  if (e.ok === true) parts.push("ok");
  if (e.ok === false) parts.push(e.error_class ? `failed (${e.error_class})` : "failed");
  if (typeof e.duration_ms === "number") parts.push(`${e.duration_ms} ms`);
  for (const [k, v] of Object.entries(e.fields ?? {})) {
    if (v === null || typeof v === "object") continue;
    parts.push(`${k}=${String(v)}`);
  }
  return { title: `#${e.seq} ${title}`, meta: parts.join(" · ") };
}
