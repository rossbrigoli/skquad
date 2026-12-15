import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Agent } from "../lib/api";
import { agentHref } from "../lib/menu";
import { AgentTile, AgentTilesGrid } from "./AgentTiles";

function member(id: string, name: string, manager?: string): Agent {
  return { id, name, squad_id: "team", status: "idle", reports_to_agent_id: manager };
}

const manager = member("pm", "Project Manager");
const backend = member("be", "Backend Engineer", "pm");
const mobile = member("me", "Mobile Engineer", "pm");

describe("Agent reporting hierarchy", () => {
  it("puts a manager above their reports in input order and retains the setup description", () => {
    render(<AgentTilesGrid agents={[mobile, manager, backend]} />);
    const hierarchy = screen.getByRole("list", { name: "Agent reporting hierarchy" });
    const links = within(hierarchy).getAllByRole("link");
    expect(links.map((link) => link.getAttribute("href"))).toEqual([
      "/squads/team/agents/pm",
      "/squads/team/agents/me",
      "/squads/team/agents/be",
    ]);
    expect(links[0]).toHaveAccessibleDescription("Setup needed 2 direct reports");
    const reports = screen.getByRole("list", { name: "Direct reports to Project Manager" });
    expect(within(reports).getAllByRole("link")).toHaveLength(2);
    expect(links[2]).toHaveAccessibleName("Backend Engineer, idle");
    expect(links[2]).toHaveAccessibleDescription("Setup needed Reports to Project Manager");
  });

  it("nests multiple levels, separates independent teams and keeps unrelated agents in the grid", () => {
    const tester = member("qa", "QA", "be");
    const research = member("lead", "Research Lead");
    const writer = member("writer", "Writer", "lead");
    const analyst = member("data", "Analyst");
    render(<AgentTilesGrid agents={[tester, backend, manager, research, analyst, writer]} />);
    const reports = within(screen.getByRole("list", { name: "Direct reports to Project Manager" }));
    const nested = reports.getByRole("list", { name: "Direct reports to Backend Engineer" });
    expect(within(nested).getByRole("link", { name: /QA/ })).toHaveAccessibleDescription(/Reports to Backend Engineer/);
    expect(reports.getByRole("link", { name: /Backend Engineer/ })).toHaveTextContent("1 direct report");
    expect(reports.queryByRole("link", { name: /Writer/ })).toBeNull();
    expect(screen.getByRole("link", { name: /Writer/ })).toHaveAccessibleDescription(/Reports to Research Lead/);
    expect(screen.getByRole("link", { name: /Analyst/ }).parentElement).toHaveClass("agent-tile-grid");
    expect(screen.getAllByRole("link")).toHaveLength(6);
  });

  it("keeps disconnected and invalid links visible without inventing managers or recursing", () => {
    const agents = [
      member("one", "First", "two"),
      member("two", "Second", "one"),
      member("self", "Self", "self"),
      member("foreign", "Foreign", "pm"),
      { ...manager, squad_id: "other" },
      member("filtered", "Filtered", "hidden"),
    ];
    render(<AgentTilesGrid agents={agents} />);
    expect(screen.queryByRole("list")).toBeNull();
    expect(screen.getAllByRole("link")).toHaveLength(agents.length);
    expect(screen.queryByText(/Reports to/)).toBeNull();
  });

  it("keeps directory-specific card details inside a hierarchy", () => {
    render(
      <AgentTilesGrid
        agents={[manager, backend]}
        renderTile={(agent, reporting) => (
          <AgentTile agent={agent} reporting={reporting} href={agentHref(agent.squad_id, agent.id)} costLabel="USD 1.25" />
        )}
      />,
    );
    const report = screen.getByRole("link", { name: /Backend Engineer/ });
    expect(report).toHaveTextContent("USD 1.25");
    expect(report).toHaveAccessibleDescription("Reports to Project Manager");
    expect(screen.queryByText("Setup needed")).toBeNull();
  });
});
