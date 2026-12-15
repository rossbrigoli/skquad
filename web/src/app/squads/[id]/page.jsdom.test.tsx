// S-189: jsdom behaviour tests for the Squad cockpit page (Overview).
// Covers metric-tile derivation (busy/idle/error agents, running vs
// stalled leases, done counts), the stalled section, the delete-squad
// confirm flow (apiDelete + redirect), and the new-agent modal submit.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  squad: null as Record<string, unknown> | null,
  agents: [] as unknown[],
  tasks: [] as unknown[],
  metering: null as unknown,
  meteringError: "",
  meteringLoading: false,
  audit: [] as unknown[],
  paths: [] as string[],
  apiPost: vi.fn(),
  apiDelete: vi.fn(),
  push: vi.fn(),
  refresh: vi.fn(),
  modelsNull: false,
}));

vi.mock("next/link", () => ({
  default: ({ href, className, children }: { href: string; className?: string; children: React.ReactNode }) => (
    <a href={href} className={className}>{children}</a>
  ),
}));

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
  useParams: () => ({ id: "sq1" }),
  useRouter: () => ({ push: env.push }),
}));

// The create-agent dialog is exercised by its own suite; here we only need
// its submit callback wiring.
vi.mock("../../../components/AgentForm", () => ({
  AgentFormModal: ({ onSubmit, onClose }: {
    onSubmit: (v: Record<string, unknown>) => Promise<void>;
    onClose: () => void;
  }) => (
    <div role="dialog" aria-label="New agent">
      <button type="button" onClick={() => void onSubmit({ name: "coder" })}>
        modal-submit
      </button>
      <button type="button" onClick={onClose}>
        modal-close
      </button>
    </div>
  ),
}));

vi.mock("../../../lib/auth", () => ({
  useAuth: () => ({ user: { id: "u1" }, token: "tok", mode: "token", logout: vi.fn() }),
}));

vi.mock("../../../lib/api", () => ({
  apiPost: (...args: unknown[]) => env.apiPost(...args),
  apiDelete: (...args: unknown[]) => env.apiDelete(...args),
}));

vi.mock("../../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    let data: unknown = null;
    let error = "";
    let loading = false;
    if (path === "/squads") data = env.squad ? [env.squad] : [];
    if (path.startsWith("/squads/sq1/agents")) data = env.agents;
    if (path.startsWith("/squads/sq1/board")) data = { tasks: env.tasks };
    if (path.startsWith("/squads/sq1/metering")) {
      data = env.metering;
      error = env.meteringError;
      loading = env.meteringLoading;
    }
    if (path.startsWith("/squads/sq1/audit")) data = env.audit;
    if (path === "/models/me") data = env.modelsNull ? null : [];
    return { data, loading, error, refresh: env.refresh };
  },
}));

import SquadCockpitPage from "./page";

const future = new Date(Date.now() + 600_000).toISOString();
const past = new Date(Date.now() - 600_000).toISOString();

beforeEach(() => {
  env.squad = { id: "sq1", name: "Alpha Squad", owner_id: "u1" };
  env.agents = [
    { id: "ag1", squad_id: "sq1", name: "coder", status: "busy", model: "llama-3.3-70b", current_task: { id: "t1", ref: "T-1", title: "running task", status: "in-progress" } },
    { id: "ag2", squad_id: "sq1", name: "reviewer", status: "idle", last_task: { id: "t3", ref: "T-3", title: "done task", status: "done" } },
    { id: "ag3", squad_id: "sq1", name: "broken", status: "error" },
  ];
  env.tasks = [
    { id: "t1", title: "running task", status: "in_progress", assignee_agent_id: "ag1", execution_id: "e1", lease_expires_at: future },
    { id: "t2", title: "stalled task", status: "in_progress", assignee_agent_id: "ag2", execution_id: "e2", lease_expires_at: past },
    { id: "t3", title: "done task", status: "done" },
  ];
  env.metering = { cost: 12.5, currency: "USD" };
  env.meteringLoading = false;
  env.meteringError = "";
  env.audit = [];
  env.paths = [];
  env.apiPost = vi.fn().mockResolvedValue({ id: "ag9", name: "coder" });
  env.apiDelete = vi.fn().mockResolvedValue(undefined);
  env.push = vi.fn();
  env.refresh = vi.fn();
});

function tile(label: string): HTMLElement {
  const tiles = screen
    .getAllByText(label)
    .map((el) => (el.closest(".metric") ?? el.parentElement) as HTMLElement);
  return tiles[0];
}

describe("SquadCockpitPage metrics", () => {
  it("derives agent, WIP and done counts from the loaded data", () => {
    render(<SquadCockpitPage />);
    // Agents tile: 3 total, 1 busy, 1 idle, 1 error suffix.
    const agentsTile = tile("Agents");
    expect(agentsTile).toHaveTextContent("3");
    expect(agentsTile).toHaveTextContent("1 busy");
    expect(agentsTile).toHaveTextContent("1 idle · 1 error");
    // Work in flight counts only live leases; stalled gets its own suffix.
    const wipTile = tile("Work in flight");
    expect(wipTile).toHaveTextContent("1");
    expect(wipTile).toHaveTextContent("1 stalled");
    // Tasks done 1 of 3.
    expect(tile("Tasks done")).toHaveTextContent("1");
    expect(tile("Tasks done")).toHaveTextContent("of 3 total");
  });

  it("shows the stalled section with holder + expired lease, linked to the task", () => {
    render(<SquadCockpitPage />);
    const stalled = screen.getByRole("link", { name: /stalled task/ });
    expect(stalled).toHaveAttribute("href", "/squads/sq1/tasks/t2");
    expect(stalled).toHaveTextContent("last held by reviewer");
  });

  it("hides the stalled section when nothing is stalled", () => {
    env.tasks = [env.tasks[0]];
    render(<SquadCockpitPage />);
    expect(screen.queryByText("Stalled")).not.toBeInTheDocument();
  });

  it("metering error shows the restricted-view hint", () => {
    env.metering = null;
    env.meteringError = "403";
    render(<SquadCockpitPage />);
    expect(tile("Squad spend")).toHaveTextContent("owner and platform admins only");
  });

  it("shows progress until spend arrives, then keeps the cached spend during refresh", () => {
    env.metering = null;
    env.meteringLoading = true;
    const { rerender } = render(<SquadCockpitPage />);
    expect(within(tile("Squad spend")).getByRole("status", { name: "Loading squad spend…" })).toBeInTheDocument();
    env.metering = { cost: 12.5, currency: "USD" };
    rerender(<SquadCockpitPage />);
    expect(tile("Squad spend")).toHaveTextContent("USD 12.5000");
    expect(within(tile("Squad spend")).queryByRole("status")).not.toBeInTheDocument();
  });

  it("S-474: activity names actors and falls back to the roster for an unnamed agent", async () => {
    env.agents = [{ id: "ag1", name: "coder", status: "idle" }];
    env.audit = {
      entries: [
        { id: "a1", actor_type: "agent", actor_id: "ag1", action: "task.complete", resource_type: "task", resource_id: "t1" },
        { id: "a2", actor_type: "user", actor_id: "u-1", actor_display: "Ross", action: "agent.create", resource_type: "agent", resource_id: "ag2" },
        { id: "a3", actor_type: "agent", actor_id: "ag1", action: "llm.metering.ingest", resource_type: "agent", resource_id: "ag1" },
      ],
    } as unknown as unknown[];
    // The feed lives in a collapsed-by-default section — expand it first.
    render(<SquadCockpitPage />);
    await userEvent.click(screen.getByRole("button", { name: /Recent activity/ }));
    const titles = Array.from(document.querySelectorAll(".entity-title")).map((el) => el.textContent);
    expect(titles.some((t) => t?.startsWith("coder "))).toBe(true);
    expect(titles.some((t) => t?.startsWith("Ross "))).toBe(true);
    // The metering row is bookkeeping: only the two real events show.
    expect(titles.filter((t) => /^(coder|Ross) /.test(t ?? ""))).toHaveLength(2);
    expect(document.body.textContent).not.toContain("u-1");
  });

  it("S-474: asks the server for the quiet, paged feed", () => {
    render(<SquadCockpitPage />);
    expect(env.paths).toContain("/squads/sq1/audit?paged=1&quiet=1&limit=30");
  });
  it("stalled task with no assignee reads 'unassigned'", () => {
    env.tasks = [
      { id: "t5", title: "orphan", status: "in_progress", execution_id: "e5", lease_expires_at: past },
    ];
    render(<SquadCockpitPage />);
    expect(screen.getByRole("link", { name: /orphan/ })).toHaveTextContent("last held by unassigned");
  });

  it("healthy roster with a stalled task omits the error suffix", () => {
    env.agents = [{ id: "ag1", name: "coder", status: "idle" }];
    render(<SquadCockpitPage />);
    const wip = screen
      .getAllByText("Work in flight")
      .map((el) => el.closest(".metric") as HTMLElement)[0];
    expect(wip).toHaveTextContent("1 stalled");
    const agentsTile = screen
      .getAllByText("Agents")
      .map((el) => el.closest(".metric") as HTMLElement)[0];
    expect(agentsTile.textContent).not.toContain("error");
  });

  it("null audit and model payloads still render", () => {
    env.audit = null as unknown as unknown[];
    env.modelsNull = true;
    render(<SquadCockpitPage />);
    expect(screen.getByRole("button", { name: "+ New agent" })).toBeInTheDocument();
  });
});

describe("SquadCockpitPage agents section (S-242 shared tile)", () => {
  it("renders the Agents listing with the shared AgentTiles grid component", () => {
    render(<SquadCockpitPage />);
    const grid = document.querySelector(".agent-tile-grid");
    expect(grid).not.toBeNull();
    // Same tile classes the dashboard uses — one reusable component.
    // Scoped to the grid: the stalled-task row also mentions "reviewer".
    const coderTile = within(grid as HTMLElement).getByRole("link", { name: /coder/ });
    expect(coderTile).toHaveClass("agent-tile", "agent-tile--running");
    expect(coderTile).toHaveAttribute("href", "/squads/sq1/agents/ag1");
    // Model + current task lines come from the shared tile.
    expect(coderTile.querySelector(".agent-tile-model")).toHaveTextContent("llama-3.3-70b");
    expect(coderTile.querySelector(".agent-tile-task")).toHaveTextContent("T-1 · running task");
    // Reviewer falls back to last_task; broken agent has neither line.
    const reviewerTile = within(grid as HTMLElement).getByRole("link", { name: /reviewer/ });
    expect(reviewerTile.querySelector(".agent-tile-task")).toHaveTextContent("T-3 · done task");
    const brokenTile = within(grid as HTMLElement).getByRole("link", { name: /broken/ });
    expect(brokenTile.querySelector(".agent-tile-task")).toBeNull();
    expect(brokenTile).toHaveClass("agent-tile--failed");
    // S-242 req 2: no "last 30 days" wording anywhere on the squad page.
    expect(document.body.textContent).not.toContain("last 30 days");
  });
});

// S-304: the delete flow (Danger zone + confirm dialog) moved from the
// Overview tab to the Settings tab; see settings/page.jsdom.test.tsx.
describe("SquadCockpitPage (S-304: no delete affordance on Overview)", () => {
  it("renders no Delete squad button or Danger zone on the Overview tab", () => {
    render(<SquadCockpitPage />);
    expect(screen.queryByRole("button", { name: "Delete squad" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Danger zone" })).not.toBeInTheDocument();
  });
});

describe("SquadCockpitPage layout (S-243)", () => {
  it("has no delete button on the page (it lives in Settings)", () => {
    // S-416: the squad name and tabs come from AppShell's squad header.
    const { container } = render(<SquadCockpitPage />);
    expect(container.querySelector(".btn-danger")).toBeNull();
  });

  it("+ New agent matches the larger list-page button size (no btn-sm)", () => {
    render(<SquadCockpitPage />);
    const btn = screen.getByRole("button", { name: "+ New agent" });
    expect(btn).toHaveClass("btn");
    expect(btn).toHaveClass("btn-primary");
    expect(btn).not.toHaveClass("btn-sm");
  });
});

describe("SquadCockpitPage new-agent modal", () => {
  it("opens, submits through apiPost and refreshes the agent list", async () => {
    const user = userEvent.setup();
    render(<SquadCockpitPage />);
    await user.click(screen.getByRole("button", { name: "+ New agent" }));
    const dialog = screen.getByRole("dialog", { name: "New agent" });
    await user.click(within(dialog).getByRole("button", { name: "modal-submit" }));
    await vi.waitFor(() =>
      expect(env.apiPost).toHaveBeenCalledWith("/squads/sq1/agents", "tok", { name: "coder" }),
    );
    await vi.waitFor(() => expect(env.refresh).toHaveBeenCalled());
    expect(screen.queryByRole("dialog", { name: "New agent" })).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Setup needed");
    expect(screen.getByRole("link", { name: "Connect AI" })).toHaveAttribute("href", "/squads/sq1/agents/ag9?connectModel=1");
    expect(screen.queryByRole("link", { name: "Assign first task" })).not.toBeInTheDocument();
  });

  it("offers a task when creation with a model succeeds before the identity is returned", async () => {
    env.apiPost.mockResolvedValueOnce({ id: "ag9", name: "coder", ai_model_id: "m1" });
    render(<SquadCockpitPage />);
    await userEvent.click(screen.getByRole("button", { name: "+ New agent" }));
    await userEvent.click(screen.getByText("modal-submit"));
    expect(await screen.findByRole("link", { name: "Assign first task" })).toHaveAttribute("href", "/squads/sq1/board?assign=ag9");
    expect(screen.queryByRole("link", { name: "Connect AI" })).not.toBeInTheDocument();
  });

  it("opens from the squad directory and consumes only the setup shortcut", async () => {
    env.tasks = [];
    env.agents = [];
    window.history.replaceState(null, "", "/squads/sq1?newAgent=1&tab=overview");
    render(<SquadCockpitPage />);
    expect(screen.getByRole("heading", { name: "Add your first agent" })).toBeInTheDocument();
    expect(screen.queryByText("Work in flight")).not.toBeInTheDocument();
    await userEvent.click(screen.getByText("modal-close"));
    expect(window.location.search).toBe("?tab=overview");
    window.history.replaceState(null, "", "/");
  });

  it("shows read-only guidance when a different user owns the squad", () => {
    env.agents = [];
    env.squad = { id: "sq1", name: "Alpha Squad", owner_id: "other" };
    render(<SquadCockpitPage />);
    expect(screen.getByText(/squad owner can add/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Add first agent/ })).not.toBeInTheDocument();
  });

  it("closes without submitting", async () => {
    const user = userEvent.setup();
    render(<SquadCockpitPage />);
    await user.click(screen.getByRole("button", { name: "+ New agent" }));
    await user.click(within(screen.getByRole("dialog", { name: "New agent" })).getByRole("button", { name: "modal-close" }));
    expect(screen.queryByRole("dialog", { name: "New agent" })).not.toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });
});
