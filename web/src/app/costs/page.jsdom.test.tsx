// S-400: Cost management page. Covers 2-decimal money, the series list
// beside the daily chart (idle series included), the admin-only Resource
// usage section (heatmap with full names and the ranked table), and the
// admin-only Budget tab. S-416: the Costs board layout (range button,
// three cards, legend head and shares, calls bars).
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiGet } from "../../lib/api";

const env = vi.hoisted(() => ({
  role: "platform_admin",
  summary: null as unknown,
  metering: null as unknown,
  budgets: null as unknown,
  meteringPaths: [] as string[],
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({ token: "tok", authed: true, user: { id: "u1", role: env.role }, mode: "token" }),
}));

vi.mock("../../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../../lib/api")>();
  return { ...mod, apiGet: vi.fn(async () => env.summary) };
});

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.meteringPaths.push(path);
    const data = path === "/admin/budgets" ? env.budgets : path === "" ? null : env.metering;
    return { data, loading: false, error: "", refresh: vi.fn() };
  },
}));

vi.mock("../../components/AuthGate", () => ({
  AuthGate: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/AppShell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/AdminBudgetPanel", () => ({
  AdminBudgetPanel: () => <div data-testid="budget-panel" />,
}));

import CostsPage from "./page";

const days = ["2026-12-12", "2026-12-13"];
const point = (day: string, cost: number) => ({ day, input_tokens: 0, output_tokens: 0, tokens: 0, cost });

const summary = {
  scope: "all",
  currency: "USD",
  days,
  mtd_start: "2026-12-01",
  total_cost: 12.3456,
  mtd_cost: 1.2345,
  running_cost: 1.2345,
  range: { from: "2026-12-01", to: "2026-12-31", cost: 1.2345 },
  last7_cost: 0.7,
  by_squad: [
    { id: "s1", name: "Engineering", points: [point(days[0], 0.5), point(days[1], 0.7345)] },
    { id: "s2", name: "Idle Squad", points: [point(days[0], 0), point(days[1], 0)] },
  ],
  by_agent: [],
  by_model: [],
  by_provider: [],
};

const metering = {
  rows: [
    { resource_id: "gh", resource_type: "rest", name: "GitHub Enterprise API", metered: true, calls: 12, cost: 0.6, currency: "USD" },
    { resource_id: "br", resource_type: "mcp", name: "Web Browser", metered: false, calls: 3, cost: 0, currency: "USD" },
  ],
  agents: [
    { resource_id: "gh", agent_id: "a1", agent_name: "Ada", squad_name: "Engineering", calls: 12, cost: 0.6 },
    { resource_id: "br", agent_id: "a2", agent_name: "Bob", squad_name: "Ops", calls: 3, cost: 0 },
  ],
};

beforeEach(() => {
  // 13 Dec 2026: 13 of 31 days into the month.
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-13T12:00:00Z"));
  env.role = "platform_admin";
  env.summary = summary;
  env.metering = metering;
  env.budgets = { platform: { platform_monthly_limit_usd: 1000, platform_mtd_cost: 412.8 }, users: [] };
  env.meteringPaths = [];
  vi.mocked(apiGet).mockClear();
});

afterEach(() => {
  vi.useRealTimers();
});

function card(label: string): HTMLElement {
  return screen.getByText(label).closest(".metric") as HTMLElement;
}

describe("Cost management", () => {
  it("shows this month so far, the projection and the platform limit", async () => {
    render(<CostsPage />);
    await screen.findByText("December to date");
    expect(card("December to date")).toHaveTextContent("$1.23");
    expect(card("December to date")).toHaveTextContent("13 of 31 days · whole platform");
    // $1.2345 + $0.10 a day for the 18 days left.
    expect(card("Projected for December")).toHaveTextContent("$3");
    expect(card("Projected for December")).toHaveTextContent("at the last 7 days' rate");
    expect(card("Platform limit")).toHaveTextContent("$1,000");
    expect(card("Platform limit")).toHaveTextContent("$587.20 left · projection is within the limit");
    expect(screen.queryByText("Total cost")).not.toBeInTheDocument();
  });

  it("asks for the picked range and labels the card with it", async () => {
    const user = userEvent.setup();
    render(<CostsPage />);
    await screen.findByText("December to date");
    expect(vi.mocked(apiGet).mock.calls.at(-1)?.[0]).toBe("/costs/summary?days=30&from=2026-12-01&to=2026-12-31");
    env.summary = { ...summary, range: { from: "2026-11-01", to: "2026-11-30", cost: 9.5 } };
    await user.click(screen.getByRole("button", { name: /^Cost range:/ }));
    await user.click(screen.getByRole("button", { name: "Last month" }));
    const aside = await screen.findByText("1 – 30 Nov");
    expect(vi.mocked(apiGet).mock.calls.at(-1)?.[0]).toBe("/costs/summary?days=30&from=2026-11-01&to=2026-11-30");
    const rangeCard = aside.closest(".metric") as HTMLElement;
    expect(within(rangeCard).getByText("Cost")).toHaveClass("metric-label");
    expect(rangeCard).toHaveTextContent("$9.50");
    expect(rangeCard).toHaveTextContent("30 days · whole platform");
    // S-426: resource usage follows the same range.
    expect(env.meteringPaths.at(-1)).toBe(
      "/metering/resources?since=2026-11-01T00%3A00%3A00Z&until=2026-12-01T00%3A00%3A00Z&include=agents",
    );
    expect(screen.getByText(/each resource, 1 – 30 Nov\./)).toBeInTheDocument();
  });

  it("lists every series beside the daily chart with its share, idle ones too", async () => {
    render(<CostsPage />);
    const list = await screen.findByRole("list", { name: "Series totals" });
    const items = within(list).getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["Engineering100%$1.23", "Idle Squad—"]);
    expect(screen.getByText("All 2 squads")).toBeInTheDocument();
    expect(screen.getByText("2 days")).toBeInTheDocument();
    expect(screen.getByRole("group", { name: "Group by" })).toBeInTheDocument();
  });

  it("shows resource usage by agent, and a ranked table", async () => {
    render(<CostsPage />);
    await screen.findByRole("heading", { name: "Resource usage" });
    expect(screen.getByText(/Stronger shades mean more calls/)).toBeInTheDocument();
    expect(env.meteringPaths.some((p) => p.includes("include=agents"))).toBe(true);

    const heatmap = screen.getByRole("table", { name: /Calls per agent and resource/ });
    expect(within(heatmap).getByRole("columnheader", { name: "GitHub Enterprise API" })).toHaveAttribute(
      "title",
      "GitHub Enterprise API · REST API",
    );
    expect(within(heatmap).getByRole("rowheader", { name: "Ada" })).toHaveAttribute("title", "Ada · Engineering");
    expect(within(heatmap).getByTitle("Ada → GitHub Enterprise API: 12 calls")).toHaveClass("heat-5");

    const rank = screen.getAllByRole("table").find((t) => t.classList.contains("resource-rank-table")) as HTMLElement;
    const rows = within(rank).getAllByRole("row").slice(1);
    expect(rows[0]).toHaveTextContent("GitHub Enterprise API");
    expect(rows[0]).toHaveTextContent("REST API");
    expect(rows[0]).toHaveTextContent("12");
    expect(rows[0]).toHaveTextContent("1 agent");
    expect(rows[0]).toHaveTextContent("$0.05 / call");
    expect(rows[0]).toHaveTextContent("$0.60");
    expect(rows[1]).toHaveTextContent("Not metered");
  });

  it("shows non-admins their own budget, without resource usage or the Budget tab", async () => {
    env.role = "user";
    env.summary = { ...summary, scope: "personal", budget: { user_id: "u1", monthly_budget_usd: 50, mtd_cost: 1.2345, remaining_usd: 48.77, over_budget: false } };
    render(<CostsPage />);
    await screen.findByText("December to date");
    expect(card("December to date")).toHaveTextContent("your squads");
    expect(card("My monthly budget")).toHaveTextContent("$50");
    expect(card("My monthly budget")).toHaveTextContent("$48.77 left");
    expect(env.meteringPaths).not.toContain("/admin/budgets");
    expect(screen.queryByRole("heading", { name: "Resource usage" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Budget" })).not.toBeInTheDocument();
  });

  it("opens the Budget tab for admins, without the range button", async () => {
    const user = userEvent.setup();
    render(<CostsPage />);
    await user.click(await screen.findByRole("button", { name: "Budget" }));
    expect(screen.getByTestId("budget-panel")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Cost range:/ })).not.toBeInTheDocument();
  });
});
