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
  paths: [] as string[],
  apiPost: null as unknown as import("vitest").Mock<(...args: unknown[]) => Promise<unknown>>,
  refresh: null as unknown as import("vitest").Mock<() => void>,
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "me", role: "member" } }),
}));

vi.mock("../../lib/api", () => ({
  apiPost: (...args: unknown[]) => env.apiPost(...args),
}));

// S-476: the create dialog is stubbed; AgentForm has its own tests.
vi.mock("../../components/AgentForm", () => ({
  AgentFormModal: (p: {
    title: string;
    access: { status: string };
    agents: { name: string }[];
    draft?: { name: string };
    onSaveDraft: (v: unknown) => void;
    onSubmit: (v: unknown) => Promise<void>;
    onClose: () => void;
  }) => (
    <div role="dialog" aria-label={p.title}>
      {p.access.status === "loading" ? "loading models" : "models ready"}
      {p.agents.map((agent) => agent.name).join(", ")}
      {p.draft?.name}
      <button type="button" onClick={() => void p.onSubmit({ name: "new-one" })}>
        Create
      </button>
      <button type="button" onClick={p.onClose}>
        Cancel
      </button>
    </div>
  ),
}));

vi.mock("next/link", () => ({
  default: ({ children, ...props }: React.ComponentProps<"a"> & { prefetch?: boolean }) => {
    delete props.prefetch;
    return <a {...props}>{children}</a>;
  },
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    let data: unknown = null;
    if (path === "/squads/s2/agents") data = [{ id: "a4", name: "scout", squad_id: "s2" }];
    if (path === "/models/me") data = [];
    if (path === "/dashboard") data = env.dashboard;
    if (path.startsWith("/dashboard/usage")) data = env.usage;
    return { data, loading: false, error: path === "/dashboard" ? env.error : "", refresh: env.refresh };
  },
}));

import AgentsPage from "./page";
import { agentDraftKey, agentFormInitials, readAgentDraft, writeAgentDraft } from "../../lib/agentDraft";
import { chooseOption } from "../../test/select";

const dashboard = {
  scope: "owned",
  providers: [],
  resources: [],
  squads: [
    {
      id: "s2",
      name: "Research",
      owner_id: "me",
      owner_name: "Ada",
      agents: [{ id: "a4", squad_id: "s2", name: "scout", role: "Market research", status: "busy", model: "opus" }],
    },
    {
      id: "s1",
      name: "Platform",
      owner_id: "me",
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
  env.paths = [];
  env.apiPost = vi.fn().mockResolvedValue({});
  env.refresh = vi.fn();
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

  it("S-476: each squad section has a New agent button that creates the agent in that squad", async () => {
    const draftKey = agentDraftKey("me", "s2");
    writeAgentDraft(draftKey, { ...agentFormInitials(), name: "pending-agent" });
    render(<AgentsPage />);
    // Nothing for the dialog is fetched until it opens.
    expect(env.paths).not.toContain("/models/me");
    expect(env.paths).not.toContain("/squads/s2/agents");
    const research = within(screen.getByRole("region", { name: "Research" }));
    await userEvent.click(research.getByRole("button", { name: "New agent in Research" }));
    const dialog = screen.getByRole("dialog", { name: "New agent in Research" });
    expect(dialog).toHaveTextContent("models ready");
    expect(dialog).toHaveTextContent("pending-agent");
    expect(dialog).toHaveTextContent("scout");
    expect(env.paths).toContain("/models/me");
    expect(env.paths).toContain("/agent-flavors");
    await userEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(env.apiPost).toHaveBeenCalledWith("/squads/s2/agents", "tok", { name: "new-one" });
    expect(env.refresh).toHaveBeenCalled();
    expect(readAgentDraft(draftKey)).toBeUndefined();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("only offers creation in squads owned by the signed-in user", () => {
    const [research, platform] = dashboard.squads;
    env.dashboard = { ...dashboard, squads: [{ ...research, owner_id: "someone-else" }, platform] };
    render(<AgentsPage />);
    expect(screen.queryByRole("button", { name: "New agent in Research" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New agent in Platform" })).toBeEnabled();
  });

  it("S-476: closing the dialog creates nothing", async () => {
    render(<AgentsPage />);
    await userEvent.click(screen.getByRole("button", { name: "New agent in Platform" }));
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });
});
