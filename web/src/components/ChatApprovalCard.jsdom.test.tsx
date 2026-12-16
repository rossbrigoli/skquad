// ADR-0028 D5: the approval request in the agent's chat. The owner can
// answer it there; other readers see what was asked and the outcome.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  approveOnce: vi.fn(),
  deny: vi.fn(),
}));

vi.mock("../lib/grantsApi", () => ({
  approveConfirmationOnce: (...args: unknown[]) => env.approveOnce(...args),
  approveConfirmationStanding: vi.fn(),
  denyConfirmation: (...args: unknown[]) => env.deny(...args),
}));

import { ApiError } from "../lib/api";
import type { AgentConfirmation } from "../lib/grantsWorkflow";
import { ChatApprovalCard } from "./ChatApprovalCard";

function conf(overrides: Partial<AgentConfirmation> = {}): AgentConfirmation {
  return {
    id: "c1",
    resource_id: "r1",
    resource_name: "system-exec",
    agent_id: "a1",
    tool: "exec#git",
    state: "pending",
    can_decide: true,
    created_at: new Date().toISOString(),
    display: "Run: git push origin main",
    exec_argv: ["git", "push", "origin", "main"],
    ...overrides,
  };
}

beforeEach(() => {
  env.approveOnce = vi.fn().mockResolvedValue({ id: "c1", state: "approved_once" });
  env.deny = vi.fn().mockResolvedValue({ id: "c1", state: "denied" });
});

describe("ChatApprovalCard", () => {
  it("gives the owner the command and the three answers", () => {
    render(<ChatApprovalCard confirmation={conf()} agentName="Mary" token="tok" onChanged={() => {}} />);
    expect(screen.getByText("Mary asks to run a command")).toBeInTheDocument();
    expect(screen.getByText("Waiting for an answer")).toBeInTheDocument();
    expect(screen.getByText("Run: git push origin main")).toBeInTheDocument();
    for (const name of ["Deny", "Approve", "Approve This and Future"]) {
      expect(screen.getByRole("button", { name })).toBeInTheDocument();
    }
  });

  it("approves once, shows the answer at once and reloads the list", async () => {
    const onChanged = vi.fn();
    render(<ChatApprovalCard confirmation={conf()} agentName="Mary" token="tok" onChanged={onChanged} />);
    await userEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(env.approveOnce).toHaveBeenCalledWith("tok", "c1");
    expect(await screen.findByText("Approved once by you")).toBeInTheDocument();
    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  });

  it("reloads on a 409 so the answer given in the Inbox shows", async () => {
    env.approveOnce = vi.fn().mockRejectedValue(new ApiError(409, "invalid transition"));
    const onChanged = vi.fn();
    render(<ChatApprovalCard confirmation={conf()} agentName="Mary" token="tok" onChanged={onChanged} />);
    await userEvent.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows other readers what was asked and that only its owner answers", () => {
    render(
      <ChatApprovalCard
        confirmation={conf({
          can_decide: false,
          display: undefined,
          exec_argv: undefined,
          approver: "squad_owner",
          approver_name: "Ross",
        })}
        agentName="Mary"
        token="tok"
        onChanged={() => {}}
      />,
    );
    expect(screen.getByText("Only Ross, the squad owner, can approve this.")).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("shows the answer, who gave it and the reason", () => {
    render(
      <ChatApprovalCard
        confirmation={conf({ state: "denied", decided_by_name: "Ross", denied_reason: "not today" })}
        agentName="Mary"
        token="tok"
        onChanged={() => {}}
      />,
    );
    expect(screen.getByText("Denied by Ross: not today")).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("names a push and other tools in plain words", () => {
    const { rerender } = render(
      <ChatApprovalCard confirmation={conf({ tool: "git_push#acme/api" })} agentName="Mary" token="tok" onChanged={() => {}} />,
    );
    expect(screen.getByText("Mary asks to push to a repository")).toBeInTheDocument();
    rerender(
      <ChatApprovalCard
        confirmation={conf({ tool: "deploy", resource_name: "Prod API" })}
        agentName="Mary"
        token="tok"
        onChanged={() => {}}
      />,
    );
    expect(screen.getByText("Mary asks to use Prod API")).toBeInTheDocument();
    rerender(
      <ChatApprovalCard
        confirmation={conf({ tool: "deploy", resource_name: undefined })}
        agentName="Mary"
        token="tok"
        onChanged={() => {}}
      />,
    );
    expect(screen.getByText("Mary asks to use deploy")).toBeInTheDocument();
  });
});
