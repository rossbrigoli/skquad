// TG-8 slice D: jsdom behaviour tests for the inbox confirmation card.
// Locks: the inbox_message_id join, the THREE buttons, each button's
// endpoint + body, the +90d expiry default, optimistic disable/badge,
// and error revert.
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  confirmations: [] as unknown[],
  listCalls: [] as unknown[][],
  approveOnce: vi.fn(),
  approveStanding: vi.fn(),
  deny: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "member" } }),
}));

vi.mock("../lib/grantsApi", () => ({
  listConfirmations: async (...args: unknown[]) => {
    env.listCalls.push(args);
    return env.confirmations;
  },
  approveConfirmationOnce: (...args: unknown[]) => env.approveOnce(...args),
  approveConfirmationStanding: (...args: unknown[]) => env.approveStanding(...args),
  denyConfirmation: (...args: unknown[]) => env.deny(...args),
}));

import { ConfirmationDecisionCard } from "./ConfirmationDecisionCard";
import { ApiError } from "../lib/api";
import { defaultExpiryDateString } from "../lib/grantsWorkflow";

function pendingConf(overrides: Record<string, unknown> = {}) {
  return {
    id: "c1",
    resource_id: "res1",
    agent_id: "ag1",
    tool: "deploy_prod",
    args_hash: "abcdef1234567890",
    state: "pending",
    inbox_message_id: "m1",
    requested_by: "u1",
    created_at: new Date().toISOString(),
    ...overrides,
  };
}

beforeEach(() => {
  env.confirmations = [];
  env.listCalls = [];
  env.approveOnce = vi.fn().mockResolvedValue({});
  env.approveStanding = vi.fn().mockResolvedValue({ confirmation: {}, standing_grant: {} });
  env.deny = vi.fn().mockResolvedValue({});
});

describe("join + visibility", () => {
  it("renders nothing when no confirmation links to the message", async () => {
    env.confirmations = [pendingConf({ inbox_message_id: "other" })];
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await waitFor(() => expect(container.firstChild).toBeNull());
  });

  it("renders nothing when the list is empty", async () => {
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await waitFor(() => expect(container.firstChild).toBeNull());
  });

  it("renders the three decision buttons for a linked pending confirmation", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    expect(await screen.findByRole("button", { name: "Deny" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Approve This and Future" })).toBeInTheDocument();
    expect(screen.getByText("deploy_prod")).toBeInTheDocument();
    expect(screen.getByText(/abcdef123456…/)).toBeInTheDocument();
  });
});

// ADR-0025 D4.3 (S-420 PR 3): the caller's summary and the agent's name.
describe("display and agent name", () => {
  it("shows the display text instead of the args hash, and the agent's name", async () => {
    const display =
      'acme/api via "github-acme": update refs/heads/main 3f2a9c1..8b07d44 (matched refs/heads/main)\n+1 more ref';
    env.confirmations = [pendingConf({ tool: "git_push#acme/api", display, agent_name: "Mary" })];
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await screen.findByRole("button", { name: "Approve" });
    const pre = container.querySelector("pre.confirmation-display");
    expect(pre?.textContent).toBe(display);
    expect(screen.getByText("Mary")).toBeInTheDocument();
    expect(screen.queryByText(/abcdef123456…/)).toBeNull();
    expect(screen.queryByText("ag1")).toBeNull();
  });

  it("renders display as text, never as markup", async () => {
    env.confirmations = [pendingConf({ display: "<img src=x onerror=alert(1)> refs/heads/main" })];
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await screen.findByRole("button", { name: "Approve" });
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("pre.confirmation-display")?.textContent).toContain("<img src=x");
  });

  it("falls back to the agent id and the hash without them", async () => {
    env.confirmations = [pendingConf({ agent_name: "" })];
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await screen.findByRole("button", { name: "Approve" });
    expect(screen.getByText("ag1")).toBeInTheDocument();
    expect(screen.getByText(/abcdef123456…/)).toBeInTheDocument();
    expect(container.querySelector("pre.confirmation-display")).toBeNull();
  });
});

describe("approve one-shot", () => {
  it("calls approve-once and flips to the decided badge with buttons gone", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    const btn = await screen.findByRole("button", { name: "Approve" });
    await userEvent.click(btn);
    await waitFor(() => expect(env.approveOnce).toHaveBeenCalledWith("tok", "c1"));
    expect(await screen.findByText("Approved once")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  });
});

describe("deny with reason", () => {
  it("opens the reason input and posts the reason", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Deny" }));
    const input = await screen.findByLabelText("Denial reason");
    await userEvent.type(input, "not while staging is down");
    await userEvent.click(screen.getByRole("button", { name: "Confirm Deny" }));
    await waitFor(() =>
      expect(env.deny).toHaveBeenCalledWith("tok", "c1", "not while staging is down"),
    );
    expect(await screen.findByText("Denied")).toBeInTheDocument();
  });

  it("falls back to 'denied' when the reason is blank", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Deny" }));
    await userEvent.click(screen.getByRole("button", { name: "Confirm Deny" }));
    await waitFor(() => expect(env.deny).toHaveBeenCalledWith("tok", "c1", "denied"));
  });
});

describe("approve this and future", () => {
  it("shows an expiry picker defaulted to +90 days and posts the end-of-day ISO", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve This and Future" }));
    const picker = (await screen.findByLabelText("Standing grant expiry date")) as HTMLInputElement;
    expect(picker.value).toBe(defaultExpiryDateString());
    await userEvent.click(screen.getByRole("button", { name: "Confirm standing approval" }));
    await waitFor(() =>
      expect(env.approveStanding).toHaveBeenCalledWith(
        "tok",
        "c1",
        `${defaultExpiryDateString()}T23:59:59Z`,
      ),
    );
    expect(await screen.findByText("Approved this and future")).toBeInTheDocument();
  });

  it("honours a custom expiry date", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve This and Future" }));
    const picker = (await screen.findByLabelText("Standing grant expiry date")) as HTMLInputElement;
    // jsdom's date input doesn't take typed segments; set the value directly.
    fireEvent.change(picker, { target: { value: "2026-12-24" } });
    await userEvent.click(screen.getByRole("button", { name: "Confirm standing approval" }));
    await waitFor(() =>
      expect(env.approveStanding).toHaveBeenCalledWith("tok", "c1", "2026-12-24T23:59:59Z"),
    );
  });
});

describe("error handling", () => {
  it("reverts the optimistic decision and shows an error toast", async () => {
    env.approveOnce = vi.fn().mockRejectedValue(new Error("409 invalid_transition"));
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve" }));
    const toast = await screen.findByRole("alert");
    expect(toast).toHaveTextContent("409 invalid_transition");
    // Buttons come back so the owner can retry.
    expect(screen.getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(screen.queryByText("Approved once")).not.toBeInTheDocument();
  });

  // TG-8 coverage top-up: defensive branches — non-array list payload
  // and the non-Error rejection fallback in errMessage().
  it("hides the card when the confirmations list is not an array", async () => {
    env.confirmations = "not-an-array" as unknown as unknown[];
    const { container } = render(<ConfirmationDecisionCard messageId="m1" />);
    await waitFor(() => expect(container.firstChild).toBeNull());
  });

  it("falls back to the generic message when the rejection is not an Error", async () => {
    env.approveOnce = vi.fn().mockRejectedValue("boom");
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("decision failed");
    expect(screen.getByRole("button", { name: "Approve" })).toBeInTheDocument();
  });
});

// ADR-0028 D5: the same question is asked in the agent's chat; the Inbox
// card shows an answer given there, and the winner after a race.
describe("answered elsewhere (ADR-0028 D5)", () => {
  it("asks for this message's confirmation in any state", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await screen.findByRole("button", { name: "Deny" });
    expect(env.listCalls[0]).toEqual(["tok", { mine: true, inboxMessageId: "m1" }]);
  });

  it("shows who answered and when, with no buttons", async () => {
    env.confirmations = [
      pendingConf({
        state: "denied",
        decided_by_name: "Ross",
        decided_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      }),
    ];
    render(<ConfirmationDecisionCard messageId="m1" />);
    expect(await screen.findByText("Denied")).toBeInTheDocument();
    expect(screen.getByText(/Denied by Ross, 5 minutes ago\. This card is final\./)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  });

  it("names the owner as you after answering here", async () => {
    env.confirmations = [pendingConf()];
    let finish!: () => void;
    env.approveOnce.mockReturnValueOnce(new Promise<void>((resolve) => { finish = resolve; }));
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve" }));
    expect(screen.getByRole("status")).toHaveTextContent("Saving decision…");
    expect(screen.getByText("Approved once")).toBeInTheDocument();
    expect(screen.queryByText(/This card is final/)).not.toBeInTheDocument();
    finish();
    expect(await screen.findByText(/Approved once by you\./)).toBeInTheDocument();
    expect(screen.queryByText("Saving decision…")).not.toBeInTheDocument();
  });

  it("reloads on a 409 and shows the answer that won", async () => {
    env.confirmations = [pendingConf()];
    env.approveOnce = vi.fn().mockImplementation(async () => {
      env.confirmations = [pendingConf({ state: "denied", decided_by_name: "Ross" })];
      throw new ApiError(409, "invalid transition");
    });
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve" }));
    expect(await screen.findByText(/Denied by Ross\./)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  });
});

// ADR-0028 D3: a standing approval of a command picks its scope.
describe("exec standing scope", () => {
  const execConf = (argv: string[]) =>
    pendingConf({ tool: "exec#git", exec_argv: argv, display: `Run: ${argv.join(" ")}` });

  it("defaults to the exact command and offers the family", async () => {
    env.confirmations = [execConf(["git", "push", "origin", "main"])];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve This and Future" }));
    expect(screen.getByRole("radio", { name: "Only this exact command" })).toBeChecked();
    await userEvent.click(screen.getByRole("radio", { name: /Any git push … command/ }));
    await userEvent.click(screen.getByRole("button", { name: "Confirm standing approval" }));
    await waitFor(() =>
      expect(env.approveStanding).toHaveBeenCalledWith(
        "tok",
        "c1",
        `${defaultExpiryDateString()}T23:59:59Z`,
        "family",
      ),
    );
  });

  it("offers no family for a one-word command", async () => {
    env.confirmations = [execConf(["make"])];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve This and Future" }));
    expect(screen.getByRole("radio", { name: "Only this exact command" })).toBeChecked();
    expect(screen.queryByRole("radio", { name: /Any/ })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Confirm standing approval" }));
    await waitFor(() =>
      expect(env.approveStanding).toHaveBeenCalledWith("tok", "c1", `${defaultExpiryDateString()}T23:59:59Z`, "exact"),
    );
  });

  it("shows no scope choice for other tools", async () => {
    env.confirmations = [pendingConf()];
    render(<ConfirmationDecisionCard messageId="m1" />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve This and Future" }));
    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
  });
});
