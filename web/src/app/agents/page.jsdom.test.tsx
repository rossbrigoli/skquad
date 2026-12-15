// S-397: jsdom behaviour tests for the Agents directory: grouping by squad,
// the shared agent cards with month-to-date cost, search, the status
// filter with counts, the squad filter, reset, and the empty states.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  dashboard: null as unknown,
  usage: null as unknown,
  error: "",
}));

vi.mock("next/link", () => ({
  default: ({ href, children, ...rest }: { href: string; children: React.ReactNode }) => (
    <a href={href} {...rest}>
      {children}
    </a>
  ),
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    let data: unknown = null;
    if (path === "/dashboard") data = env.dashboard;
    if (path.startsWith("/dashboard/usage")) data = env.usage;
    return { data, loading: false, error: path === "/dashboard" ? env.error : "", refresh: vi.fn() };
  },
}));

import AgentsPage from "./page";
import { chooseOption } from "../../test/select";

const dashboard = {
  scope: "owned",
  providers: [],
  resources: [],
  squads: [
    {
      id: "s2",
      name: "Research",
      owner_name: "Ada",
      agents: [{ id: "a4", squad_id: "s2", name: "scout", role: "Market research", status: "busy", model: "opus" }],
    },
    {
      id: "s1",
      name: "Platform",
      owner_name: "Ross",
      agents: [
        { id: "a2", squad_id: "s1", name: "reviewer", role: "Pull request review", status: "idle", model: "sonnet" },
        { id: "a1", squad_id: "s1", name: "builder", role: "Release builds", status: "busy", model: "opus" },
        { id: "a3", squad_id: "s1", name: "doctor", role: "CI triage", status: "failed", model: "haiku" },
      ],
    },
  ],
};

const usage = {
  currency: "USD",
  mtd_start: "2026-12-01",
  days: ["2026-11-30", "2026-12-01"],
  by_squad: [],
  by_agent: [
    {
      id: "a1",
      name: "builder",
      points: [
        { day: "2026-11-30", input_tokens: 5, output_tokens: 5, tokens: 10, cost: 3 },
        { day: "2026-12-01", input_tokens: 5, output_tokens: 5, tokens: 10, cost: 1.234 },
      ],
    },
  ],
  providers: [],
};

beforeEach(() => {
  env.dashboard = dashboard;
  env.usage = usage;
  env.error = "";
});

function groupNames() {
  return screen.queryAllByRole("region").map((r) => r.getAttribute("aria-label"));
}

describe("AgentsPage", () => {
  it("lists every agent as a card, grouped by squad, with counts and owners", () => {
    render(<AgentsPage />);
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Agents 4");
    expect(groupNames()).toEqual(["Platform", "Research"]);
    const platform = within(screen.getByRole("region", { name: "Platform" }));
    expect(platform.getByRole("link", { name: "Platform" })).toHaveAttribute("href", "/squads/s1");
    expect(screen.getByRole("region", { name: "Platform" })).toHaveTextContent("3 agents");
    expect(screen.getByRole("region", { name: "Platform" })).toHaveTextContent("Owner: Ross");
    const builder = platform.getByRole("link", { name: /^builder/ });
    expect(builder).toHaveAttribute("href", "/squads/s1/agents/a1");
    expect(builder).toHaveClass("agent-tile");
    expect(builder.querySelector(".agent-tile-cost")).toHaveTextContent("Dec$1.23");
    expect(builder.querySelector(".agent-tile-spark")).not.toBeNull();
  });

  it("keeps usage on reporting cards and shows matches even if filtering hides their manager", async () => {
    const squad = dashboard.squads[1];
    const [reviewer, builder] = squad.agents;
    env.dashboard = { ...dashboard, squads: [{ ...squad, agents: [reviewer, { ...builder, reports_to_agent_id: reviewer.id }] }] };
    render(<AgentsPage />);
    const tree = screen.getByRole("list", { name: "Agent reporting hierarchy" });
    const report = within(tree).getByRole("link", { name: /^builder/ });
    expect(report).toHaveTextContent("Reports to reviewer");
    expect(report).toHaveTextContent("$1.23");
    await userEvent.type(screen.getByRole("searchbox", { name: "Search agents" }), "builder");
    expect(screen.getByRole("link", { name: /^builder/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^reviewer/ })).not.toBeInTheDocument();
  });

  it("uses a neutral hint only when the dashboard omits the model label", () => {
    const squad = dashboard.squads[0];
    const agent = { ...squad.agents[0], id: "a5", name: "writer", model: undefined };
    env.dashboard = { ...dashboard, squads: [{ ...squad, agents: [...squad.agents, agent] }] };
    render(<AgentsPage />);
    const writer = screen.getByRole("link", { name: "writer, running" });
    expect(writer).toHaveAccessibleDescription("Check setup");
    expect(writer).toHaveTextContent("Running");
    expect(screen.getByRole("link", { name: "scout, running" })).not.toHaveTextContent("Check setup");
    expect(screen.queryByText("Setup needed")).not.toBeInTheDocument();
  });

  it("filters by status and shows how many agents each status has", async () => {
    const user = userEvent.setup();
    render(<AgentsPage />);
    const status = within(screen.getByRole("group", { name: "Status" }));
    expect(status.getByRole("button", { name: "All 4" })).toHaveAttribute("aria-pressed", "true");
    expect(status.getByRole("button", { name: "Running 2" })).toBeInTheDocument();
    expect(status.getByRole("button", { name: "Idle 1" })).toBeInTheDocument();
    await user.click(status.getByRole("button", { name: "Error 1" }));
    expect(groupNames()).toEqual(["Platform"]);
    expect(screen.getByRole("link", { name: /^doctor/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^builder/ })).not.toBeInTheDocument();
  });

  it("opens with the status filter from ?status= (S-431 dashboard link)", () => {
    window.history.replaceState(null, "", "/agents?status=error");
    try {
      render(<AgentsPage />);
      const status = within(screen.getByRole("group", { name: "Status" }));
      expect(status.getByRole("button", { name: "Error 1" })).toHaveAttribute("aria-pressed", "true");
      expect(groupNames()).toEqual(["Platform"]);
      expect(screen.queryByRole("link", { name: /^builder/ })).not.toBeInTheDocument();
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("searches by name, role or model and can reset every filter", async () => {
    const user = userEvent.setup();
    render(<AgentsPage />);
    await user.type(screen.getByRole("searchbox", { name: "Search agents" }), "research");
    expect(groupNames()).toEqual(["Research"]);
    expect(screen.getByRole("button", { name: "All 1" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(groupNames()).toEqual(["Platform", "Research"]);
    expect(screen.queryByRole("button", { name: "Clear filter" })).not.toBeInTheDocument();
  });

  it("limits to one squad", async () => {
    render(<AgentsPage />);
    await chooseOption(screen.getByRole("combobox", { name: "Squad" }), "s2");
    expect(groupNames()).toEqual(["Research"]);
  });

  it("says when nothing matches", async () => {
    const user = userEvent.setup();
    render(<AgentsPage />);
    await user.type(screen.getByRole("searchbox", { name: "Search agents" }), "zzz");
    expect(screen.getByText("No agents match")).toBeInTheDocument();
  });

  it("shows the empty state and no toolbar when there are no agents", () => {
    env.dashboard = { ...dashboard, squads: [] };
    render(<AgentsPage />);
    expect(screen.getByText("No agents yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Go to squads" })).toHaveAttribute("href", "/squads");
    expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
  });

  it("renders cards without cost until usage arrives, and surfaces errors", () => {
    env.usage = null;
    env.error = "boom";
    render(<AgentsPage />);
    expect(screen.getByText("boom")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /^builder/ }).querySelector(".agent-tile-cost")).toBeNull();
  });
});
