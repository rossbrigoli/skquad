// S-350: jsdom tests for the squad direct access-grants panel. Mirrors
// StandingGrantsPanel.jsdom.test.tsx: mocked useApi/grantsApi/auth, table
// rendering, confirm-gated revoke, empty/error states — plus the create
// form (agent + user grantee paths, permission selection, validation).
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  grants: [] as unknown[],
  error: "",
  loading: false,
  refresh: vi.fn(),
  revoke: vi.fn(),
  create: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "member" } }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: env.grants,
    loading: env.loading,
    error: env.error,
    refresh: env.refresh,
  }),
}));

vi.mock("../lib/grantsApi", () => ({
  revokeAccessGrant: (...args: unknown[]) => env.revoke(...args),
  createSquadAccessGrant: (...args: unknown[]) => env.create(...args),
}));

import { SquadAccessGrantsPanel } from "./SquadAccessGrantsPanel";
import { chooseOption } from "../test/select";

const agents = [
  { id: "ag1", name: "worker", role: "builder" },
  { id: "ag2", name: "scout", role: "researcher" },
] as never;

function grant(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    squad_id: "sq1",
    grantee_type: "agent",
    grantee_id: "ag1",
    permissions: "talk,add_task",
    granted_by: "u1",
    created_at: "2026-12-01T08:00:00Z",
    ...overrides,
  };
}

function openCreateForm() {
  return screen.getByRole("button", { name: "New access grant" });
}

beforeEach(() => {
  env.grants = [];
  env.error = "";
  env.loading = false;
  env.refresh = vi.fn();
  env.revoke = vi.fn().mockResolvedValue(undefined);
  env.create = vi.fn().mockResolvedValue({ id: "g9", permissions: "talk" });
});

function renderPanel() {
  return render(<SquadAccessGrantsPanel squadId="sq1" agents={agents} />);
}

describe("table rendering", () => {
  it("renders grantee (resolved agent name), type, permission chips, created date", () => {
    env.grants = [grant("g1")];
    renderPanel();
    const table = screen.getByRole("table", { name: "Access grants" });
    expect(table).toBeInTheDocument();
    // ag1 resolves to the squad agent's name; raw id stays in the title.
    expect(within(table).getByText("worker")).toBeInTheDocument();
    expect(within(table).getByText("agent")).toBeInTheDocument();
    expect(within(table).getByText("talk")).toBeInTheDocument();
    expect(within(table).getByText("add_task")).toBeInTheDocument();
    expect(within(table).getByText("2026-12-01")).toBeInTheDocument();
  });

  it("unknown agent ids and user grantees fall back to the raw id", () => {
    env.grants = [
      grant("g2", { grantee_id: "ghost" }),
      grant("g3", { grantee_type: "user", grantee_id: "user-77", permissions: "ping" }),
    ];
    renderPanel();
    expect(screen.getByText("ghost")).toBeInTheDocument();
    expect(screen.getByText("user-77")).toBeInTheDocument();
    expect(screen.getByText("user")).toBeInTheDocument();
  });

  it("unknown permission tokens are dropped, empty shows no chips", () => {
    env.grants = [grant("g4", { permissions: "talk,teleport," }), grant("g5", { permissions: "" })];
    renderPanel();
    expect(screen.getByText("talk")).toBeInTheDocument();
    expect(screen.queryByText("teleport")).not.toBeInTheDocument();
  });

  it("missing created_at renders an em-dash", () => {
    env.grants = [grant("g6", { created_at: "" })];
    renderPanel();
    expect(screen.getByText("—")).toBeInTheDocument();
  });
});

describe("revoke flow", () => {
  it("Revoke opens a confirm dialog; confirming calls DELETE and refreshes", async () => {
    env.grants = [grant("g1")];
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(env.revoke).not.toHaveBeenCalled();
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Revoke access grant");
    await userEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(env.revoke).toHaveBeenCalledWith("tok", "g1"));
    expect(env.refresh).toHaveBeenCalled();
  });

  it("cancelling the dialog does not revoke", async () => {
    env.grants = [grant("g1")];
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    await screen.findByRole("dialog");
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(env.revoke).not.toHaveBeenCalled();
  });

  it("a failed revoke surfaces an error alert", async () => {
    env.revoke = vi.fn().mockRejectedValue(new Error("403 forbidden"));
    env.grants = [grant("g1")];
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("403 forbidden");
  });

  it("falls back to 'revoke failed' when the rejection is not an Error", async () => {
    env.revoke = vi.fn().mockRejectedValue("boom");
    env.grants = [grant("g1")];
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("revoke failed");
  });
});

describe("create form", () => {
  it("is collapsed by default and opens behind the toggle", async () => {
    renderPanel();
    expect(screen.queryByLabelText("Grantee agent")).not.toBeInTheDocument();
    await userEvent.click(openCreateForm());
    expect(screen.getByLabelText("Grantee agent")).toBeInTheDocument();
  });

  it("agent path: pick agent + permissions, submit posts the grant and refreshes", async () => {
    renderPanel();
    await userEvent.click(openCreateForm());
    await chooseOption(screen.getByLabelText("Grantee agent"), "ag2");
    await userEvent.click(screen.getByLabelText("Permission add_task"));
    await userEvent.click(screen.getByRole("button", { name: "Create access grant" }));
    await waitFor(() =>
      expect(env.create).toHaveBeenCalledWith("tok", "sq1", {
        grantee_type: "agent",
        grantee_id: "ag2",
        permissions: "talk,add_task",
      }),
    );
    expect(await screen.findByText("Access granted (talk).")).toBeInTheDocument();
    expect(env.refresh).toHaveBeenCalled();
  });

  it("user path: switching grantee type shows the user-id input and posts user grants", async () => {
    renderPanel();
    await userEvent.click(openCreateForm());
    await chooseOption(screen.getByLabelText("Grantee type"), "user");
    await userEvent.type(screen.getByLabelText("Grantee user id"), " bob ");
    await userEvent.click(screen.getByLabelText("Permission ping"));
    await userEvent.click(screen.getByLabelText("Permission talk")); // uncheck default
    await userEvent.click(screen.getByRole("button", { name: "Create access grant" }));
    await waitFor(() =>
      expect(env.create).toHaveBeenCalledWith("tok", "sq1", {
        grantee_type: "user",
        grantee_id: "bob",
        permissions: "ping",
      }),
    );
  });

  it("requires a grantee before submitting", async () => {
    renderPanel();
    await userEvent.click(openCreateForm());
    await userEvent.click(screen.getByRole("button", { name: "Create access grant" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Pick an agent.");
    expect(env.create).not.toHaveBeenCalled();
  });

  it("requires at least one permission", async () => {
    renderPanel();
    await userEvent.click(openCreateForm());
    await chooseOption(screen.getByLabelText("Grantee agent"), "ag1");
    await userEvent.click(screen.getByLabelText("Permission talk")); // uncheck the default
    await userEvent.click(screen.getByRole("button", { name: "Create access grant" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Pick at least one permission.");
    expect(env.create).not.toHaveBeenCalled();
  });

  it("a failed create surfaces the error and keeps the form usable", async () => {
    env.create = vi.fn().mockRejectedValue(new Error("404 not found"));
    renderPanel();
    await userEvent.click(openCreateForm());
    await chooseOption(screen.getByLabelText("Grantee agent"), "ag1");
    await userEvent.click(screen.getByRole("button", { name: "Create access grant" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("404 not found");
  });
});

describe("empty + error states", () => {
  it("empty list renders the guiding empty state", () => {
    env.grants = [];
    renderPanel();
    expect(screen.getByText("No access grants")).toBeInTheDocument();
  });

  it("treats a non-array payload as empty", () => {
    env.grants = null as unknown as unknown[];
    renderPanel();
    expect(screen.getByText("No access grants")).toBeInTheDocument();
  });

  it("list fetch error is shown", () => {
    env.error = "boom";
    renderPanel();
    expect(screen.getByText("boom")).toBeInTheDocument();
  });
});
