import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { DashboardSquad } from "../../lib/dashboard";
import { chooseOption } from "../../test/select";
import { TeamOverview } from "./TeamOverview";

const team: DashboardSquad = {
  id: "production",
  name: "Production Team",
  agents: [
    { id: "be", squad_id: "production", name: "Backend Engineer", status: "busy" },
    { id: "pm", squad_id: "production", name: "Project Manager", status: "idle" },
    { id: "me", squad_id: "production", name: "Mobile Engineer", status: "blocked" },
    { id: "ops", squad_id: "production", name: "Operations", status: "paused" },
  ],
};

describe("Dashboard team overview", () => {
  it("links the squad and lists agents in squad order with their current statuses", () => {
    render(<TeamOverview squads={[team]} />);
    expect(screen.getByRole("link", { name: "Production Team" })).toHaveAttribute("href", "/squads/production");
    expect(screen.getByText("4 agents")).toBeInTheDocument();
    const roster = within(screen.getByRole("list", { name: "Agents in Production Team" }));
    const links = roster.getAllByRole("link");
    expect(links).toHaveLength(4);
    expect(links[0]).toHaveAccessibleName("Backend Engineer, Running");
    expect(links[0]).toHaveAttribute("href", "/squads/production/agents/be");
    expect(links[1]).toHaveAccessibleName("Project Manager, Idle");
    expect(links[2]).toHaveAccessibleName("Mobile Engineer, Blocked");
    expect(links[3]).toHaveAccessibleName("Operations, Paused");
  });

  it("keeps the selected squad across polls and falls back when it leaves scope", async () => {
    const other = { id: "test", name: "Test Team" };
    const { rerender } = render(<TeamOverview squads={[team, other]} />);
    await chooseOption(screen.getByRole("combobox", { name: "Dashboard squad" }), "test");
    rerender(<TeamOverview squads={[team, { ...other }]} />);
    expect(screen.getByRole("link", { name: "Open Test Team, 0 agents" })).toHaveAttribute("href", "/squads/test");
    expect(screen.getByText("No agents in this squad yet.")).toBeInTheDocument();
    expect(screen.queryByText("Backend Engineer")).toBeNull();
    rerender(<TeamOverview squads={[team]} />);
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getByText("Backend Engineer")).toBeInTheDocument();
  });
});
