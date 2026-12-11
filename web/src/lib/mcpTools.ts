"use client";

// S-352 (UI-5): MCP tool enumeration + approval surface.
//
// Backend model (control-plane/internal/httpapi/mcp_drift.go, TG-5
// slice B2b): an MCP resource carries an enumerated tool snapshot
// (`tools_snapshot`, a JSON array of {name, description, inputSchema}),
// the policy ceiling carries `tools_allow` (exact names or '*'
// wildcards — a tool is APPROVED when it matches any entry), and the
// computed `drift` view carries `pending` (tools newly matched by a
// wildcard after drift; they stay DENIED until approve-tools).
//
//   - POST /registry/mcp/{id}/re-enumerate (platform admin) re-runs the
//     gateway enumeration and returns the drift outcome
//     {changed, added, removed, changed_tools, hash, drift_pending}.
//   - POST /registry/mcp/{id}/approve-tools (platform admin) takes
//     {"tools_allow": [...]} validated against the CURRENT snapshot
//     (unknown names / wildcards matching nothing are rejected),
//     replaces the ceiling's tools_allow wholesale and clears pending.
//
// There is no separate tools endpoint — state is read off the resource
// GET, so the panel derives per-tool state client-side with the SAME
// wildcard semantics the backend/gateway enforce (mcpWildcardMatch
// mirrors mcpAllowlistViolations / the gateway driver).

import { apiPost, type RegistryResource } from "./api";

export type MCPToolInfo = {
  readonly name: string;
  readonly description: string;
};

// Mirrors the CP's mcpDriftOutcome (re-enumerate response body).
export type MCPDriftOutcome = {
  changed: boolean;
  added: string[];
  removed: string[];
  changed_tools: string[];
  hash: string;
  drift_pending: string[];
  old_hash?: string;
  allow_rewritten?: boolean;
};

// Mirrors domain.MCPDriftState — surfaced on resource GET/list as `drift`.
export type MCPDriftState = {
  pending?: string[];
  last_checked_at?: string;
  drifted?: boolean;
};

export type McpToolState = "approved" | "pending" | "unapproved";

function asObject(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

// parseMcpSnapshot decodes resource.tools_snapshot into tool infos.
// Anything malformed degrades to an empty list (the panel then prompts
// for re-enumeration instead of crashing).
export function parseMcpSnapshot(raw: unknown): MCPToolInfo[] {
  if (!Array.isArray(raw)) return [];
  const out: MCPToolInfo[] = [];
  for (const item of raw) {
    const o = asObject(item);
    if (typeof o.name !== "string" || o.name === "") continue;
    out.push({ name: o.name, description: typeof o.description === "string" ? o.description : "" });
  }
  return out;
}

// toolsAllowFromCeiling extracts policy_ceiling.tools_allow.
export function toolsAllowFromCeiling(ceiling: unknown): string[] {
  const v = asObject(ceiling).tools_allow;
  return Array.isArray(v) ? v.filter((e): e is string => typeof e === "string" && e !== "") : [];
}

// driftPending extracts the resource `drift` view's pending list.
export function driftPendingFromResource(resource: RegistryResource): string[] {
  const drift = asObject((resource as { drift?: unknown }).drift);
  const pending = drift.pending;
  return Array.isArray(pending) ? pending.filter((p): p is string => typeof p === "string") : [];
}

// mcpWildcardMatch mirrors the CP's mcpWildcardMatch (which mirrors the
// gateway driver): '*' matches any run of characters, every other
// character must match exactly.
export function mcpWildcardMatch(pattern: string, name: string): boolean {
  if (!pattern.includes("*")) return pattern === name;
  const parts = pattern.split("*");
  if (!name.startsWith(parts[0])) return false;
  let rest = name.slice(parts[0].length);
  const last = parts[parts.length - 1];
  if (last !== "") {
    if (!rest.endsWith(last) || rest.length < last.length) return false;
    rest = rest.slice(0, rest.length - last.length);
  }
  for (const mid of parts.slice(1, -1)) {
    if (mid === "") continue;
    const idx = rest.indexOf(mid);
    if (idx < 0) return false;
    rest = rest.slice(idx + mid.length);
  }
  return true;
}

// toolAllowed reports whether a tool name matches any allow entry.
export function toolAllowed(entries: readonly string[], name: string): boolean {
  return entries.some((e) => mcpWildcardMatch(e, name));
}

// toolState classifies one enumerated tool:
//  - "pending": flagged in drift.pending — newly wildcard-matched after
//    drift, DENIED at call time until approve-tools clears it.
//  - "approved": matches the current tools_allow (and not pending).
//  - "unapproved": enumerated but not on the allowlist (default-deny).
export function toolState(
  name: string,
  allowEntries: readonly string[],
  pending: readonly string[],
): McpToolState {
  if (pending.includes(name)) return "pending";
  if (toolAllowed(allowEntries, name)) return "approved";
  return "unapproved";
}

// defaultSelection returns the names pre-checked in the approve form:
// every currently-approved tool that is NOT pending review. Pending
// tools stay unchecked so approval is always a deliberate act; the
// submitted list is the checked names verbatim (approve replaces the
// allowlist wholesale).
export function defaultSelection(
  tools: readonly MCPToolInfo[],
  allowEntries: readonly string[],
  pending: readonly string[],
): Set<string> {
  const sel = new Set<string>();
  for (const t of tools) {
    if (toolState(t.name, allowEntries, pending) === "approved") sel.add(t.name);
  }
  return sel;
}

// summarizeOutcome renders the re-enumerate result as one line.
export function summarizeOutcome(o: MCPDriftOutcome): string {
  if (!o.changed) return `No changes (hash ${shortHash(o.hash)}).`;
  const parts = [
    `${o.added.length} added`,
    `${o.removed.length} removed`,
    `${o.changed_tools.length} changed`,
  ];
  if (o.drift_pending.length > 0) parts.push(`${o.drift_pending.length} pending review`);
  if (o.allow_rewritten) parts.push("allowlist rewritten to deny new tools");
  return `Tool set changed: ${parts.join(", ")} (hash ${shortHash(o.hash)}).`;
}

function shortHash(hash: string): string {
  return hash.length <= 12 ? hash : `${hash.slice(0, 12)}…`;
}

// reEnumerateMcp asks the gateway to re-enumerate the MCP server and
// persist the new snapshot/drift state. Platform-admin only server-side.
export function reEnumerateMcp(token: string, resourceId: string): Promise<MCPDriftOutcome> {
  return apiPost<MCPDriftOutcome>(
    `/registry/mcp/${encodeURIComponent(resourceId)}/re-enumerate`,
    token,
    {},
  );
}

// approveMcpTools submits the FULL desired allowlist (approve replaces
// tools_allow wholesale and clears the pending markers). The CP returns
// the updated resource.
export function approveMcpTools(
  token: string,
  resourceId: string,
  toolsAllow: readonly string[],
): Promise<RegistryResource> {
  return apiPost<RegistryResource>(
    `/registry/mcp/${encodeURIComponent(resourceId)}/approve-tools`,
    token,
    { tools_allow: [...toolsAllow] },
  );
}
