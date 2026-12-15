// TG-8 slice D: API-client tests — every wrapper must hit the exact
// control-plane endpoint (verified against grant_requests.go /
// confirmations.go) with the right method and body.
import { beforeEach, describe, expect, it, vi } from "vitest";

const calls = vi.hoisted(() => ({
  get: [] as [string, string][],
  post: [] as [string, string, unknown][],
  del: [] as [string, string][],
  ifChanged: [] as [string, string, string | null][],
}));

vi.mock("./api", () => ({
  apiGet: async (path: string, token: string) => {
    calls.get.push([path, token]);
    return [];
  },
  apiPost: async (path: string, token: string, body: unknown) => {
    calls.post.push([path, token, body]);
    return {};
  },
  apiDelete: async (path: string, token: string) => {
    calls.del.push([path, token]);
  },
  apiGetIfChanged: async (path: string, token: string, etag: string | null) => {
    calls.ifChanged.push([path, token, etag]);
    return { data: null, etag };
  },
}));

import {
  approveConfirmationOnce,
  approveConfirmationStanding,
  approveGrantAdmin,
  approveGrantOwner,
  denyConfirmation,
  denyGrantRequest,
  listAgentConfirmations,
  listConfirmations,
  listGrantRequests,
  listStandingGrants,
  revokeStandingGrant,
  createGrantRequest,
  createStandingGrant,
} from "./grantsApi";

beforeEach(() => {
  calls.ifChanged = [];
  calls.get = [];
  calls.post = [];
  calls.del = [];
});

describe("grant-request client (slice B endpoints)", () => {
  it("lists owner-scoped requests", async () => {
    await listGrantRequests("tok", { mine: "owner" });
    expect(calls.get).toEqual([["/grant-requests?mine=owner", "tok"]]);
  });
  it("lists admin queue with a state filter", async () => {
    await listGrantRequests("tok", { mine: "admin", state: "pending_admin" });
    expect(calls.get[0][0]).toBe("/grant-requests?mine=admin&state=pending_admin");
  });
  it("lists without filters when none given", async () => {
    await listGrantRequests("tok");
    expect(calls.get[0][0]).toBe("/grant-requests");
  });
  it("approve-owner POSTs to /approve-owner with an empty body", async () => {
    await approveGrantOwner("tok", "gr1");
    expect(calls.post).toEqual([["/grant-requests/gr1/approve-owner", "tok", {}]]);
  });
  it("approve-admin POSTs to /approve-admin", async () => {
    await approveGrantAdmin("tok", "gr2");
    expect(calls.post).toEqual([["/grant-requests/gr2/approve-admin", "tok", {}]]);
  });
  it("deny POSTs the reason", async () => {
    await denyGrantRequest("tok", "gr3", "not today");
    expect(calls.post).toEqual([["/grant-requests/gr3/deny", "tok", { reason: "not today" }]]);
  });
});

describe("confirmation client (slice C1 endpoints)", () => {
  it("lists my pending confirmations", async () => {
    await listConfirmations("tok", { mine: true, state: "pending" });
    expect(calls.get).toEqual([["/confirmations?mine=true&state=pending", "tok"]]);
  });
  // TG-8 coverage top-up: the falsy side of the filter flags — no query
  // string must be appended when nothing is set (or when mine is false).
  it("lists all confirmations with no query string when no filters are given", async () => {
    await listConfirmations("tok");
    expect(calls.get).toEqual([["/confirmations", "tok"]]);
  });
  it("ignores a falsey mine flag and empty state", async () => {
    await listConfirmations("tok", { mine: false, state: "" });
    expect(calls.get[0][0]).toBe("/confirmations");
  });
  it("approve-once hits /approve-once", async () => {
    await approveConfirmationOnce("tok", "c1");
    expect(calls.post).toEqual([["/confirmations/c1/approve-once", "tok", {}]]);
  });
  it("approve-standing sends the expiry when provided", async () => {
    await approveConfirmationStanding("tok", "c2", "2027-01-05T23:59:59Z");
    expect(calls.post).toEqual([
      ["/confirmations/c2/approve-standing", "tok", { expiry: "2027-01-05T23:59:59Z" }],
    ]);
  });
  it("approve-standing sends an empty body when the expiry is omitted (backend default applies)", async () => {
    await approveConfirmationStanding("tok", "c3");
    expect(calls.post).toEqual([["/confirmations/c3/approve-standing", "tok", {}]]);
  });
  it("approve-standing sends an exec scope (ADR-0028 D3)", async () => {
    await approveConfirmationStanding("tok", "c5", "2027-01-05T23:59:59Z", "family");
    expect(calls.post).toEqual([
      ["/confirmations/c5/approve-standing", "tok", { expiry: "2027-01-05T23:59:59Z", scope: "family" }],
    ]);
  });
  it("lists one inbox message's confirmation in any state (ADR-0028 D5)", async () => {
    await listConfirmations("tok", { mine: true, inboxMessageId: "m1" });
    expect(calls.get[0][0]).toBe("/confirmations?mine=true&inbox_message_id=m1");
  });
  it("polls an agent's confirmations with the last ETag (ADR-0028 D5)", async () => {
    await listAgentConfirmations("tok", "a/1", '"v1"');
    expect(calls.ifChanged).toEqual([["/agents/a%2F1/confirmations", "tok", '"v1"']]);
  });
  it("deny sends the reason", async () => {
    await denyConfirmation("tok", "c4", "too risky");
    expect(calls.post).toEqual([["/confirmations/c4/deny", "tok", { reason: "too risky" }]]);
  });
});

describe("standing-grant client", () => {
  it("lists grants", async () => {
    await listStandingGrants("tok");
    expect(calls.get).toEqual([["/standing-grants", "tok"]]);
  });
  it("revokes via DELETE", async () => {
    await revokeStandingGrant("tok", "sg9");
    expect(calls.del).toEqual([["/standing-grants/sg9", "tok"]]);
  });
});

// S-331: creation flows — exact endpoint + body shapes verified
// against grant_requests.go / standing_grants.go.
describe("grant creation client (S-331)", () => {
  it("createGrantRequest posts the full body", async () => {
    await createGrantRequest("tok", {
      resource_id: "res1",
      agent_id: "ag1",
      requested_scope: { tools_allow: ["search"] },
      expiry: "2027-01-01T00:00:00Z",
    });
    expect(calls.post).toEqual([["/grant-requests", "tok", {
      resource_id: "res1",
      agent_id: "ag1",
      requested_scope: { tools_allow: ["search"] },
      expiry: "2027-01-01T00:00:00Z",
    }]]);
  });
  it("createGrantRequest omits optional fields when unset", async () => {
    await createGrantRequest("tok", { resource_id: "res1", agent_id: "ag1" });
    expect(calls.post).toEqual([["/grant-requests", "tok", { resource_id: "res1", agent_id: "ag1" }]]);
  });
  it("createStandingGrant posts resource/agent/tool with expiry", async () => {
    await createStandingGrant("tok", {
      resource_id: "res1",
      agent_id: "ag1",
      tool: "deploy",
      expires_at: "2027-03-01T00:00:00Z",
    });
    expect(calls.post).toEqual([["/standing-grants", "tok", {
      resource_id: "res1",
      agent_id: "ag1",
      tool: "deploy",
      expires_at: "2027-03-01T00:00:00Z",
    }]]);
  });
  it("createStandingGrant omits expires_at when unset (backend +90d default)", async () => {
    await createStandingGrant("tok", { resource_id: "res1", agent_id: "ag1", tool: "deploy" });
    expect(calls.post).toEqual([["/standing-grants", "tok", { resource_id: "res1", agent_id: "ag1", tool: "deploy" }]]);
  });
});
