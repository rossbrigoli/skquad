import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentPermission } from "./api";

const env = vi.hoisted(() => ({
  getResult: [] as unknown,
  getResults: [] as unknown[],
  getThrow: null as unknown,
  etag: '"v1"' as string | null,
  gets: [] as string[],
  puts: [] as { path: string; body: unknown; ifMatch?: string }[],
  putThrow: null as unknown,
  putThrows: [] as unknown[],
}));

vi.mock("./api", async (importOriginal) => {
  const real = await importOriginal<typeof import("./api")>();
  return {
    ApiError: real.ApiError,
    apiGetWithETag: async (path: string) => {
      env.gets.push(path);
      if (env.getThrow) throw env.getThrow;
      const data = env.getResults.length > 0 ? env.getResults.shift() : env.getResult;
      return { data, etag: env.etag === null ? null : `${env.etag}${env.gets.length}` };
    },
    apiPut: async (path: string, _token: string, body: unknown, opts?: { headers?: Record<string, string> }) => {
      env.puts.push({ path, body, ifMatch: opts?.headers?.["If-Match"] });
      if (env.putThrows.length > 0) throw env.putThrows.shift();
      if (env.putThrow) throw env.putThrow;
      return {};
    },
  };
});

import { ApiError } from "./api";
import {
  GrantAlreadyHeldError,
  grantEntry,
  readCurrentGrants,
  revokeAgentGrant,
  sameEntries,
  sameGrant,
  withAddedGrant,
  withEditedGrant,
  withoutGrant,
  updateGrantSet,
} from "./agentGrantSet";

const perm = (over: Partial<AgentPermission>): AgentPermission =>
  ({ id: "g", agent_id: "ag1", resource_type: "skill", resource_id: "x", ...over }) as AgentPermission;

beforeEach(() => {
  env.getResult = [];
  env.getResults = [];
  env.getThrow = null;
  env.etag = '"v1"';
  env.gets = [];
  env.puts = [];
  env.putThrow = null;
  env.putThrows = [];
});

describe("grant set helpers", () => {
  it("sameGrant matches on canonical type and id (api = rest)", () => {
    expect(sameGrant({ resource_type: "api", resource_id: "r1" }, { resource_type: "rest", resource_id: "r1" })).toBe(true);
    expect(sameGrant({ resource_type: "rest", resource_id: "r1" }, { resource_type: "rest", resource_id: "r2" })).toBe(false);
    expect(sameGrant({ resource_type: "mcp", resource_id: "r1" }, { resource_type: "web", resource_id: "r1" })).toBe(false);
  });

  it("grantEntry keeps non-empty constraints and drops empty ones", () => {
    expect(grantEntry(perm({ resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } }))).toEqual({
      resource_type: "rest",
      resource_id: "r1",
      constraints: { methods: ["GET"] },
    });
    expect(grantEntry(perm({ constraints: {} }))).toEqual({ resource_type: "skill", resource_id: "x" });
    expect(grantEntry(perm({ constraints: null }))).toEqual({ resource_type: "skill", resource_id: "x" });
  });

  it("withoutGrant drops only the target, matching the api alias, and keeps constraints", () => {
    const current = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1" }),
      perm({ id: "2", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } }),
      perm({ id: "3", resource_type: "mcp", resource_id: "r1" }),
    ];
    expect(withoutGrant(current, { resource_type: "api", resource_id: "r1" })).toEqual([
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
      { resource_type: "mcp", resource_id: "r1" },
    ]);
  });
});

describe("withAddedGrant", () => {
  it("appends the new grant after every current one, constraints kept", () => {
    const current = [perm({ id: "1", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } })];
    expect(withAddedGrant(current, { resource_type: "mcp", resource_id: "br1" })).toEqual([
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
      { resource_type: "mcp", resource_id: "br1" },
    ]);
  });

  it("throws GrantAlreadyHeldError, api = rest, when the set already holds it", () => {
    const current = [perm({ id: "1", resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } })];
    expect(() => withAddedGrant(current, { resource_type: "api", resource_id: "r1", constraints: { methods: ["POST"] } })).toThrow(
      GrantAlreadyHeldError,
    );
    expect(() => withAddedGrant(current, { resource_type: "api", resource_id: "r1" })).toThrow(/nothing was changed/);
    // Same id, other type: a different grant.
    expect(withAddedGrant(current, { resource_type: "git", resource_id: "r1" })).toHaveLength(2);
  });
});

describe("withEditedGrant", () => {
  it("runs only the target through edit; the rest keep their constraints", () => {
    const current = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } }),
      perm({ id: "2", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } }),
    ];
    const got = withEditedGrant(current, { resource_type: "api", resource_id: "r1" }, (p) => ({
      resource_type: p.resource_type,
      resource_id: p.resource_id,
      constraints: { methods: ["POST"] },
    }));
    expect(got).toEqual([
      { resource_type: "rest", resource_id: "r1", constraints: { methods: ["POST"] } },
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
    ]);
  });

  it("throws when the target is no longer held", () => {
    const edit = vi.fn();
    expect(() => withEditedGrant([perm({ resource_type: "git", resource_id: "g1" })], { resource_type: "rest", resource_id: "g1" }, edit)).toThrow(
      "this grant no longer exists (it was revoked meanwhile); nothing was changed",
    );
    expect(edit).not.toHaveBeenCalled();
  });
});

describe("readCurrentGrants", () => {
  it("reads the agent's permissions and drops legacy ai_provider rows", async () => {
    env.getResult = [perm({ id: "1" }), perm({ id: "2", resource_type: "ai_provider" as AgentPermission["resource_type"] })];
    const got = await readCurrentGrants("ag1", "tok");
    expect(env.gets).toEqual(["/agents/ag1/permissions"]);
    expect(got.map((p) => p.id)).toEqual(["1"]);
  });

  it("throws, saying nothing changed, when the read fails or is not a list", async () => {
    env.getThrow = new Error("503 unavailable");
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow(
      "could not load this agent's current grants: 503 unavailable; nothing was changed",
    );
    env.getThrow = "weird";
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow("could not load this agent's current grants; nothing was changed");
    env.getThrow = null;
    env.getResult = null;
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow(/nothing was changed/);
  });
});

describe("revokeAgentGrant", () => {
  it("PUTs the fresh set minus the target, so grants added since the caller's copy survive", async () => {
    env.getResult = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1" }),
      perm({ id: "new", resource_type: "mcp", resource_id: "br1" }),
    ];
    await revokeAgentGrant("ag1", "tok", { resource_type: "api", resource_id: "r1" });
    expect(env.puts).toEqual([
      { path: "/agents/ag1/permissions", body: [{ resource_type: "mcp", resource_id: "br1" }], ifMatch: '"v1"1' },
    ]);
  });

  it("writes nothing when the fresh read fails", async () => {
    env.getThrow = new Error("down");
    await expect(revokeAgentGrant("ag1", "tok", { resource_type: "skill", resource_id: "x" })).rejects.toThrow(/down/);
    expect(env.puts).toEqual([]);
  });

  it("propagates a PUT failure", async () => {
    env.getResult = [perm({})];
    env.putThrow = new ApiError(409, "409 conflict");
    await expect(revokeAgentGrant("ag1", "tok", { resource_type: "skill", resource_id: "x" })).rejects.toThrow("409 conflict");
    expect(env.puts).toHaveLength(1);
  });
});

describe("updateGrantSet (S-385)", () => {
  const skill = perm({ id: "1", resource_type: "skill", resource_id: "x" });
  const added = perm({ id: "2", resource_type: "mcp", resource_id: "m1" });
  const revokeSkill = (current: AgentPermission[]) => withoutGrant(current, { resource_type: "skill", resource_id: "x" });

  it("sends If-Match from the read it was built from", async () => {
    env.getResult = [skill];
    await updateGrantSet("ag1", "tok", revokeSkill);
    expect(env.puts).toEqual([{ path: "/agents/ag1/permissions", body: [], ifMatch: '"v1"1' }]);
  });

  it("sends no If-Match when the server has no version", async () => {
    env.getResult = [skill];
    env.etag = null;
    await updateGrantSet("ag1", "tok", revokeSkill);
    expect(env.puts[0].ifMatch).toBeUndefined();
  });

  it("on 412 re-reads and recomputes once, keeping the other writer's grant", async () => {
    env.getResults = [[skill], [skill, added]];
    env.putThrows = [new ApiError(412, "changed")];
    const reads: AgentPermission[][] = [];
    await updateGrantSet("ag1", "tok", revokeSkill, (c) => reads.push(c));
    expect(env.puts).toHaveLength(2);
    expect(env.puts[1]).toEqual({
      path: "/agents/ag1/permissions",
      body: [{ resource_type: "mcp", resource_id: "m1" }],
      ifMatch: '"v1"2',
    });
    expect(reads).toHaveLength(2);
  });

  it("gives up after the second 412", async () => {
    env.getResult = [skill];
    env.putThrows = [new ApiError(412, "changed"), new ApiError(412, "changed again")];
    await expect(updateGrantSet("ag1", "tok", revokeSkill)).rejects.toThrow("changed again");
    expect(env.puts).toHaveLength(2);
  });

  it("does not retry other HTTP errors", async () => {
    env.getResult = [skill];
    env.putThrows = [new ApiError(400, "bad")];
    await expect(updateGrantSet("ag1", "tok", revokeSkill)).rejects.toThrow("bad");
    expect(env.puts).toHaveLength(1);
    expect(env.gets).toHaveLength(1);
  });

  it("after an unknown outcome that landed, writes nothing more", async () => {
    // The first PUT's answer was lost, but it was applied: the re-read
    // already shows the change, so the old body is not sent again.
    env.getResults = [[skill, added], [added]];
    env.putThrows = [new TypeError("Failed to fetch")];
    let retried = false;
    await updateGrantSet("ag1", "tok", (c, retry) => {
      retried ||= retry;
      return revokeSkill(c);
    });
    expect(retried).toBe(true);
    expect(env.puts).toHaveLength(1);
    expect(env.gets).toHaveLength(2);
  });

  it("after an unknown outcome that did not land, writes once more from the fresh read", async () => {
    env.getResults = [[skill], [skill]];
    env.putThrows = [new TypeError("Failed to fetch")];
    await updateGrantSet("ag1", "tok", revokeSkill);
    expect(env.puts).toHaveLength(2);
    expect(env.puts[1].body).toEqual([]);
  });

  it("propagates a compute error without writing", async () => {
    env.getResult = [skill];
    await expect(
      updateGrantSet("ag1", "tok", (c) => withAddedGrant(c, { resource_type: "skill", resource_id: "x" })),
    ).rejects.toBeInstanceOf(GrantAlreadyHeldError);
    expect(env.puts).toEqual([]);
  });
});

describe("sameEntries", () => {
  const e = (resource_id: string, constraints?: Record<string, unknown>) =>
    grantEntry(perm({ resource_id, constraints }));
  const accent = String.fromCodePoint(0x301); // combining acute accent

  it("compares as sets: order does not matter, api = rest", () => {
    expect(sameEntries([e("b"), e("a")], [e("a"), e("b")])).toBe(true);
    const api = grantEntry(perm({ resource_type: "api", resource_id: "r" }));
    const rest = grantEntry(perm({ resource_type: "rest", resource_id: "r" }));
    expect(sameEntries([api], [rest])).toBe(true);
  });

  it("is false when a member, its constraints or the count differ", () => {
    expect(sameEntries([e("a"), e("b")], [e("a"), e("c")])).toBe(false);
    expect(sameEntries([e("a", { x: 1 })], [e("a", { x: 2 })])).toBe(false);
    expect(sameEntries([e("a"), e("a")], [e("a")])).toBe(false);
  });

  it("keeps precomposed and decomposed accents apart, whatever their order", () => {
    const pre = e("caf" + String.fromCodePoint(0xe9)); // precomposed é
    const dec = e("cafe" + accent);
    expect(sameEntries([pre, dec, e("z")], [e("z"), dec, pre])).toBe(true);
    expect(sameEntries([pre, pre], [pre, dec])).toBe(false);
  });
});
