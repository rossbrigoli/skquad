// S-211 items 5–7: agent tiles — robot icon, name, role, status;
// running → pulsing halo class, failed/error → red outline class.
// Node-env static render, same pattern as ToolTiles.test.tsx.
import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { AgentTile, AgentTilesGrid, agentTaskLine, agentTileClass } from "./AgentTiles";
import type { Agent } from "../lib/api";

const agents: Agent[] = [
  { id: "a1", squad_id: "s1", name: "Ross", role: "architect", status: "busy" },
  { id: "a2", squad_id: "s1", name: "Breaker", role: "chaos", status: "failed" },
  { id: "a3", squad_id: "s1", name: "Sleeper", role: "", status: "idle" },
  { id: "a4", squad_id: "s1", name: "Errored", role: "qa", status: "error" },
  { id: "a5", squad_id: "s1", name: "Paused", role: "ops", status: "paused" },
];

describe("agentTileClass (S-211)", () => {
  it("running agents get the halo modifier", () => {
    expect(agentTileClass("running")).toBe("agent-tile agent-tile--running");
  });

  it("failed/error agents get the red-outline modifier", () => {
    expect(agentTileClass("error")).toBe("agent-tile agent-tile--failed");
  });

  it("idle/paused tiles carry no state modifier", () => {
    expect(agentTileClass("idle")).toBe("agent-tile");
    expect(agentTileClass("paused")).toBe("agent-tile");
  });

  it("S-242: variant appends a contextual modifier class", () => {
    expect(agentTileClass("idle", "dashboard")).toBe("agent-tile agent-tile--dashboard");
    expect(agentTileClass("running", "dashboard")).toBe("agent-tile agent-tile--dashboard agent-tile--running");
  });
});

describe("agentTaskLine (S-242)", () => {
  it("prefers current_task over last_task", () => {
    const line = agentTaskLine({
      current_task: { id: "t2", ref: "S-102", title: "Fix the login bug" },
      last_task: { id: "t1", ref: "S-101", title: "Old work" },
    });
    expect(line).toBe("S-102 · Fix the login bug");
  });

  it("falls back to last_task when nothing is running", () => {
    const line = agentTaskLine({ last_task: { id: "t1", ref: "S-7", title: "Ship tiles" } });
    expect(line).toBe("S-7 · Ship tiles");
  });

  it("falls back to a short id prefix when no ref is set", () => {
    const line = agentTaskLine({ last_task: { id: "abcdef123456", title: "No ref here" } });
    expect(line).toBe("abcdef12 · No ref here");
  });

  it("renders just the ref when the title is blank", () => {
    expect(agentTaskLine({ current_task: { id: "t9", ref: "S-9" } })).toBe("S-9");
  });

  it("returns null when neither task exists", () => {
    expect(agentTaskLine({})).toBeNull();
    expect(agentTaskLine({ current_task: null, last_task: null })).toBeNull();
  });
});

describe("AgentTilesGrid (S-211)", () => {
  const html = renderToStaticMarkup(createElement(AgentTilesGrid, { agents }));

// tileClassFor extracts the class attribute of the anchor linking to an
// agent's detail page (class precedes href in the rendered markup).
function tileClassFor(markup: string, agentId: string): string {
  const m = markup.match(new RegExp(`<a class="([^"]+)"[^>]*href="/squads/s1/agents/${agentId}"`));
  return m ? m[1] : "";
}

  it("renders one tile per agent linking to the agent detail page", () => {
    expect(html).toContain('class="agent-tile-grid"');
    expect((html.match(/class="agent-tile[ "]/g) ?? []).length).toBe(5);
    expect(html).toContain('href="/squads/s1/agents/a1"');
    expect(html).toContain('href="/squads/s1/agents/a5"');
  });

  it("busy agent renders with the running class", () => {
    expect(tileClassFor(html, "a1")).toContain("agent-tile--running");
  });

  it("failed and error agents render with the failed class", () => {
    expect(tileClassFor(html, "a2")).toContain("agent-tile--failed");
    expect(tileClassFor(html, "a4")).toContain("agent-tile--failed");
  });

  it("idle agent tile has no halo/failed modifier", () => {
    const cls = tileClassFor(html, "a3");
    expect(cls).toBe("agent-tile");
  });

  it("keeps the runtime status alongside setup guidance on incomplete squad agents", () => {
    const tile = renderToStaticMarkup(createElement(AgentTilesGrid, { agents: [agents[1]] }));
    expect(tile).toContain('aria-label="Breaker, error"');
    expect(tile).toContain('class="chip chip-error"');
    expect(tile).toContain("Setup needed");
  });

  it("accepts a complete model binding even when the model label is unavailable", () => {
    const agent = { ...agents[2], ai_model_id: "model-1", identity_id: "identity-1" };
    const tile = renderToStaticMarkup(createElement(AgentTilesGrid, { agents: [agent] }));
    expect(tile).not.toContain("Setup needed");
    expect(tile).not.toContain("Check setup");
  });

  it("S-230/S-242: costLabel renders a plain-amount cost line; omitted means no cost element", () => {
    const withCost = renderToStaticMarkup(
      createElement(AgentTile, { agent: agents[0], href: "/squads/s1/agents/a1", costLabel: "USD 1.2500" }),
    );
    expect(withCost).toContain('class="agent-tile-cost"');
    expect(withCost).toContain('<span class="agent-tile-value mono">USD 1.2500</span>');
    // S-242 req 2: the tile never says "last 30 days".
    expect(withCost).not.toContain("last 30 days");
    const withoutCost = renderToStaticMarkup(createElement(AgentTile, { agent: agents[0], href: "/squads/s1/agents/a1" }));
    expect(withoutCost).not.toContain("agent-tile-cost");
  });

  it("S-242 req 3: model renders as a muted truncated line, hidden when absent", () => {
    const withModel = renderToStaticMarkup(
      createElement(AgentTile, { agent: { ...agents[0], model: "claude-sonnet-4.5" }, href: "/squads/s1/agents/a1" }),
    );
    expect(withModel).toContain('class="agent-tile-model"');
    expect(withModel).toContain("claude-sonnet-4.5");
    const withoutModel = renderToStaticMarkup(createElement(AgentTile, { agent: agents[0], href: "/squads/s1/agents/a1" }));
    expect(withoutModel).not.toContain("agent-tile-model");
  });

  it("S-242 req 4: task line carries the truncation classes and prefers current over last", () => {
    const htmlTile = renderToStaticMarkup(
      createElement(AgentTile, {
        agent: {
          ...agents[0],
          current_task: { id: "t2", ref: "S-102", title: "Fix the login bug" },
          last_task: { id: "t1", ref: "S-101", title: "Old work" },
        },
        href: "/squads/s1/agents/a1",
      }),
    );
    expect(htmlTile).toContain('class="agent-tile-task"');
    expect(htmlTile).toContain("S-102 · Fix the login bug");
    expect(htmlTile).not.toContain("Old work");
    const noTasks = renderToStaticMarkup(createElement(AgentTile, { agent: agents[0], href: "/squads/s1/agents/a1" }));
    expect(noTasks).not.toContain("agent-tile-task");
    // S-397: the card says so instead of leaving a hole.
    expect(noTasks).toContain('<span class="agent-tile-quiet">No tasks yet</span>');
  });

  it("S-397: the avatar shows the agent's initials instead of an icon", () => {
    const tile = renderToStaticMarkup(
      createElement(AgentTile, { agent: { ...agents[0], name: "release-manager" }, href: "/squads/s1/agents/a1" }),
    );
    expect(tile).toContain('<span class="agent-tile-avatar" aria-hidden="true">RM</span>');
    expect(tile).not.toContain("<svg");
  });

  it("S-397: the activity sparkline renders one bar per day, quiet days flagged", () => {
    const tile = renderToStaticMarkup(
      createElement(AgentTile, {
        agent: agents[0],
        href: "/squads/s1/agents/a1",
        activity: [
          { day: "2026-12-11", value: 0 },
          { day: "2026-12-12", value: 50 },
          { day: "2026-12-13", value: 100 },
        ],
      }),
    );
    expect(tile).toContain('<span class="sr-only">Active on 2 of the last 3 days</span>');
    expect((tile.match(/class="agent-tile-spark-bar/g) ?? []).length).toBe(3);
    expect(tile).toContain('class="agent-tile-spark-bar is-quiet" style="height:2px"');
    expect(tile).toContain('style="height:11px"');
    expect(tile).toContain('style="height:22px"');
  });

  it("S-397: model and cost carry captions in the footer; the task line has none", () => {
    const tile = renderToStaticMarkup(
      createElement(AgentTile, {
        agent: {
          ...agents[0],
          model: "claude-sonnet-4.5",
          current_task: { id: "t2", ref: "S-102", title: "Fix it" },
        },
        href: "/squads/s1/agents/a1",
        costLabel: "USD 1.25",
        costCaption: "Cost, Dec",
      }),
    );
    expect(tile).toContain('<span class="agent-tile-label">Model</span>');
    expect(tile).toContain('<span class="agent-tile-label">Cost, Dec</span>');
    expect((tile.match(/agent-tile-label/g) ?? []).length).toBe(2);
    // Values still render next to their labels.
    expect(tile).toContain("claude-sonnet-4.5");
    expect(tile).toContain("S-102 \u00b7 Fix it");
    expect(tile).toContain("USD 1.25");
  });

  it("S-301: no label elements when the field itself is absent", () => {
    const tile = renderToStaticMarkup(
      createElement(AgentTile, { agent: agents[2], href: "/squads/s1/agents/a3" }),
    );
    expect(tile).not.toContain("agent-tile-label");
  });

  it("each tile shows the initials, name, role and status chip", () => {
    const tile = html.split('href="/squads/s1/agents/a1"')[1].split("</a>")[0];
    expect(tile).toContain("agent-tile-avatar");
    expect(tile).toContain("Ross");
    expect(tile).toContain("architect");
    expect(tile).toContain('class="chip chip-running"');
    const roleless = html.split('href="/squads/s1/agents/a3"')[1];
    expect(roleless).toContain("No role set");
  });
});

describe("AgentTile presence (S-473)", () => {
  const base = { id: "p1", squad_id: "s1", name: "Pat", status: "idle" } as Agent;
  const tile = (agent: Agent) => renderToStaticMarkup(createElement(AgentTile, { agent, href: "/x" }));

  it("shows Online or Offline beside the status chip", () => {
    expect(tile({ ...base, runtime: { state: "online" } })).toContain('class="presence presence-online"');
    expect(tile({ ...base, runtime: { state: "offline" } })).toContain(">Offline</span>");
  });

  it("reads Waking up… while the pod starts, with no presence chip", () => {
    const html = tile({ ...base, runtime: { state: "starting" } });
    expect(html).toContain("chip-waking");
    expect(html).toContain("Waking up…");
    expect(html).not.toContain("presence");
  });

  it("shows no presence chip when the platform does not report the pod", () => {
    expect(tile(base)).not.toContain("presence");
  });
});
