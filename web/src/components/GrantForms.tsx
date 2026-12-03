"use client";

// S-331: creation forms for the grants surface. GrantRequestsPanel grew
// a "Request access" form (POST /grant-requests — the workflow the
// Inbox/agent side already feeds); StandingGrantsPanel grew a "New
// standing grant" form (POST /standing-grants — direct pre-
// authorization, owner/admin only). Both forms are collapsed behind a
// toggle so the review lists stay the default view.
//
// The forms stay generic: resource + agent (+ tool/scope/expiry). No CI
// or vendor concepts leak in — same posture as the WATCH/wait_for work.

import { useState } from "react";
import { useAuth } from "../lib/auth";
import { useGrantPickers, type GrantPickers, type GrantResourceOption } from "../lib/grantPickers";
import { createGrantRequest, createStandingGrant } from "../lib/grantsApi";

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
      <select value={value} onChange={(e) => onChange(e.target.value)} aria-label="Resource">
        <option value="">— choose a resource —</option>
        {[...groups.entries()].map(([category, items]) => (
          <optgroup key={category} label={category}>
            {items.map((r) => (
              <option key={r.id} value={r.id}>
                {r.name}
                {r.riskTier ? ` · ${r.riskTier} tier` : ""}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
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
      <select value={value} onChange={(e) => onChange(e.target.value)} aria-label="Agent">
        <option value="">— choose an agent —</option>
        {pickers.agents.map((a) => (
          <option key={a.id} value={a.id}>
            {a.name} ({a.squadName})
          </option>
        ))}
      </select>
    </label>
  );
}

function FormToggle({ label, open, onToggle }: {
  readonly label: string;
  readonly open: boolean;
  readonly onToggle: () => void;
}) {
  return (
    <button type="button" className="btn btn-sm grant-form-toggle" aria-expanded={open} onClick={onToggle}>
      {label}
    </button>
  );
}

// GrantRequestForm lets a user ask for an agent→resource grant. The
// backend decides routing: BYO non-high-tier requests auto-approve
// (banner says so), everything else lands in the owner/admin queues.
export function GrantRequestForm({ onCreated }: { readonly onCreated: () => void }) {
  const pickers = useGrantPickers();
  const apiToken = useApiToken();
  const [open, setOpen] = useState(false);
  const [resourceId, setResourceId] = useState("");
  const [agentId, setAgentId] = useState("");
  const [scope, setScope] = useState("");
  const [expiry, setExpiry] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");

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
      setDone(res.auto_approved
        ? "Auto-approved — the grant is already in effect."
        : `Request ${res.id ?? ""} submitted — waiting for the owner to review.`.trim());
      setScope("");
      setExpiry("");
      onCreated();
    } catch (err) {
      setError(errMessage(err, "grant request failed"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="grant-request-form">
      <FormToggle label="Request access" open={open} onToggle={() => setOpen((v) => !v)} />
      {open ? (
        <div className="grant-create-fields">
          {pickers.error ? <div className="notice error">{pickers.error}</div> : null}
          <ResourceSelect pickers={pickers} value={resourceId} onChange={setResourceId} />
          <AgentSelect pickers={pickers} value={agentId} onChange={setAgentId} />
          <label className="field">
            <span>Requested scope (JSON, optional)</span>
            <textarea
              value={scope}
              onChange={(e) => setScope(e.target.value)}
              placeholder='{"tools_allow":["search"]}'
              aria-label="Requested scope JSON"
              rows={3}
            />
          </label>
          <label className="field">
            <span>Expiry (optional)</span>
            <input type="datetime-local" value={expiry} onChange={(e) => setExpiry(e.target.value)} aria-label="Expiry" />
          </label>
          {error ? <div className="notice error" role="alert">{error}</div> : null}
          {done ? <div className="notice success" role="status">{done}</div> : null}
          <div className="confirmation-action-row">
            <button type="button" className="btn btn-primary grant-request-submit" disabled={busy || pickers.loading} onClick={submit}>
              Submit request
            </button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

// StandingGrantCreateForm pre-authorizes (resource, agent, tool) until
// an expiry — the same row the confirmation "Approve This and Future"
// button creates, available up front. Tool suggestions come from the
// selected resource&apos;s MCP tool snapshot when it has one.
export function StandingGrantCreateForm({ onCreated }: { readonly onCreated: () => void }) {
  const pickers = useGrantPickers();
  const apiToken = useApiToken();
  const [open, setOpen] = useState(false);
  const [resourceId, setResourceId] = useState("");
  const [agentId, setAgentId] = useState("");
  const [tool, setTool] = useState("");
  const [expiry, setExpiry] = useState(defaultExpiryLocal);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");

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
      setDone(`Standing grant ${grant.id} active until ${grant.expires_at.slice(0, 10)}.`);
      setTool("");
      onCreated();
    } catch (err) {
      setError(errMessage(err, "standing grant creation failed"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="standing-grant-create-form">
      <FormToggle label="New standing grant" open={open} onToggle={() => setOpen((v) => !v)} />
      {open ? (
        <div className="grant-create-fields">
          {pickers.error ? <div className="notice error">{pickers.error}</div> : null}
          <ResourceSelect pickers={pickers} value={resourceId} onChange={setResourceId} />
          <AgentSelect pickers={pickers} value={agentId} onChange={setAgentId} />
          <label className="field">
            <span>Tool</span>
            <input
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
          {error ? <div className="notice error" role="alert">{error}</div> : null}
          {done ? <div className="notice success" role="status">{done}</div> : null}
          <div className="confirmation-action-row">
            <button type="button" className="btn btn-primary standing-grant-create-submit" disabled={busy || pickers.loading} onClick={submit}>
              Create standing grant
            </button>
          </div>
        </div>
      ) : null}
    </div>
  );
}
