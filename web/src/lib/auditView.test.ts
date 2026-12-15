// S-402: Audit page presentation helpers.
import { describe, expect, it } from "vitest";
import {
  DEFAULT_AUDIT_FILTERS,
  activityRows,
  auditStamp,
  buildAuditQueryPath,
  decisionChip,
  describeAuditText,
  describeAudit,
  keyedSegments,
  matchesAuditText,
  onParty,
  parseAuditPage,
  rangeSince,
  resourceTypeLabel,
  whoParty,
  type AuditView,
} from "./auditView";

function view(overrides: Partial<AuditView> = {}): AuditView {
  return {
    id: "e1",
    actor_type: "agent",
    actor_id: "ag1",
    action: "task.move",
    resource_type: "task",
    resource_id: "t1",
    timestamp: "2026-12-13T01:12:07Z",
    decision: "",
    ...overrides,
  };
}

const ANCHOR = Date.parse("2026-12-13T12:00:00Z");

describe("parseAuditPage", () => {
  it("reads the paged envelope", () => {
    const page = parseAuditPage({ entries: [view()], next_cursor: "abc" });
    expect(page).toMatchObject({ nextCursor: "abc", legacy: false });
    expect(page.entries).toHaveLength(1);
  });

  it("treats a plain array as an older control plane", () => {
    expect(parseAuditPage([view()])).toMatchObject({ nextCursor: "", legacy: true });
  });

  it("tolerates nothing", () => {
    expect(parseAuditPage(null)).toEqual({ entries: [], nextCursor: "", legacy: false });
  });
});

describe("buildAuditQueryPath", () => {
  it("sends every filter to the platform route for admins", () => {
    const path = buildAuditQueryPath(
      { q: "  ticketboard ", squadId: "s1", agentId: "a1", resourceId: "r1", decision: "deny", range: "24h" },
      true,
      ANCHOR,
      "cur",
    );
    const params = new URLSearchParams(path.split("?")[1]);
    expect(path.startsWith("/audit?")).toBe(true);
    expect(Object.fromEntries(params)).toEqual({
      paged: "1",
      limit: "100",
      agent_id: "a1",
      resource_id: "r1",
      decision: "deny",
      since: "2026-12-12T12:00:00Z",
      q: "ticketboard",
      cursor: "cur",
      squad_id: "s1",
    });
  });

  it("uses the squad route for members and needs a squad", () => {
    expect(buildAuditQueryPath(DEFAULT_AUDIT_FILTERS, false, ANCHOR)).toBe("");
    const path = buildAuditQueryPath({ ...DEFAULT_AUDIT_FILTERS, squadId: "s 1", range: "all" }, false, ANCHOR);
    expect(path).toBe("/squads/s%201/audit?paged=1&limit=100");
  });

  it("anchors presets so the path is stable", () => {
    expect(rangeSince("1h", ANCHOR)).toBe("2026-12-13T11:00:00Z");
    expect(rangeSince("all", ANCHOR)).toBe("");
  });
});

describe("whoParty", () => {
  it("shows an agent with its squad", () => {
    expect(whoParty(view({ actor_display: "release-manager", squad_name: "Platform team" }))).toEqual({
      name: "release-manager",
      sub: "agent · Platform team",
    });
  });

  it("degrades a deleted agent to a label with copy ID", () => {
    expect(whoParty(view({ actor_deleted: true }))).toEqual({ name: "A deleted agent", sub: "agent", copyId: "ag1" });
  });

  it("shows a user's role", () => {
    const who = whoParty(view({ actor_type: "user", actor_id: "u1", actor_display: "Ross", actor_role: "platform_admin" }));
    expect(who).toEqual({ name: "Ross", sub: "platform admin" });
  });

  it("shows the agent a system row was recorded for", () => {
    const who = whoParty(view({ actor_type: "system", agent_id: "a2", agent_name: "Alpha", squad_name: "Eng" }));
    expect(who).toEqual({ name: "Alpha", sub: "agent · Eng" });
    expect(whoParty(view({ actor_type: "system" }))).toEqual({ name: "skquad", sub: "system" });
  });
});

describe("onParty", () => {
  it("names the resource and its kind", () => {
    expect(onParty(view({ resource_type: "rest", resource_name: "ticketboard" }))).toEqual({ name: "ticketboard", sub: "REST resource" });
  });

  it("shows the model for metering rows", () => {
    const row = view({ action: "llm.metering.ingest", resource_type: "agent", metadata: { model: "gpt-6" } });
    expect(onParty(row)).toEqual({ name: "gpt-6", sub: "AI model" });
  });

  it("marks deleted resources and hides ids from legacy rows", () => {
    expect(onParty(view({ resource_deleted: true }))).toEqual({ name: "A deleted task", sub: "Task", copyId: "t1" });
    expect(onParty(view({ decision: undefined }))).toEqual({ name: "Task", sub: "", copyId: "t1" });
  });

  it("labels unknown types readably", () => {
    expect(resourceTypeLabel("widget_thing")).toBe("Widget thing");
  });
});

describe("describeAudit", () => {
  it("names the task", () => {
    const segs = describeAudit(view({ resource_name: "Ship it" }));
    expect(segs).toEqual([{ text: "Moved " }, { text: "task " }, { text: "Ship it", kind: "name" }]);
  });

  it("says when the target is gone or unknown", () => {
    expect(describeAuditText(view({ resource_deleted: true }))).toBe("Moved a deleted task");
    expect(describeAuditText(view())).toBe("Moved a task");
    expect(describeAuditText(view({ action: "agent.create", resource_type: "agent" }))).toBe("Created an agent");
  });

  it("describes confirmations with the agent and the tool", () => {
    const once = view({ action: "confirmation.approve_once", agent_name: "release-manager", metadata: { tool: "git push" } });
    expect(describeAuditText(once)).toBe("Approved a one-time confirmation for release-manager to call git push");
    expect(describeAudit(once).at(-1)).toEqual({ text: "git push", kind: "code" });
    const standing = view({
      action: "standing_grant.create",
      agent_name: "ci",
      metadata: { tool: "GET /logs", expires_at: "2026-12-20T00:00:00Z" },
    });
    expect(describeAuditText(standing)).toBe("Granted ci a standing grant for GET /logs until 20 Dec");
    expect(describeAuditText(view({ action: "confirmation.standing_match", metadata: { tool: "POST /cards" } }))).toBe("Called POST /cards");
  });

  it("describes metering, credentials, roles and drift", () => {
    const metering = view({
      action: "llm.metering.ingest",
      metadata: { model: "test-model", input_tokens: 16350, output_tokens: 313 },
    });
    expect(describeAuditText(metering)).toBe("Used test-model · 16.4K in / 313 out tokens");
    expect(describeAuditText(view({ action: "llm.metering.ingest", metadata: { model: "m", error: "boom" } }))).toBe("Model call to m failed");
    const cred = view({ action: "credentials.access", resource_type: "git", resource_name: "Repo", metadata: { outcome: "served" } });
    expect(describeAuditText(cred)).toBe("Used the stored credential for Repo");
    const role = view({
      action: "user.role_changed",
      resource_type: "user",
      resource_name: "Ross Brigoli",
      metadata: { old_role: "user", new_role: "platform_admin" },
    });
    expect(describeAuditText(role)).toBe("Changed Ross Brigoli's role from Member to Platform admin");
    const drift = view({ action: "registry.mcp.drift_detected", resource_type: "mcp", metadata: { added: ["a", "b"], resource_name: "browser" } });
    expect(describeAuditText(drift)).toBe("Found tool changes (2 new) on browser");
  });

  it("describes a tool-call record gap (S-417)", () => {
    const gap = view({
      action: "task.tool_events_gap",
      resource_type: "task",
      resource_name: "Fix the login bug",
      metadata: { reasons: ["missing_seq"], missing_ranges: [{ from: 2, to: 4 }, { from: 7, to: 7 }, { from: 9 }, null] },
    });
    expect(describeAuditText(gap)).toBe("Found unrecorded tool calls on task Fix the login bug (4 missing)");
    const closeOnly = view({ action: "task.tool_events_gap", resource_type: "task", metadata: { reasons: ["missing_close"] } });
    expect(describeAuditText(closeOnly)).toBe("Found unrecorded tool calls on a task");
  });

  it("falls back to fixed sentences and a readable action", () => {
    expect(describeAuditText(view({ action: "message.ack" }))).toBe("Acknowledged a message");
    expect(describeAuditText(view({ action: "something.new_thing" }))).toBe("Something new thing");
  });
});

describe("decisionChip", () => {
  it("shows no chip for a plain change", () => {
    expect(decisionChip(view())).toBeNull();
  });

  it("labels allows by how they were allowed", () => {
    expect(decisionChip(view({ decision: "allow", metadata: { gate: "auto" } }))).toEqual({ kind: "allow", label: "Allowed · standing grant" });
    expect(decisionChip(view({ decision: "allow", metadata: { gate: "once" } }))).toEqual({ kind: "allow", label: "Allowed · one-shot" });
  });

  it("labels denials with the reason", () => {
    const owner = view({ decision: "deny", action: "confirmation.deny", metadata: { reason: "denied_by_owner: no" } });
    expect(decisionChip(owner)).toEqual({ kind: "deny", label: "Denied · by owner" });
    const busy = view({ decision: "deny", action: "confirmation.denied", metadata: { reason: "browser_busy" } });
    expect(decisionChip(busy)).toEqual({ kind: "deny", label: "Denied · browser busy" });
  });

  it("shows pending as awaiting owner", () => {
    expect(decisionChip(view({ decision: "pending" }))).toEqual({ kind: "pending", label: "Awaiting owner" });
  });

  it("derives a decision on legacy rows", () => {
    expect(decisionChip(view({ decision: undefined }))).toBeNull();
    const served = view({ decision: undefined, action: "credentials.access", metadata: { outcome: "served" } });
    expect(decisionChip(served)).toEqual({ kind: "allow", label: "Allowed · credential served" });
    expect(decisionChip(view({ decision: undefined, action: "access.denied" }))).toEqual({ kind: "deny", label: "Denied" });
  });
});

describe("auditStamp and legacy text search", () => {
  it("splits date and zoned time", () => {
    expect(auditStamp("2026-12-13T01:12:07Z", "Australia/Adelaide")).toEqual({ date: "13 Dec 2026", time: "11:42:07 ACDT" });
    expect(auditStamp(undefined)).toEqual({ date: "—", time: "" });
  });

  it("matches names, actions and metadata", () => {
    const row = view({ agent_name: "Alpha", metadata: { tool: "git push" } });
    expect(matchesAuditText(row, "alph")).toBe(true);
    expect(matchesAuditText(row, "GIT PUSH")).toBe(true);
    expect(matchesAuditText(row, "nothing")).toBe(false);
    expect(matchesAuditText(row, " ")).toBe(true);
  });
});

describe("keyedSegments", () => {
  it("keys segments by content, numbering repeats", () => {
    const keyed = keyedSegments([
      { text: "Called " },
      { text: "merge", kind: "code" },
      { text: " and " },
      { text: "merge", kind: "code" },
    ]);
    expect(keyed.map((k) => k.key)).toEqual(["text:Called ", "code:merge", "text: and ", "code:merge#2"]);
    expect(keyed[1].segment).toEqual({ text: "merge", kind: "code" });
  });
});

describe("activityRows (S-474)", () => {
  it("drops bookkeeping actions and caps the rest", () => {
    const rows = [
      { action: "llm.metering.ingest" },
      { action: "task.create" },
      { action: "message.ack" },
      { action: "agent.update" },
      { action: "memory.delete" },
    ];
    expect(activityRows(rows, 10).map((r) => r.action)).toEqual(["task.create", "agent.update", "memory.delete"]);
    expect(activityRows(rows, 2).map((r) => r.action)).toEqual(["task.create", "agent.update"]);
  });
});
