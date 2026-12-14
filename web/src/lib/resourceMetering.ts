// S-269: per-RESOURCE metering from the real control-plane endpoint.
//
// Replaces the TG-9 slice C audit-derived rollup: the control plane now
// exposes per-resource usage (GET /api/v1/metering/resources and
// GET /api/v1/resources/{id}/metering), aggregated from metering
// events carrying the resource dimension. Metering is OPTIONAL per
// resource: `metered=false` rows report an EXPLICIT zero cost (every
// call to a non-metered resource costs 0), so a zero is a billed
// fact, not missing data.
//
// Pure/browser-independent like the rest of lib: parsing, totals and
// path building only — the UI wires useApi/fetch around it.

export type ResourceMeteringRow = {
  resourceId: string;
  resourceType: string;
  name: string;
  metered: boolean;
  calls: number;
  cost: number;
  currency: string;
  lastSeen: string; // ISO timestamp ("" when the API carried none)
};

export type ResourceMeteringTotals = {
  resources: number;
  calls: number;
  cost: number;
  currency: string;
};

// resourceMeteringPath builds the single-resource endpoint path.
// `since` is an optional RFC3339 lower bound (absent = all time).
export function resourceMeteringPath(resourceId: string, since?: string): string {
  const params = new URLSearchParams();
  if (since) params.set("since", since);
  const qs = params.toString();
  const suffix = qs === "" ? "" : "?" + qs;
  return `/resources/${encodeURIComponent(resourceId)}/metering${suffix}`;
}

// listResourceMeteringPath builds the platform list endpoint path with
// optional since/type filters and (S-426) an exclusive `until` end.
export function listResourceMeteringPath(since?: string, type?: string, includeAgents = false, until?: string): string {
  const params = new URLSearchParams();
  if (since) params.set("since", since);
  if (until) params.set("until", until);
  if (type) params.set("type", type);
  // S-400: the per-agent split behind the Cost management heatmap.
  if (includeAgents) params.set("include", "agents");
  const qs = params.toString();
  const suffix = qs === "" ? "" : "?" + qs;
  return `/metering/resources${suffix}`;
}

// meteringWindowForRange (S-426): the [since, until) instants that cover
// the inclusive UTC days from..to (YYYY-MM-DD), for the Cost management
// date range.
export function meteringWindowForRange(from: string, to: string): { since: string; until: string } {
  const [y, m, d] = to.split("-").map(Number);
  const next = new Date(Date.UTC(y, m - 1, d + 1));
  return { since: `${from}T00:00:00Z`, until: next.toISOString().replace(".000Z", "Z") };
}

function num(value: unknown, fallback = 0): number {
  return typeof value === "number" && Number.isFinite(value) ? value : fallback;
}

function str(value: unknown): string {
  return typeof value === "string" ? value : "";
}

// parseResourceMeteringRow normalises one wire row (snake_case CP
// shape). Malformed or missing numeric fields degrade to 0 rather than
// poisoning the table.
export function parseResourceMeteringRow(raw: unknown): ResourceMeteringRow | null {
  if (typeof raw !== "object" || raw === null) return null;
  const o = raw as Record<string, unknown>;
  const resourceId = str(o.resource_id).trim();
  if (resourceId === "") return null;
  return {
    resourceId,
    resourceType: str(o.resource_type),
    name: str(o.name),
    metered: o.metered === true,
    calls: num(o.calls),
    cost: num(o.cost),
    currency: str(o.currency) || "USD",
    lastSeen: str(o.last_seen),
  };
}

// parseResourceMeteringRows accepts the list endpoint envelope
// ({ rows: [...] }) or a bare array and returns normalised rows,
// dropping unparseable entries. Sorted by calls desc, then id for
// stable rendering.
export function parseResourceMeteringRows(payload: unknown): ResourceMeteringRow[] {
  let list: unknown = payload;
  if (payload && typeof payload === "object" && !Array.isArray(payload)) {
    list = (payload as Record<string, unknown>).rows ?? [];
  }
  if (!Array.isArray(list)) return [];
  const rows = list
    .map(parseResourceMeteringRow)
    .filter((r): r is ResourceMeteringRow => r !== null);
  return rows.sort((a, b) => b.calls - a.calls || a.resourceId.localeCompare(b.resourceId));
}

// resourceMeteringTotals sums the per-resource rows for the summary
// strip. Currency is the first non-empty row currency (the platform
// bills in one currency; mixed currencies would be a data bug).
export function resourceMeteringTotals(rows: ResourceMeteringRow[]): ResourceMeteringTotals {
  return rows.reduce<ResourceMeteringTotals>(
    (acc, row) => ({
      resources: acc.resources + 1,
      calls: acc.calls + row.calls,
      cost: acc.cost + row.cost,
      currency: acc.currency || row.currency,
    }),
    { resources: 0, calls: 0, cost: 0, currency: "" },
  );
}

// ---------------------------------------------------------------------------
// S-400: resource usage by agent (Cost management heatmap + ranked table)
// ---------------------------------------------------------------------------

export type ResourceAgentRow = {
  resourceId: string;
  agentId: string;
  agentName: string;
  squadName: string;
  calls: number;
  cost: number;
};

// parseResourceAgentRows reads the `agents` array of the list endpoint
// (?include=agents); anything else yields no rows.
export function parseResourceAgentRows(payload: unknown): ResourceAgentRow[] {
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) return [];
  const list = (payload as Record<string, unknown>).agents;
  if (!Array.isArray(list)) return [];
  const out: ResourceAgentRow[] = [];
  for (const raw of list) {
    if (typeof raw !== "object" || raw === null) continue;
    const o = raw as Record<string, unknown>;
    const resourceId = str(o.resource_id).trim();
    if (resourceId === "") continue;
    out.push({
      resourceId,
      agentId: str(o.agent_id),
      agentName: str(o.agent_name),
      squadName: str(o.squad_name),
      calls: num(o.calls),
      cost: num(o.cost),
    });
  }
  return out;
}

// Full names for the registry's resource types (no abbreviations on screen).
const RESOURCE_TYPE_NAMES: Record<string, string> = {
  rest: "REST API",
  api: "REST API",
  mcp: "MCP server",
  skill: "Skill",
  tool: "Tool",
  git: "Git repository",
  ssh: "SSH host",
  knowledge_base: "Knowledge base",
  project_workspace: "Project workspace",
};

export function resourceTypeName(type: string): string {
  const known = RESOURCE_TYPE_NAMES[type];
  if (known) return known;
  const spaced = type.replaceAll("_", " ").trim();
  return spaced === "" ? "Resource" : spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

export function resourceDisplayName(row: { name: string }): string {
  return row.name || "Deleted resource";
}

function agentDisplayName(row: ResourceAgentRow): string {
  if (row.agentId === "") return "No agent";
  return row.agentName || "Deleted agent";
}

export type HeatmapAxisEntry = { id: string; name: string; detail: string; calls: number };

export type ResourceHeatmap = {
  /** Columns: resources, most calls first. */
  resources: HeatmapAxisEntry[];
  /** Rows: agents, most calls first. */
  agents: HeatmapAxisEntry[];
  /** calls[agentId][resourceId]. */
  calls: Record<string, Record<string, number>>;
  max: number;
};

// buildResourceHeatmap lays out calls per agent (rows) and resource
// (columns). Only resources in `rows` appear, so a ?type filter on the
// list carries over to the split.
export function buildResourceHeatmap(rows: ResourceMeteringRow[], agents: ResourceAgentRow[]): ResourceHeatmap {
  const known = new Set(rows.map((r) => r.resourceId));
  const calls: Record<string, Record<string, number>> = {};
  const agentAxis = new Map<string, HeatmapAxisEntry>();
  let max = 0;
  for (const a of agents) {
    if (!known.has(a.resourceId) || a.calls <= 0) continue;
    const key = a.agentId;
    const entry = agentAxis.get(key) ?? { id: key, name: agentDisplayName(a), detail: a.squadName, calls: 0 };
    entry.calls += a.calls;
    agentAxis.set(key, entry);
    calls[key] ??= {};
    calls[key][a.resourceId] = (calls[key][a.resourceId] ?? 0) + a.calls;
    max = Math.max(max, calls[key][a.resourceId]);
  }
  const byCalls = (x: HeatmapAxisEntry, y: HeatmapAxisEntry) => y.calls - x.calls || x.name.localeCompare(y.name);
  return {
    resources: rows
      .map((r) => ({ id: r.resourceId, name: resourceDisplayName(r), detail: resourceTypeName(r.resourceType), calls: r.calls }))
      .sort(byCalls),
    agents: [...agentAxis.values()].sort(byCalls),
    calls,
    max,
  };
}

// heatLevel buckets a cell into 0 (no calls) .. 5 (the busiest cell) on a
// square-root scale, so a few heavy cells do not wash out the rest.
export function heatLevel(value: number, max: number): number {
  if (value <= 0 || max <= 0) return 0;
  return Math.max(1, Math.min(5, Math.ceil(Math.sqrt(value / max) * 5)));
}

export type RankedResource = ResourceMeteringRow & { agents: number; typeName: string };

// rankResources: the table under the heatmap, most calls first, with the
// number of agents that called each resource.
export function rankResources(rows: ResourceMeteringRow[], agents: ResourceAgentRow[]): RankedResource[] {
  const users = new Map<string, Set<string>>();
  for (const a of agents) {
    if (a.calls <= 0 || a.agentId === "") continue;
    const set = users.get(a.resourceId) ?? new Set<string>();
    set.add(a.agentId);
    users.set(a.resourceId, set);
  }
  return [...rows]
    .sort((a, b) => b.calls - a.calls || b.cost - a.cost || a.resourceId.localeCompare(b.resourceId))
    .map((r) => ({ ...r, agents: users.get(r.resourceId)?.size ?? 0, typeName: resourceTypeName(r.resourceType) }));
}
