// S-352: lib tests for the MCP tool enumeration/approval helpers.
// The wildcard matcher is a client-side mirror of the control-plane's
// mcpWildcardMatch (which mirrors the gateway driver), so the cases
// below deliberately match the Go table in mcp_registration_test.go.
import { describe, expect, it, vi } from "vitest";

const apiPost = vi.hoisted(() => vi.fn());
vi.mock("./api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("./api")>();
  return { ...mod, apiPost: (...args: unknown[]) => apiPost(...args) };
});

import {
  approveMcpTools,
  defaultSelection,
  driftPendingFromResource,
  mcpWildcardMatch,
  parseMcpSnapshot,
  reEnumerateMcp,
  summarizeOutcome,
  toolAllowed,
  toolState,
  toolsAllowFromCeiling,
  type MCPDriftOutcome,
} from "./mcpTools";

describe("parseMcpSnapshot", () => {
  it("keeps well-formed entries and coerces a missing description", () => {
    const tools = parseMcpSnapshot([
      { name: "search", description: "find things", inputSchema: { type: "object" } },
      { name: "no_desc" },
    ]);
    expect(tools).toEqual([
      { name: "search", description: "find things" },
      { name: "no_desc", description: "" },
    ]);
  });

  it("drops malformed rows and non-array payloads", () => {
    expect(parseMcpSnapshot("nope")).toEqual([]);
    expect(parseMcpSnapshot(undefined)).toEqual([]);
    expect(parseMcpSnapshot([null, 7, { description: "nameless" }, { name: "" }, { name: "ok" }])).toEqual([
      { name: "ok", description: "" },
    ]);
  });
});

describe("toolsAllowFromCeiling / driftPendingFromResource", () => {
  it("reads tools_allow and ignores junk", () => {
    expect(toolsAllowFromCeiling({ tools_allow: ["a", "b*", 5, ""] })).toEqual(["a", "b*"]);
    expect(toolsAllowFromCeiling(undefined)).toEqual([]);
    expect(toolsAllowFromCeiling({ tools_allow: "nope" })).toEqual([]);
  });

  it("reads drift.pending and degrades to empty", () => {
    expect(driftPendingFromResource({ drift: { pending: ["x"], drifted: true } } as never)).toEqual(["x"]);
    expect(driftPendingFromResource({} as never)).toEqual([]);
    expect(driftPendingFromResource({ drift: "junk" } as never)).toEqual([]);
  });
});

describe("mcpWildcardMatch (mirror of the CP/gateway matcher)", () => {
  it("treats a plain pattern as exact equality", () => {
    expect(mcpWildcardMatch("search", "search")).toBe(true);
    expect(mcpWildcardMatch("search", "search_x")).toBe(false);
  });

  it("matches prefix, suffix and middle wildcards", () => {
    expect(mcpWildcardMatch("git_*", "git_commit")).toBe(true);
    expect(mcpWildcardMatch("*_test", "unit_test")).toBe(true);
    expect(mcpWildcardMatch("db_*_query", "db_read_query")).toBe(true);
    expect(mcpWildcardMatch("db_*_query", "db_query")).toBe(false);
  });

  it("supports the catch-all and multiple stars", () => {
    expect(mcpWildcardMatch("*", "anything")).toBe(true);
    expect(mcpWildcardMatch("a*b*c", "axxbxxc")).toBe(true);
    expect(mcpWildcardMatch("a*b*c", "axxcxxb")).toBe(false);
  });

  it("handles star-adjacent edges", () => {
    expect(mcpWildcardMatch("a*", "a")).toBe(true);
    expect(mcpWildcardMatch("*a", "a")).toBe(true);
    expect(mcpWildcardMatch("a*a", "a")).toBe(false);
  });
});

describe("toolState", () => {
  it("classifies approved / pending / unapproved", () => {
    const allow = ["search", "git_*"];
    const pending = ["git_force_push"];
    expect(toolState("search", allow, pending)).toBe("approved");
    expect(toolState("git_commit", allow, pending)).toBe("approved");
    expect(toolState("git_force_push", allow, pending)).toBe("pending");
    expect(toolState("drop_table", allow, pending)).toBe("unapproved");
  });

  it("toolAllowed matches exact and wildcard entries", () => {
    expect(toolAllowed(["a*", "b"], "abc")).toBe(true);
    expect(toolAllowed(["b"], "abc")).toBe(false);
  });
});

describe("defaultSelection", () => {
  it("pre-checks approved tools and leaves pending/unapproved unchecked", () => {
    const tools = parseMcpSnapshot([{ name: "a" }, { name: "b_new" }, { name: "c" }]);
    const sel = defaultSelection(tools, ["a", "*"], ["b_new"]);
    expect([...sel].sort()).toEqual(["a", "c"]);
  });
});

describe("summarizeOutcome", () => {
  const base: MCPDriftOutcome = {
    changed: true,
    added: ["x", "y"],
    removed: [],
    changed_tools: ["z"],
    hash: "abcdef0123456789",
    drift_pending: ["x"],
  };

  it("renders the unchanged case", () => {
    expect(summarizeOutcome({ ...base, changed: false, added: [], drift_pending: [] })).toBe(
      "No changes (hash abcdef012345…).",
    );
  });

  it("renders added/removed/changed/pending and the rewrite flag", () => {
    expect(summarizeOutcome(base)).toBe(
      "Tool set changed: 2 added, 0 removed, 1 changed, 1 pending review (hash abcdef012345…).",
    );
    expect(summarizeOutcome({ ...base, allow_rewritten: true })).toContain(
      "allowlist rewritten to deny new tools",
    );
  });
});

describe("API wrappers", () => {
  it("reEnumerateMcp posts to the re-enumerate route", async () => {
    apiPost.mockResolvedValue({ changed: false });
    await reEnumerateMcp("tok", "res/1");
    expect(apiPost).toHaveBeenCalledWith("/registry/mcp/res%2F1/re-enumerate", "tok", {});
  });

  it("approveMcpTools posts the full tools_allow list", async () => {
    apiPost.mockResolvedValue({ id: "r1" });
    await approveMcpTools("tok", "r1", ["a", "b"]);
    expect(apiPost).toHaveBeenCalledWith("/registry/mcp/r1/approve-tools", "tok", {
      tools_allow: ["a", "b"],
    });
  });
});
