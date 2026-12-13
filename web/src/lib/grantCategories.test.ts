import { describe, expect, it } from "vitest";
import type { AgentPermission, RegistryResource } from "./api";
import {
  GRANT_CATEGORIES,
  MAX_GRANT_SOURCES,
  SYSTEM_WEB_RESOURCE_ID,
  groupGrantsByCategory,
  isSystemWebResource,
  canonicalGrantType,
  grantCandidates,
  grantCategoryIndexFor,
  isAlreadyGranted,
  isBrowserResource,
  mcpApprovalSummary,
  toolOptionLabel,
} from "./grantCategories";

const res = (over: Partial<RegistryResource>): RegistryResource =>
  ({ id: "x", type: "mcp", name: "x", status: "active", ...over }) as RegistryResource;

const tools = GRANT_CATEGORIES[grantCategoryIndexFor("mcp")];

describe("grant categories", () => {
  it("no category is wider than the modal's fixed fetch slots", () => {
    for (const c of GRANT_CATEGORIES) expect(c.sources.length).toBeLessThanOrEqual(MAX_GRANT_SOURCES);
  });

  it("edit mode resolves every tool-like grant type to Tools and rest to APIs", () => {
    for (const t of ["mcp", "ssh", "web", "tool"]) {
      expect(GRANT_CATEGORIES[grantCategoryIndexFor(t)].label).toBe("Tools");
    }
    expect(GRANT_CATEGORIES[grantCategoryIndexFor("rest")].label).toBe("APIs");
    expect(GRANT_CATEGORIES[grantCategoryIndexFor("api")].label).toBe("APIs");
    expect(GRANT_CATEGORIES[grantCategoryIndexFor("git")].label).toBe("Git repos");
    expect(grantCategoryIndexFor("ai_provider")).toBe(-1);
  });

  it("canonicalizes the api alias", () => {
    expect(canonicalGrantType("api")).toBe("rest");
    expect(canonicalGrantType("mcp")).toBe("mcp");
  });

  it("detects the browser driver like egresspolicy.IsBrowserConfig", () => {
    expect(isBrowserResource(res({ endpoint_config: { driver: " Browser " } }))).toBe(true);
    expect(isBrowserResource(res({ endpoint_config: { driver: "mcp" } }))).toBe(false);
    expect(isBrowserResource(res({ endpoint_config: null }))).toBe(false);
    expect(isBrowserResource(res({ type: "web", endpoint_config: { driver: "browser" } }))).toBe(false);
  });

  it("labels each Tools row with its kind", () => {
    expect(toolOptionLabel(res({ name: "b", endpoint_config: { driver: "browser" } }))).toBe("b — Web Browser (mcp)");
    expect(toolOptionLabel(res({ name: "k" }))).toBe("k — MCP server (mcp)");
    expect(toolOptionLabel(res({ name: "h", type: "ssh" }))).toBe("h — SSH host (ssh)");
    expect(toolOptionLabel(res({ name: "w", type: "web" }))).toBe("w — web fetch (web)");
    expect(toolOptionLabel(res({ name: "t", type: "tool" }))).toBe("t (tool)");
  });

  it("merges Tools sources, keeps only active rows of the source's type, and carries that type", () => {
    const lists = [
      [res({ id: "m1", name: "zz" }), res({ id: "m2", name: "dep", status: "deprecated" }), res({ id: "s9", type: "ssh", name: "stray" })],
      [res({ id: "s1", type: "ssh", name: "aa" })],
      null,
      [res({ id: "t1", type: "tool", name: "mm" })],
    ];
    const got = grantCandidates(tools, lists).map((c) => [c.resource.id, c.grantType]);
    expect(got).toEqual([
      ["s1", "ssh"],
      ["t1", "tool"],
      ["m1", "mcp"],
    ]);
  });

  it("single-source categories offer only active rows, in registry order, with the category type", () => {
    const skills = GRANT_CATEGORIES[grantCategoryIndexFor("skill")];
    const got = grantCandidates(skills, [
      [
        res({ id: "b", type: "skill", name: "zz" }),
        res({ id: "a", type: "skill", name: "old", status: "deprecated" }),
        res({ id: "c", type: "skill", name: "aa" }),
        res({ id: "d", type: "skill", name: "nostatus", status: undefined }),
      ],
    ]);
    expect(got).toEqual([
      { resource: expect.objectContaining({ id: "b" }), grantType: "skill", label: "zz" },
      { resource: expect.objectContaining({ id: "c" }), grantType: "skill", label: "aa" },
    ]);
  });

  it("every single-source category drops inactive rows, like Tools", () => {
    for (const c of GRANT_CATEGORIES.filter((x) => x.sources.length === 1)) {
      const t = c.sources[0].type;
      const got = grantCandidates(c, [[res({ id: "on", type: t }), res({ id: "off", type: t, status: "deprecated" })]]);
      expect(got.map((g) => g.resource.id)).toEqual(["on"]);
    }
  });

  it("keeps the edited grant's resource even when it is no longer active, labelled with its status", () => {
    const git = GRANT_CATEGORIES[grantCategoryIndexFor("git")];
    const lists = [[res({ id: "g1", type: "git", name: "Old Repo", status: "deprecated" }), res({ id: "g2", type: "git", name: "Other", status: "deprecated" })]];
    expect(grantCandidates(git, lists, "g1")).toEqual([
      { resource: expect.objectContaining({ id: "g1" }), grantType: "git", label: "Old Repo (deprecated)" },
    ]);
    // Tools too, with the kind label.
    const kept = grantCandidates(tools, [[res({ id: "m1", name: "retired", status: "" })]], "m1");
    expect(kept.map((c) => c.label)).toEqual(["retired — MCP server (mcp) (inactive)"]);
    // Without keepId nothing inactive is offered.
    expect(grantCandidates(git, lists)).toEqual([]);
  });

  it("already-granted compares canonical types", () => {
    const perms = [{ id: "g", agent_id: "a", resource_type: "rest", resource_id: "r1" }] as AgentPermission[];
    const apis = GRANT_CATEGORIES[grantCategoryIndexFor("api")];
    const [c] = grantCandidates(apis, [[res({ id: "r1", type: "rest" })]]);
    expect(isAlreadyGranted(perms, c)).toBe(true);
    const [m] = grantCandidates(tools, [[res({ id: "r1" })]]);
    expect(isAlreadyGranted(perms, m)).toBe(false);
  });

  it("counts callable MCP tools over the snapshot, not allowlist entries", () => {
    const snap = (...names: string[]) => names.map((name) => ({ name, description: "" }));
    // A wildcard over three tools approves all three.
    expect(mcpApprovalSummary(res({ policy_ceiling: { tools_allow: ["*"] }, tools_snapshot: snap("a", "b", "c") }))).toEqual({
      approved: 3,
      pending: 0,
      allowEntries: 1,
    });
    // Every wildcard match drift-pending: nothing is callable.
    expect(
      mcpApprovalSummary(
        res({
          policy_ceiling: { tools_allow: ["get_*"] },
          tools_snapshot: snap("get_pods", "get_logs", "delete_pod"),
          drift: { pending: ["get_pods", "get_logs"] },
        }),
      ),
    ).toEqual({ approved: 0, pending: 2, allowEntries: 1 });
    // Exact names plus a wildcard; unlisted tools stay unapproved.
    expect(
      mcpApprovalSummary(
        res({ policy_ceiling: { tools_allow: ["a", "b*"] }, tools_snapshot: snap("a", "b1", "b2", "z"), drift: { pending: ["b2"] } }),
      ),
    ).toEqual({ approved: 2, pending: 1, allowEntries: 2 });
    // No snapshot: the count is unknown.
    expect(mcpApprovalSummary(res({ policy_ceiling: { tools_allow: ["a"] } }))).toEqual({ approved: null, pending: 0, allowEntries: 1 });
    expect(mcpApprovalSummary(res({}))).toEqual({ approved: null, pending: 0, allowEntries: 0 });
  });

  it("single-source categories drop rows of another type (stale data from the previous category)", () => {
    const apis = GRANT_CATEGORIES[grantCategoryIndexFor("api")];
    const got = grantCandidates(apis, [[res({ id: "br1", type: "mcp" }), res({ id: "r1", type: "rest" }), res({ id: "a1", type: "api" })]]);
    expect(got.map((c) => [c.grantType, c.resource.id])).toEqual([
      ["api", "r1"],
      ["api", "a1"],
    ]);
  });
});

// S-390 (ADR-0023 D6): system-web follows the web_fetch built-in grant, so
// on a control plane with built-in grants the Grant access dialog does not
// offer it; other web resources stay. An older control plane keeps it.
describe("system-web is not offered as a resource grant", () => {
  const lists = [[], [], [res({ id: SYSTEM_WEB_RESOURCE_ID, type: "web", name: "system-web" }), res({ id: "w2", type: "web", name: "my-web" })], []];

  it("hides system-web from Tools and keeps owner-registered web resources", () => {
    expect(grantCandidates(tools, lists, "", { hideSystemWeb: true }).map((c) => c.resource.id)).toEqual(["w2"]);
  });

  it("keeps system-web when the control plane has no built-in grants", () => {
    expect(grantCandidates(tools, lists).map((c) => c.resource.id)).toEqual(["w2", SYSTEM_WEB_RESOURCE_ID]);
  });

  it("matches the fixed id and the web type only", () => {
    expect(isSystemWebResource({ id: SYSTEM_WEB_RESOURCE_ID, type: "web" })).toBe(true);
    expect(isSystemWebResource({ id: SYSTEM_WEB_RESOURCE_ID, type: "mcp" })).toBe(false);
    expect(isSystemWebResource({ id: "other", type: "web" })).toBe(false);
    // A row without a type is judged by the source it was listed under.
    expect(isSystemWebResource({ id: SYSTEM_WEB_RESOURCE_ID } as RegistryResource, "web")).toBe(true);
  });
});

describe("groupGrantsByCategory (S-390)", () => {
  const g = (id: string, resource_type: string) => ({ id, resource_type });

  it("groups by type in the list order, keeping each group's input order", () => {
    const got = groupGrantsByCategory([
      g("s1", "skill"),
      g("m1", "mcp"),
      g("r1", "rest"),
      g("k1", "knowledge_base"),
      g("w1", "web"),
      g("a1", "api"),
      g("p1", "project_workspace"),
      g("git1", "git"),
      g("x1", "mystery"),
    ]);
    expect(got.map((b) => [b.label, b.grants.map((x) => x.id)])).toEqual([
      ["Tools", ["m1", "w1"]],
      ["APIs", ["r1", "a1"]],
      ["Git repos", ["git1"]],
      ["Knowledge bases", ["k1"]],
      ["Project workspaces", ["p1"]],
      ["Skills", ["s1"]],
      ["Other", ["x1"]],
    ]);
  });

  it("leaves out empty groups", () => {
    expect(groupGrantsByCategory([g("s1", "skill")]).map((b) => b.key)).toEqual(["skill"]);
    expect(groupGrantsByCategory([])).toEqual([]);
  });
});
