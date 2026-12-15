"use client";

// ADR-0028 D5: an approval request in the agent's chat, where the agent
// asked. The same question is in the owner's Inbox; whichever place is
// answered first wins, and the other shows the outcome. Readers who
// cannot answer see what was asked for and the outcome, without the
// command text.

import { useState } from "react";
import { formatRelativeTime } from "../lib/format";
import {
  confirmationDecisionChip,
  confirmationDecisionLabel,
  confirmationOutcomeText,
  type AgentConfirmation,
  type ConfirmationState,
} from "../lib/grantsWorkflow";
import { ConfirmationActions } from "./ConfirmationActions";

// What the agent asked to do, in plain words ("asks to …").
function requestPhrase(c: AgentConfirmation): string {
  if (c.tool.startsWith("exec#")) return "run a command";
  if (c.tool.startsWith("git_push#")) return "push to a repository";
  // The server omits an empty resource name, so ?? covers it.
  return `use ${c.resource_name ?? c.tool}`;
}

export function ChatApprovalCard({
  confirmation,
  agentName,
  token,
  onChanged,
}: {
  readonly confirmation: AgentConfirmation;
  readonly agentName: string;
  readonly token: string;
  // Reload the list (after an answer, or a 409 from a race).
  readonly onChanged: () => void;
}) {
  const [optimistic, setOptimistic] = useState<ConfirmationState | "">("");
  const state = optimistic || confirmation.state;
  const pending = state === "pending";
  const outcome = optimistic
    ? `${confirmationDecisionLabel(state)} by you`
    : confirmationOutcomeText(confirmation, formatRelativeTime);

  return (
    <article
      className={pending ? "chat-approval is-pending" : "chat-approval"}
      aria-label={`Approval request: ${requestPhrase(confirmation)}`}
    >
      <div className="chat-approval-head">
        <span className="chat-approval-title">
          {`${agentName} asks to ${requestPhrase(confirmation)}`}
        </span>
        <span className={pending ? "chip chip-in-review" : confirmationDecisionChip(state)}>
          {pending ? "Waiting for an answer" : confirmationDecisionLabel(state)}
        </span>
      </div>
      {confirmation.display ? <pre className="confirmation-display">{confirmation.display}</pre> : null}
      {pending ? null : (
        <p className="chat-approval-outcome">
          {outcome}
          {confirmation.denied_reason && state === "denied" ? `: ${confirmation.denied_reason}` : ""}
        </p>
      )}
      {pending && !confirmation.can_decide ? (
        <p className="chat-approval-outcome">Waiting for the person who approves these requests.</p>
      ) : null}
      {confirmation.can_decide && confirmation.state === "pending" ? (
        <ConfirmationActions
          token={token}
          confirmationId={confirmation.id}
          execArgv={confirmation.exec_argv}
          hidden={!pending}
          onOptimistic={setOptimistic}
          onDecided={() => onChanged()}
          onConflict={() => {
            setOptimistic("");
            onChanged();
          }}
        />
      ) : null}
    </article>
  );
}
