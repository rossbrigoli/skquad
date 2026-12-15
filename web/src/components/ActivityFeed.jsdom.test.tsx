// S-189: real jsdom behaviour tests for ActivityFeed (previously 0%).
// Covers: empty state copy, action humanising, deep links per resource
// type, non-linkable resources, actor naming via nameFor/actor_type.
import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { ActivityFeed } from "./ActivityFeed";
import type { AuditEntry } from "../lib/api";

vi.mock("next/link", () => ({
  default: ({ href, children, ...rest }: { href: string; children: React.ReactNode }) => (
    <a href={typeof href === "string" ? href : "#"} {...rest}>
      {children}
    </a>
  ),
}));

function entry(overrides: Partial<AuditEntry> = {}): AuditEntry {
  return {
    id: "e1",
    actor_type: "agent",
    actor_id: "coder-1",
    action: "task.created",
    resource_type: "task",
    resource_id: "abcdef1234567890",
    timestamp: new Date().toISOString(),
    ...overrides,
  };
}

describe("ActivityFeed empty state", () => {
  it("renders the caller-supplied empty copy", () => {
    render(
      <ActivityFeed squadId="s1" entries={[]} emptyTitle="No activity" emptyHint="Go do things" />,
    );
    expect(screen.getByText("No activity")).toBeInTheDocument();
    expect(screen.getByText("Go do things")).toBeInTheDocument();
  });
});

describe("ActivityFeed entries", () => {
  it("humanises dotted actions ('task.created' → 'task created')", () => {
    render(<ActivityFeed squadId="s1" entries={[entry()]} emptyTitle="" emptyHint="" />);
    const title = document.querySelector(".entity-title");
    expect(title?.textContent).toContain("task created");
  });

  it("renders underscore actions with spaces in the verb", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[entry({ action: "log_in.session" })]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    expect(screen.getByText("log in session", { exact: false })).toBeInTheDocument();
  });

  it("renders single-word actions verbatim", () => {
    render(
      <ActivityFeed squadId="s1" entries={[entry({ action: "ping" })]} emptyTitle="" emptyHint="" />
    );
    expect(screen.getByText("ping", { exact: false })).toBeInTheDocument();
  });

  it("deep-links task, agent and board resources into the squad routes", () => {
    render(
      <ActivityFeed
        squadId="sq9"
        entries={[
          entry({ id: "a", resource_type: "task", resource_id: "t1" }),
          entry({ id: "b", resource_type: "agent", resource_id: "ag1" }),
          entry({ id: "c", resource_type: "board" }),
        ]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    const links = document.querySelectorAll("a.entity-row");
    expect(links).toHaveLength(3);
    expect(links[0]).toHaveAttribute("href", "/squads/sq9/tasks/t1");
    expect(links[1]).toHaveAttribute("href", "/squads/sq9/agents/ag1");
    expect(links[2]).toHaveAttribute("href", "/squads/sq9/board");
  });

  it("renders a plain row (no link) for unknown resource types", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[entry({ resource_type: "platform" })]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    expect(document.querySelectorAll("a.entity-row")).toHaveLength(0);
    expect(document.querySelectorAll("div.entity-row")).toHaveLength(1);
  });

  it("S-474: names people and agents, never their ids", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[
          entry({ id: "u", actor_type: "user", actor_id: "8dc465af-0c98-43fc", actor_display: "Ross", action: "memory.delete", resource_type: "agent" }),
          entry({ id: "g", actor_type: "agent", actor_id: "coder-1", actor_display: "Reviewer", action: "task.create" }),
          entry({ id: "x", actor_type: "user", actor_id: "gone-user", action: "squad.update", resource_type: "squad" }),
        ]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    expect(screen.getByText("Ross").closest(".entity-title")).toHaveTextContent("Ross deleted a memory");
    expect(screen.getByText("Reviewer").closest(".entity-title")).toHaveTextContent("Reviewer created a task");
    expect(screen.getByText("Unknown user")).toBeInTheDocument();
    expect(document.body.textContent).not.toContain("8dc465af");
  });

  it("S-474: leaves out bookkeeping rows such as metering and message delivery", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[
          entry({ id: "m", action: "llm.metering.ingest" }),
          entry({ id: "a", action: "message.ack" }),
          entry({ id: "t", action: "task.claim", actor_display: "Bob" }),
        ]}
        emptyTitle="Nothing"
        emptyHint=""
      />,
    );
    expect(screen.getAllByText("Bob")).toHaveLength(1);
    expect(document.body.textContent).not.toMatch(/metering|Acknowledged/);
  });

  it("S-474: a feed of only bookkeeping shows the empty state, and max caps the rows", () => {
    const { rerender } = render(
      <ActivityFeed squadId="s1" entries={[entry({ action: "resource.usage.ingest" })]} emptyTitle="Nothing yet" emptyHint="" />,
    );
    expect(screen.getByText("Nothing yet")).toBeInTheDocument();
    rerender(
      <ActivityFeed
        squadId="s1"
        entries={[entry({ id: "1", action: "task.claim" }), entry({ id: "2", action: "task.start" })]}
        emptyTitle=""
        emptyHint=""
        max={1}
      />,
    );
    expect(screen.getAllByRole("link")).toHaveLength(1);
  });

  it("prefers nameFor() over the raw actor fields", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[entry({ actor_type: "user", actor_id: "u-123" })]}
        emptyTitle=""
        emptyHint=""
        nameFor={(e) => (e.actor_id === "u-123" ? "Ross B" : undefined)}
      />,
    );
    expect(screen.getByText("Ross B", { exact: true })).toBeInTheDocument();
    expect(screen.queryByText("u-123")).not.toBeInTheDocument();
  });

  it("S-474: the meta line does not repeat a name the sentence already has", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[
          entry({ id: "c", action: "task.complete", resource_name: "Fix login" } as Partial<AuditEntry>),
        ]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    const row = screen.getByText(/completed task Fix login/).closest(".entity-main") as HTMLElement;
    expect(row.querySelector(".entity-meta")).toHaveTextContent(/^Task$/);
  });

  it("S-474: the meta line names the thing it was about, not its id", () => {
    render(
      <ActivityFeed
        squadId="s1"
        entries={[
          entry({ id: "n", resource_id: "abcdef1234567890", resource_name: "Fix login" } as Partial<AuditEntry>),
          entry({ id: "k", resource_id: "fedcba0987654321", resource_type: "squad" }),
        ]}
        emptyTitle=""
        emptyHint=""
      />,
    );
    expect(screen.getByText("Fix login · Task")).toBeInTheDocument();
    expect(screen.getByText("Squad")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/abcdef12|fedcba09/);
  });
});
