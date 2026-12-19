"use client";

// BT-4 (S-151) / S-204: built-in tool configuration form.
// ToolCard renders one built-in tool (exec / web_fetch / web_search /
// send_message) with an enable toggle, the tool's pinned policy form
// (ADR-0012 §3), inline validation errors from the server (400),
// success feedback, and the per-tool updatedAt/updatedBy line.
//
// S-204: built-in tools are no longer a separate settings screen —
// they live on the unified Tools page and each tool's form opens on the
// tool configuration route (/settings/resources/tools/{name}). This
// component is the form itself; loading/saving lives in the route.

import { useId, useMemo, useState } from "react";
import { apiPatch, ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import { Loading } from "./Loading";
import { ToggleSwitch } from "./ToggleSwitch";
import {
  buildToolPayload,
  SEARCH_PROVIDERS,
  formFromTool,
  formatToolUpdate,
  toolsFromList,
  toolSaveErrorMessage,
  validateToolForm,
  isFileToolName,
  MAX_APPROVAL_WAIT_SECONDS,
  type BuiltinTool,
  type BuiltinToolName,
  type BuiltinToolsList,
  type ToolFormValues,
} from "../lib/builtinTools";
import { Select } from "./Select";

const TOOL_LABELS: Record<BuiltinToolName, string> = {
  exec: "exec — run terminal commands",
  web_fetch: "web_fetch — fetch a URL",
  web_search: "web_search — web search",
  send_message: "send_message — agent-to-agent messaging",
  send_inbox: "send_inbox — deliver to the squad owner's inbox",
  notify_owner: "notify_owner — action_required inbox ping",
  memory_search: "memory_search — long-term memory recall",
  spawn_subagent: "spawn_subagent — nested subagent delegation",
  // S-279: file tools.
  read: "read — read workspace files",
  write: "write — create/overwrite workspace files",
  edit: "edit — atomic exact-match edits",
  apply_patch: "apply_patch — structured atomic patches",
  // S-280: background process management.
  process: "process — manage background exec sessions",
  // S-281: built-in CRON.
  cron: "cron — scheduled tasks",
  // S-282: session inspection.
  sessions_list: "sessions_list — list visible sessions",
  sessions_history: "sessions_history — sanitized session/task history",
  session_status: "session_status — current run status card",
  // S-283: built-in BROWSER (ADR-0014).
  browser: "browser — quarantined headless browsing",
};

const TOOL_HINTS: Record<BuiltinToolName, string> = {
  exec: "Runs inside the agent pod (the container is the sandbox). Denied patterns are regexes matched against the full command before execution.",
  web_fetch: "GET only, ≤3 redirects with an SSRF re-check per hop. Private-network targets stay blocked unless explicitly allowed.",
  web_search: "Provider API keys live only in the control plane; agents call the search proxy and never see credentials.",
  send_message: "Queued through the control plane: same-squad always allowed, cross-squad needs an access grant. Reply threads are capped at 12 messages per correlation chain (S-164).",
  // S-232: the four built-ins that were missing from this page.
  send_inbox: "Delivers content a human asked you to send as an agent_message into your own squad owner's inbox. Capped body; no cross-squad reach.",
  notify_owner: "Files an action_required InboxMessage with your squad owner — no auto-action, one capped row per call.",
  memory_search: "Semantic recall over the agent's own agent_memory rows only (read-only, excludes rejected memories). No-ops unless memory embeddings are enabled platform-wide.",
  spawn_subagent: "Runs a nested agent loop inheriting this agent's model, grants, config and composed prompt from an empty context. The subagent cannot spawn further subagents. Each agent also needs the Subagents built-in grant (ADR-0023), and the agent pod must have subagents enabled (SKQUAD_SUBAGENT_ENABLED).",
  // S-279: file tools — the workspace jail is the security boundary.
  read: "Reads text files from the agent's task workspace only. Paths that resolve outside the workspace (via .. or symlinks) are rejected. Images return an attachment marker instead of binary content. Max bytes caps the returned content.",
  write: "Creates or overwrites files inside the agent's task workspace only (parent dirs created). maxBytes caps the content size. Path escapes outside the workspace are rejected.",
  edit: "Exact-match edits applied atomically: every oldText must occur exactly once in the original file and edits must not overlap — any failure writes nothing. maxBytes caps the resulting file.",
  apply_patch: "Applies a *** Begin Patch / *** End Patch changeset (Add/Update/Delete file with @@ context hunks) atomically inside the workspace. A failing hunk writes nothing. maxBytes caps the total bytes written across all patched files.",
  // S-280: background process management.
  process: "Controls background commands started with exec(background=true): list, poll, log, write (stdin), kill (whole process group) and clear. maxSessions caps concurrently-running background sessions per task; maxLogBytes caps each captured log (the session is killed when its log exceeds the cap).",
  // S-281: the scheduler runs in the control plane — jobs fire even when no pod is up.
  cron: "Lets agents schedule their own future work (one-shot 'at', fixed 'every' interval, or 5-field 'cron' with IANA timezone). Each fire materializes a task on the agent's board with the job's prompt, exactly like a delegate. maxActiveJobs caps how many enabled jobs one agent may hold; there is no per-call timeout because scheduling is control-plane-side.",
  // S-282: read-only inspection over existing agent-scoped endpoints —
  // the server's own authorization is the visibility boundary.
  sessions_list: "Read-only listing of what the agent can already see: its assigned tasks and its squad peer roster (GET /agents/me/tasks, /agents/me/peers). Never widens access; there are no policy knobs.",
  sessions_history: "Read-only sanitized history: one task's context (assigned tasks only), an agent's chat transcript, or the agent's own message history. Secret-shaped values are redacted, long bodies truncated, tool-call payloads hidden unless include_tools=true. No policy knobs.",
  session_status: "Read-only status card of the agent's own current run: agent id, bound model, task counts/active tasks, visible peers, elapsed time. Always self-scoped; unavailable fields are omitted, never fabricated. No policy knobs.",
  // S-283: the browser never runs in the agent pod — it is the
  // quarantined browser-service, driven through the tool gateway
  // (ADR-0014). This policy only bounds the runtime side; the
  // security-relevant ceilings live on the browser resource grant.
  browser: "Drives the platform's quarantined Playwright service (never the agent pod) through the tool gateway: open/snapshot/screenshot/click/type/close. Agents need a granted browser resource for the tool to do anything — without one it fails closed. maxSnapshotChars caps rendered page text; maxScreenshotBytes caps what the runtime persists per screenshot (returned as a workspace file reference, never inlined). Navigation ceilings (deny_hosts, max_pages) and per-agent session caps are enforced by the browser resource grant, not this policy.",
};

// BuiltinToolConfig is the admin config surface for ONE built-in tool,
// loaded from GET /admin/tools (platform_admin only). Rendered by the
// S-204 tool configuration route. Built-in tools are shipped with the
// platform and cannot be deleted — there is deliberately no delete
// affordance (and no delete route on the API).
export function BuiltinToolConfig({ name }: { readonly name: BuiltinToolName }) {
  const { token, mode } = useAuth();
  const list = useApi<BuiltinToolsList>("/admin/tools", 0);
  // Locally-saved config overlays the loaded list (no effect-driven setState).
  const [saved, setSaved] = useState<BuiltinTool | null>(null);

  const tool = useMemo(() => {
    if (saved && saved.name === name) return saved;
    return toolsFromList(list.data).find((t) => t.name === name) ?? null;
  }, [list.data, saved, name]);

  async function saveTool(n: BuiltinToolName, form: ToolFormValues): Promise<BuiltinTool> {
    const authedToken = mode === "oidc" ? "" : token;
    return apiPatch<BuiltinTool>(`/admin/tools/${n}`, authedToken, buildToolPayload(n, form));
  }

  return (
    <>
      <div className="section-head" style={{ marginTop: "var(--space-3)" }}>
        <h1 className="page-title">Built-in tool: {name}</h1>
        <span className="tool-badge">Built-in</span>
      </div>
      <p className="entity-meta">
        Built-in tools ship pre-installed with the platform. They can be enabled/disabled and
        policy-tuned here, but they cannot be deleted.
      </p>
      {list.error ? <div className="notice error">{list.error}</div> : null}
      {!tool && list.loading ? <div className="notice"><Loading>Loading tool configuration…</Loading></div> : null}
      {!tool && !list.loading && !list.error ? (
        <div className="notice">
          The control plane has not seeded <code>{name}</code>. (BT-2 migration pending?)
        </div>
      ) : null}
      {tool ? (
        <ToolCard
          tool={tool}
          onSave={saveTool}
          onUpdated={(updated) => setSaved(updated)}
        />
      ) : null}
    </>
  );
}

// ToolCard renders one tool's enable toggle + policy form. The card owns
// its form state; Save sends PATCH {enabled, policy} and the server's
// full config replaces the card on success.
export function ToolCard({
  tool,
  onSave,
  onUpdated,
}: {
  readonly tool: BuiltinTool;
  readonly onSave: (name: BuiltinToolName, form: ToolFormValues) => Promise<BuiltinTool>;
  readonly onUpdated: (updated: BuiltinTool) => void;
}) {
  const [form, setForm] = useState<ToolFormValues>(() => formFromTool(tool));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [savedNote, setSavedNote] = useState("");

  function setField<K extends keyof ToolFormValues>(key: K, value: ToolFormValues[K]) {
    setForm((f) => ({ ...f, [key]: value }));
    setSavedNote("");
  }

  function setDeniedPatterns(rows: string[]) {
    setField("deniedPatterns", rows);
  }

  async function save() {
    const clientErr = validateToolForm(tool.name, form);
    if (clientErr) {
      setError(clientErr);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const updated = await onSave(tool.name, form);
      onUpdated(updated);
      setForm(formFromTool(updated));
      setSavedNote("Saved.");
    } catch (err) {
      // 400 → the server's policy validation message, inline.
      if (err instanceof ApiError && err.status === 403) {
        setError("Forbidden — this settings surface requires the platform_admin role.");
      } else {
        setError(toolSaveErrorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="card" style={{ marginBottom: "var(--space-4)" }}>
      <div className="section-head">
        <h3>
          {TOOL_LABELS[tool.name]}{" "}
          <span className="entity-meta">
            ({form.enabled ? "status: ENABLED" : "status: disabled"})
          </span>
        </h3>
        <div
          className="field"
          style={{ flexDirection: "row", alignItems: "center", gap: 8 }}
        >
          {/* S-241: the old bare checkbox is replaced by the shared
              ToggleSwitch — same component as the tool tiles. */}
          <ToggleSwitch
            checked={form.enabled}
            disabled={busy}
            label={`Enable ${tool.name}`}
            onToggle={(next) => setField("enabled", next)}
          />
          <span>Enable this tool</span>
        </div>
      </div>
      <p className="entity-meta" style={{ marginTop: 0 }}>
        {TOOL_HINTS[tool.name]}
      </p>

      <div className="field-row">
        {tool.name !== "spawn_subagent" && tool.name !== "process" && tool.name !== "cron" ? (
          <label className="field">
            <span>Timeout (seconds)</span>
            <input
              type="number"
              min={1}
              value={form.timeoutSeconds}
              disabled={busy}
              onChange={(e) => setField("timeoutSeconds", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "exec" ? (
          <label className="field">
            <span>Max output (bytes)</span>
            <input
              type="number"
              min={1}
              value={form.maxOutputBytes}
              disabled={busy}
              onChange={(e) => setField("maxOutputBytes", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "web_fetch" || isFileToolName(tool.name) ? (
          <label className="field">
            <span>Max bytes</span>
            <input
              type="number"
              min={1}
              value={form.maxBytes}
              disabled={busy}
              onChange={(e) => setField("maxBytes", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "send_message" || tool.name === "send_inbox" || tool.name === "notify_owner" ? (
          <label className="field">
            <span>Max message chars</span>
            <input
              type="number"
              min={1}
              value={form.maxMessageChars}
              disabled={busy}
              onChange={(e) => setField("maxMessageChars", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "memory_search" ? (
          <label className="field">
            <span>Max results</span>
            <input
              type="number"
              min={1}
              value={form.maxResults}
              disabled={busy}
              onChange={(e) => setField("maxResults", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "process" ? (
          <>
            <label className="field">
              <span>Max sessions</span>
              <input
                type="number"
                min={1}
                value={form.maxSessions}
                disabled={busy}
                onChange={(e) => setField("maxSessions", e.target.value)}
              />
            </label>
            <label className="field">
              <span>Max log bytes</span>
              <input
                type="number"
                min={1}
                value={form.maxLogBytes}
                disabled={busy}
                onChange={(e) => setField("maxLogBytes", e.target.value)}
              />
            </label>
          </>
        ) : null}
        {tool.name === "cron" ? (
          <label className="field">
            <span>Max active jobs</span>
            <input
              type="number"
              min={1}
              value={form.maxActiveJobs}
              disabled={busy}
              onChange={(e) => setField("maxActiveJobs", e.target.value)}
            />
          </label>
        ) : null}
        {tool.name === "browser" ? (
          <>
            <label className="field">
              <span>Max snapshot chars</span>
              <input
                type="number"
                min={1}
                value={form.maxSnapshotChars}
                disabled={busy}
                onChange={(e) => setField("maxSnapshotChars", e.target.value)}
              />
            </label>
            <label className="field">
              <span>Max screenshot bytes</span>
              <input
                type="number"
                min={1}
                value={form.maxScreenshotBytes}
                disabled={busy}
                onChange={(e) => setField("maxScreenshotBytes", e.target.value)}
              />
            </label>
          </>
        ) : null}
        {tool.name === "web_search" ? (
          <>
            <label className="field">
              <span>Max results</span>
              <input
                type="number"
                min={1}
                value={form.maxResults}
                disabled={busy}
                onChange={(e) => setField("maxResults", e.target.value)}
              />
            </label>
            <label className="field">
              <span>Provider</span>
              <Select
                value={form.provider}
                disabled={busy}
                onChange={(v) => setField("provider", v)}
                options={SEARCH_PROVIDERS.map((p) => ({ value: p, label: p }))}
              />
            </label>
          </>
        ) : null}
      </div>

      {tool.name === "web_fetch" ? (
        <label className="field" style={{ flexDirection: "row", alignItems: "center", gap: 8 }}>
          <input
            type="checkbox"
            checked={form.allowPrivateNetwork}
            disabled={busy}
            onChange={(e) => setField("allowPrivateNetwork", e.target.checked)}
            aria-label="Allow private network targets"
          />
          <span>Allow private network (SSRF guard off for RFC1918/CGNAT/link-local)</span>
        </label>
      ) : null}

      {tool.name === "exec" ? (
        <>
          <ExecTierPolicyFields
            minTier={form.minTier}
            approvalWaitSeconds={form.approvalWaitSeconds}
            disabled={busy}
            onMinTier={(v) => setField("minTier", v)}
            onApprovalWait={(v) => setField("approvalWaitSeconds", v)}
          />
          <DeniedPatternsEditor rows={form.deniedPatterns} disabled={busy} onChange={setDeniedPatterns} />
        </>
      ) : null}

      <div style={{ display: "flex", gap: 8, alignItems: "center", marginTop: "var(--space-4)" }}>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={() => { void save(); }}>
          {busy ? <Loading>Saving…</Loading> : <>Save {tool.name}</>}
        </button>
        {savedNote ? (
          <output className="notice" aria-live="polite">
            {savedNote}
          </output>
        ) : null}
        {error ? (
          <span className="notice error" role="alert">
            {error}
          </span>
        ) : null}
      </div>
      <p className="entity-meta" style={{ marginBottom: 0, marginTop: "var(--space-2)" }}>
        {formatToolUpdate(tool)}
      </p>
    </div>
  );
}

// DeniedPatternsEditor: add/remove rows of regex strings.
let patternSeq = 0;
// S-189/S2004: shared removal helper keeps the row handlers under the
// function-nesting depth limit.
function removeAt<T>(list: readonly T[], idx: number): T[] {
  return list.filter((_, i) => i !== idx);
}

export function DeniedPatternsEditor({
  rows,
  disabled,
  onChange,
}: {
  readonly rows: string[];
  readonly disabled: boolean;
  readonly onChange: (rows: string[]) => void;
}) {
  // S-189: stable per-row ids so editing a row never remounts it (content
  // keys would lose focus on every keystroke). Ids are owned by this
  // component and updated alongside every add/remove it performs; the
  // parent's rows only change through these handlers.
  const uid = useId();
  const [rowIds, setRowIds] = useState<string[]>(() => rows.map(() => `${uid}-p${++patternSeq}`));
  return (
    <div className="field">
      <span>Denied patterns (regex, matched against the full command)</span>
      {rows.map((row, i) => (
        <div key={rowIds[i]} style={{ display: "flex", gap: 8, alignItems: "center", marginTop: 4 }}>
          <input
            type="text"
            value={row}
            disabled={disabled}
            style={{ flex: 1 }}
            placeholder="rm\\s+-rf\\s+/"
            onChange={(e) => {
              const next = [...rows];
              next[i] = e.target.value;
              onChange(next);
            }}
          />
          <button
            type="button"
            className="btn btn-sm btn-danger"
            disabled={disabled}
            aria-label={`Remove denied pattern ${i + 1}`}
            onClick={() => {
              setRowIds((prev) => removeAt(prev, i));
              onChange(removeAt(rows, i));
            }}
          >
            Remove
          </button>
        </div>
      ))}
      <div style={{ marginTop: 4 }}>
        <button
          type="button"
          className="btn btn-sm"
          disabled={disabled}
          onClick={() => {
            setRowIds((prev) => [...prev, `${uid}-p${++patternSeq}`]);
            onChange([...rows, ""]);
          }}
        >
          + Add pattern
        </button>
      </div>
    </div>
  );
}

// ADR-0028: the platform's floor for every agent's command access, and
// how long a High agent waits for the owner to answer an approval.
function ExecTierPolicyFields({
  minTier,
  approvalWaitSeconds,
  disabled,
  onMinTier,
  onApprovalWait,
}: {
  readonly minTier: string;
  readonly approvalWaitSeconds: string;
  readonly disabled: boolean;
  readonly onMinTier: (value: string) => void;
  readonly onApprovalWait: (value: string) => void;
}) {
  return (
    <div className="field-row">
      <label className="field">
        <span>Minimum command access</span>
        <select value={minTier} disabled={disabled} onChange={(e) => onMinTier(e.target.value)}>
          <option value="">None (owners choose)</option>
          <option value="low">Low</option>
          <option value="medium">Medium</option>
          <option value="high">High</option>
        </select>
        <span className="field-hint">Agents below this run at this level instead.</span>
      </label>
      <label className="field">
        <span>Approval wait (seconds)</span>
        <input
          type="number"
          min={0}
          max={MAX_APPROVAL_WAIT_SECONDS}
          placeholder="300"
          value={approvalWaitSeconds}
          disabled={disabled}
          onChange={(e) => onApprovalWait(e.target.value)}
        />
        <span className="field-hint">How long a High agent waits for the owner to answer. 0 to 3600; empty means 300.</span>
      </label>
    </div>
  );
}
