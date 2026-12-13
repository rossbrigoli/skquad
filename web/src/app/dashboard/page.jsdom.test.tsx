// S-189: jsdom behaviour tests for the Dashboard page. Covers the
// loading empty state, admin vs member tiles, the two sliding chart
// toggles (series + metric), squad/provider sections with their empty
// states, and error notices for both API calls.
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  dashboard: null as Record<string, unknown> | null,
  usage: null as Record<string, unknown> | null,
  error: "",
  usageError: "",
  refresh: vi.fn(),
  usagePaths: [] as string[],
}));

vi.mock("next/link", () => ({
  default: ({ href, className, children }: { href: string; className?: string; children: React.ReactNode }) => (
    <a href={href} className={className}>{children}</a>
  ),
}));

vi.mock("../../components/AuthGate", () => ({
  AuthGate: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/AppShell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/BarChart", () => ({
  BarChart: ({ model, formatValue }: { model: unknown; formatValue: (n: number) => string }) => (
    <div
      data-testid="barchart"
      data-formatted={formatValue(1234)}
      data-series={(model as { series?: unknown[] })?.series?.length ?? 0}
    />
  ),
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    if (path === "/dashboard") {
      return { data: env.dashboard, loading: !env.dashboard && !env.error, error: env.error, refresh: env.refresh };
    }
    env.usagePaths.push(path);
    return { data: env.usage, loading: false, error: env.usageError, refresh: env.refresh };
  },
}));

import DashboardPage from "./page";

const memberDashboard = {
  scope: "member",
  squads: [
    {
      id: "sq1",
      name: "Alpha",
      cost: { cost: 4.25, currency: "USD", tokens: 1000 },
      owner_name: "Ross",
      task_counts: { todo: 2, "in-progress": 1, done: 5 },
      agents: [
        { id: "ag1", squad_id: "sq1", name: "coder", status: "busy", cost: { cost: 1, currency: "USD", tokens: 10 }, model: "claude-sonnet-4.5", current_task: { id: "t2", ref: "S-102", title: "Fix the login bug", status: "in-progress" }, last_task: { id: "t1", ref: "S-101", title: "Old work", status: "done" } },
        { id: "ag2", squad_id: "sq1", name: "broken", status: "error" },
      ],
    },
  ],
  providers: [
    { id: "p1", name: "OpenAI", kind: "openai", latency_ms: 120, status: "active", online: true },
    { id: "p2", name: "Local", kind: "ollama", status: "active", online: false, error: "timeout" },
  ],
  resources: [{ id: "r1", name: "deploy-skill", type: "skill", status: "active" }],
};

const adminDashboard = { ...memberDashboard, scope: "all" };

const usagePayload = {
  currency: "USD",
  squad_mtd_cost: 2.5,
  days: ["2026-10-01", "2026-10-02"],
  by_squad: [
    {
      id: "sq1",
      name: "Alpha",
      points: [
        { day: "2026-10-01", input_tokens: 80, output_tokens: 20, tokens: 100, cost: 0.5 },
        { day: "2026-10-02", input_tokens: 150, output_tokens: 50, tokens: 200, cost: 1.5 },
      ],
    },
  ],
  by_agent: [
    {
      id: "ag1",
      name: "coder",
      squad_id: "sq1",
      points: [
        { day: "2026-10-01", input_tokens: 80, output_tokens: 20, tokens: 100, cost: 0.75 },
        { day: "2026-10-02", input_tokens: 150, output_tokens: 50, tokens: 200, cost: 0.25 },
      ],
    },
  ],
  providers: [
    {
      provider_id: "p1",
      provider_name: "OpenAI",
      cost: 3.5,
      tokens: 9000,
      models: [{ model: "gpt-x", cost: 3.5, tokens: 9000 }],
    },
  ],
  platform: { total_cost: 100, mtd_cost: 20, users: 7, agents: 12 },
  range: { from: "2026-12-01", to: "2026-12-31", cost: 12.5 },
};

beforeEach(() => {
  env.dashboard = memberDashboard;
  env.usage = usagePayload;
  env.error = "";
  env.usageError = "";
  env.refresh = vi.fn();
  env.usagePaths = [];
});

describe("DashboardPage top-level states", () => {
  it("shows the loading empty state before first data", () => {
    env.dashboard = null;
    render(<DashboardPage />);
    expect(screen.getByText("Loading your dashboard…")).toBeInTheDocument();
  });

  it("surfaces both the main and usage errors", () => {
    env.error = "api down";
    env.usageError = "usage down";
    render(<DashboardPage />);
    expect(screen.getByText("api down")).toBeInTheDocument();
    expect(screen.getByText(/Usage series unavailable: usage down/)).toBeInTheDocument();
  });

  it("refresh button wires to the hook refresh", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    expect(env.refresh).toHaveBeenCalledTimes(1);
  });
});

describe("DashboardPage metric tiles", () => {
  const tile = (label: string) => screen.getByText(label, { selector: ".metric-label" }).closest(".metric") as HTMLElement;

  it("S-399: a member sees Squads, Agents and Cost, no Users", () => {
    render(<DashboardPage />);
    expect(screen.queryByText("Users", { selector: ".metric-label" })).not.toBeInTheDocument();
    expect(tile("Squads")).toHaveTextContent("owned and shared with you");
    // 2 agents: 1 running, 1 in error, so the card asks for attention.
    const agents = tile("Agents");
    expect(agents).toHaveTextContent("2");
    expect(agents).toHaveTextContent("1 running");
    expect(agents).toHaveTextContent("1 in error");
    expect(agents).toHaveClass("attention");
    expect(tile("Cost")).toHaveTextContent("USD 12.50");
    expect(tile("Cost")).toHaveTextContent("1–31 Dec 2026 · your squads");
  });

  it("S-399: an admin also sees Users, and Cost covers the whole platform", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(tile("Users")).toHaveTextContent("7");
    expect(tile("Squads")).toHaveTextContent("all squads");
    expect(tile("Cost")).toHaveTextContent("whole platform");
    expect(screen.queryByText("Platform MTD cost")).not.toBeInTheDocument();
    expect(screen.queryByText("Total cost")).not.toBeInTheDocument();
  });

  it("S-399: the Cost range defaults to this month and drives the usage query", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    expect(screen.getByLabelText("Cost range")).toHaveValue("this-month");
    expect(env.usagePaths.at(-1)).toMatch(/^\/dashboard\/usage\?days=30&from=\d{4}-\d{2}-01&to=\d{4}-\d{2}-\d{2}$/);

    await user.selectOptions(screen.getByLabelText("Cost range"), "custom");
    const from = screen.getByLabelText("From");
    const to = screen.getByLabelText("To");
    await user.clear(from);
    await user.type(from, "2026-11-01");
    await user.clear(to);
    await user.type(to, "2026-11-15");
    expect(env.usagePaths.at(-1)).toBe("/dashboard/usage?days=30&from=2026-11-01&to=2026-11-15");

    // A reversed range is flagged and not sent.
    await user.clear(from);
    await user.type(from, "2026-11-20");
    expect(screen.getByText("Pick a start on or before the end.")).toBeInTheDocument();
    expect(env.usagePaths.at(-1)).toBe("/dashboard/usage?days=30");
  });
});

describe("DashboardPage chart toggles", () => {
  it("source toggle switches the chart series between squads and agents", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    const sourceSwitch = screen.getByRole("switch", { name: "Chart series: squads" });
    expect(sourceSwitch).toHaveAttribute("aria-checked", "false");
    await user.click(sourceSwitch);
    expect(screen.getByRole("switch", { name: "Chart series: agents" })).toHaveAttribute("aria-checked", "true");
  });

  it("mode toggle flips tokens → cost via keyboard", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    const modeSwitch = screen.getByRole("switch", { name: "Chart metric: tokens" });
    await user.click(modeSwitch);
    expect(screen.getByRole("switch", { name: "Chart metric: cost" })).toHaveAttribute("aria-checked", "true");
    // The cost formatter is now the active value formatter.
    expect(screen.getByTestId("barchart").getAttribute("data-formatted")).toContain("USD 1234");
    // Keyboard activation (Enter) flips it back.
    await user.keyboard("{Enter}");
    expect(screen.getByRole("switch", { name: "Chart metric: tokens" })).toHaveAttribute("aria-checked", "false");
  });
});

describe("DashboardPage sections", () => {
  it("S-230: renders squad blocks with tiles, running chip and 30-day cost", () => {
    render(<DashboardPage />);
    const squadLink = screen.getByRole("link", { name: "Alpha" });
    expect(squadLink).toHaveAttribute("href", "/squads/sq1");
    const block = squadLink.closest(".squad-block") as HTMLElement;
    // S-399: the agent count sits next to the squad name.
    expect(block.querySelector(".squad-block-header .page-count")).toHaveTextContent("2 agents");
    expect(block).toHaveTextContent("2 todo · 1 in progress");
    expect(block).toHaveTextContent("owner: Ross");
    // S-230 req 3: a running (busy) agent puts a running chip next to the name.
    expect(block.querySelector(".chip.chip-running")).not.toBeNull();
    // S-230 req 1: squad block shows the rolling cost. S-242 req 2:
    // plain amount — the "last 30 days" wording is gone from the block.
    expect(block.querySelector(".squad-block-cost")).toHaveTextContent("USD 2.0000");
    expect(block.textContent).not.toContain("last 30 days");
    // Agents render as the shared cards with the month-to-date cost (S-397:
    // cents, captioned; the fixture has no mtd_start, so every day counts).
    const agentTile = screen.getByRole("link", { name: /coder/ });
    expect(agentTile).toHaveAttribute("href", "/squads/sq1/agents/ag1");
    expect(agentTile).toHaveClass("agent-tile", "agent-tile--running", "agent-tile--dashboard");
    expect(agentTile.querySelector(".agent-tile-cost")).toHaveTextContent("CostUSD 1.00");
    // S-397: 14-day activity sparkline from the agent's daily tokens.
    expect(agentTile.querySelector(".agent-tile-spark")).toHaveAttribute("aria-label", "Active on 2 of the last 14 days");
    // S-242 req 3: model line on the dashboard tile.
    expect(agentTile.querySelector(".agent-tile-model")).toHaveTextContent("claude-sonnet-4.5");
    // S-242 req 4: current task preferred over last, truncation class present.
    const taskLine = agentTile.querySelector(".agent-tile-task");
    expect(taskLine).toHaveTextContent("S-102 · Fix the login bug");
    expect(agentTile.textContent).not.toContain("Old work");
    // S-230 req 2: failed agent tile carries the red-outline modifier.
    expect(screen.getByRole("link", { name: /broken/ })).toHaveClass("agent-tile--failed");
  });

  it("S-230: no running chip when no agent is running", () => {
    env.dashboard = {
      ...memberDashboard,
      squads: [{ ...(memberDashboard.squads as Record<string, unknown>[])[0], agents: [{ id: "ag3", squad_id: "sq1", name: "sleeper", status: "idle" }] }],
    };
    render(<DashboardPage />);
    const block = screen.getByRole("link", { name: "Alpha" }).closest(".squad-block") as HTMLElement;
    expect(block.querySelector(".chip.chip-running")).toBeNull();
  });

  it("S-230: renders provider tiles with green ONLINE indicator and 30-day cost", () => {
    render(<DashboardPage />);
    const tile = screen.getByText("OpenAI").closest(".provider-tile") as HTMLElement;
    expect(tile).toHaveClass("provider-tile--online");
    expect(tile).toHaveTextContent("ONLINE");
    expect(tile).toHaveTextContent("last 30 days USD 3.5000 · 9K tokens");
    expect(tile).toHaveTextContent("gpt-x");
    const offlineTile = screen.getByText("Local").closest(".provider-tile") as HTMLElement;
    expect(offlineTile).not.toHaveClass("provider-tile--online");
    expect(offlineTile).toHaveTextContent("OFFLINE");
    expect(offlineTile).toHaveTextContent("timeout");
    expect(offlineTile).toHaveTextContent("no usage in the last 30 days");
  });

  it("S-399: the Resources section is gone", () => {
    render(<DashboardPage />);
    expect(screen.queryByText("deploy-skill")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Resources" })).not.toBeInTheDocument();
  });

  it("empty sections fall back to EmptyState", () => {
    env.dashboard = { scope: "member", squads: [], providers: [], resources: [] };
    render(<DashboardPage />);
    expect(screen.getByText("No squads yet")).toBeInTheDocument();
    expect(screen.getByText("No providers registered")).toBeInTheDocument();
  });

  it("S-399: an older control plane without range falls back to the month-to-date cost", () => {
    env.usage = { ...usagePayload, range: undefined };
    render(<DashboardPage />);
    const cost = screen.getByText("Cost", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(cost.querySelector(".metric-value")).toHaveTextContent("USD 2.50");
  });

  it("usage feed missing shows a placeholder cost, never a wrong figure", () => {
    env.usage = null;
    render(<DashboardPage />);
    const cost = screen.getByText("Cost", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(cost.querySelector(".metric-value")).toHaveTextContent("—");
  });

  it("space key activates the sliding switch", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    const modeSwitch = screen.getByRole("switch", { name: "Chart metric: tokens" });
    modeSwitch.focus();
    await user.keyboard(" ");
    expect(screen.getByRole("switch", { name: "Chart metric: cost" })).toHaveAttribute("aria-checked", "true");
  });

  it("squad blocks without owner/agents/cost degrade gracefully", () => {
    env.dashboard = {
      scope: "member",
      squads: [{ id: "sq9", name: "Sparse" }],
      providers: [{ id: "p9", name: "Bare", kind: "other" }],
      resources: [],
    };
    render(<DashboardPage />);
    const block = screen.getByRole("link", { name: "Sparse" }).closest(".squad-block") as HTMLElement;
    expect(block).toHaveTextContent("no agents in this squad");
    expect(block).toHaveTextContent("0 todo");
    const tile = screen.getByText("Bare").closest(".provider-tile") as HTMLElement;
    expect(tile).toHaveTextContent("no usage in the last 30 days");
    expect(block.querySelector(".page-count")).toHaveTextContent("0 agents");
    // No error agents → the Agents card does not ask for attention.
    const agents = screen.getByText("Agents", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(agents).not.toHaveClass("attention");
    expect(agents).toHaveTextContent("0 in error");
  });
});
