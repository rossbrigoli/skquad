// S-400: Cost management page. Covers 2-decimal money, the series list
// beside the daily chart (idle series included), the admin-only Resource
// usage section (heatmap with full names and the ranked table), and the
// admin-only Budget tab.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  role: "platform_admin",
  summary: null as unknown,
  metering: null as unknown,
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
    return { data: env.metering, loading: false, error: "", refresh: vi.fn() };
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
    { resource_id: "gh", agent_id: "a1", agent_name: "Sherlock", squad_name: "Engineering", calls: 12, cost: 0.6 },
    { resource_id: "br", agent_id: "a2", agent_name: "Groot", squad_name: "Ops", calls: 3, cost: 0 },
  ],
};

beforeEach(() => {
  env.role = "platform_admin";
  env.summary = summary;
  env.metering = metering;
  env.meteringPaths = [];
});

describe("Cost management", () => {
  it("shows money to 2 decimals", async () => {
    render(<CostsPage />);
    const total = (await screen.findByText("Total cost")).closest(".metric") as HTMLElement;
    expect(total).toHaveTextContent("USD 12.35");
    expect(screen.getByText("Month to date").closest(".metric")).toHaveTextContent("USD 1.23");
  });

  it("lists every series beside the daily chart, idle ones too", async () => {
    render(<CostsPage />);
    const list = await screen.findByRole("list", { name: "Series totals" });
    const items = within(list).getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual(["EngineeringUSD 1.23", "Idle Squad—"]);
  });

  it("shows resource usage by agent with full names, and a ranked table", async () => {
    render(<CostsPage />);
    await screen.findByRole("heading", { name: "Resource usage" });
    expect(env.meteringPaths.some((p) => p.includes("include=agents"))).toBe(true);

    const heatmap = screen.getByRole("table", { name: /Calls per agent and resource/ });
    expect(within(heatmap).getByRole("columnheader", { name: /GitHub Enterprise API\s*REST API/ })).toBeInTheDocument();
    expect(within(heatmap).getByRole("columnheader", { name: /Web Browser\s*MCP server/ })).toBeInTheDocument();
    expect(within(heatmap).getByRole("rowheader", { name: /Sherlock\s*Engineering/ })).toBeInTheDocument();
    expect(within(heatmap).getByTitle("Sherlock → GitHub Enterprise API: 12 calls")).toHaveClass("heat-5");

    const rank = screen.getAllByRole("table").find((t) => t.classList.contains("resource-rank-table")) as HTMLElement;
    const rows = within(rank).getAllByRole("row").slice(1);
    expect(rows[0]).toHaveTextContent("GitHub Enterprise API");
    expect(rows[0]).toHaveTextContent("REST API");
    expect(rows[0]).toHaveTextContent("12");
    expect(rows[0]).toHaveTextContent("Per call");
    expect(rows[0]).toHaveTextContent("USD 0.60");
    expect(rows[1]).toHaveTextContent("Free");
  });

  it("hides resource usage and the Budget tab from non-admins", async () => {
    env.role = "user";
    render(<CostsPage />);
    await screen.findByText("Total cost");
    expect(screen.queryByRole("heading", { name: "Resource usage" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Budget" })).not.toBeInTheDocument();
  });

  it("opens the Budget tab for admins", async () => {
    const user = userEvent.setup();
    render(<CostsPage />);
    await user.click(await screen.findByRole("button", { name: "Budget" }));
    expect(screen.getByTestId("budget-panel")).toBeInTheDocument();
  });
});
