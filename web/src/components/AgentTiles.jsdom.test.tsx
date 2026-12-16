import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import type { Agent } from "../lib/api";
import { AgentTilesGrid } from "./AgentTiles";

it("keeps squad order and describes setup only for agents that need it", () => {
  const agents: Agent[] = [
    { id: "me", name: "Mobile Engineer", squad_id: "team", status: "idle" },
    { id: "be", name: "Backend Engineer", squad_id: "team", status: "idle", ai_model_id: "model", identity_id: "id" },
  ];
  render(<AgentTilesGrid agents={agents} />);
  const links = screen.getAllByRole("link");
  expect(links).toHaveLength(2);
  expect(links[0]).toHaveAttribute("href", "/squads/team/agents/me");
  expect(links[0]).toHaveAccessibleDescription("Setup needed");
  expect(links[1]).toHaveAccessibleName("Backend Engineer, idle");
  expect(links[1]).toHaveAttribute("href", "/squads/team/agents/be");
  expect(links[1]).not.toHaveAttribute("aria-describedby");
});
