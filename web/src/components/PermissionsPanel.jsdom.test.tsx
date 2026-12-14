// S-426: Settings > Permissions (access requests + standing grants on one
// page). Locks: both request queues merge into one list with names, not
// ids; Waiting / Decided / All views; the caller's decision buttons
// (Approve for pending_owner, Co-sign for pending_admin and admins only);
// deny with a reason (blank → "denied"); the detail fold; standing grants
// by Active / Ended with confirm-gated revoke and its errors; the figures
// up top; and the two create dialogs.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  byPath: {} as Record<string, unknown>,
  errors: {} as Record<string, string>,
  paths: [] as string[],
  approveOwner: vi.fn(),
  approveAdmin: vi.fn(),
  deny: vi.fn(),
  revoke: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "member" } }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    return { data: path ? (env.byPath[path] ?? null) : null, loading: false, error: env.errors[path] ?? "", refresh: vi.fn() };
  },
}));

vi.mock("../lib/grantsApi", () => ({
  approveGrantOwner: (...a: unknown[]) => env.approveOwner(...a),
  approveGrantAdmin: (...a: unknown[]) => env.approveAdmin(...a),
  denyGrantRequest: (...a: unknown[]) => env.deny(...a),
  revokeStandingGrant: (...a: unknown[]) => env.revoke(...a),
}));

vi.mock("./GrantForms", () => ({
  GrantRequestModal: ({ onCreated }: { onCreated: (n: string) => void }) => (
    <div role="dialog" aria-label="Request access">
      <button type="button" onClick={() => onCreated("Request sent.")}>
        fake-send
      </button>
    </div>
  ),
  StandingGrantModal: () => <div role="dialog" aria-label="New standing grant" />,
}));

import { PermissionsPanel } from "./PermissionsPanel";

const OWNER = "/grant-requests?mine=owner";
const ADMIN = "/grant-requests?mine=admin";
const GRANTS = "/standing-grants";

const dashboard = {
  squads: [{ id: "sq1", name: "Alpha", agents: [{ id: "ag1", name: "Sherlock" }, { id: "ag2", name: "Bob" }] }],
  resources: [
    { id: "res1", name: "Deploy API", type: "rest", status: "active" },
    { id: "res2", name: "Search MCP", type: "mcp", status: "active" },
  ],
};

function req(id: string, over: Record<string, unknown> = {}) {
  return {
    id,
    resource_id: "res1",
    agent_id: "ag1",
    requester_user_id: "u1",
    tier: "high",
    state: "pending_owner",
    requested_scope: { hosts: ["api.example.com"] },
    findings: [],
    created_at: "2026-12-10T00:00:00Z",
    ...over,
  };
}

const inDays = (d: number) => new Date(Date.now() + d * 86400000).toISOString();

function grant(id: string, over: Record<string, unknown> = {}) {
  return {
    id,
    resource_id: "res2",
    agent_id: "ag2",
    tool: "search_issues",
    expires_at: inDays(60),
    created_by: "u1",
    created_at: "2026-12-01T00:00:00Z",
    ...over,
  };
}

beforeEach(() => {
  env.byPath = { "/dashboard": dashboard };
  env.errors = {};
  env.paths = [];
  env.approveOwner = vi.fn().mockResolvedValue({});
  env.approveAdmin = vi.fn().mockResolvedValue({});
  env.deny = vi.fn().mockResolvedValue({});
  env.revoke = vi.fn().mockResolvedValue(undefined);
});

const requests = () => within(screen.getByRole("region", { name: "Access requests" }));
const grants = () => within(screen.getByRole("region", { name: "Standing grants" }));

describe("access requests", () => {
  it("shows names, not ids, and only the member's own queue", () => {
    env.byPath[OWNER] = [req("r1")];
    render(<PermissionsPanel isAdmin={false} />);
    expect(env.paths).not.toContain(ADMIN);
    const row = requests().getByRole("listitem");
    expect(row).toHaveTextContent("Sherlock→Deploy API");
    expect(row).toHaveTextContent("Requested by you");
    expect(row).toHaveTextContent("high risk");
    expect(row).toHaveTextContent("Waiting for owner");
    expect(row).not.toHaveTextContent("ag1");
    expect(row).not.toHaveTextContent("res1");
  });

  it("merges the admin queue, newest first, each request once", () => {
    env.byPath[OWNER] = [req("r1", { created_at: "2026-12-01T00:00:00Z" })];
    env.byPath[ADMIN] = [
      req("r1", { created_at: "2026-12-01T00:00:00Z" }),
      req("r2", { state: "pending_admin", resource_id: "res2", created_at: "2026-12-12T00:00:00Z" }),
    ];
    render(<PermissionsPanel isAdmin />);
    const rows = requests().getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("Search MCP");
    expect(within(rows[0]).getByRole("button", { name: "Co-sign" })).toBeInTheDocument();
    expect(within(rows[1]).getByRole("button", { name: "Approve" })).toBeInTheDocument();
  });

  it("members cannot co-sign; admins co-sign through approve-admin", async () => {
    env.byPath[OWNER] = [req("r2", { state: "pending_admin" })];
    const { unmount } = render(<PermissionsPanel isAdmin={false} />);
    expect(requests().queryByRole("button", { name: "Co-sign" })).toBeNull();
    unmount();
    env.byPath[ADMIN] = [req("r2", { state: "pending_admin" })];
    render(<PermissionsPanel isAdmin />);
    await userEvent.click(requests().getByRole("button", { name: "Co-sign" }));
    expect(env.approveAdmin).toHaveBeenCalledWith("tok", "r2");
  });

  it("approves as owner", async () => {
    env.byPath[OWNER] = [req("r1")];
    render(<PermissionsPanel isAdmin={false} />);
    await userEvent.click(requests().getByRole("button", { name: "Approve" }));
    expect(env.approveOwner).toHaveBeenCalledWith("tok", "r1");
  });

  it("denies with a reason, or 'denied' when left blank", async () => {
    env.byPath[OWNER] = [req("r1"), req("r3", { resource_id: "res2" })];
    render(<PermissionsPanel isAdmin={false} />);
    const [first, second] = requests().getAllByRole("listitem");
    await userEvent.click(within(first).getByRole("button", { name: "Deny" }));
    await userEvent.type(within(first).getByLabelText("Denial reason"), "too broad");
    await userEvent.click(within(first).getByRole("button", { name: "Deny request" }));
    expect(env.deny).toHaveBeenCalledWith("tok", "r1", "too broad");
    await userEvent.click(within(second).getByRole("button", { name: "Deny" }));
    await userEvent.click(within(second).getByRole("button", { name: "Deny request" }));
    expect(env.deny).toHaveBeenLastCalledWith("tok", "r3", "denied");
  });

  it("a failed decision shows its error", async () => {
    env.approveOwner = vi.fn().mockRejectedValue(new Error("forbidden"));
    env.byPath[OWNER] = [req("r1")];
    render(<PermissionsPanel isAdmin={false} />);
    await userEvent.click(requests().getByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("forbidden");
  });

  it("expands to the checks and the scope; decided requests sit under Decided", async () => {
    env.byPath[OWNER] = [
      req("r1", { findings: [{ code: "wide", severity: "block", detail: "Opens every host" }] }),
      req("r4", { state: "denied", denied_reason: "not needed", requested_scope: null, agent_id: undefined }),
    ];
    render(<PermissionsPanel isAdmin={false} />);
    const row = requests().getByRole("listitem");
    expect(row).toHaveClass("is-blocked");
    expect(row).toHaveTextContent("1 blocking issue");
    await userEvent.click(within(row).getByRole("button", { expanded: false }));
    expect(row).toHaveTextContent("Opens every host");
    expect(row).toHaveTextContent("api.example.com");

    await userEvent.click(requests().getByRole("button", { name: "Decided 1" }));
    const denied = requests().getByRole("listitem");
    expect(denied).toHaveTextContent("Whole squad→Deploy API");
    expect(denied).toHaveTextContent("Denied");
    await userEvent.click(within(denied).getByRole("button", { expanded: false }));
    expect(denied).toHaveTextContent("not needed");
    expect(denied).toHaveTextContent("The resource's default scope.");
  });

  it("says when nothing waits, and treats a non-array payload as empty", () => {
    env.byPath[OWNER] = { not: "a list" };
    render(<PermissionsPanel isAdmin={false} />);
    expect(screen.getByText("Nothing waiting for a decision")).toBeInTheDocument();
  });
});

describe("standing grants", () => {
  it("lists active grants with names and hides ended ones until asked", async () => {
    env.byPath[GRANTS] = [
      grant("g1"),
      grant("g2", { expires_at: inDays(-3) }),
      grant("g3", { revoked_at: "2026-12-05T00:00:00Z" }),
    ];
    render(<PermissionsPanel isAdmin={false} />);
    const table = grants().getByRole("table");
    expect(within(table).getAllByRole("row")).toHaveLength(2);
    expect(table).toHaveTextContent("Bob");
    expect(table).toHaveTextContent("Search MCP");
    expect(table).toHaveTextContent("search_issues");
    expect(table).toHaveTextContent("you");
    expect(table).toHaveTextContent("Active");
    await userEvent.click(grants().getByRole("button", { name: "Ended 2" }));
    const ended = grants().getByRole("table");
    expect(ended).toHaveTextContent("Expired");
    expect(ended).toHaveTextContent("Revoked");
    expect(within(ended).queryByRole("button", { name: "Revoke" })).toBeNull();
  });

  it("flags grants that end soon, in the table and the figures", () => {
    env.byPath[GRANTS] = [grant("g1", { expires_at: inDays(5) }), grant("g4")];
    render(<PermissionsPanel isAdmin={false} />);
    expect(grants().getByText("in 5 days")).toHaveClass("is-soon");
    const soon = screen.getByText("Expiring soon").closest(".metric") as HTMLElement;
    expect(soon).toHaveTextContent("1");
    const active = screen.getByText("Active standing grants").closest(".metric") as HTMLElement;
    expect(active).toHaveTextContent("2");
  });

  it("revokes after confirming; cancelling does nothing", async () => {
    env.byPath[GRANTS] = [grant("g1")];
    render(<PermissionsPanel isAdmin={false} />);
    await userEvent.click(grants().getByRole("button", { name: "Revoke" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent("Bob will have to ask again before calling search_issues on Search MCP.");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(env.revoke).not.toHaveBeenCalled();
    await userEvent.click(grants().getByRole("button", { name: "Revoke" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(env.revoke).toHaveBeenCalledWith("tok", "g1"));
  });

  it("a failed revoke shows its error", async () => {
    env.revoke = vi.fn().mockRejectedValue("nope");
    env.byPath[GRANTS] = [grant("g1")];
    render(<PermissionsPanel isAdmin={false} />);
    await userEvent.click(grants().getByRole("button", { name: "Revoke" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Revoke" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("revoke failed");
  });

  it("shows list errors", () => {
    env.errors[GRANTS] = "grants unavailable";
    render(<PermissionsPanel isAdmin={false} />);
    expect(screen.getByRole("alert")).toHaveTextContent("grants unavailable");
  });
});

describe("header", () => {
  it("opens the create dialogs and reports what happened", async () => {
    render(<PermissionsPanel isAdmin={false} />);
    await userEvent.click(screen.getByRole("button", { name: "New standing grant" }));
    expect(screen.getByRole("dialog", { name: "New standing grant" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    await userEvent.click(screen.getByRole("button", { name: "fake-send" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent("Request sent.");
  });

  it("counts requests waiting for the caller", () => {
    env.byPath[OWNER] = [req("r1"), req("r2", { state: "approved" })];
    render(<PermissionsPanel isAdmin={false} />);
    const waiting = screen.getByText("Waiting for you").closest(".metric") as HTMLElement;
    expect(waiting).toHaveTextContent("1");
    expect(waiting).toHaveClass("attention");
  });
});
