// Skquad UI v2 — unified status vocabulary.
// One key per state, rendered identically everywhere (chip, row, tile, log).
// Design basis: docs/archive/UI-REDESIGN-PROPOSAL.md §3.3

import type { Agent, Task } from "./api";
import { leaseState } from "./format";

export type StatusKey =
  | "running"
  | "waking"
  | "stalled"
  | "blocked"
  | "in-review"
  | "idle"
  | "error"
  | "over-budget"
  | "paused"
  | "backlog"
  | "todo"
  | "done";

export const statusLabels: Record<StatusKey, string> = {
  running: "Running",
  waking: "Waking up…",
  stalled: "Stalled",
  blocked: "Blocked",
  "in-review": "In review",
  idle: "Idle",
  error: "Error",
  "over-budget": "Over budget",
  paused: "Paused",
  backlog: "Backlog",
  todo: "To do",
  done: "Done",
};

// Attention ordering: most urgent first. Used by the inbox and any sort-by-need.
export const statusAttention: Record<StatusKey, number> = {
  error: 0,
  "over-budget": 1,
  stalled: 2,
  blocked: 3,
  "in-review": 4,
  running: 5,
  waking: 5,
  paused: 6,
  todo: 7,
  idle: 8,
  done: 9,
  backlog: 10,
};

export function taskStatus(task: Task): StatusKey {
  if (task.status === "blocked") return "blocked";
  if (task.status === "in-review") return "in-review";
  if (task.status === "done") return "done";
  // S-213: backlog tasks are parked, never lease-checked — no agent runs them.
  if (task.status === "backlog") return "backlog";
  const lease = leaseState(task);
  if (lease === "running") return "running";
  if (lease === "stalled") return "stalled";
  return "todo";
}

export function agentStatus(agent: Agent): StatusKey {
  const status = (agent.status ?? "").toLowerCase();
  if (status === "error" || status === "failed") return "error";
  if (status === "paused") return "paused";
  // S-473: the pod is starting, or the agent has work while still scaled
  // to zero (the operator has not started the pod yet): it is waking up.
  const runtime = agent.runtime?.state;
  if (runtime === "starting" || (status === "busy" && runtime === "offline")) return "waking";
  if (status === "busy") return "running";
  // S-300: the agent owns work it cannot start yet (every remaining
  // to-do task has an unsatisfied upstream dependency). Render the same Blocked chip
  // tasks use, so "why isn't this agent moving" is answerable at a glance.
  if (status === "blocked") return "blocked";
  return "idle";
}

// S-473: whether the agent's pod is up, shown beside the status chip.
// Starting is left to the "Waking up…" status chip; null hides the chip
// (no runtime reported, or starting).
export type RuntimePresence = {
  readonly key: "online" | "offline" | "error";
  readonly label: string;
  readonly title: string;
};

const RUNTIME_ERROR_DETAIL: Record<string, string> = {
  workspace: "its workspace storage is not ready",
  credential: "its credentials are not set up",
  orphaned: "its squad's space no longer exists",
};

export function runtimePresence(agent: Pick<Agent, "runtime"> | null | undefined): RuntimePresence | null {
  const runtime = agent?.runtime;
  switch (runtime?.state) {
    case "online":
      return { key: "online", label: "Online", title: "Online: the agent is running and answers right away." };
    case "offline":
      return {
        key: "offline",
        label: "Offline",
        title: "Offline: the agent is stopped to save resources. It starts by itself when it gets a message or a task.",
      };
    case "error": {
      const detail = RUNTIME_ERROR_DETAIL[runtime.reason ?? ""] ?? "ask a platform admin to check it";
      return { key: "error", label: "Not running", title: `Not running: the agent cannot start; ${detail}.` };
    }
    default:
      return null;
  }
}
