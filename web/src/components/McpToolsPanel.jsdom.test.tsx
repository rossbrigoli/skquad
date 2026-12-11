// S-352: jsdom behaviour tests for the MCP tools approval section.
// Covers: state chips per tool (approved / pending review / not
// allowed), the re-enumerate round-trip (API call + outcome render +
// parent refresh), the approve flow (pre-seeded checkboxes, toggling
// a pending tool, exact tools_allow payload) and the non-admin
// read-only posture.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  apiPost: vi.fn(),
  onChanged: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "platform_admin" } }),
}));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return { ...mod, apiPost: (...args: unknown[]) => env.apiPost(...args) };
});

import { McpToolsPanel } from "./McpToolsPanel";

const resource = {
  id: "m1",
  type: "mcp",
  name: "github-mcp",
  status: "active",
  tools_hash: "abcdef0123456789",
  tools_snapshot: [
    { name: "search", description: "Search code", inputSchema: {} },
    { name: "git_commit", description: "", inputSchema: {} },
    { name: "git_force_push", description: "Dangerous", inputSchema: {} },
    { name: "drop_table", description: "", inputSchema: {} },
  ],
  policy_ceiling: { tools_allow: ["search", "git_*"] },
  drift: { pending: ["git_force_push"], drifted: true },
};

function renderPanel(isAdmin = true) {
  return render(<McpToolsPanel resource={resource as never} isAdmin={isAdmin} onChanged={env.onChanged} />);
}

beforeEach(() => {
  env.apiPost = vi.fn();
  env.onChanged = vi.fn();
});

describe("McpToolsPanel state rendering", () => {
  it("labels every tool with its approval state", () => {
    renderPanel();
    const list = document.querySelector(".entity-list") as HTMLElement;
    expect(within(list).getByText("search").textContent).toBe("search");
    expect(within(list).getAllByText("Approved", { selector: ".chip" }).length).toBe(2);
    expect(within(list).getAllByText("Pending review").length).toBe(1);
    expect(within(list).getAllByText("Not allowed").length).toBe(1);
    expect(screen.getByText(/4 enumerated tools/)).toBeTruthy();
    expect(screen.getByText(/1 pending review/)).toBeTruthy();
  });

  it("prompts for re-enumeration when there is no snapshot", () => {
    render(
      <McpToolsPanel
        resource={{ id: "m2", type: "mcp", name: "bare", status: "active" } as never}
        isAdmin
        onChanged={env.onChanged}
      />,
    );
    expect(screen.getByText(/No tool snapshot yet/)).toBeTruthy();
  });
});

describe("McpToolsPanel re-enumerate", () => {
  it("calls the re-enumerate route, renders the outcome and refreshes", async () => {
    env.apiPost.mockResolvedValue({
      changed: true,
      added: ["new_tool"],
      removed: [],
      changed_tools: [],
      hash: "abcdef0123456789",
      drift_pending: ["new_tool"],
    });
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: /Re-enumerate/ }));
    await waitFor(() =>
      expect(env.apiPost).toHaveBeenCalledWith("/registry/mcp/m1/re-enumerate", "tok", {}),
    );
    expect(await screen.findByText(/Tool set changed: 1 added/)).toBeTruthy();
    expect(env.onChanged).toHaveBeenCalledTimes(1);
  });

  it("surfaces a failed enumeration", async () => {
    env.apiPost.mockRejectedValue(new Error("tool gateway unavailable"));
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: /Re-enumerate/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("tool gateway unavailable");
    expect(env.onChanged).not.toHaveBeenCalled();
  });
});

describe("McpToolsPanel approve", () => {
  it("pre-checks approved tools and submits the checked names as the new allowlist", async () => {
    env.apiPost.mockResolvedValue(resource);
    renderPanel();
    // Pre-seeded: search + git_commit (approved). Pending and unapproved start unchecked.
    const boxes = screen.getAllByRole("checkbox");
    expect(boxes.map((b) => (b as HTMLInputElement).checked)).toEqual([true, true, false, false]);

    // Deliberately approve the pending tool too.
    await userEvent.click(screen.getByLabelText("Include git_force_push in approved tools"));
    await userEvent.click(screen.getByRole("button", { name: /Approve selected \(3\)/ }));

    await waitFor(() =>
      expect(env.apiPost).toHaveBeenCalledWith("/registry/mcp/m1/approve-tools", "tok", {
        tools_allow: expect.arrayContaining(["search", "git_commit", "git_force_push"]),
      }),
    );
    expect(await screen.findByText(/Approved 3 tools; pending review cleared/)).toBeTruthy();
    expect(env.onChanged).toHaveBeenCalledTimes(1);
  });

  it("surfaces backend validation failures", async () => {
    env.apiPost.mockRejectedValue(new Error("invalid_tool_allowlist"));
    renderPanel();
    await userEvent.click(screen.getByRole("button", { name: /Approve selected/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("invalid_tool_allowlist");
  });
});

describe("McpToolsPanel non-admin", () => {
  it("hides actions and shows the read-only notice", () => {
    renderPanel(false);
    expect(screen.queryByRole("button", { name: /Re-enumerate/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Approve selected/ })).toBeNull();
    expect(document.querySelectorAll('input[type="checkbox"]').length).toBe(0);
    expect(screen.getByText(/platform_admin/)).toBeTruthy();
    // State chips stay visible for everyone.
    expect(screen.getByText("Pending review")).toBeTruthy();
  });
});
