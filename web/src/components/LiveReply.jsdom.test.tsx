// ADR-0031 (S-477): the live reply bubble.
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { LiveReply } from "./LiveReply";
import type { LiveTurnView } from "../lib/chatStream";

function view(over: Partial<LiveTurnView> = {}): LiveTurnView {
  return { turn: "t1", text: "", reasoning: "", tools: [], streaming: true, ...over };
}

describe("LiveReply", () => {
  it("shows the text being written as markdown, without the status marker", () => {
    const { container } = render(
      <LiveReply view={view({ text: "Hello **world**\n\nskquad_status: done" })} agentName="Ada" />,
    );
    expect(screen.getByText("Ada")).toBeInTheDocument();
    expect(screen.getByText("replying")).toBeInTheDocument();
    expect(screen.getByText("world").tagName).toBe("STRONG");
    expect(container.textContent).not.toContain("skquad_status");
    expect(container.querySelector(".chat-live-caret")).not.toBeNull();
    expect(container.querySelector(".chat-live-bubble")).toHaveAttribute("aria-busy", "true");
  });

  it("folds the reasoning, saying Thinking… until text arrives", () => {
    const { rerender } = render(<LiveReply view={view({ reasoning: "Let me plan" })} agentName="Ada" />);
    expect(screen.getByText("Thinking…")).toBeInTheDocument();
    expect(screen.getByText("Let me plan")).toBeInTheDocument();
    rerender(<LiveReply view={view({ reasoning: "Let me plan", text: "Answer" })} agentName="Ada" />);
    expect(screen.getByText("Thinking")).toBeInTheDocument();
    // A running tool is not "thinking".
    rerender(
      <LiveReply
        view={view({ reasoning: "r", tools: [{ step: 1, name: "exec", state: "started" }] })}
        agentName="Ada"
      />,
    );
    expect(screen.getByText("Thinking")).toBeInTheDocument();
  });

  it("lists tools as running, done or failed", () => {
    render(
      <LiveReply
        view={view({
          tools: [
            { step: 1, name: "web_search", call: "c1", state: "started" },
            { step: 1, name: "exec", state: "finished", ok: true },
            { step: 2, name: "git", state: "finished", ok: false },
            { step: 2, name: "fs", state: "finished" },
          ],
        })}
        agentName="Ada"
      />,
    );
    expect(screen.getByLabelText("running")).toHaveTextContent("…");
    expect(screen.getAllByLabelText("done").map((n) => n.textContent)).toEqual(["✓", "✓"]);
    expect(screen.getByLabelText("failed")).toHaveTextContent("✗");
    expect(screen.getByText("web_search")).toBeInTheDocument();
  });

  it("shows a finished reply without the replying state", () => {
    const { container } = render(<LiveReply view={view({ text: "Done", streaming: false })} agentName="Ada" />);
    expect(screen.queryByText("replying")).toBeNull();
    expect(container.querySelector(".chat-live-caret")).toBeNull();
    expect(screen.getByText("Done")).toBeInTheDocument();
  });
});
