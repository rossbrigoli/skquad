"use client";

// S-331: creation forms for the grants surface: "Request access" (POST
// /grant-requests — the workflow the Inbox/agent side already feeds) and
// "New standing grant" (POST /standing-grants — direct pre-authorization,
// owner/admin only). S-426: both are dialogs opened from the Settings >
// Permissions header instead of inline toggles.
//
// The forms stay generic: resource + agent (+ tool/scope/expiry). No CI
// or vendor concepts leak in — same posture as the WATCH/wait_for work.

import { useState } from "react";
import { Loading } from "./Loading";
import { Modal, ModalForm } from "./Modal";
import { useAuth } from "../lib/auth";
import { useGrantPickers, type GrantPickers, type GrantResourceOption } from "../lib/grantPickers";
import { createGrantRequest, createStandingGrant } from "../lib/grantsApi";
import { Select } from "./Select";

function errMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

// isoFromLocal converts a datetime-local value to RFC3339; empty ⇒ undefined
// so the backend applies its own default (both creation paths agree on +90d).
function isoFromLocal(value: string): string | undefined {
  if (!value) return undefined;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

function defaultExpiryLocal(): string {
  const d = new Date(Date.now() + 90 * 24 * 3600 * 1000);
  // datetime-local wants YYYY-MM-DDTHH:MM (local time).
  d.setSeconds(0, 0);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// apiTokenFor mirrors useApi's auth posture: OIDC mode sends no bearer,
// token mode does — one rule for both forms and the pickers.
function useApiToken(): string {
  const { token, mode } = useAuth();
  return mode === "oidc" ? "" : token;
}

function ResourceSelect({ pickers, value, onChange }: {
  readonly pickers: GrantPickers;
  readonly value: string;
  readonly onChange: (v: string) => void;
}) {
  const groups = new Map<string, GrantResourceOption[]>();
  for (const r of pickers.resources) {
    const list = groups.get(r.category) ?? [];
    list.push(r);
    groups.set(r.category, list);
  }
  return (
    <label className="field">
      <span>Resource</span>
      <Select
        value={value}
        onChange={onChange}
        aria-label="Resource"
        options={[
          { value: "", label: "— choose a resource —" },
          ...[...groups.entries()].flatMap(([category, items]) =>
            items.map((r) => ({
              value: r.id,
              label: r.riskTier ? `${r.name} · ${r.riskTier} tier` : r.name,
              group: category,
            })),
          ),
        ]}
      />
    </label>
  );
}

function AgentSelect({ pickers, value, onChange }: {
  readonly pickers: GrantPickers;
  readonly value: string;
  readonly onChange: (v: string) => void;
}) {
  return (
    <label className="field">
      <span>Agent</span>
      <Select
        value={value}
        onChange={onChange}
        aria-label="Agent"
        options={[
          { value: "", label: "— choose an agent —" },
          ...pickers.agents.map((a) => ({ value: a.id, label: `${a.name} (${a.squadName})` })),
        ]}
      />
    </label>
  );
}

// GrantRequestModal lets a user ask for an agent→resource grant. The
// backend decides routing: BYO non-high-tier requests auto-approve, and
// everything else lands in the owner/admin queues. onCreated gets the
// line to show once the dialog closes.
export function GrantRequestModal({
  onClose,
  onCreated,
}: {
  readonly onClose: () => void;
  readonly onCreated: (note: string) => void;
}) {
  const pickers = useGrantPickers();
  const apiToken = useApiToken();
  const [resourceId, setResourceId] = useState("");
  const [agentId, setAgentId] = useState("");
  const [scope, setScope] = useState("");
  const [expiry, setExpiry] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const submit = async () => {
    if (busy) return;
    if (!resourceId || !agentId) {
      setError("Pick a resource and an agent.");
      return;
    }
    let parsedScope: unknown;
    if (scope.trim()) {
      try {
        parsedScope = JSON.parse(scope);
      } catch {
        setError("Requested scope must be valid JSON (or empty).");
        return;
      }
    }
    setBusy(true);
    setError("");
    try {
      const res = await createGrantRequest(apiToken, {
        resource_id: resourceId,
        agent_id: agentId,
        ...(scope.trim() ? { requested_scope: parsedScope } : {}),
        ...(isoFromLocal(expiry) ? { expiry: isoFromLocal(expiry) } : {}),
      });
      onCreated(
        res.auto_approved
          ? "Access approved automatically; the grant is already in effect."
          : "Request sent; it waits for the resource owner's decision.",
      );
    } catch (err) {
      setError(errMessage(err, "grant request failed"));
      setBusy(false);
    }
  };

  return (
    <Modal title="Request access" onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        onCancel={onClose}
        submitLabel="Send request"
        submitDisabled={pickers.loading}
        onSubmit={submit}
      >
        <p className="modal-intro">
          Ask for an agent to use a resource. On your own resources the grant applies at once, unless the resource is
          high-risk or the checks flag something; other requests wait for the owner, and high-risk ones for an admin
          too.
        </p>
        {pickers.loading && <Loading>Loading resources and agents…</Loading>}
        {pickers.error ? <div className="notice error">{pickers.error}</div> : null}
        <ResourceSelect pickers={pickers} value={resourceId} onChange={setResourceId} />
        <AgentSelect pickers={pickers} value={agentId} onChange={setAgentId} />
        <label className="field">
          <span>Requested scope (JSON, optional)</span>
          <textarea
            className="mono"
            value={scope}
            onChange={(e) => setScope(e.target.value)}
            placeholder='{"tools_allow":["search"]}'
            aria-label="Requested scope JSON"
            rows={3}
          />
        </label>
        <label className="field">
          <span>Expires (optional)</span>
          <input type="datetime-local" value={expiry} onChange={(e) => setExpiry(e.target.value)} aria-label="Expiry" />
        </label>
      </ModalForm>
    </Modal>
  );
}

// StandingGrantModal pre-authorizes (resource, agent, tool) until an
// expiry: the same row the confirmation "Approve This and Future" button
// creates, available up front. Tool suggestions come from the selected
// resource's MCP tool snapshot when it has one.
export function StandingGrantModal({
  onClose,
  onCreated,
}: {
  readonly onClose: () => void;
  readonly onCreated: (note: string) => void;
}) {
  const pickers = useGrantPickers();
  const apiToken = useApiToken();
  const [resourceId, setResourceId] = useState("");
  const [agentId, setAgentId] = useState("");
  const [tool, setTool] = useState("");
  const [expiry, setExpiry] = useState(defaultExpiryLocal);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const selected = pickers.resources.find((r) => r.id === resourceId);
  const toolNames = selected && selected.tools.length > 0 ? selected.tools : null;

  const submit = async () => {
    if (busy) return;
    if (!resourceId || !agentId || !tool.trim()) {
      setError("Resource, agent and tool are all required.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const grant = await createStandingGrant(apiToken, {
        resource_id: resourceId,
        agent_id: agentId,
        tool: tool.trim(),
        ...(isoFromLocal(expiry) ? { expires_at: isoFromLocal(expiry) } : {}),
      });
      onCreated(`Standing grant active until ${grant.expires_at.slice(0, 10)}.`);
    } catch (err) {
      setError(errMessage(err, "standing grant creation failed"));
      setBusy(false);
    }
  };

  return (
    <Modal title="New standing grant" onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        onCancel={onClose}
        submitLabel="Create grant"
        submitDisabled={pickers.loading}
        onSubmit={submit}
      >
        <p className="modal-intro">
          Let an agent call one tool on a resource without asking each time, until the grant expires. You can revoke it
          at any moment.
        </p>
        {pickers.loading && <Loading>Loading resources and agents…</Loading>}
        {pickers.error ? <div className="notice error">{pickers.error}</div> : null}
        <ResourceSelect pickers={pickers} value={resourceId} onChange={setResourceId} />
        <AgentSelect pickers={pickers} value={agentId} onChange={setAgentId} />
        <label className="field">
          <span>Tool</span>
          <input
            className="mono"
            value={tool}
            onChange={(e) => setTool(e.target.value)}
            list="standing-grant-tool-suggestions"
            placeholder={toolNames ? "pick or type a tool name" : "tool name as the resource exposes it"}
            aria-label="Tool"
          />
          {toolNames ? (
            <datalist id="standing-grant-tool-suggestions">
              {toolNames.map((t) => (
                <option key={t} value={t} />
              ))}
            </datalist>
          ) : null}
        </label>
        <label className="field">
          <span>Expires</span>
          <input type="datetime-local" value={expiry} onChange={(e) => setExpiry(e.target.value)} aria-label="Expires" />
        </label>
      </ModalForm>
    </Modal>
  );
}
