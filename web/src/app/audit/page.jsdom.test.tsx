// Audit & metering page (TG-9 slice C; UI v3 S-402). Locks: admin vs
// owner scoping, server-side filter paths, chips and Clear filters, the
// five columns with names instead of ids, Load older events, the detail
// drawer, the fallback for an older control plane, and the metering tab.
import { render, screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  role: "platform_admin" as string,
  squads: [] as unknown[],
  dashboard: null as unknown,
  audit: null as unknown,
  auditError: "" as string,
  meteringRows: [] as unknown[],
  paths: [] as string[],
  apiGet: vi.fn(),
}));

vi.mock("../../components/AuthGate", () => ({
  AuthGate: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/AppShell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({
    token: "tok",
    mode: "token",
    user: { id: "me", email: "me@x", name: "Me", role: env.role },
    authed: true,
  }),
}));

vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  apiGet: env.apiGet,
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    const ok = (data: unknown) => ({ data, loading: false, error: "", refresh: vi.fn() });
    if (path.startsWith("/squads?all=true") || path === "/squads") return ok(env.squads);
    if (path === "/dashboard") return ok(env.dashboard);
    if (path === "") return ok(null);
    if (path.startsWith("/metering/resources")) return ok({ rows: env.meteringRows });
    return { data: env.auditError ? null : env.audit, loading: false, error: env.auditError, refresh: vi.fn() };
  },
}));

import AuditPage from "./page";

const MATCH = {
  id: "1",
  actor_type: "agent",
  actor_id: "ag1",
  actor_display: "release-manager",
  agent_id: "ag1",
  agent_name: "release-manager",
  squad_name: "Platform team",
  action: "confirmation.standing_match",
  resource_type: "tool_resource",
  resource_id: "res-1",
  resource_name: "ticketboard",
  timestamp: "2026-12-13T01:12:07Z",
  metadata: { gate: "auto", tool: "POST /cards" },
  decision: "allow",
};

const GONE = {
  id: "2",
  actor_type: "agent",
  actor_id: "dead-agent-id",
  actor_deleted: true,
  action: "confirmation.deny",
  resource_type: "rest",
  resource_id: "res-2",
  resource_name: "GitHub API",
  timestamp: "2026-12-13T00:30:00Z",
  metadata: { reason: "denied_replayed", risk_tier: "high", tool: "merge" },
  decision: "deny",
};

const CHANGE = {
  id: "3",
  actor_type: "user",
  actor_id: "u1",
  actor_display: "Ross",
  actor_role: "platform_admin",
  action: "agent.update",
  resource_type: "agent",
  resource_id: "ag1",
  resource_name: "release-manager",
  timestamp: "2026-12-12T23:00:00Z",
  decision: "",
};

function rowFor(text: string): HTMLElement {
  return screen.getByText(text, { exact: false }).closest("tr") as HTMLElement;
}

beforeEach(() => {
  env.role = "platform_admin";
  env.squads = [{ id: "s1", name: "Alpha Squad" }];
  env.dashboard = {
    squads: [{ id: "s1", name: "Alpha Squad", agents: [{ id: "ag1", name: "release-manager" }] }],
    resources: [{ id: "res-1", name: "ticketboard", type: "rest", status: "active" }],
  };
  env.audit = { entries: [MATCH, GONE, CHANGE], next_cursor: "" };
  env.auditError = "";
  env.meteringRows = [];
  env.paths = [];
  env.apiGet.mockReset();
});

const auditPaths = () => env.paths.filter((p) => p.startsWith("/audit?") || /^\/squads\/[^/]+\/audit/.test(p));
const lastParams = () => new URLSearchParams((auditPaths().at(-1) ?? "").split("?")[1]);

describe("audit log (admin)", () => {
  it("queries the platform route for the last 24 hours, paged", () => {
    render(<AuditPage />);
    const params = lastParams();
    expect(auditPaths().at(-1)?.startsWith("/audit?")).toBe(true);
    expect(params.get("paged")).toBe("1");
    expect(params.get("limit")).toBe("100");
    expect(Date.now() - Date.parse(params.get("since") ?? "")).toBeGreaterThan(86_000_000);
  });

  it("renders the five columns with names, sentences and decisions", () => {
    render(<AuditPage />);
    const heads = screen.getAllByRole("columnheader").map((h) => h.textContent);
    expect(heads).toEqual(["Timestamp", "Who", "What happened", "On", "Decision"]);
    const match = rowFor("Called");
    expect(match).toHaveTextContent("release-manager");
    expect(match).toHaveTextContent("agent · Platform team");
    expect(match).toHaveTextContent("Called POST /cards");
    expect(match).toHaveTextContent("ticketboardResource");
    expect(within(match).getByText("Allowed · standing grant").className).toContain("chip-allow");
    expect(match).toHaveTextContent("2026");
    const change = rowFor("Changed the settings of");
    expect(change).toHaveTextContent("Rossplatform admin");
    expect(within(change).getByText("—")).toBeInTheDocument();
    expect(screen.queryByText("ag1")).toBeNull();
    expect(screen.getByText("3 events")).toBeInTheDocument();
  });

  it("shows a deleted actor as a label with copy ID", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    render(<AuditPage />);
    const gone = rowFor("A deleted agent");
    expect(within(gone).getByText("Denied · already used")).toBeInTheDocument();
    expect(gone).not.toHaveTextContent("dead-agent-id");
    await userEvent.click(within(gone).getByRole("button", { name: "Copy actor ID" }));
    expect(writeText).toHaveBeenCalledWith("dead-agent-id");
    expect(screen.queryByLabelText("Event detail")).toBeNull();
  });

  it("sends filters to the server and shows removable chips", async () => {
    const user = userEvent.setup();
    render(<AuditPage />);
    await user.selectOptions(screen.getByLabelText("Squad filter"), "s1");
    expect(lastParams().get("squad_id")).toBe("s1");
    await user.selectOptions(screen.getByLabelText("Agent filter"), "ag1");
    expect(lastParams().get("agent_id")).toBe("ag1");
    await user.selectOptions(screen.getByLabelText("Resource filter"), "res-1");
    expect(lastParams().get("resource_id")).toBe("res-1");
    const denied = screen.getByRole("radio", { name: "Denied" });
    await user.click(denied);
    expect(denied).toHaveAttribute("aria-checked", "true");
    expect(lastParams().get("decision")).toBe("deny");
    await user.type(screen.getByRole("searchbox", { name: "Search events" }), "merge");
    expect(lastParams().get("q")).toBe("merge");
    await user.selectOptions(screen.getByLabelText("Time range filter"), "all");
    expect(lastParams().has("since")).toBe(false);

    for (const chip of ["Squad: Alpha Squad", "Agent: release-manager", "Resource: ticketboard", "Decision: Denied", "Search: merge", "All time"]) {
      expect(screen.getByRole("button", { name: `Remove ${chip} filter` })).toBeInTheDocument();
    }
    await user.click(screen.getByRole("button", { name: "Remove Agent: release-manager filter" }));
    expect(lastParams().has("agent_id")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    const params = lastParams();
    expect(["squad_id", "resource_id", "decision", "q"].some((k) => params.has(k))).toBe(false);
    expect(params.has("since")).toBe(true);
    expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  });

  it("loads older events with the cursor and appends them", async () => {
    const user = userEvent.setup();
    env.audit = { entries: [MATCH], next_cursor: "cur-1" };
    env.apiGet.mockResolvedValue({ entries: [CHANGE], next_cursor: "" });
    render(<AuditPage />);
    expect(screen.getByText("1+ events")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Load older events" }));
    await screen.findByText("Changed the settings of", { exact: false });
    const [path, token] = env.apiGet.mock.calls[0];
    expect(new URLSearchParams(path.split("?")[1]).get("cursor")).toBe("cur-1");
    expect(token).toBe("tok");
    expect(screen.getByText("Showing 2")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load older events" })).toBeNull();
  });

  it("surfaces a failed Load older", async () => {
    const user = userEvent.setup();
    env.audit = { entries: [MATCH], next_cursor: "cur-1" };
    env.apiGet.mockRejectedValue(new Error("older boom"));
    render(<AuditPage />);
    await user.click(screen.getByRole("button", { name: "Load older events" }));
    expect(await screen.findByText("older boom")).toBeInTheDocument();
  });

  it("opens the detail drawer and closes it with Escape", async () => {
    const user = userEvent.setup();
    render(<AuditPage />);
    await user.click(rowFor("Called"));
    const drawer = screen.getByLabelText("Event detail");
    expect(within(drawer).getByText("confirmation.standing_match")).toBeInTheDocument();
    expect(within(drawer).getByText("Platform team")).toBeInTheDocument();
    expect(within(drawer).getByText("Raw metadata")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByLabelText("Event detail")).toBeNull();
    await user.click(rowFor("A deleted agent"));
    const second = screen.getByLabelText("Event detail");
    expect(within(second).getByText("denied_replayed")).toBeInTheDocument();
    expect(within(second).getByText("high")).toBeInTheDocument();
    await user.click(within(second).getByRole("button", { name: "Close event detail" }));
    expect(screen.queryByLabelText("Event detail")).toBeNull();
  });

  it("shows the empty state when nothing matches", () => {
    env.audit = { entries: [], next_cursor: "" };
    render(<AuditPage />);
    expect(screen.getByText("No matching events")).toBeInTheDocument();
    expect(screen.getByText("Nothing was audited in this time range.")).toBeInTheDocument();
  });

  it("surfaces the API error", () => {
    env.auditError = "boom: forbidden";
    render(<AuditPage />);
    expect(screen.getByText("boom: forbidden")).toBeInTheDocument();
  });
});

describe("older control plane (plain array reply)", () => {
  it("filters the fetched window in the browser and offers no Load older", async () => {
    const user = userEvent.setup();
    const now = new Date().toISOString();
    env.audit = [
      { ...MATCH, decision: undefined, timestamp: now },
      { ...GONE, decision: undefined, actor_deleted: undefined, timestamp: now },
    ];
    render(<AuditPage />);
    expect(screen.getByText(/filtered in the browser/)).toBeInTheDocument();
    expect(screen.getByText("Unknown agent")).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "Denied" }));
    await waitFor(() => expect(screen.queryByText("Called", { exact: false })).toBeNull());
    expect(screen.getByText("Unknown agent")).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "All" }));
    await user.type(screen.getByRole("searchbox", { name: "Search events" }), "ticketboard");
    expect(screen.queryByText("Unknown agent")).toBeNull();
    expect(screen.queryByRole("button", { name: "Load older events" })).toBeNull();
  });
});

describe("owner (non-admin) scoping", () => {
  it("prompts for a squad and never calls the platform route", () => {
    env.role = "member";
    render(<AuditPage />);
    expect(screen.getByText("Pick a squad")).toBeInTheDocument();
    expect(env.paths.some((p) => p.startsWith("/audit?"))).toBe(false);
  });

  it("uses the squad route once a squad is selected, and keeps it on Clear", async () => {
    const user = userEvent.setup();
    env.role = "member";
    render(<AuditPage />);
    await user.selectOptions(screen.getByLabelText("Squad filter"), "s1");
    expect(auditPaths().at(-1)?.startsWith("/squads/s1/audit?paged=1")).toBe(true);
    expect(screen.queryByText("Squad: Alpha Squad")).toBeNull();
    await user.click(screen.getByRole("radio", { name: "Pending" }));
    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(auditPaths().at(-1)?.startsWith("/squads/s1/audit?")).toBe(true);
    expect(rowFor("Called")).toBeTruthy();
  });
});

describe("resource metering tab (S-269)", () => {
  it("renders per-resource calls and cost with readable types", async () => {
    const user = userEvent.setup();
    env.meteringRows = [
      { resource_id: "res-aaaa-1111", resource_type: "rest", name: "paid-api", metered: true, calls: 4, cost: 0.2, currency: "USD", last_seen: "2026-10-16T00:00:00Z" },
      { resource_id: "res-bbbb-2222", resource_type: "skill", name: "", metered: false, calls: 9, cost: 0, currency: "USD" },
    ];
    render(<AuditPage />);
    await user.click(screen.getByRole("button", { name: "Resource metering" }));
    expect(env.paths.some((p) => p.startsWith("/metering/resources"))).toBe(true);
    const table = screen.getByRole("table");
    const paid = [...within(table).getByText("paid-api").closest("tr")!.children].map((td) => td.textContent);
    expect(paid.slice(1, 5)).toEqual(["REST resource", "yes", "4", "USD 0.2000"]);
    const gone = within(table).getByText("Deleted resource").closest("tr")!;
    expect(gone).not.toHaveTextContent("res-bbbb");
    expect(gone.children[5].textContent).toBe("—");
    // The metering tab keeps only the time range control.
    expect(screen.queryByRole("searchbox", { name: "Search events" })).toBeNull();
    expect(screen.getByLabelText("Time range filter")).toBeInTheDocument();
  });

  it("empty metering shows the empty state", async () => {
    render(<AuditPage />);
    await userEvent.click(screen.getByRole("button", { name: "Resource metering" }));
    expect(screen.getByText("No resource usage")).toBeInTheDocument();
  });

  it("non-admins get the admin-only view and never call the endpoint", async () => {
    env.role = "member";
    render(<AuditPage />);
    await userEvent.click(screen.getByRole("button", { name: "Resource metering" }));
    expect(screen.getByText("Platform-admin view")).toBeInTheDocument();
    expect(env.paths.some((p) => p.startsWith("/metering/resources"))).toBe(false);
  });
});
