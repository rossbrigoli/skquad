"use client";

// S-416: "Add MCP server" dialog. Registering a server makes the control
// plane connect to it with the token and list its tools; the request
// fails (and nothing is saved) when the server cannot be reached. No
// tool is callable until it is approved on the server's page, unless the
// optional allowlist names it here.

import { useState } from "react";
import { apiPost, type RegistryResource } from "../lib/api";
import { useAuth } from "../lib/auth";
import {
  buildMcpServerPayload,
  emptyMcpServerForm,
  validateMcpServerForm,
  type McpServerForm,
} from "../lib/mcpResources";
import { IconChevronDown } from "./icons";
import { Modal, ModalForm } from "./Modal";
import { Select } from "./Select";

export function McpServerModal({
  onClose,
  onSaved,
}: {
  readonly onClose: () => void;
  readonly onSaved: (created: RegistryResource | null) => void;
}) {
  const { token } = useAuth();
  const [form, setForm] = useState<McpServerForm>(emptyMcpServerForm);
  const [limitsOpen, setLimitsOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  function set<K extends keyof McpServerForm>(key: K, value: McpServerForm[K]) {
    setForm((f) => ({ ...f, [key]: value }));
  }

  return (
    <Modal title="Add MCP server" onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel="Add server"
        submitDisabled={form.name.trim() === "" || form.url.trim() === "" || form.token.trim() === ""}
        onCancel={onClose}
        onSubmit={async () => {
          const problem = validateMcpServerForm(form);
          if (problem) {
            setError(problem);
            return;
          }
          setError("");
          setBusy(true);
          try {
            const created = await apiPost<RegistryResource>("/registry/mcp", token, buildMcpServerPayload(form));
            onSaved(created ?? null);
          } catch (err) {
            setError(err instanceof Error ? err.message : "Could not add the server");
            setBusy(false);
          }
        }}
      >
        <p className="modal-intro">
          skquad connects to the server when you add it and lists its tools. Agents can call a tool only after you
          approve it on the server&rsquo;s page.
        </p>
        <label className="field">
          <span>Name</span>
          <input value={form.name} onChange={(e) => set("name", e.target.value)} placeholder="e.g. linear" autoFocus />
        </label>
        <label className="field">
          <span>Description</span>
          <input
            value={form.description}
            onChange={(e) => set("description", e.target.value)}
            placeholder="What agents use it for (optional)"
          />
        </label>
        <label className="field">
          <span>Server URL</span>
          <input
            className="mono"
            inputMode="url"
            value={form.url}
            onChange={(e) => set("url", e.target.value)}
            placeholder="https://mcp.example.com/mcp"
            spellCheck={false}
          />
        </label>
        <div className="field">
          <label className="field-label" htmlFor="mcp-token">
            Access token
          </label>
          <input
            id="mcp-token"
            type="password"
            autoComplete="off"
            aria-describedby="mcp-token-hint"
            value={form.token}
            onChange={(e) => set("token", e.target.value)}
            spellCheck={false}
          />
          <small id="mcp-token-hint" className="field-hint">
            Sent to the server as a bearer token. skquad stores it; agents never see it.
          </small>
        </div>
        <label className="field">
          <span>Network</span>
          <Select
            value={form.network}
            onChange={(v) => set("network", v as McpServerForm["network"])}
            options={[
              { value: "public", label: "Public internet" },
              { value: "internal", label: "Private network (inside the cluster)" },
            ]}
          />
        </label>

        <div className={limitsOpen ? "modal-disclosure is-open" : "modal-disclosure"}>
          <button
            type="button"
            className="modal-disclosure-toggle"
            aria-expanded={limitsOpen}
            aria-controls="mcp-limits"
            onClick={() => setLimitsOpen((v) => !v)}
          >
            <span className="modal-disclosure-chevron" aria-hidden="true">
              <IconChevronDown />
            </span>
            <span>Limits and billing</span>
            <span className="modal-disclosure-note">optional</span>
          </button>
          {limitsOpen ? (
            <div id="mcp-limits" className="modal-disclosure-body">
              <div className="field">
                <label className="field-label" htmlFor="mcp-allow">
                  Allow these tools now
                </label>
                <textarea
                  id="mcp-allow"
                  className="mono"
                  rows={2}
                  aria-describedby="mcp-allow-hint"
                  value={form.toolsAllow}
                  onChange={(e) => set("toolsAllow", e.target.value)}
                  placeholder={"search_issues\nget_*"}
                  spellCheck={false}
                />
                <small id="mcp-allow-hint" className="field-hint">
                  One tool name per line; * matches any text. Each must match a tool the server lists. Leave empty to
                  approve tools one by one.
                </small>
              </div>
              <label className="field">
                <span>Always block these tools</span>
                <textarea
                  className="mono"
                  rows={2}
                  value={form.toolsDeny}
                  onChange={(e) => set("toolsDeny", e.target.value)}
                  placeholder="delete_*"
                  spellCheck={false}
                />
              </label>
              <label className="field">
                <span>Calls per minute</span>
                <input
                  inputMode="numeric"
                  value={form.ratePerMin}
                  onChange={(e) => set("ratePerMin", e.target.value)}
                  placeholder="No limit"
                />
              </label>
              <label className="field field-checkbox">
                <input type="checkbox" checked={form.metered} onChange={(e) => set("metered", e.target.checked)} />
                <span>Charge per call</span>
              </label>
              {form.metered ? (
                <label className="field">
                  <span>Price per call (USD)</span>
                  <input
                    type="number"
                    min="0"
                    step="0.0001"
                    value={form.pricePerCall}
                    onChange={(e) => set("pricePerCall", e.target.value)}
                    placeholder="0.0000"
                  />
                </label>
              ) : null}
            </div>
          ) : null}
        </div>
      </ModalForm>
    </Modal>
  );
}
