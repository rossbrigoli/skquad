// S-269: per-resource metering from the real CP endpoint.
import { describe, expect, it } from "vitest";
import {
  buildResourceHeatmap,
  heatLevel,
  listResourceMeteringPath,
  meteringWindowForRange,
  parseResourceAgentRows,
  rankResources,
  resourceTypeName,
  parseResourceMeteringRow,
  parseResourceMeteringRows,
  resourceMeteringPath,
  resourceMeteringTotals,
  type ResourceMeteringRow,
} from "./resourceMetering";

function row(overrides: Partial<ResourceMeteringRow> = {}): ResourceMeteringRow {
  return {
    resourceId: "r1",
    resourceType: "rest",
    name: "paid-api",
    metered: true,
    calls: 2,
    cost: 0.1,
    currency: "USD",
    lastSeen: "2026-10-17T00:00:00Z",
    ...overrides,
  };
}

describe("resourceMeteringPath", () => {
  it("builds the single-resource path with optional since", () => {
    expect(resourceMeteringPath("abc")).toBe("/resources/abc/metering");
    expect(resourceMeteringPath("abc", "2026-10-01T00:00:00Z")).toBe(
      "/resources/abc/metering?since=2026-10-01T00%3A00%3A00Z",
    );
    expect(resourceMeteringPath("a/b")).toBe("/resources/a%2Fb/metering");
  });

  it("builds the list path with optional filters", () => {
    expect(listResourceMeteringPath()).toBe("/metering/resources");
    expect(listResourceMeteringPath("2026-10-01T00:00:00Z", "rest")).toBe(
      "/metering/resources?since=2026-10-01T00%3A00%3A00Z&type=rest",
    );
    expect(listResourceMeteringPath(undefined, "mcp")).toBe("/metering/resources?type=mcp");
  });
});

describe("parseResourceMeteringRow", () => {
  it("normalises the CP snake_case wire shape", () => {
    const parsed = parseResourceMeteringRow({
      resource_id: "r9",
      resource_type: "mcp",
      name: "toolsrv",
      metered: true,
      calls: 7,
      cost: 0.42,
      currency: "USD",
      last_seen: "2026-10-17T09:00:00Z",
    });
    expect(parsed).toEqual({
      resourceId: "r9",
      resourceType: "mcp",
      name: "toolsrv",
      metered: true,
      calls: 7,
      cost: 0.42,
      currency: "USD",
      lastSeen: "2026-10-17T09:00:00Z",
    });
  });

  it("treats non-metered as an explicit zero-cost row", () => {
    const parsed = parseResourceMeteringRow({
      resource_id: "free1",
      resource_type: "skill",
      name: "free-skill",
      metered: false,
      calls: 5,
      cost: 0,
    });
    expect(parsed?.metered).toBe(false);
    expect(parsed?.calls).toBe(5);
    expect(parsed?.cost).toBe(0);
    expect(parsed?.currency).toBe("USD"); // default when wire omits it
  });

  it("drops rows without a resource id and degrades bad numbers to 0", () => {
    expect(parseResourceMeteringRow({ name: "orphan" })).toBeNull();
    expect(parseResourceMeteringRow(null)).toBeNull();
    const parsed = parseResourceMeteringRow({ resource_id: "x", calls: "nope", cost: null });
    expect(parsed?.calls).toBe(0);
    expect(parsed?.cost).toBe(0);
  });
});

describe("parseResourceMeteringRows", () => {
  it("accepts the {rows:[...]} envelope and a bare array", () => {
    const envelope = { rows: [{ resource_id: "b", calls: 1 }, { resource_id: "a", calls: 3 }] };
    expect(parseResourceMeteringRows(envelope).map((r) => r.resourceId)).toEqual(["a", "b"]);
    expect(parseResourceMeteringRows([{ resource_id: "c" }]).map((r) => r.resourceId)).toEqual(["c"]);
  });

  it("returns empty for garbage payloads", () => {
    expect(parseResourceMeteringRows(undefined)).toEqual([]);
    expect(parseResourceMeteringRows("nope")).toEqual([]);
    expect(parseResourceMeteringRows({ nope: true })).toEqual([]);
  });
});

describe("resourceMeteringTotals", () => {
  it("sums resources, calls and cost", () => {
    const totals = resourceMeteringTotals([
      row({ resourceId: "a", calls: 3, cost: 0.15 }),
      row({ resourceId: "b", metered: false, calls: 4, cost: 0 }),
    ]);
    expect(totals).toEqual({ resources: 2, calls: 7, cost: 0.15, currency: "USD" });
  });

  it("empty rows produce zero totals", () => {
    expect(resourceMeteringTotals([])).toEqual({ resources: 0, calls: 0, cost: 0, currency: "" });
  });
});

describe("S-400 resource usage by agent", () => {
  const rows = [
    row({ resourceId: "gh", name: "GitHub REST", resourceType: "rest", calls: 10, cost: 0.5 }),
    row({ resourceId: "br", name: "", resourceType: "mcp", calls: 4, cost: 0, metered: false }),
  ];
  const agents = parseResourceAgentRows({
    rows: [],
    agents: [
      { resource_id: "gh", agent_id: "a1", agent_name: "Ada", squad_name: "Eng", calls: 7, cost: 0.35 },
      { resource_id: "gh", agent_id: "a2", agent_name: "Bob", squad_name: "Ops", calls: 3, cost: 0.15 },
      { resource_id: "br", agent_id: "a2", agent_name: "Bob", squad_name: "Ops", calls: 3, cost: 0 },
      { resource_id: "br", agent_id: "", agent_name: "", squad_name: "", calls: 1, cost: 0 },
      { resource_id: "other", agent_id: "a3", agent_name: "Filtered", squad_name: "", calls: 9, cost: 0 },
      { agent_id: "a1", calls: 1 },
    ],
  });

  it("builds the include=agents list path", () => {
    expect(listResourceMeteringPath("2026-11-14T00:00:00Z", undefined, true)).toBe(
      "/metering/resources?since=2026-11-14T00%3A00%3A00Z&include=agents",
    );
  });

  it("parses the agents array and skips rows without a resource", () => {
    expect(agents).toHaveLength(5);
    expect(parseResourceAgentRows({ rows: [] })).toEqual([]);
    expect(parseResourceAgentRows([])).toEqual([]);
  });

  it("lays out agents by resources with full names, busiest first", () => {
    const heat = buildResourceHeatmap(rows, agents);
    expect(heat.resources.map((r) => [r.name, r.detail])).toEqual([
      ["GitHub REST", "REST API"],
      ["Deleted resource", "MCP server"],
    ]);
    expect(heat.agents.map((a) => [a.name, a.detail, a.calls])).toEqual([
      ["Ada", "Eng", 7],
      ["Bob", "Ops", 6],
      ["No agent", "", 1],
    ]);
    expect(heat.calls.a2).toEqual({ gh: 3, br: 3 });
    expect(heat.max).toBe(7);
    // Resources outside rows (a type filter) stay out.
    expect(heat.agents.some((a) => a.name === "Filtered")).toBe(false);
  });

  it("buckets cells on a square-root scale", () => {
    expect(heatLevel(0, 7)).toBe(0);
    expect(heatLevel(7, 7)).toBe(5);
    expect(heatLevel(1, 100)).toBe(1);
    expect(heatLevel(25, 100)).toBe(3);
  });

  it("ranks resources with the number of agents calling each", () => {
    const ranked = rankResources(rows, agents);
    expect(ranked.map((r) => [r.resourceId, r.agents, r.typeName])).toEqual([
      ["gh", 2, "REST API"],
      ["br", 1, "MCP server"],
    ]);
  });

  it("names resource types in full", () => {
    expect(resourceTypeName("knowledge_base")).toBe("Knowledge base");
    expect(resourceTypeName("ssh")).toBe("SSH host");
    expect(resourceTypeName("new_kind")).toBe("New kind");
    expect(resourceTypeName("")).toBe("Resource");
  });
});

describe("meteringWindowForRange (S-426)", () => {
  it("covers the inclusive UTC days with an exclusive end", () => {
    expect(meteringWindowForRange("2026-12-01", "2026-12-31")).toEqual({
      since: "2026-12-01T00:00:00Z",
      until: "2027-01-01T00:00:00Z",
    });
    expect(meteringWindowForRange("2026-02-28", "2026-02-28").until).toBe("2026-03-01T00:00:00Z");
  });

  it("puts until on the list path", () => {
    expect(listResourceMeteringPath("2026-12-01T00:00:00Z", undefined, true, "2026-12-08T00:00:00Z")).toBe(
      "/metering/resources?since=2026-12-01T00%3A00%3A00Z&until=2026-12-08T00%3A00%3A00Z&include=agents",
    );
  });
});
