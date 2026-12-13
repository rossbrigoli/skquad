// Grant dialog categories for the agent page's "+ Grant access" modal.
//
// Each category lists the registry types it covers. Most categories are one
// registry type. "Tools" covers every grantable tool-like resource: MCP
// servers (the Web Browser is an mcp resource with endpoint_config.driver
// "browser"), SSH hosts, the platform web fetch resource and legacy `tool`
// rows. The CP accepts each of those as a grant type
// (resourceTypeFromString, control-plane/internal/httpapi/server.go), and the
// grant must carry the picked row's own type, never a fixed "tool".

import type { AgentPermission, RegistryResource, ResourceType } from "./api";
import { driftPendingFromResource, parseMcpSnapshot, toolState, toolsAllowFromCeiling } from "./mcpTools";

export type GrantSource = { readonly type: ResourceType; readonly path: string };

export type GrantCategory = {
  readonly key: string;
  readonly label: string;
  readonly sources: readonly GrantSource[];
  // Shown when the category has nothing to grant.
  readonly emptyHint: string;
};

export const GRANT_CATEGORIES: readonly GrantCategory[] = [
  {
    key: "skill",
    label: "Skills",
    sources: [{ type: "skill", path: "skills" }],
    emptyHint: "No active skills registered — add some in Settings → Resources.",
  },
  {
    key: "tools",
    label: "Tools",
    sources: [
      { type: "mcp", path: "mcp" },
      { type: "ssh", path: "ssh" },
      { type: "web", path: "web" },
      { type: "tool", path: "tools" },
    ],
    emptyHint:
      "No active tools registered — add MCP servers (including the Web Browser) or SSH hosts in Settings → Resources.",
  },
  {
    key: "api",
    label: "APIs",
    sources: [{ type: "api", path: "apis" }],
    emptyHint: "No active APIs registered — add some in Settings → Resources.",
  },
  {
    key: "git",
    label: "Git repos",
    sources: [{ type: "git", path: "git" }],
    emptyHint: "No active git repos registered — add some in Settings → Resources.",
  },
  {
    key: "knowledge_base",
    label: "Knowledge bases",
    sources: [{ type: "knowledge_base", path: "knowledge-bases" }],
    emptyHint: "No active knowledge bases registered — add some in Settings → Resources.",
  },
  {
    key: "project_workspace",
    label: "Project workspaces",
    sources: [{ type: "project_workspace", path: "project-workspaces" }],
    emptyHint: "No active project workspaces registered — add some in Settings → Resources.",
  },
];

// The modal calls one fetch hook per source slot, so the hook count must
// stay fixed. No category may have more sources than this (pinned by
// grantCategories.test.ts); widening it means adding a hook in GrantModal.
export const MAX_GRANT_SOURCES = 4;

// canonicalGrantType folds the legacy "api" alias onto "rest", the type the
// CP stores (domain.CanonicalResourceType).
export function canonicalGrantType(t: string): string {
  return t === "api" ? "rest" : t;
}

// grantCategoryIndexFor finds the category an existing grant belongs to
// (edit mode). -1 when no category covers the type.
export function grantCategoryIndexFor(resourceType: string): number {
  const want = canonicalGrantType(resourceType);
  return GRANT_CATEGORIES.findIndex((c) => c.sources.some((s) => canonicalGrantType(s.type) === want));
}

// SYSTEM_WEB_RESOURCE_ID is the fixed id of the platform `web` resource
// (control-plane storage.SystemWebResourceID, migration 0046).
export const SYSTEM_WEB_RESOURCE_ID = "736b7175-6164-4000-8000-000000000002";

// isSystemWebResource: since S-390 (ADR-0023 D6) the system-web grant
// follows the web_fetch built-in grant, so it is granted through Built-in
// tools → Web Permissions, never as a resource. Owner-registered `web`
// resources are ordinary resource grants.
export function isSystemWebResource(r: Pick<RegistryResource, "id" | "type">, type: string = r.type ?? ""): boolean {
  return canonicalGrantType(type) === "web" && r.id === SYSTEM_WEB_RESOURCE_ID;
}

// isBrowserResource mirrors egresspolicy.IsBrowserConfig: an mcp resource
// whose endpoint_config.driver is "browser" is the Web Browser.
export function isBrowserResource(r: Pick<RegistryResource, "type" | "endpoint_config">): boolean {
  if (r.type !== "mcp") return false;
  const cfg = r.endpoint_config;
  if (!cfg || typeof cfg !== "object") return false;
  const driver = (cfg as { driver?: unknown }).driver;
  return typeof driver === "string" && driver.trim().toLowerCase() === "browser";
}

// toolOptionLabel names a Tools row so the kinds can be told apart in one
// dropdown, e.g. "platform-browser — Web Browser (mcp)".
export function toolOptionLabel(r: RegistryResource): string {
  if (isBrowserResource(r)) return `${r.name} — Web Browser (mcp)`;
  switch (r.type) {
    case "mcp":
      return `${r.name} — MCP server (mcp)`;
    case "ssh":
      return `${r.name} — SSH host (ssh)`;
    case "web":
      return `${r.name} — web fetch (web)`;
    default:
      return `${r.name} (${r.type})`;
  }
}

export type GrantCandidate = {
  readonly resource: RegistryResource;
  // The resource_type the grant entry must carry.
  readonly grantType: ResourceType;
  readonly label: string;
};

// sameSourceType reports whether a registry row belongs to the source it
// was listed under. A row without a type is trusted to the source. This
// also drops rows a fetch hook still holds from the previous category's
// path (useApi keeps the old data until the new fetch lands), so they are
// never offered under the wrong grant type.
function sameSourceType(r: RegistryResource, source: GrantSource): boolean {
  return canonicalGrantType(r.type ?? source.type) === canonicalGrantType(source.type);
}

// grantCandidates turns the per-source registry lists into dropdown rows.
// Only active rows are offered, in every category: the runtime ignores
// grants on inactive (deprecated) resources. Rows must be of the source's
// own type and carry that type as the grant type. Single-source categories
// keep registry order and label rows by name; multi-source categories
// (Tools) label rows by kind and sort by label.
//
// keepId (edit mode) is the id of the grant being edited: that row is kept
// whatever its status, so a grant on a since-deprecated resource still
// resolves (name, ceiling, constraints form). It is labelled with its
// status so the dialog says why it is no longer offered for new grants.
//
// hideSystemWeb (S-390): on a control plane with built-in grants,
// system-web is not offered: it follows the web_fetch built-in grant
// (Built-in tools → Web Permissions). The caller passes it only when that
// control plane answered GET /builtin-grants; an older one (404) has no
// other way to give an agent web fetch, so system-web stays offered there.
export function grantCandidates(
  category: GrantCategory,
  lists: readonly (readonly RegistryResource[] | null | undefined)[],
  keepId = "",
  { hideSystemWeb = false }: { readonly hideSystemWeb?: boolean } = {},
): GrantCandidate[] {
  const single = category.sources.length === 1;
  const out: GrantCandidate[] = [];
  category.sources.forEach((source, i) => {
    for (const r of lists[i] ?? []) {
      const active = r.status === "active";
      if (!active && !(keepId !== "" && r.id === keepId)) continue;
      if (!sameSourceType(r, source)) continue;
      if (hideSystemWeb && isSystemWebResource(r, source.type) && r.id !== keepId) continue;
      const base = single ? r.name : toolOptionLabel({ ...r, type: source.type });
      const label = active ? base : `${base} (${r.status || "inactive"})`;
      out.push({ resource: r, grantType: source.type, label });
    }
  });
  return single ? out : out.sort((a, b) => a.label.localeCompare(b.label));
}

// isAlreadyGranted reports whether the agent already holds this candidate.
// Compares canonical types, so an "api" row is hidden when the CP returned
// the grant as "rest".
export function isAlreadyGranted(existing: readonly AgentPermission[], c: GrantCandidate): boolean {
  const want = canonicalGrantType(c.grantType);
  return existing.some((p) => canonicalGrantType(p.resource_type) === want && p.resource_id === c.resource.id);
}

// mcpApprovalSummary is the approval state a plain MCP grant depends on.
// approved counts the enumerated tools that are callable: they match the
// ceiling's tools_allow (exact names or '*' wildcards) and are not
// drift-pending (pending tools stay denied until an admin approves them),
// the same per-tool state the MCP tools panel shows (mcpTools.toolState).
// Without a snapshot the tools cannot be counted: approved is then null
// and allowEntries says whether an allowlist is set at all.
export function mcpApprovalSummary(r: RegistryResource): {
  approved: number | null;
  pending: number;
  allowEntries: number;
} {
  const allow = toolsAllowFromCeiling(r.policy_ceiling);
  const pending = driftPendingFromResource(r);
  const snapshot = parseMcpSnapshot(r.tools_snapshot);
  return {
    approved: snapshot.length > 0 ? snapshot.filter((t) => toolState(t.name, allow, pending) === "approved").length : null,
    pending: pending.length,
    allowEntries: allow.length,
  };
}

// S-390: the Granted resources list groups grants by type, in this order.
// Keys are GRANT_CATEGORIES keys; a type no category covers goes last,
// under "Other".
export const GRANT_LIST_ORDER: readonly string[] = ["tools", "api", "git", "knowledge_base", "project_workspace", "skill"];

export type GrantListGroup<T> = { readonly key: string; readonly label: string; readonly grants: T[] };

// groupGrantsByCategory buckets grants by their category (canonical type,
// so a legacy "api" grant and a "rest" one land together) in
// GRANT_LIST_ORDER, keeping each bucket's input order. Empty buckets are
// left out.
export function groupGrantsByCategory<T extends { resource_type: string }>(grants: readonly T[]): GrantListGroup<T>[] {
  const buckets = new Map<string, T[]>();
  for (const g of grants) {
    const idx = grantCategoryIndexFor(g.resource_type);
    const key = idx >= 0 ? GRANT_CATEGORIES[idx].key : "other";
    const list = buckets.get(key) ?? [];
    list.push(g);
    buckets.set(key, list);
  }
  // A category missing from GRANT_LIST_ORDER still shows (before Other).
  const order = [...GRANT_LIST_ORDER, ...GRANT_CATEGORIES.map((c) => c.key).filter((k) => !GRANT_LIST_ORDER.includes(k)), "other"];
  const out: GrantListGroup<T>[] = [];
  for (const key of order) {
    const list = buckets.get(key);
    if (!list) continue;
    out.push({ key, label: GRANT_CATEGORIES.find((c) => c.key === key)?.label ?? "Other", grants: list });
  }
  return out;
}
