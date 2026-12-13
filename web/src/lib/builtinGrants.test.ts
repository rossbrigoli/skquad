import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  gets: [] as unknown[],
  puts: [] as { path: string; body: unknown; headers?: Record<string, string> }[],
  putAnswers: [] as unknown[],
}));

vi.mock("./api", () => ({
  apiGet: async () => {
    const next = api.gets.shift();
    if (next instanceof Error) throw next;
    return next;
  },
  apiPut: async (path: string, _token: string, body: unknown, opts?: { headers?: Record<string, string> }) => {
    api.puts.push({ path, body, headers: opts?.headers });
    const next = api.putAnswers.shift();
    if (next instanceof Error) throw next;
    return next;
  },
}));

import {
  BuiltinGrantsConflictError,
  applyBuiltinGrantChange,
  builtinGrantErrorText,
  builtinToolDescription,
  grantableBuiltinNames,
  groupState,
  groupStateLabel,
  nextGrantedSet,
  otherGrantedTools,
  parseBuiltinGrantsView,
  readBuiltinGrants,
  sameNameSet,
  writeBuiltinGrantChange,
  type BuiltinGrantsView,
} from "./builtinGrants";

function view(granted: string[], etag = "e1"): BuiltinGrantsView {
  const groups = [
    { key: "files", label: "File Permissions", tools: ["read", "write"] },
    { key: "web", label: "Web Permissions", tools: ["web_fetch", "web_search"] },
  ];
  return {
    agent_id: "a1",
    groups: groups.map((g) => ({ ...g, tools: g.tools.map((name) => ({ name, granted: granted.includes(name), enabled: true })) })),
    granted,
    etag,
  };
}

const err = (status: number, message = "x") => Object.assign(new Error(message), { status });

beforeEach(() => {
  api.gets = [];
  api.puts = [];
  api.putAnswers = [];
});

describe("group state", () => {
  const files = view([]).groups[0];
  it("is granted, partial or none from the granted set", () => {
    expect(groupState(files, ["read", "write", "web_fetch"])).toEqual({ kind: "granted", held: 2, total: 2 });
    expect(groupState(files, ["write"])).toEqual({ kind: "partial", held: 1, total: 2 });
    expect(groupState(files, ["web_fetch"])).toEqual({ kind: "none", held: 0, total: 2 });
    expect(groupState({ tools: [] }, ["read"])).toEqual({ kind: "none", held: 0, total: 0 });
  });

  it("labels the state", () => {
    expect(groupStateLabel({ kind: "granted", held: 2, total: 2 })).toBe("Granted");
    expect(groupStateLabel({ kind: "partial", held: 1, total: 4 })).toBe("Partial 1/4");
    expect(groupStateLabel({ kind: "none", held: 0, total: 2 })).toBe("Not granted");
  });
});

describe("set operations", () => {
  it("removes, then adds, without duplicates, keeping untouched names in place", () => {
    expect(applyBuiltinGrantChange(["a", "b", "c"], { add: ["d", "b"], remove: ["a"] })).toEqual(["b", "c", "d"]);
    expect(applyBuiltinGrantChange(["a", "a"], { add: [], remove: [] })).toEqual(["a"]);
    // A name both added and removed ends up removed.
    expect(applyBuiltinGrantChange(["a"], { add: ["x"], remove: ["x"] })).toEqual(["a"]);
  });

  it("compares sets regardless of order", () => {
    expect(sameNameSet(["a", "b"], ["b", "a"])).toBe(true);
    expect(sameNameSet(["a"], ["a", "b"])).toBe(false);
    expect(sameNameSet(["a", "c"], ["a", "b"])).toBe(false);
  });

  it("derives the Other bucket and the grantable names", () => {
    const v = view(["read", "future", "web_search"]);
    expect(otherGrantedTools(v)).toEqual(["future"]);
    expect([...grantableBuiltinNames(v)].sort()).toEqual(["read", "web_fetch", "web_search", "write"]);
  });
});

describe("parseBuiltinGrantsView", () => {
  it("rejects a body without groups, granted or etag", () => {
    expect(() => parseBuiltinGrantsView({})).toThrow("unexpected built-in grants response");
    expect(() => parseBuiltinGrantsView(null)).toThrow();
    expect(() => parseBuiltinGrantsView({ groups: [], granted: [1], etag: "e" })).toThrow();
    expect(() => parseBuiltinGrantsView({ groups: [], granted: [], etag: "" })).toThrow();
  });

  it("drops malformed groups and tools and defaults the label", () => {
    const got = parseBuiltinGrantsView({
      groups: [
        null,
        { key: "files", tools: [{ name: "read", granted: true, enabled: true }, { granted: true }, null] },
        { key: "bad" },
      ],
      granted: ["read"],
      etag: "e",
    });
    expect(got).toEqual({
      agent_id: "",
      groups: [{ key: "files", label: "files", tools: [{ name: "read", granted: true, enabled: true }] }],
      granted: ["read"],
      etag: "e",
    });
  });
});

describe("writeBuiltinGrantChange", () => {
  it("PUTs the changed set with If-Match from the base view", async () => {
    api.putAnswers = [view(["read", "web_fetch"], "e2")];
    const out = await writeBuiltinGrantChange("a1", "tok", view(["read"]), { add: ["web_fetch"], remove: [] });
    expect(api.puts).toEqual([{ path: "/agents/a1/builtin-grants", body: { tools: ["read", "web_fetch"] }, headers: { "If-Match": '"e1"' } }]);
    expect(out.etag).toBe("e2");
  });

  it("sends only names a group lists: the PUT refuses any other (400 unknown_builtin_tool)", async () => {
    // future_tool is granted but in no group (the Other bucket).
    expect(nextGrantedSet(view(["read", "future_tool"]), { add: ["web_fetch", "browser"], remove: [] })).toEqual(["read", "web_fetch"]);
    api.putAnswers = [view(["read", "web_search"], "e2")];
    await writeBuiltinGrantChange("a1", "tok", view(["read", "future_tool"]), { add: ["web_search"], remove: [] });
    expect(api.puts[0].body).toEqual({ tools: ["read", "web_search"] });
  });

  it("on 412 re-reads once and applies the same change to the fresh set", async () => {
    api.putAnswers = [err(412), view(["write", "web_fetch"], "e3")];
    api.gets = [view(["write"], "e2")];
    const out = await writeBuiltinGrantChange("a1", "tok", view(["read"]), { add: ["web_fetch"], remove: ["read"] });
    expect(api.puts.map((p) => [p.body, p.headers])).toEqual([
      [{ tools: ["web_fetch"] }, { "If-Match": '"e1"' }],
      [{ tools: ["write", "web_fetch"] }, { "If-Match": '"e2"' }],
    ]);
    expect(out.etag).toBe("e3");
  });

  it("returns the fresh view without a second PUT when the change is already applied there", async () => {
    api.putAnswers = [err(412)];
    api.gets = [view(["read", "web_fetch"], "e2")];
    const out = await writeBuiltinGrantChange("a1", "tok", view(["read"]), { add: ["web_fetch"], remove: [] });
    expect(api.puts).toHaveLength(1);
    expect(out.etag).toBe("e2");
  });

  it("a second 412 is a conflict error; nothing more is sent", async () => {
    api.putAnswers = [err(412), err(412), view([], "never")];
    api.gets = [view(["read", "write"], "e2")];
    await expect(writeBuiltinGrantChange("a1", "tok", view(["read"]), { add: [], remove: ["read"] })).rejects.toBeInstanceOf(
      BuiltinGrantsConflictError,
    );
    expect(api.puts.map((p) => p.body)).toEqual([{ tools: [] }, { tools: ["write"] }]);
  });

  it("passes other failures through without a retry", async () => {
    api.putAnswers = [err(403, "forbidden")];
    await expect(writeBuiltinGrantChange("a1", "tok", view([]), { add: ["read"], remove: [] })).rejects.toThrow("forbidden");
    expect(api.puts).toHaveLength(1);
    api.putAnswers = [err(412), err(500, "down")];
    api.gets = [view([], "e2")];
    await expect(writeBuiltinGrantChange("a1", "tok", view([]), { add: ["read"], remove: [] })).rejects.toThrow("down");
  });

  it("a failed re-read writes nothing more", async () => {
    api.putAnswers = [err(412)];
    api.gets = [err(500, "read failed")];
    await expect(writeBuiltinGrantChange("a1", "tok", view([]), { add: ["read"], remove: [] })).rejects.toThrow("read failed");
    expect(api.puts).toHaveLength(1);
  });

  it("readBuiltinGrants parses the GET", async () => {
    api.gets = [view(["read"])];
    expect((await readBuiltinGrants("a1", "tok")).granted).toEqual(["read"]);
  });
});

describe("texts", () => {
  it("maps write failures to inline messages", () => {
    expect(builtinGrantErrorText(err(403, "forbidden"))).toMatch(/^Only the squad owner/);
    expect(builtinGrantErrorText(err(428, "need it"))).toMatch(/without the grant set's version \(need it\)/);
    expect(builtinGrantErrorText(err(400, "unknown built-in tool: x"))).toBe(
      "The control plane refused the change: unknown built-in tool: x. Nothing was changed.",
    );
    expect(builtinGrantErrorText(new BuiltinGrantsConflictError())).toMatch(/changed again while saving/);
    expect(builtinGrantErrorText("nope")).toBe("request failed");
  });

  it("describes built-ins from the catalog, the extras, or not at all", () => {
    expect(builtinToolDescription("read")).toMatch(/Read text files/);
    expect(builtinToolDescription("wait_for")).toMatch(/Wake the agent once/);
    expect(builtinToolDescription("nope")).toBe("");
  });
});
