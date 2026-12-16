// S-402: Audit page presentation — server-side query paths, the paged
// envelope, plain-language event text, Who / On cells, decision chips and
// timestamps. Pure and browser-independent.
//
// The control plane (S-402) answers GET /audit?paged=1 and
// GET /squads/{id}/audit?paged=1 with {entries, next_cursor}; entries
// carry resolved names, deleted flags and the gate decision. An older
// control plane ignores paged and returns a plain array: parseAuditPage
// reports that as legacy, and the page falls back to filtering the
// fetched window in the browser (lib/audit filterAuditEntries).

import type { AuditEntry } from "./api";
import { decisionLabel, deriveDecision, parseAuditMetadata, type DecisionKind } from "./audit";

export type AuditView = AuditEntry & {
  actor_role?: string;
  actor_deleted?: boolean;
  agent_id?: string;
  agent_name?: string;
  agent_deleted?: boolean;
  squad_name?: string;
  resource_name?: string;
  resource_deleted?: boolean;
  // "" = a plain change with no gate decision; absent on a legacy reply.
  decision?: "" | DecisionKind;
};

export type AuditPage = {
  entries: AuditView[];
  nextCursor: string;
  // legacy: the control plane predates S-402 (plain array, no names).
  legacy: boolean;
};

export function parseAuditPage(data: unknown): AuditPage {
  if (Array.isArray(data)) return { entries: data as AuditView[], nextCursor: "", legacy: true };
  if (data && typeof data === "object") {
    const d = data as { entries?: unknown; next_cursor?: unknown };
    return {
      entries: Array.isArray(d.entries) ? (d.entries as AuditView[]) : [],
      nextCursor: typeof d.next_cursor === "string" ? d.next_cursor : "",
      legacy: false,
    };
  }
  return { entries: [], nextCursor: "", legacy: false };
}

// ---------------------------------------------------------------------------
// Filters and the query path
// ---------------------------------------------------------------------------

export type AuditRange = "1h" | "24h" | "7d" | "30d" | "all";

export const AUDIT_RANGES: readonly { id: AuditRange; label: string; ms: number }[] = [
  { id: "1h", label: "Last hour", ms: 3_600_000 },
  { id: "24h", label: "Last 24 hours", ms: 86_400_000 },
  { id: "7d", label: "Last 7 days", ms: 7 * 86_400_000 },
  { id: "30d", label: "Last 30 days", ms: 30 * 86_400_000 },
  { id: "all", label: "All time", ms: 0 },
];

export type AuditQueryFilters = {
  q: string;
  squadId: string;
  agentId: string;
  resourceId: string;
  decision: "" | DecisionKind;
  range: AuditRange;
};

export const DEFAULT_AUDIT_FILTERS: AuditQueryFilters = {
  q: "",
  squadId: "",
  agentId: "",
  resourceId: "",
  decision: "",
  range: "24h",
};

export const AUDIT_PAGE_SIZE = 100;

// rangeSince is the ISO start of the range, anchored at anchorMs so the
// query path stays stable between renders.
export function rangeSince(range: AuditRange, anchorMs: number): string {
  const r = AUDIT_RANGES.find((x) => x.id === range);
  if (!r || r.ms === 0) return "";
  return new Date(anchorMs - r.ms).toISOString().replace(/\.\d{3}Z$/, "Z");
}

// buildAuditQueryPath is the paged path for the filters. "" when a
// non-admin has no squad (the platform route is admin-only).
export function buildAuditQueryPath(
  filters: AuditQueryFilters,
  isAdmin: boolean,
  anchorMs: number,
  cursor = "",
): string {
  const params = new URLSearchParams({ paged: "1", limit: String(AUDIT_PAGE_SIZE) });
  if (filters.agentId) params.set("agent_id", filters.agentId);
  if (filters.resourceId) params.set("resource_id", filters.resourceId);
  if (filters.decision) params.set("decision", filters.decision);
  const since = rangeSince(filters.range, anchorMs);
  if (since) params.set("since", since);
  const q = filters.q.trim();
  if (q) params.set("q", q);
  if (cursor) params.set("cursor", cursor);
  if (isAdmin) {
    if (filters.squadId) params.set("squad_id", filters.squadId);
    return `/audit?${params.toString()}`;
  }
  if (!filters.squadId) return "";
  return `/squads/${encodeURIComponent(filters.squadId)}/audit?${params.toString()}`;
}

// matchesAuditText is the legacy (old control plane) text search.
export function matchesAuditText(entry: AuditView, q: string): boolean {
  const needle = q.trim().toLowerCase();
  if (!needle) return true;
  const hay = [
    entry.action,
    entry.resource_type,
    entry.actor_display,
    entry.agent_name,
    entry.resource_name,
    entry.squad_name,
    JSON.stringify(entry.metadata ?? ""),
  ];
  return hay.some((h) => typeof h === "string" && h.toLowerCase().includes(needle));
}

// ---------------------------------------------------------------------------
// Cells
// ---------------------------------------------------------------------------

export type Party = {
  name: string;
  sub: string;
  // copyId is set when the entity is gone (or unnamed): the page offers
  // "copy ID" instead of printing the id.
  copyId?: string;
};

const ROLE_LABELS: Record<string, string> = { platform_admin: "platform admin", user: "member" };

function str(v: unknown): string {
  return typeof v === "string" ? v.trim() : "";
}

function agentSub(entry: AuditView): string {
  return entry.squad_name ? `agent · ${entry.squad_name}` : "agent";
}

// whoParty renders the Who cell. A system row recorded on an agent's
// behalf (metering, credentials) shows that agent.
export function whoParty(entry: AuditView): Party {
  if (entry.actor_type === "agent") return agentActorParty(entry);
  if (entry.actor_type === "user") return userActorParty(entry);
  if (entry.agent_id) return subjectAgentParty(entry);
  return { name: "skquad", sub: "system" };
}

function agentActorParty(entry: AuditView): Party {
  const name = str(entry.actor_display) || str(entry.agent_name);
  if (name && !entry.actor_deleted) return { name, sub: agentSub(entry) };
  return { name: entry.actor_deleted ? "A deleted agent" : "Unknown agent", sub: "agent", copyId: entry.actor_id };
}

function userActorParty(entry: AuditView): Party {
  const name = str(entry.actor_display);
  if (name && !entry.actor_deleted) return { name, sub: ROLE_LABELS[entry.actor_role ?? ""] ?? "user" };
  return { name: entry.actor_deleted ? "A deleted user" : "Unknown user", sub: "user", copyId: entry.actor_id };
}

// A system row recorded on an agent's behalf.
function subjectAgentParty(entry: AuditView): Party {
  if (entry.agent_name && !entry.agent_deleted) return { name: entry.agent_name, sub: agentSub(entry) };
  return { name: entry.agent_deleted ? "A deleted agent" : "An agent", sub: "agent", copyId: entry.agent_id };
}

const TYPE_LABELS: Record<string, string> = {
  rest: "REST resource",
  api: "REST resource",
  git: "Git repo",
  mcp: "MCP server",
  ssh: "SSH host",
  skill: "Skill",
  tool: "Tool",
  web: "Web resource",
  knowledge_base: "Knowledge base",
  project_workspace: "Project workspace",
  tool_resource: "Resource",
  resource: "Resource",
  agent: "Agent",
  agent_identity: "Agent identity",
  squad: "Squad",
  board: "Board",
  task: "Task",
  user: "User",
  message: "Message",
  inbox_message: "Inbox message",
  ai_model: "AI model",
  ai_provider: "AI provider",
  user_model_grant: "Model access",
  scheduled_job: "Routine",
  platform_settings: "Platform settings",
  instance_settings: "Platform settings",
  builtin_tools: "Built-in tools",
  access_grant: "Access grant",
  gateway: "Model gateway",
  upload: "Upload",
};

export function resourceTypeLabel(type: string): string {
  if (TYPE_LABELS[type]) return TYPE_LABELS[type];
  const words = (type || "item").replace(/[_-]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

// onParty renders the On cell: the resource's name and its kind.
export function onParty(entry: AuditView): Party {
  const meta = parseAuditMetadata(entry);
  const typeLabel = resourceTypeLabel(entry.resource_type);
  if (entry.action === "llm.metering.ingest" && str(meta?.model)) {
    return { name: str(meta?.model), sub: "AI model" };
  }
  const name = str(entry.resource_name) || str(meta?.resource_name);
  if (name) return { name, sub: typeLabel };
  if (entry.resource_deleted && entry.resource_id) {
    return { name: `A deleted ${typeLabel.toLowerCase()}`, sub: typeLabel, copyId: entry.resource_id };
  }
  if (entry.resource_id && entry.decision === undefined) {
    // Legacy reply: no names at all; offer the id without printing it.
    return { name: typeLabel, sub: "", copyId: entry.resource_id };
  }
  return { name: typeLabel, sub: "" };
}

// ---------------------------------------------------------------------------
// What happened
// ---------------------------------------------------------------------------

// Segment is one run of the event sentence: plain text, an entity name
// (rendered medium weight) or code (rendered mono).
export type Segment = { text: string; kind?: "name" | "code" };

// keyedSegments gives each segment a React key built from its content
// (a repeated segment gets a #n suffix), so keys never depend on position.
export function keyedSegments(segments: readonly Segment[]): { key: string; segment: Segment }[] {
  const seen = new Map<string, number>();
  return segments.map((segment) => {
    const base = `${segment.kind ?? "text"}:${segment.text}`;
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    return { key: n > 1 ? `${base}#${n}` : base, segment };
  });
}

function shortDate(iso: string): string {
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return "";
  return new Intl.DateTimeFormat("en-AU", { day: "numeric", month: "short" }).format(new Date(ms));
}

function tokens(n: unknown): string {
  const v = typeof n === "number" ? n : Number(n);
  if (!Number.isFinite(v)) return "0";
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(1).replace(/\.0$/, "")}K`;
  return String(Math.round(v));
}

const ROLE_NAMES: Record<string, string> = { platform_admin: "Platform admin", user: "Member" };

// Verbs: action -> [verb, noun]. The noun is dropped before a resolved
// name only when empty ("Registered ticketboard").
const VERBS: Record<string, readonly [string, string]> = {
  "task.create": ["Created", "task"],
  "task.update": ["Updated", "task"],
  "task.move": ["Moved", "task"],
  "task.claim": ["Claimed", "task"],
  "task.start": ["Started", "task"],
  "task.complete": ["Completed", "task"],
  "task.block": ["Blocked", "task"],
  "task.unblock": ["Unblocked", "task"],
  "task.delete": ["Deleted", "task"],
  "task.assign": ["Assigned", "task"],
  "task.reopen": ["Reopened", "task"],
  "task.request_changes": ["Requested changes on", "task"],
  "task.leader_approved": ["Approved", "task"],
  "task.message": ["Commented on", "task"],
  "task.add_dependency": ["Added a dependency to", "task"],
  "task.remove_dependency": ["Removed a dependency from", "task"],
  "task.workspace_linked": ["Linked a workspace to", "task"],
  "task.workspace_link_denied": ["Was refused a workspace link on", "task"],
  "task.memory_persist_failed": ["Could not save memory for", "task"],
  "agent.create": ["Created", "agent"],
  "agent.delete": ["Deleted", "agent"],
  "agent.create_rollback": ["Rolled back creating", "agent"],
  "agent_identity.create": ["Created the gateway identity for", ""],
  "agent_identity.rotate": ["Rotated the gateway key for", ""],
  "squad.create": ["Created", "squad"],
  "squad.update": ["Updated", "squad"],
  "squad.delete": ["Deleted", "squad"],
  "squad.board_policy.update": ["Changed the board policy of", ""],
  "registry.resource.create": ["Registered", ""],
  "registry.resource.update": ["Updated", ""],
  "registry.resource.delete": ["Deleted", ""],
  "registry.resource.deprecate": ["Deprecated", ""],
  "registry.mcp.tools_approved": ["Approved tools on", ""],
  "registry.ai_provider.create": ["Registered", "provider"],
  "registry.ai_provider.update": ["Updated", "provider"],
  "registry.ai_provider.deprecate": ["Deprecated", "provider"],
  "registry.ai_provider.delete": ["Deleted", "provider"],
  "aimodel.create": ["Registered", "model"],
  "aimodel.update": ["Updated", "model"],
  "aimodel.deprecate": ["Deprecated", "model"],
  "aimodel.delete": ["Deleted", "model"],
  "access_grant.create": ["Granted access to", ""],
  "access_grant.delete": ["Removed access to", ""],
  "resource.usage.ingest": ["Called", ""],
};

// Fixed sentences with no resource name.
const SENTENCES: Record<string, string> = {
  "message.ack": "Acknowledged a message",
  "message.send": "Sent a message",
  "message.create": "Sent a message",
  "message.fail": "A message could not be delivered",
  "message.denied": "Was blocked from sending a message",
  "message.chain_exceeded": "Hit the message chain limit",
  "message.delegate_materialized": "Turned a delegation into a task",
  "inbox.send_inbox": "Sent an inbox message",
  "inbox.notify_owner": "Notified the squad owner",
  "inbox.deleted": "Deleted an inbox message",
  "task.reorder": "Reordered the board",
  "scheduled_job.create": "Scheduled a routine",
  "scheduled_job.delete": "Deleted a routine",
  "scheduled_job.resume": "Resumed a routine",
  "budget.user.update": "Changed a user's budget",
  "budget.platform.update": "Changed the platform budget",
  "budget.chat_expired": "A chat stopped: budget used up",
  "settings.platform.update": "Changed platform settings",
  "settings.org_prompt.update": "Changed the organisation prompt",
  "builtin_tools.update": "Changed built-in tool settings",
  "upload.create": "Uploaded a file",
  "memory.import": "Imported memory",
  "chat.cancel": "Cancelled a chat turn",
  "wait.create": "Started waiting",
  "wait.delete": "Stopped waiting",
  "llm.failure": "A model call failed",
  "llm.upstream_auth_alert": "A provider rejected its API key",
  "gateway.models.reconcile": "Synced models to the gateway",
  "gateway.keys.reconcile": "Synced agent keys to the gateway",
  "registry.resource.secret_sweep": "Swept stored secrets",
  "aimodel.grants.set": "Changed model access",
  "aimodel.grant.revoke": "Revoked model access",
  "access.denied": "Was denied access",
  // S-474: memory, routine and agent events the activity feeds show.
  "memory.delete": "Deleted a memory",
  "memory.compact_start": "Started a memory tidy-up",
  "memory.compact": "Applied a memory tidy-up",
  "memory.compact_discard": "Discarded a memory tidy-up",
  "scheduled_job.pause": "Paused a routine",
  "scheduled_job.update": "Changed a routine",
  "agent.credentials": "Changed the agent's credentials",
};

// S-474: actions recorded on every model call, tool call or message. The
// activity feeds leave them out (the control plane does too, with
// quiet=1); the full audit trail keeps them.
export const AUDIT_QUIET_ACTIONS: ReadonlySet<string> = new Set([
  "llm.metering.ingest",
  "resource.usage.ingest",
  "message.ack",
  "message.send",
  "message.create",
  "wait.create",
  "wait.delete",
]);

// activityRows drops the bookkeeping rows (metering, message delivery,
// waits) and keeps at most max of the rest (S-474).
export function activityRows<T extends Pick<AuditEntry, "action">>(entries: readonly T[], max: number): T[] {
  return entries.filter((e) => !AUDIT_QUIET_ACTIONS.has(e.action)).slice(0, max);
}

function article(word: string): string {
  return /^[aeiou]/i.test(word) ? "an" : "a";
}

// typeNoun is the resource kind inside a sentence ("REST resource" stays,
// "Task" becomes "task").
function typeNoun(type: string): string {
  const label = resourceTypeLabel(type);
  return /^[A-Z][a-z]/.test(label) ? label.charAt(0).toLowerCase() + label.slice(1) : label;
}

// refSegments names the entry's resource inside a sentence: "task Fix
// login", "a deleted task", or "a task" when the name is unknown.
function refSegments(entry: AuditView, noun: string): Segment[] {
  const meta = parseAuditMetadata(entry) ?? {};
  const name = str(entry.resource_name) || str(meta.resource_name);
  if (name) return [...(noun ? [{ text: `${noun} ` }] : []), { text: name, kind: "name" as const }];
  const kind = noun || typeNoun(entry.resource_type);
  if (entry.resource_deleted) return [{ text: `a deleted ${kind}` }];
  return [{ text: `${article(kind)} ${kind}` }];
}

function humanise(action: string): string {
  const words = action.replace(/[._]+/g, " ").trim();
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : "Event";
}

// What a describer gets: the entry plus the pieces most sentences use.
type DescribeContext = {
  readonly entry: AuditView;
  readonly meta: Record<string, unknown>;
  readonly ref: Segment[];
  readonly agentName: string;
  readonly tool: string;
  readonly toolSeg: Segment[];
};

function agentSeg(ctx: DescribeContext): Segment {
  return { text: ctx.agentName, kind: "name" };
}

function describeMetering({ meta }: DescribeContext): Segment[] {
  const model = str(meta.model_used) || str(meta.model) || "a model";
  if (str(meta.error)) return [{ text: "Model call to " }, { text: model, kind: "name" }, { text: " failed" }];
  return [
    { text: "Used " },
    { text: model, kind: "name" },
    { text: ` · ${tokens(meta.input_tokens)} in / ${tokens(meta.output_tokens)} out tokens` },
  ];
}

function describeStandingGrant(ctx: DescribeContext): Segment[] {
  const until = shortDate(str(ctx.meta.expires_at));
  return [
    { text: "Granted " },
    agentSeg(ctx),
    { text: " a standing grant for " },
    ...ctx.toolSeg,
    ...(until ? [{ text: ` until ${until}` }] : []),
  ];
}

function describeRoleChange({ meta, ref }: DescribeContext): Segment[] {
  const from = ROLE_NAMES[str(meta.old_role)] ?? str(meta.old_role);
  const to = ROLE_NAMES[str(meta.new_role)] ?? str(meta.new_role);
  const change = from && to ? ` from ${from} to ${to}` : "";
  return [{ text: "Changed " }, ...ref, { text: `'s role${change}` }];
}

function describeDrift({ meta, ref }: DescribeContext): Segment[] {
  const added = Array.isArray(meta.added) ? meta.added.length : 0;
  const removed = Array.isArray(meta.removed) ? meta.removed.length : 0;
  const parts = [added ? `${added} new` : "", removed ? `${removed} removed` : ""].filter(Boolean).join(", ");
  const detail = parts ? ` (${parts})` : "";
  return [{ text: `Found tool changes${detail} on ` }, ...ref];
}

// Sentences that need more than a verb and the resource's name.
const DESCRIBERS: Record<string, (ctx: DescribeContext) => Segment[]> = {
  "llm.metering.ingest": describeMetering,
  "credentials.access": ({ meta, ref }) =>
    str(meta.outcome) === "served"
      ? [{ text: "Used the stored credential for " }, ...ref]
      : [{ text: "Was refused the stored credential for " }, ...ref],
  "access.denied": ({ entry, ref }) =>
    entry.resource_type === "squad" && (entry.resource_name || entry.resource_id)
      ? [{ text: "Was denied access to " }, ...ref]
      : [{ text: "Was denied access" }],
  "confirmation.standing_match": ({ tool, toolSeg, ref }) => [{ text: "Called " }, ...(tool ? toolSeg : ref)],
  "confirmation.denied": ({ toolSeg }) => [{ text: "Tried to call " }, ...toolSeg],
  "confirmation.approve_once": (ctx) => [
    { text: "Approved a one-time confirmation for " },
    agentSeg(ctx),
    { text: " to call " },
    ...ctx.toolSeg,
  ],
  "confirmation.approve_standing": describeStandingGrant,
  "standing_grant.create": describeStandingGrant,
  "confirmation.deny": (ctx) => [{ text: "Denied " }, agentSeg(ctx), { text: " a call to " }, ...ctx.toolSeg],
  "standing_grant.revoke": (ctx) => [{ text: "Revoked " }, agentSeg(ctx), { text: "'s standing grant for " }, ...ctx.toolSeg],
  "user.role_changed": describeRoleChange,
  "agent.update": ({ ref }) => [{ text: "Changed the settings of " }, ...ref],
  "agent_permissions.set": ({ meta, ref }) => {
    const count = typeof meta.count === "number" ? ` (${meta.count} granted)` : "";
    return [{ text: "Set the resource access of " }, ...ref, { text: count }];
  },
  "agent_builtin_grants.set": ({ ref }) => [{ text: "Changed the built-in tools of " }, ...ref],
  "rest.credential.agent_set": ({ ref }) => [{ text: "Set a per-agent credential on " }, ...ref],
  "rest.credential.agent_delete": ({ ref }) => [{ text: "Removed a per-agent credential from " }, ...ref],
  "registry.mcp.drift_detected": describeDrift,
  // S-417 (ADR-0024 D6): the check found a gap in a task's tool-call record.
  "task.tool_events_gap": ({ entry, meta }) => {
    const ranges = Array.isArray(meta.missing_ranges) ? meta.missing_ranges : [];
    const missing = ranges.reduce((n: number, r: unknown) => {
      const { from, to } = (r ?? {}) as { from?: unknown; to?: unknown };
      return typeof from === "number" && typeof to === "number" && to >= from ? n + to - from + 1 : n;
    }, 0);
    const detail = missing > 0 ? ` (${missing} missing)` : "";
    return [{ text: "Found unrecorded tool calls on " }, ...refSegments(entry, "task"), { text: detail }];
  },
  "resource.usage.ingest": ({ meta, ref }) => {
    const calls = typeof meta.calls === "number" && meta.calls > 1 ? ` · ${meta.calls} calls` : "";
    return [{ text: "Called " }, ...ref, { text: calls }];
  },
};

// describeAudit turns one entry into a plain-language sentence.
export function describeAudit(entry: AuditView): Segment[] {
  const action = entry.action ?? "";
  const describer = DESCRIBERS[action];
  if (describer) {
    const meta = parseAuditMetadata(entry) ?? {};
    const tool = str(meta.tool);
    return describer({
      entry,
      meta,
      ref: refSegments(entry, ""),
      agentName: str(entry.agent_name) || "an agent",
      tool,
      toolSeg: tool ? [{ text: tool, kind: "code" }] : [{ text: "a tool" }],
    });
  }
  if (action.startsWith("aimodel.cascade")) return [{ text: "Updated agents after a model change" }];
  if (action.startsWith("browser.")) return [{ text: "Browser: " }, { text: action.slice(8).replace(/_/g, " ") }];
  const verb = VERBS[action];
  if (verb) {
    // "Moved " + "task " + name, or "Moved " + "a deleted task".
    return [{ text: `${verb[0]} ` }, ...refSegments(entry, verb[1])];
  }
  if (SENTENCES[action]) return [{ text: SENTENCES[action] }];
  return [{ text: humanise(action) }];
}

export function describeAuditText(entry: AuditView): string {
  return describeAudit(entry)
    .map((s) => s.text)
    .join("");
}

// ---------------------------------------------------------------------------
// Decision chip
// ---------------------------------------------------------------------------

export type DecisionChipInfo = { kind: DecisionKind; label: string } | null;

const ALLOW_DETAIL: Record<string, string> = {
  auto: "standing grant",
  standing: "standing grant",
  standing_grant: "standing grant",
  once: "one-shot",
  owner_approved: "owner approved",
};

// decisionChip is the Decision cell; null renders "—" (no gate).
export function decisionChip(entry: AuditView): DecisionChipInfo {
  const derived = deriveDecision(entry);
  const meta = parseAuditMetadata(entry) ?? {};
  const kind = chipKind(entry, meta, derived);
  if (!kind) return null;
  if (kind === "pending") return { kind, label: "Awaiting owner" };
  if (kind === "allow") return { kind, label: withDetail("Allowed", allowDetail(entry, derived.code)) };
  return { kind, label: withDetail("Denied", denyDetail(entry, meta, derived)) };
}

type Derived = ReturnType<typeof deriveDecision>;

// The server's decision when it sent one; else derived from the row.
function chipKind(entry: AuditView, meta: Record<string, unknown>, derived: Derived): "" | DecisionKind {
  if (entry.decision !== undefined) return entry.decision;
  if (entry.action === "credentials.access") return str(meta.outcome) === "served" ? "allow" : "deny";
  if (entry.action === "access.denied") return "deny";
  if (derived.kind === "allow" && !derived.code) return "";
  return derived.kind;
}

function withDetail(label: string, detail: string): string {
  return detail ? `${label} · ${detail}` : label;
}

function allowDetail(entry: AuditView, code: string): string {
  return ALLOW_DETAIL[code] ?? (entry.action === "credentials.access" ? "credential served" : "");
}

function denyDetail(entry: AuditView, meta: Record<string, unknown>, derived: Derived): string {
  let detail = derived.kind === "deny" ? decisionLabel(derived.code) : "";
  if (!detail && entry.action === "credentials.access") detail = str(meta.reason).replace(/_/g, " ") || "refused";
  return detail.replace(/^denied by owner$/, "by owner");
}

// ---------------------------------------------------------------------------
// Timestamp
// ---------------------------------------------------------------------------

// auditStamp splits a timestamp into a date line and a time line with the
// zone, in the browser's time zone (e.g. "13 Dec 2026" / "11:42:07 ACDT").
export function auditStamp(iso: string | undefined, timeZone?: string): { date: string; time: string } {
  const ms = iso ? Date.parse(iso) : NaN;
  if (!Number.isFinite(ms)) return { date: "—", time: "" };
  const d = new Date(ms);
  const date = new Intl.DateTimeFormat("en-AU", { day: "numeric", month: "short", year: "numeric", timeZone }).format(d);
  const time = new Intl.DateTimeFormat("en-AU", {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
    timeZoneName: "short",
    timeZone,
  }).format(d);
  return { date, time };
}
