"use client";

// TG-8 slice D: the owner's 3-action confirmation card, rendered inside
// the inbox reading view for action_required messages that are gated-call
// confirmations (docs/tg8-grant-approvals-spec.md §C/§D).
//
// Join strategy: the C1 inbox message carries NO structured confirmation
// id — the confirmation row carries `inbox_message_id` — so the card asks
// for the confirmation linked to this message (GET /confirmations?mine=true
// &inbox_message_id=) and matches on that link. No match ⇒ renders nothing
// (the action_required message is some other flow, e.g. a grant review).
//
// ADR-0028 D5: the same question is also asked in the agent's chat. The
// card loads the confirmation in any state, so an answer given there
// shows here as the outcome (who and when) with no buttons. Answering
// here after the chat did gets a 409; the card reloads and shows the
// answer that won.
//
// THREE buttons exactly (ConfirmationActions): Deny (opens a reason
// input) / Approve (one-shot) / Approve This and Future (expiry picker,
// default +90 days; an exec command also picks exact or family scope).
// Optimistic UI: the card flips to its decided badge on click; a failed
// call reverts the card and surfaces an error toast.

import { useCallback, useEffect, useState } from "react";
import { useAuth } from "../lib/auth";
import { formatRelativeTime } from "../lib/format";
import { listConfirmations } from "../lib/grantsApi";
import {
  confirmationDecisionChip,
  confirmationDecisionLabel,
  confirmationOutcomeText,
  matchConfirmationForInboxMessage,
  shortArgsHash,
  type ConfirmationState,
  type PendingConfirmation,
} from "../lib/grantsWorkflow";
import { ConfirmationActions } from "./ConfirmationActions";

export function ConfirmationDecisionCard({
  messageId,
}: {
  readonly messageId: string;
}) {
  const { token } = useAuth();
  const [confirmation, setConfirmation] = useState<PendingConfirmation | null>(
    null,
  );
  // The answer given on this card: optimistic until the server's row lands.
  const [decided, setDecided] = useState<ConfirmationState | "">("");
  const [answeredHere, setAnsweredHere] = useState(false);

  const load = useCallback(
    (isCancelled: () => boolean = () => false): void => {
      // Errors are handled in the chain, so nothing is left to await.
      listConfirmations(token, { mine: true, inboxMessageId: messageId })
        .then((list) => {
          if (isCancelled()) return;
          const match = matchConfirmationForInboxMessage(
            Array.isArray(list) ? list : [],
            messageId,
          );
          if (match) setConfirmation(match);
        })
        .catch(() => {
          // A failed lookup hides the card; the inbox message itself still
          // renders. The decision can be retried by reopening the message.
        });
    },
    [token, messageId],
  );

  useEffect(() => {
    let cancelled = false;
    load(() => cancelled);
    return () => {
      cancelled = true;
    };
  }, [load]);

  if (!confirmation) return null;

  const decidedState = decided || confirmation.state;
  const isDecided = decidedState !== "pending";
  // Who and when: the server's row when it names them; "you" for an
  // answer given on this card.
  const outcome = answeredHere
    ? `${confirmationDecisionLabel(decidedState)} by you`
    : confirmationOutcomeText({ ...confirmation, state: decidedState }, formatRelativeTime);

  return (
    <section className="confirmation-card" aria-label="Confirmation decision">
      <div className="confirmation-card-head">
        <span className="confirmation-tool">{confirmation.tool}</span>
        <span className="confirmation-meta">
          agent <strong>{confirmation.agent_name || confirmation.agent_id}</strong> · resource{" "}
          <strong>{confirmation.resource_id}</strong>
          {confirmation.display ? null : (
            <>
              {" "}
              · args <code>{shortArgsHash(confirmation.args_hash)}</code>
            </>
          )}
        </span>
        {isDecided ? (
          <span className={confirmationDecisionChip(decidedState)}>
            {confirmationDecisionLabel(decidedState)}
          </span>
        ) : null}
      </div>
      {confirmation.display ? (
        // ADR-0025 D4.3: what the call would do, in the caller's words
        // (React escapes it; the CP strips control characters).
        <pre className="confirmation-display">{confirmation.display}</pre>
      ) : null}
      {/* The badge is optimistic. Only call a decision final after the server accepts it. */}
      {answeredHere || confirmation.state !== "pending" ? (
        <p className="confirmation-decided-note">
          {`${outcome}. This card is final. Manage standing authorizations under Settings → Standing Grants.`}
        </p>
      ) : null}
      <ConfirmationActions
        token={token}
        confirmationId={confirmation.id}
        execArgv={confirmation.exec_argv}
        hidden={isDecided}
        onOptimistic={setDecided}
        onDecided={(row) => {
          setAnsweredHere(true);
          if (row?.id === confirmation.id) setConfirmation({ ...confirmation, ...row });
        }}
        onConflict={() => load()}
      />
    </section>
  );
}
