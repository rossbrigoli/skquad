// S-426: Settings > Diagnostics (was Dead letters). Locks: the healthy
// empty state; the figures and the cause list (which filters); names, not
// ids, in the table; the raw reason behind a fold; server-side filters by
// name (squad, agent, type, time) in the request path; search; Replay and
// confirm-gated Delete per row and for a selection, with their results.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  letters: [] as unknown[],
  paths: [] as string[],
  post: vi.fn(),
  del: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "platform_admin" } }),
}));

vi.mock("../lib/api", () => ({
  apiPost: (...a: unknown[]) => env.post(...a),
  apiDelete: (...a: unknown[]) => env.del(...a),
}));

const dashboard = {
  squads: [
    { id: "sq1", name: "Alpha", agents: [{ id: "ag1", name: "Sherlock" }, { id: "ag2", name: "Groot" }] },
    { id: "sq2", name: "Beta", agents: [{ id: "ag3", name: "Bob" }] },
  ],
};

vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    if (path === "/dashboard") return { data: dashboard, loading: false, error: "", refresh: vi.fn() };
    return { data: { dead_letters: env.letters }, loading: false, error: "", refresh: env.refresh };
  },
}));

import { DiagnosticsPanel } from "./DiagnosticsPanel";

const hoursAgo = (h: number) => new Date(Date.now() - h * 3600000).toISOString();

function dl(id: string, over: Record<string, unknown> = {}) {
  return {
    id,
    from_type: "agent",
    from_id: "ag2",
    to_agent_id: "ag1",
    squad_id: "sq1",
    type: "consult",
    status: "dead",
    attempts: 3,
    max_attempts: 3,
    created_at: hoursAgo(50),
    delivered_at: hoursAgo(48),
    terminal_reason: "LLM returned an empty reply",
    ...over,
  };
}

const lastPath = () => env.paths.filter((p) => p.startsWith("/admin/dead-letters")).at(-1) ?? "";
const table = () => screen.getByRole("table");

beforeEach(() => {
  env.letters = [];
  env.paths = [];
  env.post = vi.fn().mockResolvedValue({});
  env.del = vi.fn().mockResolvedValue(undefined);
  env.refresh = vi.fn();
});

describe("DiagnosticsPanel", () => {
  it("says so when every message was delivered", () => {
    render(<DiagnosticsPanel />);
    expect(screen.getByText("Every message was delivered")).toBeInTheDocument();
    expect(lastPath()).toBe("/admin/dead-letters?limit=500");
  });

  it("shows the figures, the causes and a row per message with names", () => {
    env.letters = [
      dl("m1"),
      dl("m2", { to_agent_id: "ag3", squad_id: "sq2", delivered_at: hoursAgo(2), terminal_reason: "RateLimitError: no credits" }),
      dl("m3", { terminal_reason: "LLM returned an empty reply" }),
    ];
    render(<DiagnosticsPanel />);
    const metric = (label: string) => screen.getByText(label, { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(metric("Undelivered")).toHaveTextContent("3");
    expect(metric("Last 24 hours")).toHaveTextContent("1");
    expect(metric("Agents affected")).toHaveTextContent("2");
    expect(metric("Top cause")).toHaveTextContent("Model returned an empty reply");

    const causes = within(screen.getByRole("region", { name: "Causes" })).getAllByRole("button");
    expect(causes.map((b) => b.textContent)).toEqual([
      expect.stringContaining("Model returned an empty reply"),
      expect.stringContaining("Provider out of credits or rate-limited"),
    ]);

    const rows = within(table()).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(3);
    expect(rows[1]).toHaveTextContent("to Bob from Groot");
    expect(rows[1]).toHaveTextContent("Beta");
    expect(rows[1]).toHaveTextContent("Provider out of credits or rate-limited");
    expect(rows[1]).toHaveTextContent("3/3");
    expect(table()).not.toHaveTextContent("ag1");
  });

  it("filters by cause and by search", async () => {
    env.letters = [dl("m1"), dl("m2", { terminal_reason: "AuthenticationError: Incorrect API key" })];
    render(<DiagnosticsPanel />);
    const cause = screen.getByRole("button", { name: /Provider rejected the API key/ });
    await userEvent.click(cause);
    expect(cause).toHaveAttribute("aria-pressed", "true");
    expect(within(table()).getAllByRole("row")).toHaveLength(2);
    await userEvent.click(cause);
    await userEvent.type(screen.getByRole("searchbox", { name: "Search undelivered messages" }), "empty");
    expect(within(table()).getAllByRole("row")).toHaveLength(2);
    await userEvent.type(screen.getByRole("searchbox", { name: "Search undelivered messages" }), "zzz");
    expect(screen.getByText("No messages match")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(within(table()).getAllByRole("row")).toHaveLength(3);
  });

  it("sends the squad, agent, type and time filters to the server by name", async () => {
    env.letters = [dl("m1")];
    render(<DiagnosticsPanel />);
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Squad" }), "Beta");
    expect(lastPath()).toContain("squad=sq2");
    const agents = within(screen.getByRole("combobox", { name: "Agent" })).getAllByRole("option");
    expect(agents.map((o) => o.textContent)).toEqual(["All agents", "Bob"]);
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Agent" }), "Bob");
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Message type" }), "delegate");
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Time" }), "Last 7 days");
    const path = lastPath();
    expect(path).toContain("agent=ag3");
    expect(path).toContain("type=delegate");
    expect(path).toMatch(/since=\d{4}-\d\d-\d\dT\d\d%3A\d\d%3A00Z/);
  });

  it("shows the full reason behind the fold", async () => {
    env.letters = [dl("m1", { terminal_reason: "LLM call failed: a very long provider dump" })];
    render(<DiagnosticsPanel />);
    await userEvent.click(within(table()).getByRole("button", { name: /a very long provider dump/ }));
    expect(screen.getByText("Full reason")).toBeInTheDocument();
    expect(document.querySelector(".diag-reason-full")).toHaveTextContent("LLM call failed: a very long provider dump");
  });

  it("replays one message and refreshes", async () => {
    env.letters = [dl("m1")];
    render(<DiagnosticsPanel />);
    await userEvent.click(within(table()).getByRole("button", { name: "Replay" }));
    expect(env.post).toHaveBeenCalledWith("/admin/dead-letters/m1/replay", "tok", {});
    expect(await screen.findByRole("status")).toHaveTextContent("Replayed 1 message.");
    expect(env.refresh).toHaveBeenCalled();
  });

  it("deletes only after confirming", async () => {
    env.letters = [dl("m1")];
    render(<DiagnosticsPanel />);
    await userEvent.click(within(table()).getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent("Delete this message?");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(env.del).not.toHaveBeenCalled();
    await userEvent.click(within(table()).getByRole("button", { name: "Delete" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(env.del).toHaveBeenCalledWith("/admin/dead-letters/m1", "tok"));
  });

  it("acts on a selection and reports partial failures", async () => {
    env.letters = [dl("m1"), dl("m2"), dl("m3")];
    env.post = vi.fn().mockImplementation((path: string) =>
      path.includes("m2") ? Promise.reject(new Error("gone")) : Promise.resolve({}),
    );
    render(<DiagnosticsPanel />);
    await userEvent.click(screen.getByRole("checkbox", { name: "Select all shown messages" }));
    expect(screen.getByRole("toolbar", { name: "Selected messages" })).toHaveTextContent("3 selected");
    await userEvent.click(screen.getByRole("button", { name: "Replay selected" }));
    expect(await screen.findByRole("status")).toHaveTextContent("Replayed 2 of 3; 1 message failed.");

    await userEvent.click(within(table()).getAllByRole("checkbox")[1]);
    await userEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(env.del).toHaveBeenCalledTimes(1));
  });
});
