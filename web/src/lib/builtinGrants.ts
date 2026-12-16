// S-390 (ADR-0023): per-agent built-in tool grants, web side.
//
//   GET /agents/{id}/builtin-grants -> BuiltinGrantsView (etag in the body:
//       the web OIDC proxy forwards no response headers but Content-Type
//       and X-Total-Count)
//   PUT /agents/{id}/builtin-grants  If-Match: "<etag>"  {"tools":[...]}
//       -> the same view | 400 | 403 | 412 precondition_failed
//          | 428 precondition_required
//
// The PUT replaces the agent's whole granted set. The page never sends a
// set it did not derive from a version it read: every write is a SET
// OPERATION (add these names, remove those) applied to the granted set of
// the view the page last read, sent with that view's etag. A 412 means the
// set changed meanwhile (another tab, another owner): the page re-reads
// once, applies the same operation to the fresh set and sends that, with
// the fresh etag. It never resends the first body. A second 412 is shown
// to the user (nothing more is written).
//
// Groups come from the API (control-plane domain.BuiltinToolGroups), so a
// new group or tool shows up without a web change. A granted tool that is
// in no group the API returned lands in an "Other" bucket, so it stays
// visible and revocable.
//
// A PUT carries only names some group of the view lists: the control
// plane answers 400 unknown_builtin_tool for any other name (it accepts
// only grantable built-ins, and keeps unknown stored rows itself). So any
// write drops the Other names from the set it sends; the section says so.

import { apiGet, apiPut } from "./api";
import { BUILTIN_TOOL_DESCRIPTIONS } from "./toolsPage";

export type BuiltinGrantTool = {
  name: string;
  granted: boolean;
  // The platform flag (Settings > Tools). A granted tool reaches the
  // runtime only while it is also enabled.
  enabled: boolean;
};

export type BuiltinGrantGroup = {
  key: string;
  label: string;
  tools: BuiltinGrantTool[];
};

export type BuiltinGrantsView = {
  agent_id: string;
  groups: BuiltinGrantGroup[];
  // The canonical granted set (the etag's input).
  granted: string[];
  etag: string;
};

// A set operation on the granted set.
export type BuiltinGrantChange = {
  readonly add: readonly string[];
  readonly remove: readonly string[];
};

export type GroupStateKind = "granted" | "partial" | "none";

export type GroupState = {
  readonly kind: GroupStateKind;
  readonly held: number;
  readonly total: number;
};

// Descriptions the Settings > Tools catalog does not carry; any other
// unknown name has none (callers fall back to the name alone).
const EXTRA_DESCRIPTIONS: Record<string, string> = {
  wait_for: "Wake the agent once when an external HTTPS condition is true or a deadline passes.",
  "board.create_task": "Create a task on the squad board (backlog by default).",
  "board.assign": "Assign a board task to itself, or to another agent with a leader capability.",
  "board.claim": "Claim a task from the squad board.",
  "board.complete": "Finish its task, into review or done per the self-approval policy.",
  "board.block": "Mark its task blocked, with a reason.",
  "board.unblock": "Return its own blocked task to TO DO.",
  "board.reopen": "Reopen a done task it was assigned.",
  "board.request_changes": "Send an in-review task back with requested changes.",
  "board.approve": "Approve another agent's in-review task.",
};

// builtinToolDescription is the short human description of a built-in,
// or "" when the web has none.
export function builtinToolDescription(name: string): string {
  return (BUILTIN_TOOL_DESCRIPTIONS as Record<string, string>)[name] ?? EXTRA_DESCRIPTIONS[name] ?? "";
}

export const PLATFORM_DISABLED_LABEL = "Disabled by a platform admin";

// groupState derives a group's state from the granted set: every member
// held, some, or none. A group with no members reads as not granted.
export function groupState(group: Pick<BuiltinGrantGroup, "tools">, granted: readonly string[]): GroupState {
  const held = new Set(granted);
  const total = group.tools.length;
  const n = group.tools.filter((t) => held.has(t.name)).length;
  if (total > 0 && n === total) return { kind: "granted", held: n, total };
  if (n === 0) return { kind: "none", held: 0, total };
  return { kind: "partial", held: n, total };
}

export function groupStateLabel(s: GroupState): string {
  switch (s.kind) {
    case "granted":
      return "Granted";
    case "partial":
      return `Partial ${s.held}/${s.total}`;
    default:
      return "Not granted";
  }
}

// groupMemberNames lists a group's CURRENT members (from the view).
export function groupMemberNames(group: Pick<BuiltinGrantGroup, "tools">): string[] {
  return group.tools.map((t) => t.name);
}

// otherGrantedTools: names in the granted set that are in no group of the
// view, in granted-set order.
export function otherGrantedTools(view: Pick<BuiltinGrantsView, "groups" | "granted">): string[] {
  const inGroup = new Set(view.groups.flatMap((g) => g.tools.map((t) => t.name)));
  return view.granted.filter((n) => !inGroup.has(n));
}

// grantableBuiltinNames: every name some group of the view lists, i.e.
// the names a PUT may carry. browser is never one (it is in no group).
export function grantableBuiltinNames(view: Pick<BuiltinGrantsView, "groups">): Set<string> {
  return new Set(view.groups.flatMap((g) => g.tools.map((t) => t.name)));
}

// applyBuiltinGrantChange applies a set operation to a granted set:
// current minus `remove`, plus `add`, without duplicates. Names that the
// operation does not mention keep their place, so other groups and the
// Other bucket are untouched.
export function applyBuiltinGrantChange(current: readonly string[], change: BuiltinGrantChange): string[] {
  const remove = new Set(change.remove);
  const out: string[] = [];
  const seen = new Set<string>();
  for (const n of current) {
    if (remove.has(n) || seen.has(n)) continue;
    seen.add(n);
    out.push(n);
  }
  for (const n of change.add) {
    if (remove.has(n) || seen.has(n)) continue;
    seen.add(n);
    out.push(n);
  }
  return out;
}

export function sameNameSet(a: readonly string[], b: readonly string[]): boolean {
  const sa = new Set(a);
  const sb = new Set(b);
  if (sa.size !== sb.size) return false;
  for (const n of sa) if (!sb.has(n)) return false;
  return true;
}

export function builtinGrantsPath(agentId: string): string {
  return `/agents/${agentId}/builtin-grants`;
}

function isStringArray(v: unknown): v is string[] {
  return Array.isArray(v) && v.every((x) => typeof x === "string");
}

// parseBuiltinGrantsView checks the shape the page depends on; anything
// else is an error, never an empty view (an empty granted set would read
// as "nothing granted").
export function parseBuiltinGrantsView(raw: unknown): BuiltinGrantsView {
  const v = raw as Partial<BuiltinGrantsView> | null;
  if (!v || typeof v !== "object" || !Array.isArray(v.groups) || !isStringArray(v.granted) || typeof v.etag !== "string" || v.etag === "") {
    throw new Error("unexpected built-in grants response");
  }
  const groups: BuiltinGrantGroup[] = v.groups
    .filter((g): g is BuiltinGrantGroup => !!g && typeof g === "object" && typeof g.key === "string" && Array.isArray(g.tools))
    .map((g) => ({
      key: g.key,
      label: typeof g.label === "string" && g.label !== "" ? g.label : g.key,
      tools: g.tools
        .filter((t) => !!t && typeof t === "object" && typeof t.name === "string")
        .map((t) => ({ name: t.name, granted: t.granted === true, enabled: t.enabled === true })),
    }));
  return { agent_id: typeof v.agent_id === "string" ? v.agent_id : "", groups, granted: [...v.granted], etag: v.etag };
}

export async function readBuiltinGrants(agentId: string, token: string): Promise<BuiltinGrantsView> {
  return parseBuiltinGrantsView(await apiGet<unknown>(builtinGrantsPath(agentId), token));
}

function statusOf(err: unknown): number {
  const status = err && typeof err === "object" ? (err as { status?: unknown }).status : undefined;
  return typeof status === "number" ? status : 0;
}

async function putBuiltinGrants(agentId: string, token: string, tools: string[], etag: string): Promise<BuiltinGrantsView> {
  const raw = await apiPut<unknown>(builtinGrantsPath(agentId), token, { tools }, { headers: { "If-Match": `"${etag}"` } });
  return parseBuiltinGrantsView(raw);
}

// BuiltinGrantsConflictError: the set changed again between the re-read
// and the second PUT. Nothing more is written.
export class BuiltinGrantsConflictError extends Error {
  readonly status = 412;
  constructor() {
    super("this agent's built-in tools changed again while saving; the list was reloaded — check it and retry");
    this.name = "BuiltinGrantsConflictError";
  }
}

// nextGrantedSet is the set a write sends: `change` applied to the
// view's granted set, keeping only names a group of the view lists (the
// only names the PUT accepts).
export function nextGrantedSet(view: Pick<BuiltinGrantsView, "groups" | "granted">, change: BuiltinGrantChange): string[] {
  const grantable = grantableBuiltinNames(view);
  return applyBuiltinGrantChange(view.granted, change).filter((n) => grantable.has(n));
}

// writeBuiltinGrantChange applies `change` to the set `base` holds and
// PUTs it with base's etag. On 412 it re-reads once, re-applies the same
// change to the fresh set and PUTs that with the fresh etag. Returns the
// view the server answered with (or the fresh view when the change turned
// out to be a no-op against it).
export async function writeBuiltinGrantChange(
  agentId: string,
  token: string,
  base: BuiltinGrantsView,
  change: BuiltinGrantChange,
): Promise<BuiltinGrantsView> {
  const next = nextGrantedSet(base, change);
  try {
    return await putBuiltinGrants(agentId, token, next, base.etag);
  } catch (err) {
    if (statusOf(err) !== 412) throw err;
  }
  const fresh = await readBuiltinGrants(agentId, token);
  const retry = nextGrantedSet(fresh, change);
  if (sameNameSet(retry, fresh.granted)) return fresh;
  try {
    return await putBuiltinGrants(agentId, token, retry, fresh.etag);
  } catch (err) {
    if (statusOf(err) === 412) throw new BuiltinGrantsConflictError();
    throw err;
  }
}

// builtinGrantErrorText turns a write failure into the inline message.
export function builtinGrantErrorText(err: unknown): string {
  const status = statusOf(err);
  const msg = err instanceof Error && err.message ? err.message : "request failed";
  switch (status) {
    case 403:
      return `Only the squad owner can change this agent's built-in tools (${msg}).`;
    case 428:
      return `The control plane refused the change without the grant set's version (${msg}). Nothing was changed.`;
    case 400:
      return `The control plane refused the change: ${msg}. Nothing was changed.`;
    default:
      return msg;
  }
}

// Shown on an agent's grant settings to a platform admin who does not own
// the squad: they may read them, and only the owner may change them.
export const SQUAD_OWNER_ONLY_NOTE = "Read-only: only the squad owner can change this.";
