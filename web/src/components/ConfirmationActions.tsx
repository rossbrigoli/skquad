"use client";

// The owner's three answers to a confirmation: Deny (with a reason),
// Approve (once) and Approve This and Future (expiry picker, default
// +90 days). Shared by the Inbox card and the agent's chat card
// (ADR-0028 D5), so both places answer the same way. For an exec
// confirmation the standing approval also picks its scope: this exact
// command, or its family (ADR-0028 D3; no family for a one-word command).

import { useState } from "react";
import { ApiError } from "../lib/api";
import {
  approveConfirmationOnce,
  approveConfirmationStanding,
  denyConfirmation,
} from "../lib/grantsApi";
import {
  dateInputToIso,
  defaultExpiryDateString,
  execFamilyLabel,
  type ConfirmationState,
  type ExecStandingScope,
  type PendingConfirmation,
} from "../lib/grantsWorkflow";
import { Loading } from "./Loading";

export type ConfirmationAnswer = "approved_once" | "approved_standing" | "denied";

type Run = (answer: ConfirmationAnswer, action: () => Promise<PendingConfirmation | null>) => void;

function errMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function DenyForm({
  busy,
  onDeny,
  onCancel,
}: {
  readonly busy: boolean;
  readonly onDeny: (reason: string) => void;
  readonly onCancel: () => void;
}) {
  const [reason, setReason] = useState("");
  return (
    <div className="confirmation-deny-form">
      <label className="field">
        <span>Reason (shared with the agent)</span>
        <input
          value={reason}
          onChange={(e) => setReason(e.target.value)}
          placeholder="Why is this denied?"
          aria-label="Denial reason"
        />
      </label>
      <div className="confirmation-action-row">
        <button type="button" className="btn btn-danger" disabled={busy} onClick={() => onDeny(reason.trim() || "denied")}>
          Confirm Deny
        </button>
        <button type="button" className="btn" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

// ADR-0028 D3: the exact argv, or its family when it has one.
function ScopeChoice({
  name,
  family,
  scope,
  onChange,
}: {
  readonly name: string;
  readonly family: string;
  readonly scope: ExecStandingScope;
  readonly onChange: (scope: ExecStandingScope) => void;
}) {
  return (
    <fieldset className="confirmation-scope">
      <legend>Approve in future</legend>
      <label>
        <input type="radio" name={name} checked={scope === "exact"} onChange={() => onChange("exact")} /> Only this
        exact command
      </label>
      {family ? (
        <label>
          <input type="radio" name={name} checked={scope === "family"} onChange={() => onChange("family")} /> Any{" "}
          <code>{family}</code> command
        </label>
      ) : null}
    </fieldset>
  );
}

function StandingForm({
  busy,
  confirmationId,
  execArgv,
  onApprove,
  onCancel,
}: {
  readonly busy: boolean;
  readonly confirmationId: string;
  readonly execArgv?: readonly string[];
  // scope is undefined for anything but an exec confirmation.
  readonly onApprove: (expiryIso: string, scope?: ExecStandingScope) => void;
  readonly onCancel: () => void;
}) {
  const [expiryDate, setExpiryDate] = useState(() => defaultExpiryDateString());
  const [scope, setScope] = useState<ExecStandingScope>("exact");
  const isExec = (execArgv?.length ?? 0) > 0;
  const expiryIso = dateInputToIso(expiryDate);
  return (
    <div className="confirmation-standing-form">
      {isExec ? (
        <ScopeChoice name={`scope-${confirmationId}`} family={execFamilyLabel(execArgv)} scope={scope} onChange={setScope} />
      ) : null}
      <label className="field">
        <span>Standing grant expires</span>
        <input
          type="date"
          value={expiryDate}
          min={new Date().toISOString().slice(0, 10)}
          onChange={(e) => setExpiryDate(e.target.value)}
          aria-label="Standing grant expiry date"
        />
      </label>
      <div className="confirmation-action-row">
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy || expiryIso === ""}
          onClick={() => onApprove(expiryIso, isExec ? scope : undefined)}
        >
          Confirm standing approval
        </button>
        <button type="button" className="btn" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

export function ConfirmationActions({
  token,
  confirmationId,
  execArgv,
  hidden = false,
  onOptimistic,
  onDecided,
  onConflict,
}: {
  readonly token: string;
  readonly confirmationId: string;
  // Set for an exec confirmation the caller may see the argv of.
  readonly execArgv?: readonly string[];
  // The card shows an answer: no buttons. The component stays mounted so
  // a failed call can bring them back with its error.
  readonly hidden?: boolean;
  // The answer as soon as it is clicked; "" when the call failed.
  readonly onOptimistic: (state: ConfirmationState | "") => void;
  // The stored row once the server took the answer.
  readonly onDecided: (row: PendingConfirmation | null) => void;
  // 409: someone answered first; the caller reloads to show that answer.
  readonly onConflict: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [form, setForm] = useState<"" | "deny" | "standing">("");

  const run: Run = (answer, action) => {
    if (busy) return;
    setBusy(true);
    setError("");
    setForm("");
    onOptimistic(answer);
    action()
      .then(onDecided, (err: unknown) => {
        onOptimistic("");
        if (err instanceof ApiError && err.status === 409) {
          onConflict();
        } else {
          setError(errMessage(err, "decision failed"));
        }
      })
      .finally(() => setBusy(false));
  };

  const approveStanding = (expiryIso: string, scope?: ExecStandingScope) =>
    run("approved_standing", async () => {
      const res = scope
        ? await approveConfirmationStanding(token, confirmationId, expiryIso, scope)
        : await approveConfirmationStanding(token, confirmationId, expiryIso);
      return res?.confirmation ?? null;
    });

  const close = () => setForm("");
  const forms = {
    deny: (
      <DenyForm
        busy={busy}
        onDeny={(reason) => run("denied", () => denyConfirmation(token, confirmationId, reason))}
        onCancel={close}
      />
    ),
    standing: (
      <StandingForm
        busy={busy}
        confirmationId={confirmationId}
        execArgv={execArgv}
        onApprove={approveStanding}
        onCancel={close}
      />
    ),
    "": (
      <>
        <button type="button" className="btn btn-danger confirmation-btn-deny" disabled={busy} onClick={() => setForm("deny")}>
          Deny
        </button>
        <button
          type="button"
          className="btn btn-primary confirmation-btn-approve"
          disabled={busy}
          onClick={() => run("approved_once", () => approveConfirmationOnce(token, confirmationId))}
        >
          Approve
        </button>
        <button type="button" className="btn confirmation-btn-standing" disabled={busy} onClick={() => setForm("standing")}>
          Approve This and Future
        </button>
      </>
    ),
  };

  return (
    <>
      {error ? (
        <div className="notice error confirmation-toast" role="alert">
          {error}
        </div>
      ) : null}
      {busy && <Loading>Saving decision…</Loading>}
      {hidden ? null : <div className="confirmation-actions">{forms[form]}</div>}
    </>
  );
}
