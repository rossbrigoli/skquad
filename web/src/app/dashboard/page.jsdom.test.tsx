// S-189: jsdom behaviour tests for the Dashboard page. Covers the
// loading empty state, admin vs member tiles, the header date range, the
// two chart controls (series + metric), squad/provider sections with their
// empty states, and error notices for both API calls.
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
  budgets: null as Record<string, unknown> | null,
}));

vi.mock("next/link", () => ({
  default: ({ href, className, children, ...rest }: { href: string; className?: string; children: React.ReactNode; "aria-label"?: string }) => (
    <a href={href} className={className} aria-label={rest["aria-label"]}>{children}</a>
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
    if (path === "" || path === "/admin/budgets") {
      return { data: path ? env.budgets : null, loading: false, error: "", refresh: env.refresh };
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
  env.budgets = null;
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

  it("S-416: the header carries the scope line and no Refresh button (the data polls)", () => {
    render(<DashboardPage />);
    expect(screen.getByRole("heading", { level: 1, name: "Dashboard" })).toBeInTheDocument();
    expect(screen.getByText("Your squads and the ones shared with you")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Refresh" })).not.toBeInTheDocument();
  });

  it("S-416: an admin's scope line says platform-wide", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(screen.getByText("Platform-wide · you are a platform admin")).toBeInTheDocument();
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
    expect(tile("Cost")).toHaveTextContent("$12.50");
    // S-416: the range sits in the card's corner, without the year.
    expect(tile("Cost").querySelector(".metric-aside")).toHaveTextContent("1 – 31 Dec");
    expect(tile("Cost").querySelector(".metric-sub")).toHaveTextContent("your squads");
  });

  it("S-399: an admin also sees Users, and Cost covers the whole platform", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(tile("Users")).toHaveTextContent("7");
    expect(tile("Squads")).toHaveTextContent("all squads");
    expect(tile("Cost")).toHaveTextContent("whole platform");
    expect(screen.queryByText("Platform MTD cost")).not.toBeInTheDocument();
    expect(screen.queryByText("Total cost")).not.toBeInTheDocument();
    // No platform limit set: no bar.
    expect(tile("Cost").querySelector(".metric-limit")).toBeNull();
  });

  it("S-416: an admin sees month-to-date spend against the platform limit", () => {
    env.dashboard = adminDashboard;
    env.budgets = { platform: { default_monthly_usd: 10, max_usd: 100, platform_monthly_limit_usd: 1000, platform_mtd_cost: 412.8 }, users: [] };
    render(<DashboardPage />);
    const limit = tile("Cost").querySelector(".metric-limit") as HTMLElement;
    expect(limit).toHaveTextContent("41% of the $1,000 platform limit");
    expect((limit.querySelector(".metric-limit-fill") as HTMLElement).style.width).toBe("41%");
  });

  it("S-416: over the limit the bar fills and says so", () => {
    env.dashboard = adminDashboard;
    env.budgets = { platform: { default_monthly_usd: 10, max_usd: 100, platform_monthly_limit_usd: 50, platform_mtd_cost: 75 }, users: [] };
    render(<DashboardPage />);
    const limit = tile("Cost").querySelector(".metric-limit") as HTMLElement;
    expect(limit).toHaveClass("is-over");
    expect(limit).toHaveTextContent("Over the $50 platform limit (150%)");
  });

  it("S-416: the header range button defaults to this month and drives the usage query", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    const button = screen.getByRole("button", { name: /^Date range: / });
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(env.usagePaths.at(-1)).toMatch(/^\/dashboard\/usage\?days=30&from=\d{4}-\d{2}-01&to=\d{4}-\d{2}-\d{2}$/);

    await user.click(button);
    const dialog = screen.getByRole("dialog", { name: "Date range" });
    expect(screen.getByRole("button", { name: "This month" })).toHaveAttribute("aria-pressed", "true");
    expect(dialog).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Custom range" }));
    const from = screen.getByLabelText("From");
    const to = screen.getByLabelText("To");
    await user.clear(from);
    await user.type(from, "2026-11-01");
    await user.clear(to);
    await user.type(to, "2026-11-15");
    expect(env.usagePaths.at(-1)).toBe("/dashboard/usage?days=30&from=2026-11-01&to=2026-11-15");
    expect(screen.getByRole("button", { name: "Date range: 1 – 15 Nov 2026" })).toBeInTheDocument();

    // A reversed range is flagged and not sent.
    await user.clear(from);
    await user.type(from, "2026-11-20");
    expect(screen.getByText("Pick a start on or before the end.")).toBeInTheDocument();
    expect(env.usagePaths.at(-1)).toBe("/dashboard/usage?days=30");
  });

  it("S-416: a preset closes the popover; Escape closes it too", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    await user.click(screen.getByRole("button", { name: /^Date range: / }));
    await user.click(screen.getByRole("button", { name: "Last month" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(env.usagePaths.at(-1)).toMatch(/&from=\d{4}-\d{2}-01&to=/);

    await user.click(screen.getByRole("button", { name: /^Date range: / }));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});

describe("DashboardPage chart toggles", () => {
  it("S-416: the series control switches the chart between squads and agents", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    const series = screen.getByRole("group", { name: "Chart series" });
    expect(series).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Squads" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("1 – 31 Dec · 1 squad")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Agents" }));
    expect(screen.getByRole("button", { name: "Agents" })).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("1 – 31 Dec · 1 agent")).toBeInTheDocument();
  });

  it("S-416: the metric control flips tokens → cost", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    expect(screen.getByRole("group", { name: "Chart metric" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cost" }));
    expect(screen.getByRole("button", { name: "Cost" })).toHaveAttribute("aria-pressed", "true");
    // The cost formatter is now the active value formatter.
    expect(screen.getByTestId("barchart").getAttribute("data-formatted")).toBe("$1,234.00");
    await user.click(screen.getByRole("button", { name: "Tokens" }));
    expect(screen.getByRole("button", { name: "Tokens" })).toHaveAttribute("aria-pressed", "true");
  });

  it("S-426: the date range drives the chart note and the agent cards", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    env.usage = { ...usagePayload, range: { from: "2026-11-01", to: "2026-11-30", cost: 1 } };
    await user.click(screen.getByRole("button", { name: /^Date range: / }));
    await user.click(screen.getByRole("button", { name: "Last month" }));
    expect(await screen.findByText("1 – 30 Nov · 1 squad")).toBeInTheDocument();
    const agentTile = screen.getByRole("link", { name: /coder/ });
    expect(agentTile.querySelector(".agent-tile-cost")).toHaveTextContent("Nov$1.00");
  });

  it("S-416: an admin's note counts all series", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(screen.getByText("1 – 31 Dec · all 1 squad")).toBeInTheDocument();
  });
});

describe("DashboardPage sections", () => {
  it("S-416: each squad is a section headed by its name, an agent count and Open squad", () => {
    render(<DashboardPage />);
    const heading = screen.getByRole("heading", { level: 2, name: "Alpha" });
    const block = heading.closest("section") as HTMLElement;
    expect(block).toHaveAttribute("aria-labelledby", heading.id);
    expect(block.querySelector(".count-pill")).toHaveTextContent("2 agents");
    const open = screen.getByRole("link", { name: "Open squad Alpha" });
    expect(open).toHaveAttribute("href", "/squads/sq1");
    expect(open).toHaveTextContent("Open squad →");
    // The board drops the task counts, owner, running chip and squad cost.
    expect(block).not.toHaveTextContent("todo");
    expect(block).not.toHaveTextContent("owner");
    expect(block.querySelector(".dashboard-section-head .chip")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Squads" })).not.toBeInTheDocument();
    // Agents render as the shared cards with their cost over the date range
    // (S-426: the series span the range; cents, S-397), captioned with the
    // month for a whole month.
    const agentTile = screen.getByRole("link", { name: /coder/ });
    expect(agentTile).toHaveAttribute("href", "/squads/sq1/agents/ag1");
    expect(agentTile).toHaveClass("agent-tile", "agent-tile--running", "agent-tile--dashboard");
    expect(agentTile.querySelector(".agent-tile-cost")).toHaveTextContent("Dec$1.00");
    // S-397: 14-day activity sparkline from the agent's daily tokens.
    expect(agentTile.querySelector(".agent-tile-spark .sr-only")).toHaveTextContent("Active on 2 of the last 14 days");
    // S-242 req 3: model line on the dashboard tile.
    expect(agentTile.querySelector(".agent-tile-model")).toHaveTextContent("claude-sonnet-4.5");
    // S-242 req 4: current task preferred over last, truncation class present.
    const taskLine = agentTile.querySelector(".agent-tile-task");
    expect(taskLine).toHaveTextContent("S-102 · Fix the login bug");
    expect(agentTile.textContent).not.toContain("Old work");
    // S-230 req 2: failed agent tile carries the red-outline modifier.
    expect(screen.getByRole("link", { name: /broken/ })).toHaveClass("agent-tile--failed");
  });

  it("S-416: AI providers are one-line cards with latency and cost", () => {
    render(<DashboardPage />);
    expect(screen.getByRole("heading", { level: 2, name: "AI providers" })).toBeInTheDocument();
    const tile = screen.getByText("OpenAI").closest(".provider-tile") as HTMLElement;
    expect(tile).toHaveClass("provider-tile--online");
    expect(tile).toHaveAttribute("aria-label", "OpenAI, online");
    expect(tile).toHaveTextContent("120 ms · $3.50");
    const offlineTile = screen.getByText("Local").closest(".provider-tile") as HTMLElement;
    expect(offlineTile).not.toHaveClass("provider-tile--online");
    expect(offlineTile).toHaveTextContent("offline · $0.00");
    expect(offlineTile.getAttribute("title")).toContain("Error: timeout");
  });

  it("S-429: AI providers come right after the metric cards, before Daily usage", () => {
    render(<DashboardPage />);
    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(headings.indexOf("AI providers")).toBe(0);
    expect(headings.indexOf("Daily usage")).toBe(1);
    const metrics = document.querySelector(".metric-grid, .card.metric") as HTMLElement;
    const providers = screen.getByRole("heading", { level: 2, name: "AI providers" });
    expect(metrics.compareDocumentPosition(providers) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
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
    expect(cost.querySelector(".metric-value")).toHaveTextContent("$2.50");
  });

  it("usage feed missing shows a placeholder cost, never a wrong figure", () => {
    env.usage = null;
    render(<DashboardPage />);
    const cost = screen.getByText("Cost", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(cost.querySelector(".metric-value")).toHaveTextContent("—");
  });

  it("squad blocks without owner/agents/cost degrade gracefully", () => {
    env.dashboard = {
      scope: "member",
      squads: [{ id: "sq9", name: "Sparse" }],
      providers: [{ id: "p9", name: "Bare", kind: "other" }],
      resources: [],
    };
    render(<DashboardPage />);
    const block = screen.getByRole("heading", { level: 2, name: "Sparse" }).closest("section") as HTMLElement;
    expect(block).toHaveTextContent("No agents in this squad yet.");
    expect(block.querySelector(".count-pill")).toHaveTextContent("0 agents");
    const tile = screen.getByText("Bare").closest(".provider-tile") as HTMLElement;
    expect(tile).toHaveTextContent("inactive · $0.00");
    // No error agents → the Agents card does not ask for attention.
    const agents = screen.getByText("Agents", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(agents).not.toHaveClass("attention");
    expect(agents).toHaveTextContent("0 in error");
  });
});
