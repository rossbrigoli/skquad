// S-122: pure helpers for the agent chat UI — ordering, tool-call rendering,
// and the tiny context-size status bar. Kept free of React so they are unit
// testable and reusable.
import type { Message } from "./api";
import { orText } from "./format";

export type ChatToolCall = {
  name: string;
  arguments: unknown;
  ok: boolean;
  result: string;
  // S-163: subagent transparency — the full captured thread when the
  // tool is spawn_subagent (emitted by the runtime since S-163).
  subagent?: SubagentInfo;
};

export type SubagentThreadEntry = {
  role: "user" | "assistant" | "tool" | "notice";
  content: string;
  name?: string;
  ok?: boolean;
  tool_calls?: { name: string; arguments?: unknown }[];
};

export type SubagentInfo = {
  thread: SubagentThreadEntry[];
  turns: number;
  steps: string[];
};

/** Chronological order (oldest first); the chat box anchors the newest at the
 *  bottom via CSS so new messages push up like ChatGPT/Telegram. */
export function sortChatMessages(messages: Message[]): Message[] {
  return [...messages].sort((a, b) => (a.created_at ?? "").localeCompare(b.created_at ?? ""));
}

/** S-301 follow-up: the task a chat message belongs to, if any. Task
 * thread messages (progress, results, thread posts) carry
 * payload.task_id; plain chat messages do not. */
export function chatTaskId(msg: Message): string | null {
  const id = msg.payload?.task_id;
  return typeof id === "string" && id !== "" ? id : null;
}

// The three task-lifecycle markers the control plane emits into the chat
// thread (S-301 follow-up). Rendered as thin dividers (started/done) or
// a 🤖 Details chip (delegated) instead of a plain bubble.
export type TaskLifecycle = "started" | "done" | "delegated";

/** S-301 follow-up: read the task_lifecycle marker off a message, if
 * present. Returns null for ordinary messages (including ordinary
 * task-thread turns that only carry task_id). */
export function chatTaskLifecycle(msg: Message): TaskLifecycle | null {
  const v = msg.payload?.task_lifecycle;
  return v === "started" || v === "done" || v === "delegated" ? v : null;
}

/** Parse `payload.tool_calls` (emitted by the agent runtime since S-122)
 *  into renderable tool calls. Malformed entries are skipped, never thrown. */
export function chatToolCalls(msg: Message): ChatToolCall[] {
  const raw = msg.payload?.tool_calls;
  if (!Array.isArray(raw)) return [];
  const calls: ChatToolCall[] = [];
  for (const item of raw) {
    if (!item || typeof item !== "object" || Array.isArray(item)) continue;
    const entry = item as Record<string, unknown>;
    const name = typeof entry.name === "string" && entry.name.trim() !== "" ? entry.name.trim() : "tool";
    const call: ChatToolCall = {
      name,
      arguments: entry.arguments ?? {},
      ok: entry.ok !== false,
      result: typeof entry.result === "string" ? entry.result : "",
    };
    const sub = parseSubagent(entry.subagent);
    if (sub) call.subagent = sub;
    calls.push(call);
  }
  return calls;
}

/** S-189: stable React keys for lists without natural ids. Content-derived,
 * with an occurrence suffix so exact duplicates stay unique. Only valid for
 * lists that are not reordered/edited in place while rendered. */
export function uniqueContentKeys<T>(items: T[], keyOf: (item: T) => string): string[] {
  const seen = new Map<string, number>();
  return items.map((item) => {
    const base = keyOf(item);
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    return n > 1 ? `${base}#${n}` : base;
  });
}

function toolCallsFromRaw(raw: unknown): { name: string; arguments: unknown }[] | null {
  if (!Array.isArray(raw)) {
    return null;
  }
  return raw
    .filter((c): c is Record<string, unknown> => !!c && typeof c === "object")
    .map((c) => ({
      name: typeof c.name === "string" ? c.name : "tool",
      arguments: c.arguments,
    }));
}

function threadEntryFromItem(item: unknown): SubagentThreadEntry | null {
  if (!item || typeof item !== "object" || Array.isArray(item)) {
    return null;
  }
  const entry = item as Record<string, unknown>;
  const role = entry.role;
  if (role !== "user" && role !== "assistant" && role !== "tool" && role !== "notice") {
    return null;
  }
  const parsed: SubagentThreadEntry = {
    role,
    content: typeof entry.content === "string" ? entry.content : "",
  };
  if (typeof entry.name === "string") parsed.name = entry.name;
  if (typeof entry.ok === "boolean") parsed.ok = entry.ok;
  const calls = toolCallsFromRaw(entry.tool_calls);
  if (calls) parsed.tool_calls = calls;
  return parsed;
}

/** Lenient parse of the S-163 `subagent` payload; returns null when the
 *  shape is unusable (older runtimes, truncated payloads, junk). */
export function parseSubagent(raw: unknown): SubagentInfo | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const value = raw as Record<string, unknown>;
  const rawThread = Array.isArray(value.thread) ? value.thread : [];
  const thread: SubagentThreadEntry[] = [];
  for (const item of rawThread) {
    const entry = threadEntryFromItem(item);
    if (entry) thread.push(entry);
  }
  const turns = typeof value.turns === "number" && Number.isFinite(value.turns) ? value.turns : 0;
  const steps = Array.isArray(value.steps)
    ? value.steps.filter((s): s is string => typeof s === "string")
    : [];
  if (thread.length === 0 && steps.length === 0) return null;
  return { thread, turns, steps };
}

/** One-line summary for the subagent chip: "3 steps (a → b → c), 4 turns". */
export function subagentSummary(info: SubagentInfo): string {
  const parts: string[] = [];
  if (info.steps.length > 0) {
    const shown = info.steps.length > 6 ? info.steps.slice(0, 6).concat("…") : info.steps;
    parts.push(`${info.steps.length} step${info.steps.length === 1 ? "" : "s"} (${shown.join(" → ")})`);
  } else {
    parts.push("no tool steps");
  }
  parts.push(`${info.turns} turn${info.turns === 1 ? "" : "s"}`);
  return parts.join(", ");
}

/** Last-known context size (prompt tokens) for this conversation: the
 *  `context_tokens` the runtime recorded on the most recent agent reply —
 *  i.e. the prompt size of the last actual LLM call. Null until the agent
 *  has answered at least once on a runtime that reports usage. */
export function chatContextTokens(messages: Message[]): number | null {
  const sorted = sortChatMessages(messages);
  for (let i = sorted.length - 1; i >= 0; i--) {
    const msg = sorted[i];
    if (msg.from_type !== "agent") continue;
    const value = msg.payload?.context_tokens;
    if (typeof value === "number" && Number.isFinite(value) && value >= 0) return value;
  }
  return null;
}

export function truncateText(value: string, max: number): string {
  if (max <= 0 || value.length <= max) return value;
  return value.slice(0, max).trimEnd() + "…";
}

function collapseWhitespace(value: string): string {
  let out = "";
  let inWhitespace = true;
  for (const char of value) {
    if (char.trim() === "") {
      inWhitespace = true;
      continue;
    }
    if (out !== "" && inWhitespace) {
      out += " ";
    }
    out += char;
    inWhitespace = false;
  }
  return out;
}

/** One-line summary of tool arguments for the collapsed row. */
export function summarizeToolArgs(args: unknown, max = 90): string {
  let text: string;
  if (typeof args === "string") {
    text = args;
  } else {
    try {
      text = JSON.stringify(args);
    } catch {
      text = String(args);
    }
  }
  if (!text || text === "{}" || text === "null") return "";
  return truncateText(collapseWhitespace(text), max);
}

/** Pretty-printed, bounded JSON for the expanded tool-call detail. */
export function prettyToolArgs(args: unknown, max = 2000): string {
  let text: string;
  if (typeof args === "string") {
    text = args;
  } else {
    try {
      text = JSON.stringify(args, null, 2) ?? String(args);
    } catch {
      text = String(args);
    }
  }
  return truncateText(text, max);
}

/** Display string for the context-size status bar. */
export function formatContextTokens(value: number): string {
  return value.toLocaleString("en-US");
}

// S-154: if an agent never replies (crash, lost message), the composer must
// not stay locked forever — the pending-turn lock expires after this window.
export const CHAT_TURN_LOCK_MS = 5 * 60 * 1000;

// S-175: terminal message statuses — a user message in one of these states
// can never produce an agent reply, so it must not keep the turn "pending".
// "cancelled" is set by the chat stop button; dead/expired messages were
// never answered either.
const TURN_TERMINAL_STATUSES = new Set(["cancelled", "dead", "expired"]);

/** S-262: an *interim* progress reply (S-195 `payload.interim` flag) is
 *  not the end of the agent's turn — more messages are still coming.
 *  Strict boolean check: anything else (missing flag, non-`true` values,
 *  user-authored messages) counts as not interim. */
export function isInterimChatReply(msg: Message): boolean {
  return msg.from_type === "agent" && msg.payload?.interim === true;
}

/** S-265: the terminal closure the runtime posts when the LLM call fails
 *  (`payload.turn_error`, see runtime `_close_failed_turn`). Renderers use
 *  this to style the message as an error; it is NOT interim, so
 *  `agentTurnPending` releases the composer as soon as it arrives. */
export function isTurnErrorMessage(msg: Message): boolean {
  return msg.from_type === "agent" && msg.payload?.turn_error === true;
}

/** True while the agent's turn is still in flight. S-154 baseline: the
 *  chronologically-last message is from a user (no agent reply after it).
 *  S-262 extends this through multi-message turns: a last message that is
 *  an *interim* agent progress note (S-195) also keeps the turn pending —
 *  the turn completes only on the final (non-interim) reply or the
 *  `turn_error` closure the runtime posts when the turn dies. In both cases
 *  the lock window is measured from the last message's `created_at` and
 *  terminal statuses release immediately, so a dropped final reply can
 *  never lock the composer forever (existing expiry fail-safe reused). */
export function agentTurnPending(
  messages: Message[],
  nowMs: number,
  lockWindowMs: number = CHAT_TURN_LOCK_MS,
): boolean {
  const sorted = sortChatMessages(messages);
  const last = sorted[sorted.length - 1];
  if (!last) return false;
  const sentAt = Date.parse(last.created_at ?? "");
  if (!Number.isFinite(sentAt) || nowMs - sentAt >= lockWindowMs) return false;
  const turnInFlight = last.from_type === "user" || isInterimChatReply(last);
  if (turnInFlight && !TURN_TERMINAL_STATUSES.has(last.status)) return true;
  // #612: a reply ends its own turn, but a message that waited behind it
  // starts the next one.
  return chatQueue(sorted).answering !== null;
}

/** #612: the user's chat messages the agent has not answered yet. The
 *  runtime answers them one at a time, oldest first, and acks each one
 *  only when its turn ends, so they are the user messages still
 *  "pending". `answering` is the one the agent is on; `queued` wait
 *  behind it. A final reply answers its own message (correlation id)
 *  and, as turns run in order, every earlier one; a reply without a
 *  correlation id (older runtimes) answers everything before it. */
export type ChatQueue = { readonly answering: Message | null; readonly queued: readonly Message[] };

export function chatQueue(messages: readonly Message[]): ChatQueue {
  const sorted = sortChatMessages([...messages]);
  let waiting: Message[] = [];
  for (const msg of sorted) {
    if (msg.from_type === "user") {
      if (msg.status === "pending") waiting.push(msg);
      continue;
    }
    if (msg.from_type !== "agent" || isInterimChatReply(msg)) continue;
    const answered = msg.correlation_id ? waiting.findIndex((m) => m.id === msg.correlation_id) : waiting.length - 1;
    if (answered >= 0) waiting = waiting.slice(answered + 1);
  }
  return { answering: waiting[0] ?? null, queued: waiting.slice(1) };
}

/** #612: the thread in the order turns ran. A message sent while the
 *  agent was busy waited for the reply before it, so it is shown after
 *  that reply rather than at the time it was typed. Messages with an
 *  unreadable time keep the plain time order. */
export function inAnswerOrder(sorted: readonly Message[]): Message[] {
  const times = sorted.map((m) => Date.parse(m.created_at ?? ""));
  if (times.some((t) => !Number.isFinite(t))) return [...sorted];
  const repliedAt = new Map<string, number>();
  sorted.forEach((m, i) => {
    const corr = m.correlation_id;
    if (m.from_type === "agent" && corr && !isInterimChatReply(m) && !repliedAt.has(corr)) repliedAt.set(corr, times[i]);
  });
  // A moved message sorts just after the reply it waited for (+0.5 ms).
  let previousTurnEnd = Number.NEGATIVE_INFINITY;
  const keyed = sorted.map((msg, index) => {
    let key = times[index];
    if (msg.from_type === "user") {
      if (previousTurnEnd >= key) key = previousTurnEnd + 0.5;
      previousTurnEnd = Math.max(previousTurnEnd, repliedAt.get(msg.id) ?? Number.NEGATIVE_INFINITY);
    }
    return { msg, key, index };
  });
  keyed.sort((a, b) => a.key - b.key || a.index - b.index);
  return keyed.map((k) => k.msg);
}

// S-416 (AgentSubagent board): a task run shows in the chat as one divider
// ("Task T-29 · 2 hours ago") and one task row (state chip, ref · title,
// Details), instead of a "started" divider, a delegation chip and a "done"
// divider. taskMarkerViews decides, per lifecycle message, which of the two
// it draws: the divider sits at the run's first marker, the row at the
// delegation (or at "started" when no delegation follows), and "done" only
// flips the row to Done. A "done" with no earlier marker draws both.
export type TaskMarkerView = { readonly divider: boolean; readonly row: boolean; readonly done: boolean };

function laterLifecycle(sorted: readonly Message[], from: number, taskId: string): TaskLifecycle[] {
  const kinds: TaskLifecycle[] = [];
  for (let j = from + 1; j < sorted.length; j++) {
    const kind = chatTaskLifecycle(sorted[j]);
    if (kind && (chatTaskId(sorted[j]) ?? "") === taskId) kinds.push(kind);
  }
  return kinds;
}

// runEndsDone: the run that this marker belongs to reaches "done" before
// the task is claimed again.
function runEndsDone(later: readonly TaskLifecycle[]): boolean {
  for (const kind of later) {
    if (kind === "done") return true;
    if (kind === "started") return false;
  }
  return false;
}

export function taskMarkerViews(sorted: readonly Message[]): Map<string, TaskMarkerView> {
  const views = new Map<string, TaskMarkerView>();
  const openRuns = new Set<string>();
  // Runs that already drew their row: a re-spawned task sub-agent (a
  // rework round) posts another "delegated" and must not add a second row.
  const rowDrawn = new Set<string>();
  sorted.forEach((msg, i) => {
    const kind = chatTaskLifecycle(msg);
    if (!kind) return;
    const taskId = chatTaskId(msg) ?? "";
    const later = laterLifecycle(sorted, i, taskId);
    if (kind === "started") {
      const row = later[0] !== "delegated";
      views.set(msg.id, { divider: true, row, done: runEndsDone(later) });
      openRuns.add(taskId);
      rowDrawn.delete(taskId);
      if (row) rowDrawn.add(taskId);
    } else if (kind === "delegated") {
      views.set(msg.id, { divider: !openRuns.has(taskId), row: !rowDrawn.has(taskId), done: runEndsDone(later) });
      openRuns.add(taskId);
      rowDrawn.add(taskId);
    } else {
      const open = openRuns.has(taskId);
      views.set(msg.id, { divider: !open, row: !open, done: true });
      openRuns.delete(taskId);
      rowDrawn.delete(taskId);
    }
  });
  return views;
}

// taskMarkerLabel: the ref and title a lifecycle message names, from the
// board when the task is still there, else from the marker's own payload.
export function taskMarkerLabel(
  msg: Message,
  task: { task_number?: number; title?: string } | undefined,
): { ref: string; title: string } {
  const payloadRef = typeof msg.payload?.task_ref === "string" ? msg.payload.task_ref : "";
  const payloadTitle = typeof msg.payload?.task_title === "string" ? msg.payload.task_title : "";
  const ref = task?.task_number ? `T-${task.task_number}` : payloadRef;
  const title = orText(task?.title, orText(payloadTitle, "a task no longer on the board"));
  return { ref, title };
}

// taskRunState: the chip on a task row. A run whose "done" marker is in
// the chat reads Done whatever the board says now.
export function taskRunState(status: string | undefined, done: boolean): { label: string; chipClass: string; live: boolean } {
  if (done || status === "done") return { label: "Done", chipClass: "chip-done", live: false };
  switch (status) {
    case "in-progress":
      return { label: "Live", chipClass: "chip-running", live: true };
    case "in-review":
      return { label: "In review", chipClass: "chip-pending", live: false };
    case "blocked":
      return { label: "Blocked", chipClass: "chip-error", live: false };
    case "todo":
    case "backlog":
      return { label: "Queued", chipClass: "chip-idle", live: false };
    default:
      return { label: "Ended", chipClass: "chip-idle", live: false };
  }
}

// S-416: the sub-agent thread as a timeline (AgentSubagent board): each
// assistant turn is a step (its text, then a tag per tool it called), and
// each tool result lands on the tag that asked for it. The first user
// entry is the task; it shows in the panel's Task box, not as a step.
export type TimelineTool = { name: string; args: unknown; ok?: boolean; result?: string };
export type TimelineItem =
  | { kind: "step"; text: string; tools: TimelineTool[] }
  | { kind: "notice"; text: string };

export function subagentTask(thread: readonly SubagentThreadEntry[]): string {
  return thread.find((e) => e.role === "user")?.content ?? "";
}

function attachResult(items: TimelineItem[], entry: SubagentThreadEntry): void {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.kind !== "step") continue;
    const open = item.tools.find((t) => t.result === undefined && t.ok === undefined && t.name === (entry.name ?? t.name));
    if (open) {
      open.ok = entry.ok ?? true;
      open.result = entry.content;
      return;
    }
    break;
  }
  items.push({ kind: "step", text: "", tools: [{ name: entry.name ?? "tool", args: undefined, ok: entry.ok ?? true, result: entry.content }] });
}

export function subagentTimeline(thread: readonly SubagentThreadEntry[]): TimelineItem[] {
  const items: TimelineItem[] = [];
  let taskSeen = false;
  for (const entry of thread) {
    if (entry.role === "notice") {
      items.push({ kind: "notice", text: entry.content });
    } else if (entry.role === "user") {
      if (taskSeen) items.push({ kind: "step", text: entry.content, tools: [] });
      taskSeen = true;
    } else if (entry.role === "assistant") {
      items.push({
        kind: "step",
        text: entry.content.trim(),
        tools: (entry.tool_calls ?? []).map((c) => ({ name: c.name, args: c.arguments })),
      });
    } else {
      attachResult(items, entry);
    }
  }
  return items;
}

/** ADR-0028 D5: places timed items (the agent's approval requests) among
 * the sorted chat messages. Each item goes before the first message
 * created after it; items newer than every message go in tail. Items
 * keep their order. */
export function placeByTime<T extends { created_at: string }>(
  sorted: readonly Message[],
  items: readonly T[],
): { before: Map<string, T[]>; tail: T[] } {
  const before = new Map<string, T[]>();
  const tail: T[] = [];
  const ordered = [...items].sort((a, b) => a.created_at.localeCompare(b.created_at));
  let i = 0;
  for (const item of ordered) {
    const at = Date.parse(item.created_at);
    // A message is passed over unless it is known to be newer than the
    // item: an unparseable time on either side counts as "not newer".
    const notNewer = (msgAt: number) =>
      Number.isNaN(msgAt) || Number.isNaN(at) || msgAt <= at;
    while (i < sorted.length && notNewer(Date.parse(sorted[i].created_at ?? ""))) i++;
    if (i < sorted.length) {
      const list = before.get(sorted[i].id) ?? [];
      list.push(item);
      before.set(sorted[i].id, list);
    } else {
      tail.push(item);
    }
  }
  return { before, tail };
}

// S-474: the runtime asks an agent to end a task reply with a status line
// ("skquad_status: done" or "skquad_status: blocked"), which it reads to
// settle the task. People do not need to see it: drop such lines (with or
// without backticks) and the blank space they leave at the end.
const STATUS_MARKER_LINE = /^[ \t>*_-]*`?skquad_status:\s*(?:done|blocked)\b[^\n]*$/gim;

export function stripStatusMarker(text: string): string {
  if (!/skquad_status/i.test(text)) return text;
  return text.replace(STATUS_MARKER_LINE, "").replace(/\n{3,}/g, "\n\n").trimEnd();
}
