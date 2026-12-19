// S-189: jsdom behaviour tests for the Dashboard page. Covers the
// loading empty state, admin vs member tiles, the header date range, the
// two chart controls (series + metric), provider sections with their
// empty states, scoped team overview and platform health disclosures.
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
  health: null as Record<string, unknown> | null,
  grants: [] as { id: string }[],
  catalog: [] as { id: string; provider_id: string }[],
}));

vi.mock("next/link", () => ({
  default: ({ href, className, children, ...rest }: { href: string; className?: string; children: React.ReactNode; "aria-label"?: string }) => (
    <a href={href} className={className} aria-label={rest["aria-label"]}>{children}</a>
  ),
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({ user: { id: "owner", role: env.dashboard?.scope === "all" ? "platform_admin" : "member" } }),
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
    if (path === "/dashboard/health") {
      return { data: env.health, loading: false, error: "", refresh: env.refresh };
    }
    if (path === "/models/me") return { data: env.grants };
    if (path === "/registry/ai-providers") return { data: env.dashboard?.providers };
    if (path === "/ai-models?status=active") return { data: env.catalog };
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
  env.health = null;
  env.grants = [];
  env.catalog = [];
});

describe("First agent setup", () => {
  const squad = { id: "mine", owner_id: "owner", name: "Production Team", agents: [] };

  it("offers members their own squad when they only have shared squads", () => {
    env.dashboard = { ...memberDashboard, squads: [{ ...squad, owner_id: "another-user" }] };
    render(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Create squad" })).toHaveAttribute("href", "/squads?newSquad=1");
    expect(screen.queryByRole("link", { name: "Manage access" })).not.toBeInTheDocument();
  });

  it("links admins to credentials, grants and the owner's first agent as setup progresses", () => {
    env.dashboard = { ...adminDashboard, squads: [squad], providers: [] };
    const { rerender } = render(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Connect provider" })).toHaveAttribute("href", "/squads/mine?newAgent=model");
    const create = screen.getByRole("link", { name: "Add first agent" });
    expect(create).toHaveAttribute("href", "/squads/mine?newAgent=1");
    expect(create).toHaveClass("btn-primary");
    env.dashboard = { ...adminDashboard, squads: [squad] };
    rerender(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Select model" })).toHaveAttribute("href", "/squads/mine?newAgent=model");
    env.catalog = [{ id: "m1", provider_id: "p1" }];
    rerender(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Manage access" })).toHaveAttribute("href", "/squads/mine?newAgent=model");
    env.grants = env.catalog;
    rerender(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Add first agent" })).toHaveAttribute("href", "/squads/mine?newAgent=1");
    env.dashboard = adminDashboard;
    rerender(<DashboardPage />);
    expect(screen.queryByText("Set up your first agent")).not.toBeInTheDocument();
  });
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

  it("identifies the platform admin view", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(screen.getByText("Platform admin")).toBeInTheDocument();
  });
});

describe("DashboardPage metric tiles", () => {
  const tile = (label: string) => screen.getByText(label, { selector: ".metric-label" }).closest(".metric") as HTMLElement;

  it("S-399: a member sees Squads, Agents and Cost, no Users", () => {
    render(<DashboardPage />);
    expect(screen.queryByText("Users", { selector: ".metric-label" })).not.toBeInTheDocument();
    expect(tile("Squads")).toHaveTextContent("8 tasks");
    // 2 agents: 1 running, 1 in error, so the card asks for attention.
    const agents = tile("Agents");
    expect(agents).toHaveTextContent("2");
    expect(agents).toHaveTextContent("1 running");
    expect(agents).toHaveTextContent("1 in error");
    expect(agents).toHaveClass("attention");
    expect(tile("Cost")).toHaveTextContent("$12.50");
    // The current range is displayed beneath the cost.
    expect(tile("Cost").querySelector(".metric-aside")).toHaveTextContent("1 – 31 Dec");
    expect(tile("Cost").querySelector(".metric-sub")).toHaveTextContent("1 – 31 Dec");
  });

  it("S-399: an admin also sees Users, and Cost covers the whole platform", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(tile("Users")).toHaveTextContent("7");
    expect(tile("Squads")).toHaveTextContent("8 tasks");
    expect(tile("Cost")).toHaveTextContent("$12.50");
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

  it("S-426: the date range drives the chart note", async () => {
    const user = userEvent.setup();
    render(<DashboardPage />);
    env.usage = { ...usagePayload, range: { from: "2026-11-01", to: "2026-11-30", cost: 1 } };
    await user.click(screen.getByRole("button", { name: /^Date range: / }));
    await user.click(screen.getByRole("button", { name: "Last month" }));
    expect(await screen.findByText("1 – 30 Nov · 1 squad")).toBeInTheDocument();
  });

  it("uses the same concise series label for admins", () => {
    env.dashboard = adminDashboard;
    render(<DashboardPage />);
    expect(screen.getByText("1 – 31 Dec · 1 squad")).toBeInTheDocument();
  });

  it("keeps the usage toggles useful with an empty range", async () => {
    env.usage = {
      ...usagePayload,
      by_squad: [{ id: "sq1", name: "Alpha", points: [] }],
      by_agent: [{ id: "a", name: "Coder", points: [] }, { id: "b", name: "Tester", points: [] }],
    };
    render(<DashboardPage />);
    expect(screen.getByText("No token usage recorded")).toBeInTheDocument();
    expect(screen.getByText("Alpha · 1 – 31 Dec")).toBeInTheDocument();
    expect(screen.queryByTestId("barchart")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Agents" }));
    await userEvent.click(screen.getByRole("button", { name: "Cost" }));
    expect(screen.getByText("No costs recorded")).toBeInTheDocument();
    expect(screen.getByText("2 agents · 1 – 31 Dec")).toBeInTheDocument();
  });
});

describe("DashboardPage sections", () => {
  it("shows the current team with direct links to the squad and agent", () => {
    render(<DashboardPage />);
    expect(screen.getByRole("link", { name: "Alpha" })).toHaveAttribute("href", "/squads/sq1");
    expect(screen.getByRole("link", { name: "coder, Running" })).toHaveAttribute("href", "/squads/sq1/agents/ag1");
  });

  it("offers one provider action for admins with existing agents, and removes it after connection", () => {
    env.dashboard = { ...adminDashboard, providers: [] };
    const { rerender } = render(<DashboardPage />);
    const setup = screen.getByRole("link", { name: "Connect provider" });
    expect(setup).toHaveAttribute("href", "/settings?tab=ai-models");
    expect(screen.getByText(/each of your 2 agents/)).toBeInTheDocument();
    env.dashboard = adminDashboard;
    rerender(<DashboardPage />);
    expect(screen.queryByText("No AI provider connected")).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Manage providers/ })).toHaveAttribute("href", "/settings?tab=ai-models");
  });

  it("directs members to their admin when no provider is registered", () => {
    env.dashboard = { ...memberDashboard, providers: [] };
    render(<DashboardPage />);
    expect(screen.getByText(/Ask a platform admin to connect a provider/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Connect provider" })).not.toBeInTheDocument();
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

  it("S-429: against an API without platform health, AI providers come right after the metric cards", () => {
    render(<DashboardPage />);
    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(headings.indexOf("AI providers")).toBe(0);
    expect(headings.slice(1)).toEqual(["Alpha", "Daily usage"]);
    const metrics = document.querySelector(".metric-grid, .card.metric") as HTMLElement;
    const providers = screen.getByRole("heading", { level: 2, name: "AI providers" });
    expect(metrics.compareDocumentPosition(providers) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("S-399: the Resources section is gone", () => {
    render(<DashboardPage />);
    expect(screen.queryByText("deploy-skill")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Resources" })).not.toBeInTheDocument();
  });

  it("prioritizes initial setup over an empty team and a duplicate provider action", () => {
    env.dashboard = { scope: "member", squads: [], providers: [], resources: [] };
    render(<DashboardPage />);
    expect(screen.getByText("Set up your first agent")).toBeInTheDocument();
    expect(screen.queryByText("No AI provider connected")).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Team overview" })).not.toBeInTheDocument();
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

  it("sparse squads and providers degrade gracefully", () => {
    env.dashboard = {
      scope: "member",
      squads: [{ id: "sq9", name: "Sparse" }],
      providers: [{ id: "p9", name: "Bare", kind: "other" }],
      resources: [],
    };
    render(<DashboardPage />);
    const tile = screen.getByText("Bare").closest(".provider-tile") as HTMLElement;
    expect(tile).toHaveTextContent("inactive · $0.00");
    // No error agents → the Agents card does not ask for attention.
    const agents = screen.getByText("Agents", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(agents).not.toHaveClass("attention");
    expect(agents).toHaveTextContent("0 running");
    expect(agents).not.toHaveTextContent("0 in error");
  });
});

const healthPayload = {
  scope: "all",
  checked_at: new Date(Date.now() - 20_000).toISOString(),
  services: [
    { id: "control-plane", status: "healthy", version: "0.2.550", copies_ready: 1, copies_desired: 1, restarts: 0, up_since: new Date(Date.now() - 2 * 3600_000 - 14 * 60_000).toISOString() },
    { id: "browser", status: "degraded", version: "0.2.540", copies_ready: 1, copies_desired: 2, restarts: 4, last_restart_at: new Date(Date.now() - 40 * 60_000).toISOString() },
    { id: "operator", status: "healthy", version: "0.2.550", copies_ready: 1, copies_desired: 1, restarts: 0 },
  ],
  storage: { database_bytes: 1.24 * 1024 ** 3, memory_bytes: 412 * 1024 ** 2, memories: 48210, memories_estimated: true },
  users: { total: 8, active: 3, window_minutes: 15 },
  attention: { access_requests: 1, undelivered_messages: 19 },
  recent_errors: {
    window_hours: 24,
    count: 2,
    capped: false,
    items: [
      { id: "e1", timestamp: new Date(Date.now() - 12 * 60_000).toISOString(), action: "llm.failure", squad_name: "Alpha", agent_name: "coder" },
      { id: "e2", timestamp: new Date(Date.now() - 3 * 3600_000).toISOString(), action: "llm.upstream_auth_alert", squad_name: "Alpha" },
    ],
  },
  budget: { monthly_budget_usd: 600, mtd_cost: 324.6 },
};

describe("DashboardPage platform health (S-431)", () => {
  const blockedDashboard = {
    ...adminDashboard,
    squads: [{ ...memberDashboard.squads[0], task_counts: { todo: 2, blocked: 2 } }],
  };

  it("an admin sees the sections in the board's order", () => {
    env.dashboard = blockedDashboard;
    env.health = healthPayload;
    render(<DashboardPage />);
    const headings = screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent);
    expect(headings).toEqual(["Needs attention", "AI providers", "Alpha", "Daily usage", "Platform services", "Storage", "Recent errors"]);
  });

  it("Users counts who was active in the last 15 minutes", () => {
    env.dashboard = adminDashboard;
    env.health = healthPayload;
    render(<DashboardPage />);
    const users = screen.getByText("Users", { selector: ".metric-label" }).closest(".metric") as HTMLElement;
    expect(users.querySelector(".metric-value")).toHaveTextContent("8");
    expect(users).toHaveTextContent("3 active in the last 15 min");
  });

  it("Needs attention links each count to its list; non-zero counts take a tone", () => {
    env.dashboard = blockedDashboard;
    env.health = healthPayload;
    env.budgets = { platform: { platform_monthly_limit_usd: null, platform_mtd_cost: 0 }, users: [
      { user_id: "u1", monthly_budget_usd: 10, mtd_cost: 9 },
      { user_id: "u2", monthly_budget_usd: 10, mtd_cost: 1 },
      { user_id: "u3", monthly_budget_usd: null, mtd_cost: 50 },
    ] };
    render(<DashboardPage />);
    const blocked = screen.getByRole("link", { name: "Blocked tasks: 2" });
    expect(blocked).toHaveClass("attention-tile", "is-bad");
    expect(screen.getByRole("link", { name: "Agents in error: 1" })).toHaveAttribute("href", "/agents?status=error");
    expect(screen.getByRole("link", { name: "Access requests waiting for you: 1" })).toHaveAttribute("href", "/settings?tab=permissions");
    expect(screen.getByRole("link", { name: "Users over 80% of their budget: 1" })).toHaveClass("is-warn");
    const undelivered = screen.getByRole("link", { name: "Undelivered messages: 19" });
    expect(undelivered).toHaveAttribute("href", "/settings?tab=diagnostics");
  });

  it("Platform services read in plain words, with no Kubernetes terms", () => {
    env.dashboard = adminDashboard;
    env.health = healthPayload;
    render(<DashboardPage />);
    const section = screen.getByRole("heading", { level: 2, name: "Platform services" }).closest("section") as HTMLElement;
    expect(section).toHaveTextContent(/2 of 3 healthy · checked \d+ seconds ago/);
    const rows = section.querySelectorAll("tbody tr");
    expect(rows[0]).toHaveTextContent("Control planeAPI and scheduler");
    expect(rows[0]).toHaveTextContent("Healthy");
    expect(rows[0]).toHaveTextContent("2 h 14 min");
    expect(rows[1]).toHaveTextContent("Degraded1 of 2 copies up");
    expect(rows[1].querySelector(".service-uptime")).toHaveClass("is-restarted");
    expect(rows[1]).toHaveTextContent("Restarted 40 min ago · 4 restarts");
    expect(rows[2]).toHaveTextContent("Platform operatorStarts, stops and updates agents");
    expect(section.textContent).not.toMatch(/pod|replica|deployment|namespace/i);
  });

  it("Storage shows the database and agent memory", () => {
    env.dashboard = adminDashboard;
    env.health = healthPayload;
    render(<DashboardPage />);
    const card = screen.getByRole("heading", { level: 2, name: "Storage" }).closest("section") as HTMLElement;
    expect(card).toHaveTextContent("Platform-wide");
    expect(card).toHaveTextContent("Database1.2 GB");
    expect(card).toHaveTextContent("Agent memory412 MBAbout 48,210 memories");
  });

  it("Recent errors are red, plain and link to the audit trail for admins", () => {
    env.dashboard = adminDashboard;
    env.health = healthPayload;
    render(<DashboardPage />);
    const section = screen.getByRole("heading", { level: 2, name: "Recent errors" }).closest("section") as HTMLElement;
    expect(section).toHaveClass("has-errors");
    expect(section.querySelector(".recent-errors-count")).toHaveTextContent("2 in the last 24 hours");
    const rows = section.querySelectorAll("tbody tr");
    expect(rows[0]).toHaveTextContent("12 min ago");
    expect(rows[0]).toHaveTextContent("A model call failed");
    expect(rows[0]).toHaveTextContent("coder · Alpha");
    expect(rows[0]).toHaveTextContent("LLM gateway");
    expect(rows[1]).toHaveTextContent("A provider rejected its API key");
    expect(screen.getByRole("link", { name: "Open the audit trail →" })).toHaveAttribute("href", "/audit");
  });

  it("a member: no Users card, no admin tiles or audit link, their own budget and pace", () => {
    env.health = {
      ...healthPayload,
      scope: "personal",
      users: undefined,
      attention: { access_requests: 0 },
      recent_errors: { window_hours: 24, count: 0, capped: false, items: [] },
    };
    render(<DashboardPage />);
    expect(screen.queryByText("Users", { selector: ".metric-label" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Undelivered messages/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Your budget is over 80% used: 0" })).not.toHaveClass("is-warn");
    expect(screen.getByText("In your squads")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Platform services" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Storage" })).toBeInTheDocument();
    expect(screen.getByText("No errors in the last 24 hours.")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open the audit trail →" })).not.toBeInTheDocument();
    const limit = screen.getByText("Cost", { selector: ".metric-label" }).closest(".metric")!.querySelector(".metric-limit") as HTMLElement;
    expect(limit).toHaveTextContent(/^54% of your \$600 monthly budget · on pace for \$\d/);
  });
});
