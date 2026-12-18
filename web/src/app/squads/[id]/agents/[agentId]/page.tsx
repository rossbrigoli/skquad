"use client";

import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { Fragment, useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { ActivityFeed } from "../../../../../components/ActivityFeed";
import { ConfirmDialog } from "../../../../../components/ConfirmDialog";
import { EmptyState } from "../../../../../components/EmptyState";
import { Loading, LoadingMark } from "../../../../../components/Loading";
import { MarkdownMessage } from "../../../../../components/MarkdownMessage";
import { LiveReply } from "../../../../../components/LiveReply";
import { EffectivePromptPanel } from "../../../../../components/EffectivePromptPanel";
import { PromptRevisionsPanel } from "../../../../../components/PromptRevisionsPanel";
import { PromptTierEditor } from "../../../../../components/PromptTierEditor";
import { Modal, ModalForm } from "../../../../../components/Modal";
import { StatusChip } from "../../../../../components/StatusChip";
import { RuntimePresence } from "../../../../../components/RuntimePresence";
import { activityRows, parseAuditPage } from "../../../../../lib/auditView";
import {
  DEFAULT_AGENT_STORAGE_SIZE,
  isValidStorageSize,
  storageInputIsGiB,
  storageSizeFromInput,
  storageSizeInput,
} from "../../../../../lib/agentStorage";
import { SettingsDisclosure } from "../../../../../components/SettingsDisclosure";
import {
  SettingsNav,
  SettingsSaveBar,
  SettingsSection,
  UnitInput,
  type SettingsNavSection,
} from "../../../../../components/SettingsLayout";
import { chatSenderAttribution } from "../../../../../lib/actorDisplay";
import {
  agentModelInfo,
  browserIndicator,
  contextUsage,
  SIDE_PANEL_STORAGE_KEY,
  storedSideWidth,
} from "../../../../../lib/agentView";
import { SplitHandle } from "../../../../../components/SplitHandle";
import { useApi } from "../../../../../lib/useApi";
import { useAuth } from "../../../../../lib/auth";
import {
  apiDelete,
  apiGet,
  apiPatch,
  apiPost,
  type Agent,
  type AgentPermission,
  type AuditEntry,
  type BoardPayload,
  type Message,
  type RegistryResource,
  type Squad,
  type Task,
} from "../../../../../lib/api";
import { formatRelativeTime, leaseState, orText, plural } from "../../../../../lib/format";
import {
  agentTurnPending,
  chatQueue,
  inAnswerOrder,
  chatContextTokens,
  chatToolCalls,
  isTurnErrorMessage,
  prettyToolArgs,
  sortChatMessages,
  placeByTime,
  stripStatusMarker,
  subagentSummary,
  summarizeToolArgs,
  truncateText,
  uniqueContentKeys,
  chatTaskId,
  taskMarkerLabel,
  taskMarkerViews,
  taskRunState,
  type ChatToolCall,
  type SubagentInfo,
} from "../../../../../lib/chat";
import { formatTaskRef } from "../../../../../lib/taskRef";
import {
  CHAT_POLL_FALLBACK_MS,
  CHAT_POLL_STREAMING_MS,
  liveTurnViews,
  liveViewsSize,
  thoughtForLabel,
  useChatStream,
  type LiveTurns,
  type LiveTurnView,
} from "../../../../../lib/chatStream";
import { pickWorkingVerb } from "../../../../../lib/workingVerbs";
import { SubagentThreadPanel } from "../../../../../components/SubagentThreadPanel";
import { ChatApprovalCard } from "../../../../../components/ChatApprovalCard";
import { useAgentConfirmations } from "../../../../../lib/useAgentConfirmations";
import { AgentInboxPanel } from "../../../../../components/AgentInboxPanel";
import { AgentSetupNotice } from "../../../../../components/AgentSetupNotice";
import { AgentScheduledJobsPanel } from "../../../../../components/AgentScheduledJobsPanel";
import { AgentMemoryPanel } from "../../../../../components/AgentMemoryPanel";
import { WorkspaceExplorer } from "../../../../../components/WorkspaceExplorer";
import { AttachmentThumbs } from "../../../../../components/AttachmentThumbs";
import { MAX_MESSAGE_ATTACHMENTS, extractPastedImages, messageAttachments, validateImageFile, type UploadRef } from "../../../../../lib/uploads";
import { apiUploadImage } from "../../../../../lib/api";
import { agentStatus } from "../../../../../lib/status";
import { resolveThinkingLevel, thinkingLevelLabel } from "../../../../../lib/thinking";
import {
  agentFlavorOf,
  flavorLabel,
  flavorRebuildNote,
  parseAgentFlavors,
  type AgentFlavor,
  type AgentFlavorsPayload,
} from "../../../../../lib/agentFlavors";
import {
  fetchSlashCommands,
  filterSlashCommands,
  LEGACY_COMPOSER_COMMANDS,
  matchSlashCommand,
  slashQuery,
  type SlashCommand,
} from "../../../../../lib/slashCommands";
import type { AIModel } from "../../../../../lib/aimodels";
import {
  agentNeedsSetup,
  bindingWarnings,
  buildBindingPayload,
  fallbackChoices,
  findModelById,
  modelLabel,
  selectableModels,
  withCurrentOption,
} from "../../../../../lib/agentLlm";
import { foldRestConstraints, grantConstraintsLabel, restCeilingSummary, splitList, type RestCeiling } from "../../../../../lib/restResources";
import { buildGitGrantConstraints, gitCeilingSummary, gitGrantConstraintsLabel, type GitCeiling, type GitGrantConstraints } from "../../../../../lib/gitResources";
import { RestAgentCredential } from "../../../../../components/RestAgentCredential";
import { GitAgentCredential } from "../../../../../components/GitAgentCredential";
import { SshAgentCredential } from "../../../../../components/SshAgentCredential";
import { AgentToolsSection } from "../../../../../components/AgentToolsSection";
import { BuiltinGrantsSection } from "../../../../../components/BuiltinGrantsSection";
import { CommandAccessDisclosure } from "../../../../../components/ExecSettingsSection";
import { useExecSettings } from "../../../../../lib/useExecSettings";
import { useBuiltinGrants } from "../../../../../lib/useBuiltinGrants";
import { SQUAD_OWNER_ONLY_NOTE, grantableBuiltinNames, type BuiltinGrantsView } from "../../../../../lib/builtinGrants";
import { browserChip } from "../../../../../lib/browserState";
import type { AgentInboxSnapshot } from "../../../../../lib/inbox";
import {
  GRANT_CATEGORIES,
  grantCandidates,
  grantCategoryIndexFor,
  groupGrantsByCategory,
  isAlreadyGranted,
  isBrowserResource,
  isSystemWebResource,
  mcpApprovalSummary,
} from "../../../../../lib/grantCategories";
import {
  GrantAlreadyHeldError,
  grantEntry,
  type GrantEntry,
  revokeAgentGrant,
  sameGrant,
  updateGrantSet,
  withAddedGrant,
  withEditedGrant,
} from "../../../../../lib/agentGrantSet";
import { Select } from "../../../../../components/Select";

// S3776 extractions from AgentProfilePage — presentation split, no behavior change.


function TaskListSection({
  title,
  tasks,
  squadId,
  status,
  leaseLabel,
  onShowThread,
}: Readonly<{
  title: string;
  tasks: Task[];
  squadId: string;
  status: "running" | "stalled";
  leaseLabel: string;
  // S-301: open the right-hand subagent-thread panel for this task —
  // the same affordance as the regular spawn_subagent chip. The inline
  // thread dump (S-299) is gone: nested turns no longer flood the chat.
  onShowThread: (task: Task) => void;
}>) {
  if (tasks.length === 0) {
    return null;
  }
  return (
    <section style={{ marginTop: "var(--space-5)" }}>
      <h2 style={{ fontSize: "var(--text-lg)", margin: "0 0 var(--space-3)" }}>{title}</h2>
      <div className="entity-list">
        {tasks.map((task) => (
          <div key={task.id} className="entity-row task-card-row">
            <Link href={`/squads/${squadId}/tasks/${task.id}`} className="entity-main">
              <span className="entity-title">{task.title}</span>
              <span className="entity-meta">
                {leaseLabel} {formatRelativeTime(task.lease_expires_at)}
              </span>
            </Link>
            <div className="entity-side">
              <StatusChip status={status} />
              <button type="button" className="btn btn-sm" onClick={() => onShowThread(task)}>
                Details
              </button>
              <Link href={`/squads/${squadId}/tasks/${task.id}`} className="btn btn-sm">
                Show task
              </Link>
            </div>
          </div>
        ))}
      </div>
    </section>
  );
}

// S-301: the chat task-card Details panel. Polls the task's live
// subagent-thread snapshot (a replaceable view published by the runner
// each turn) and renders it with the same SubagentThreadPanel the
// regular spawn_subagent chip uses.
type SubagentThreadResponse = {
  snapshot?: {
    thread?: import("../../../../../lib/chat").SubagentThreadEntry[];
    turns?: number;
    steps?: string[];
  };
  running?: boolean;
  updated_at?: string;
};

function TaskSubagentThreadPanel({
  task,
  onClose,
}: Readonly<{
  task: Task;
  onClose: () => void;
}>) {
  const snap = useApi<SubagentThreadResponse>(`/tasks/${task.id}/subagent-thread`, 4000);
  const info: SubagentInfo = {
    thread: snap.data?.snapshot?.thread ?? [],
    turns: snap.data?.snapshot?.turns ?? 0,
    steps: snap.data?.snapshot?.steps ?? [],
  };
  const ref = formatTaskRef(task);
  // S-416: the header names the task as the chat row does; the state chip
  // is Live while the nested run is in flight.
  const state = snap.data?.running ? taskRunState("in-progress", false) : taskRunState(task.status, false);
  return (
    <SubagentThreadPanel
      info={info}
      onClose={onClose}
      title={ref ? `${ref} · ${task.title}` : task.title}
      state={state}
      task={orText(task.description, task.title)}
      emptyText={
        snap.loading && !snap.data ? <Loading>Loading task thread…</Loading> : "No sub-agent activity captured for this task yet."
      }
    />
  );
}

// S-416 (AgentSubagent board): a task run reads as one quiet divider,
// "Task T-29 · 2 hours ago", and one task row under it: the run's state,
// "T-29 · title", and Details, which opens the sub-agent thread beside the
// chat (live or after the run). taskMarkerViews (lib/chat) decides which
// lifecycle message draws which.
function TaskRunDivider({ refLabel, at }: Readonly<{ refLabel: string; at?: string }>) {
  const when = formatRelativeTime(at);
  return (
    // Its visible text names it: "Task T-29 · 2 hours ago".
    <div className="chat-task-divider">
      <span className="chat-task-divider-line" aria-hidden="true" />
      <span className="chat-task-divider-label">
        Task {refLabel}
        {when ? ` · ${when}` : ""}
      </span>
      <span className="chat-task-divider-line" aria-hidden="true" />
    </div>
  );
}

function TaskRunRow({
  msg,
  task,
  taskId,
  done,
  open,
  onShowDetails,
}: Readonly<{
  msg: Message;
  task: Task | undefined;
  taskId: string;
  done: boolean;
  open: boolean;
  onShowDetails: (taskId: string) => void;
}>) {
  const { ref, title } = taskMarkerLabel(msg, task);
  const state = taskRunState(task?.status, done);
  return (
    <article className={state.live ? "chat-task-run is-live" : "chat-task-run"} aria-label={ref ? `${ref} · ${title}` : title}>
      <span className={`chip ${state.chipClass}`}>{state.label}</span>
      <span className="chat-task-run-title" title={title}>
        {ref ? <strong>{ref}</strong> : null}
        <span>{ref ? ` · ${title}` : title}</span>
      </span>
      {taskId ? (
        <button
          type="button"
          className={open ? "btn btn-sm is-open" : "btn btn-sm"}
          aria-pressed={open}
          onClick={() => onShowDetails(taskId)}
        >
          Details
        </button>
      ) : null}
    </article>
  );
}

// S-357: grant.resource_type → registry URL path (mirrors the CP's
// registryTypeFromRequest switch). Used to resolve grant GUIDs to the
// human-readable names the grant modal already shows.
const REGISTRY_PATHS: Record<string, string> = {
  skill: "skills",
  tool: "tools",
  api: "apis",
  rest: "rest",
  web: "web",
  mcp: "mcp",
  git: "git",
  ssh: "ssh",
  knowledge_base: "knowledge-bases",
  project_workspace: "project-workspaces",
};

// One registry fetch per distinct grant type; returns `${type}:${id}` →
// name plus a done flag (rows show the GUID until resolution, and an
// "unregistered" hint once resolution proves the resource is gone).
// `browsers` holds the keys of mcp grants on the Web Browser resource.
type RegistryNames = { names: Map<string, string>; browsers: Set<string>; done: boolean };

function useRegistryNames(
  token: string,
  types: string[],
): RegistryNames {
  const [resolved, setResolved] = useState<(RegistryNames & { key: string }) | null>(null);
  const key = types.join(",");
  useEffect(() => {
    // Empty token is valid in OIDC mode (cookie auth) — same contract
    // as useApi; gating on token here broke name resolution for SSO users.
    if (key === "") return;
    let alive = true;
    void Promise.all(
      key.split(",").map(async (t) => {
        const path = REGISTRY_PATHS[t];
        if (!path) return [];
        try {
          const list = await apiGet<RegistryResource[]>(`/registry/${path}`, token);
          return (list ?? []).map((r) => [`${t}:${r.id}`, r.name, t === "mcp" && isBrowserResource({ ...r, type: "mcp" })] as const);
        } catch {
          return []; // unreachable registry type — rows fall back to the GUID
        }
      }),
    ).then((groups) => {
      if (!alive) return;
      const map = new Map<string, string>();
      const browserKeys = new Set<string>();
      for (const g of groups)
        for (const [k, n, isBrowser] of g) {
          map.set(k, n);
          if (isBrowser) browserKeys.add(k);
        }
      setResolved({ key, names: map, browsers: browserKeys, done: true });
    });
    return () => {
      alive = false;
    };
  }, [token, key]);
  return resolved?.key === key ? resolved : { names: new Map(), browsers: new Set(), done: key === "" };
}

// A grant row's Edit and Revoke (none for a read-only viewer).
function GrantRowActions({
  grant,
  revoking,
  revokingId,
  builtinGrantsSupported,
  onEdit,
  onRevoke,
}: Readonly<{
  grant: AgentPermission;
  revoking: boolean;
  revokingId: string;
  builtinGrantsSupported: boolean;
  onEdit: (grant: AgentPermission) => void;
  onRevoke: (grant: AgentPermission) => void;
}>) {
  return (
    <>
      {["git", "rest", "api"].includes(grant.resource_type as string) ? (
        // S-358: constraints are editable in place — no revoke/regrant dance.
        <button type="button" className="btn btn-sm" disabled={revoking} onClick={() => onEdit(grant)}>
          Edit
        </button>
      ) : null}
      {builtinGrantsSupported && isSystemWebResource({ id: grant.resource_id, type: grant.resource_type }) ? (
        // S-390: revoking system-web here would also revoke the
        // web_fetch built-in (ADR-0023 D6); it is managed there.
        <span className="entity-meta">Manage under Built-in tools → Web Permissions</span>
      ) : (
        <button
          type="button"
          className="btn btn-sm btn-danger"
          disabled={revoking}
          // The PUT replaces the whole set, so the parent builds it
          // from a fresh read (lib/agentGrantSet), never from this
          // list, which may be stale.
          onClick={() => onRevoke(grant)}
        >
          {revokingId && revokingId === grant.id ? <Loading>Revoking…</Loading> : "Revoke"}
        </button>
      )}
    </>
  );
}

function GrantedResourcesSection({
  grants,
  registry,
  agentId,
  token,
  builtinGrantsSupported,
  blocked,
  onWritingChange,
  onGrantClick,
  onEdit,
  onRevoke,
  readOnly = false,
}: Readonly<{
  grants: AgentPermission[];
  // S-416: the resource names, read once by the Settings pane (its
  // Resources summary line uses them too).
  registry: RegistryNames;
  agentId: string;
  token: string;
  // S-390: the control plane answered GET /builtin-grants, so system-web
  // follows web_fetch and is managed under Built-in tools.
  builtinGrantsSupported: boolean;
  // S-390: a built-in grant write is in flight. A revoke, edit or grant
  // built from a read taken before it commits could drop the system-web
  // it adds, and with it web_fetch (ADR-0023 D6): all wait.
  blocked: boolean;
  // Reports this section's own revoke in flight (the Built-in tools
  // section waits for it, for the same reason).
  onWritingChange: (writing: boolean) => void;
  onGrantClick: () => void;
  onEdit: (grant: AgentPermission) => void;
  onRevoke: (grant: AgentPermission) => Promise<void>;
  // A platform admin who does not own the squad: the list, no changes.
  readOnly?: boolean;
}>) {
  const { names, browsers, done } = registry;
  // The grant being revoked and the last revoke failure, shown above the
  // list. While a revoke runs, Grant, Edit and Revoke are all disabled: each
  // is a read-then-PUT of the whole set, and one whose read lands before the
  // revoke's PUT and whose PUT lands after it would restore the revoked
  // grant. Writers in another tab or session are caught by the version
  // check: every PUT carries If-Match from its read (S-385).
  const [revokingId, setRevokingId] = useState("");
  const revoking = revokingId !== "" || blocked;
  const [revokeError, setRevokeError] = useState("");
  // The failure is about the list it was shown over: once the list's
  // content changes (the refresh shows the grant gone, or a later grant or
  // edit landed) it is stale, so it is cleared (render-time state reset).
  const grantsKey = grants
    .map((g) => `${g.resource_type}:${g.resource_id}:${JSON.stringify(g.constraints ?? null)}`)
    .join("|");
  const [errorGrantsKey, setErrorGrantsKey] = useState(grantsKey);
  if (errorGrantsKey !== grantsKey) {
    setErrorGrantsKey(grantsKey);
    setRevokeError("");
  }
  async function revoke(grant: AgentPermission) {
    setRevokingId(grant.id);
    onWritingChange(true);
    setRevokeError("");
    try {
      await onRevoke(grant);
    } catch (err) {
      setRevokeError(`Revoke failed: ${errMsg(err, "unknown error")}`);
    } finally {
      setRevokingId("");
      onWritingChange(false);
    }
  }
  return (
    <section style={{ marginTop: "var(--space-5)" }}>
      <div className="section-head">
        <h2>Granted resources</h2>
        {readOnly ? null : (
          <button type="button" className="btn btn-sm" disabled={revoking} onClick={onGrantClick}>
            + Grant access
          </button>
        )}
      </div>
      {readOnly ? <p className="field-hint">{SQUAD_OWNER_ONLY_NOTE}</p> : null}
      {revokeError ? (
        <div className="notice error" role="alert">
          {revokeError}{" "}
          <button type="button" className="btn btn-sm" onClick={() => setRevokeError("")}>
            Dismiss
          </button>
        </div>
      ) : null}
      {grants.length === 0 ? (
        <EmptyState
          title="No resource grants"
          hint="This agent cannot reach any registered workspaces, APIs or knowledge bases yet."
        />
      ) : (
        // S-390: grouped by type (Tools, APIs, Git repos, ...); each row
        // keeps its actions.
        groupGrantsByCategory(grants).map((group) => (
          <div key={group.key} data-testid={`grant-group-${group.key}`} style={{ marginBottom: "var(--space-3)" }}>
            <h3 style={{ fontSize: "var(--text-md)", margin: "0 0 var(--space-2)" }}>
              {group.label} <span className="entity-meta">({group.grants.length})</span>
            </h3>
            <div className="entity-list">
              {group.grants.map((grant) => (
                <div key={grant.id} className="entity-row">
                  <div className="entity-main">
                    {(() => {
                      // S-357: lead with the resource name; the GUID only earns
                      // screen space while unresolved (loading or unregistered).
                      const key = `${grant.resource_type}:${grant.resource_id}`;
                      const name = names.get(key);
                      return (
                        <>
                          <span className="entity-title" title={grant.resource_id}>
                            {name ?? (done ? `${grant.resource_type} (unregistered)` : grant.resource_type)}
                          </span>
                          <span className="entity-meta mono">
                            {name ? grant.resource_type : `${grant.resource_type} ${grant.resource_id.slice(0, 12)}`}
                          </span>
                          {browsers.has(key) ? <span className="entity-meta">Web Browser</span> : null}
                          {builtinGrantsSupported && isSystemWebResource({ id: grant.resource_id, type: grant.resource_type }) ? (
                            // S-390 (ADR-0023 D6): held iff web_fetch is granted.
                            <span className="entity-meta">Follows the web_fetch grant (Built-in tools → Web Permissions)</span>
                          ) : null}
                        </>
                      );
                    })()}
                    {grantConstraintsLabel(grant.constraints) ? (
                      <span className="entity-meta">narrowing: {grantConstraintsLabel(grant.constraints)}</span>
                    ) : null}
                    {grant.resource_type === ("git" as string) && gitGrantConstraintsLabel(grant.constraints) ? (
                      // S-356: git grants narrow via allow_push / push_refs_allow.
                      <span className="entity-meta">constraints: {gitGrantConstraintsLabel(grant.constraints)}</span>
                    ) : null}
                    {["api", "rest"].includes(grant.resource_type as string) ? (
                      // TG-4c (S-259): own-vs-default credential per agent.
                      // "api" is the legacy alias the web types still use.
                      <RestAgentCredential resourceId={grant.resource_id} agentId={agentId} token={token} />
                    ) : null}
                    {grant.resource_type === ("git" as string) ? (
                      // TG-4b: same own-vs-default custody for git grants
                      // (bearer PAT, skquad-git- Secret prefix).
                      <GitAgentCredential resourceId={grant.resource_id} agentId={agentId} token={token} />
                    ) : null}
                    {grant.resource_type === ("ssh" as string) ? (
                      // S-349: own-vs-default static-key custody for ssh
                      // grants (CA-mode resources report the default only).
                      <SshAgentCredential resourceId={grant.resource_id} agentId={agentId} token={token} />
                    ) : null}
                  </div>
                  <div className="entity-side">
                    <span className="entity-meta">{formatRelativeTime(grant.created_at)}</span>
                    {readOnly ? null : (
                      <GrantRowActions
                        grant={grant}
                        revoking={revoking}
                        revokingId={revokingId}
                        builtinGrantsSupported={builtinGrantsSupported}
                        onEdit={onEdit}
                        onRevoke={(g) => void revoke(g)}
                      />
                    )}
                  </div>
                </div>
              ))}
            </div>
          </div>
        ))
      )}
    </section>
  );
}

function RuntimeIdentitySection({
  hasIdentity,
  hasModel,
  isOwner,
  busy,
  error,
  onAction,
}: Readonly<{
  hasIdentity: boolean;
  hasModel: boolean;
  isOwner: boolean;
  busy: boolean;
  error: string;
  onAction: () => Promise<void>;
}>) {
  return (
    <section style={{ marginTop: "var(--space-5)" }}>
      <div className="section-head">
        <h2>Runtime identity</h2>
        {isOwner && (hasIdentity ? (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onAction().catch(() => undefined)}>
            {busy ? <Loading>Rotating…</Loading> : "Rotate identity"}
          </button>
        ) : (
          <button type="button" className="btn btn-sm btn-primary" disabled={busy || !hasModel} onClick={() => onAction().catch(() => undefined)}>
            {busy ? <Loading>Provisioning…</Loading> : "Provision identity now"}
          </button>
        ))}
      </div>
      {error ? <div className="notice error">{error}</div> : null}
      <p style={{ color: "var(--ink-muted)", fontSize: "var(--text-sm)", margin: 0 }}>
        {hasIdentity
          ? "Identity provisioned — credentials live in the squad namespace as projected secrets. Rotating invalidates the previous credential."
          : "The squad owner can finish setup once a primary model is connected. This gives the agent the credentials it needs to run."}
      </p>
    </section>
  );
}

// S-189/S4323: agent profile page tabs.
// S-398: Chat, Routines (scheduled jobs), Workspace, Memory, Settings. The
// message queue moved into Settings as a collapsible section.
type AgentTab = "chat" | "config" | "workspace" | "scheduled" | "memory";

const AGENT_TABS: { id: AgentTab; label: string }[] = [
  { id: "chat", label: "Chat" },
  { id: "scheduled", label: "Routines" },
  { id: "workspace", label: "Workspace" },
  { id: "memory", label: "Memory" },
  { id: "config", label: "Settings" },
];

// S-189/S3776: pure helpers extracted from AgentProfilePage so its
// cognitive complexity stays under the limit.

function errMsg(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

// S-398 (UI v3): compact agent header. Initials, name and status, then
// "role · squad"; on the right the browser state and the task the agent is
// on (or stuck on). The S-178 metric tiles and the raw agent id are gone:
// cost lives in Cost Management, context in the composer, and storage and
// grants in Settings.
function AgentHeader({
  agent,
  squadId,
  squadName,
  restartNote,
  live,
  stalled,
}: {
  readonly agent: Agent | undefined;
  readonly squadId: string;
  readonly squadName: string | undefined;
  readonly restartNote: string;
  readonly live: Task[];
  readonly stalled: Task[];
}) {
  const browser = browserIndicator(agent?.browser);
  const current = live[0] ?? stalled[0];
  const currentRef = current ? formatTaskRef(current) || current.title || "a task" : "";
  return (
    <div className="agent-header">
      {/* S-416: a robot mark, as the design board draws it. */}
      <span className="agent-header-avatar" aria-hidden="true">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75">
          <rect x="5" y="8" width="14" height="11" rx="2" />
          <path d="M12 4v4M9 13h.01M15 13h.01" />
        </svg>
      </span>
      <div className="agent-header-id">
        <div className="agent-header-title">
          <h1>{agent?.name ?? "Agent"}</h1>
          {agent ? <StatusChip status={agentStatus(agent)} /> : null}
          <RuntimePresence agent={agent} />
        </div>
        <div className="agent-header-sub">
          {agent?.role ? agent.role : "No role set"}
          {squadName ? (
            <>
              {" · "}
              <Link href={`/squads/${squadId}`}>{squadName}</Link>
            </>
          ) : null}
        </div>
      </div>
      <div className="agent-header-actions">
        {/* S-304: restart is the "/restart" slash command; its outcome shows here. */}
        {restartNote ? <span className="field-hint">{restartNote}</span> : null}
        {browser ? (
          <span
            className={`agent-pill agent-pill-browser${browser.online ? " is-online" : ""}`}
            title={browser.title}
            data-testid="browser-indicator"
          >
            {/* Assistive tech reads the label; the drawn pill is decoration. */}
            <span className="sr-only">{browser.label}</span>
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" aria-hidden="true">
              <circle cx="12" cy="12" r="9" />
              <path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" />
            </svg>
            <span aria-hidden="true">Browser</span>
            <span className="agent-pill-dot" aria-hidden="true" />
          </span>
        ) : null}
        {current ? (
          <Link
            href={`/squads/${squadId}/tasks/${current.id}`}
            className={live[0] ? "agent-pill" : "agent-pill is-attention"}
            title={current.title}
          >
            {live[0] ? "Working on" : "Stalled on"} <strong>{currentRef}</strong>
          </Link>
        ) : null}
      </div>
    </div>
  );
}

// S3776: the reset/restart/identity actions moved to module scope so the
// page component keeps its cognitive-complexity budget. Behavior is
// identical to the former inline functions.
async function runResetChat(
  agentId: string,
  token: string,
  setNote: (note: string) => void,
  refresh: () => void,
) {
  setNote("");
  try {
    const res = await apiPost<{ archived: number }>(`/agents/${agentId}/chat/reset`, token, {});
    setNote(`Thread reset · ${res?.archived ?? 0} earlier message(s) archived to memory`);
    refresh();
  } catch (err) {
    setNote(errMsg(err, "reset failed"));
  }
}

async function runRestartAgent(agentId: string, token: string, setNote: (note: string) => void) {
  setNote("");
  try {
    const res = await apiPost<{ pods: number }>(`/agents/${agentId}/restart`, token, {});
    setNote(`Restarting agent (${res?.pods ?? 0} pod(s) evicted)`);
  } catch (err) {
    setNote(errMsg(err, "restart failed"));
  }
}

async function runIdentityAction(
  agentId: string,
  identityId: string | undefined,
  token: string,
  refresh: () => void,
  setBusy: (busy: boolean) => void,
  setError: (message: string) => void,
) {
  setBusy(true);
  setError("");
  try {
    await apiPost(identityId ? `/agents/${agentId}/identity/rotate` : `/agents/${agentId}/identity`, token, {});
    refresh();
  } catch (err) {
    const fallbackMsg = identityId ? "rotate failed" : "provision failed";
    setError(errMsg(err, fallbackMsg));
  } finally {
    setBusy(false);
  }
}

// S3776: the chat tab's JSX was extracted from AgentProfilePage so the
// page component stays under the cognitive-complexity limit. Rendering is
// identical to the former inline block.
function AgentChatSection(props: {
  readonly agent?: Agent;
  readonly onOpenSettings: () => void;
  readonly agentId: string;
  readonly squadId: string;
  readonly token: string;
  readonly messages: Message[];
  // ADR-0031 (S-477): replies being written, from the chat stream.
  readonly liveTurns: LiveTurns;
  readonly chatNote: string;
  readonly llmLabel: string;
  readonly contextTokens: number | null;
  readonly contextWindow: number | null;
  readonly thinkingLevel: string;
  readonly thinkingLevels: string[];
  readonly thinkingBusy: boolean;
  readonly onThinkingLevelChange: (level: string) => Promise<void>;
  readonly onSent: () => void;
  readonly taskThread: Task | null;
  readonly taskIndex: Record<string, Task>;
  readonly live: Task[];
  readonly stalled: Task[];
  readonly onOpenTaskThread: (task: Task) => void;
  readonly onCloseSidePanel: () => void;
  readonly onSlashReset: () => void;
  readonly onSlashRestart: () => void;
  readonly onSlashWake: () => void;
}) {
  const {
    agent, agentId, squadId, token, messages, liveTurns, chatNote, llmLabel, contextTokens, contextWindow,
    thinkingLevel, thinkingLevels, thinkingBusy, onThinkingLevelChange, onSent,
    taskThread, taskIndex, live, stalled, onOpenTaskThread, onCloseSidePanel,
    onSlashReset, onSlashRestart, onSlashWake,
  } = props;
  const agentName = agent?.name ?? "agent";
  const agentDisplayName = agent?.name ?? "this agent";
  // ADR-0028 D5: the agent's approval requests, where it asked.
  const approvals = useAgentConfirmations(agentId, token);
  const timed = useMemo(
    () =>
      approvals.confirmations.map((c) => ({
        id: `confirmation-${c.id}`,
        created_at: c.created_at,
        node: <ChatApprovalCard confirmation={c} agentName={agentName} token={token} onChanged={approvals.refresh} />,
      })),
    [approvals.confirmations, approvals.refresh, agentName, token],
  );
  if (agent && agentNeedsSetup(agent) && !messages.length && !live.length && !stalled.length && !timed.length) {
    return (
      <section className="chat-empty" aria-label={`Chat with ${agentName}`}>
        <div className="chat-avatar agent">{initials(agentName)}</div>
        <div className="chat-empty-title">{agentName} is saved</div>
        <p className="chat-empty-hint">You can review the role and instructions before connecting AI.</p>
        <button type="button" className="btn" onClick={props.onOpenSettings}>Review settings</button>
      </section>
    );
  }
  return (
    <section className="agent-chat-section" aria-label={`Chat with ${agentDisplayName}`}>
      {/* S-398: the header names the agent, so the old "Talk to" heading is gone. */}
      {chatNote ? <p className="field-hint agent-chat-note">{chatNote}</p> : null}
      <ChatThread
        messages={messages}
        readOnly={!agent || agentNeedsSetup(agent)}
        liveTurns={liveTurns}
        agentName={agentName}
        onSent={onSent}
        agentId={agentId}
        squadId={squadId}
        token={token}
        llmLabel={llmLabel}
        contextTokens={contextTokens}
        contextWindow={contextWindow}
        thinkingLevel={thinkingLevel}
        thinkingLevels={thinkingLevels}
        thinkingBusy={thinkingBusy}
        onThinkingLevelChange={onThinkingLevelChange}
        sidePanel={
          taskThread ? (
            <TaskSubagentThreadPanel
              task={taskThread}
              onClose={onCloseSidePanel}
            />
          ) : null
        }
        onCloseSidePanel={onCloseSidePanel}
        taskIndex={taskIndex}
        openTaskId={taskThread?.id}
        onShowTaskThread={(taskId) =>
          onOpenTaskThread(
            taskIndex[taskId] ?? ({ id: taskId, title: "a task no longer on the board" } as Task),
          )
        }
        onSlashReset={onSlashReset}
        onSlashRestart={onSlashRestart}
        onSlashWake={onSlashWake}
        timed={timed}
        // S-185: task lists ride inside the chat scroll area (they
        // used to sit below the chat and push the page past the
        // fold). S-169's "reachable without crowding" intent holds.
        footer={
          <>
            <TaskListSection title="Working on" tasks={live} squadId={squadId} status="running" leaseLabel="lease expires" onShowThread={onOpenTaskThread} />
            <TaskListSection title="Stalled work" tasks={stalled} squadId={squadId} status="stalled" leaseLabel="lease expired" onShowThread={onOpenTaskThread} />
          </>
        }
      />
    </section>
  );
}

// S3776: the modal/confirm overlays were extracted from AgentProfilePage
// so the page component stays under the cognitive-complexity limit.
// Behavior is identical to the former inline blocks.
// The Grant access dialog's state. builtinGrantsSupported (S-390): the
// control plane answered GET /builtin-grants when the dialog opened, so
// system-web follows web_fetch and is not offered as a resource.
type GrantModalState = { editing: AgentPermission | null; builtinGrantsSupported: boolean };

function AgentProfileOverlays(props: {
  readonly agent: Agent | undefined;
  readonly agentId: string;
  readonly token: string;
  readonly resourceGrants: AgentPermission[];
  readonly deleting: boolean;
  readonly confirmReset: boolean;
  readonly confirmRestart: boolean;
  readonly grantModal: GrantModalState | null;
  readonly previewEffective: boolean;
  readonly onDelete: () => Promise<void>;
  readonly onConfirmReset: () => Promise<void>;
  readonly onConfirmRestart: () => Promise<void>;
  readonly onCloseDeleting: () => void;
  readonly onCloseReset: () => void;
  readonly onCloseRestart: () => void;
  readonly onCloseGranting: () => void;
  readonly onGranted: () => void;
  readonly onClosePreview: () => void;
}) {
  const { agent, agentId, token, resourceGrants } = props;
  return (
    <>
      {props.deleting && agent ? (
        <ConfirmDialog
          title={`Delete agent “${agent.name}”?`}
          body="This removes the agent, its identity, grants and queued messages. Running work will be orphaned. This cannot be undone."
          confirmText={agent.name}
          onConfirm={props.onDelete}
          onClose={props.onCloseDeleting}
        />
      ) : null}
      {props.confirmReset ? (
        <ConfirmDialog
          title="Reset this chat thread?"
          body="Earlier turns stop being included in the agent's context. The transcript is saved to the agent's memory."
          confirmLabel="Reset chat"
          onConfirm={props.onConfirmReset}
          onClose={props.onCloseReset}
        />
      ) : null}
      {props.confirmRestart ? (
        <ConfirmDialog
          title="Restart the agent?"
          body="Its pod is evicted and a fresh one starts. Use this if the agent seems stuck."
          confirmLabel="Restart agent"
          onConfirm={props.onConfirmRestart}
          onClose={props.onCloseRestart}
        />
      ) : null}
      {props.grantModal ? (
        <GrantModal
          existing={resourceGrants}
          token={token}
          agentId={agentId}
          editing={props.grantModal.editing}
          builtinGrantsSupported={props.grantModal.builtinGrantsSupported}
          onClose={props.onCloseGranting}
          onGranted={props.onGranted}
        />
      ) : null}
      {props.previewEffective && agent ? (
        <Modal title={`Effective prompt — ${agent.name}`} wide onClose={props.onClosePreview}>
          <EffectivePromptPanel agentId={agentId} />
        </Modal>
      ) : null}
    </>
  );
}

export default function AgentProfilePage() {
  const params = useParams<{ id: string; agentId: string }>();
  const squadId = String(params?.id ?? "");
  const agentId = String(params?.agentId ?? "");
  const router = useRouter();
  const { token, user, mode } = useAuth();

  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 30000);
  // S-398: the squad's name for the header subline (same list AppShell
  // reads for the breadcrumbs; admins see every squad).
  const squads = useApi<Squad[]>(user?.role === "platform_admin" ? "/squads?all=true" : "/squads", 60000);
  const board = useApi<BoardPayload>(`/squads/${squadId}/board`, 15000);
  const perms = useApi<AgentPermission[]>(`/agents/${agentId}/permissions`, 60000);
  // S-474: this agent's activity, named and without bookkeeping rows.
  const audit = useApi<unknown>(
    `/squads/${squadId}/audit?paged=1&quiet=1&agent_id=${encodeURIComponent(agentId)}&limit=30`,
    30000,
  );
  // ADR-0031 (S-477): the reply being written streams in; the poll stays as
  // the safety net, slower while the stream is healthy. EventSource sends
  // the session cookie only, so token mode keeps polling.
  const chatStream = useChatStream(agentId, mode === "oidc");
  const chat = useApi<Message[]>(
    `/agents/${agentId}/chat`,
    chatStream.healthy ? CHAT_POLL_STREAMING_MS : CHAT_POLL_FALLBACK_MS,
  );
  const loadingChat = chat.loading && !chat.data;
  const refreshChat = chat.refresh;
  useEffect(() => {
    // A reply was stored (or the turn ended): read the chat now.
    if (chatStream.replyTick > 0) refreshChat();
  }, [chatStream.replyTick, refreshChat]);
  // S-301: the task whose subagent thread is open in the chat's side
  // panel (Details button on the task card).
  const [taskThread, setTaskThread] = useState<Task | null>(null);
  // S-169: Talk-first layout — Chat is the default tab, Configuration holds
  // everything the old Edit modal + stacked sections carried.
  // S-174: Inbox adds the delivery-queue observability panel (owner/admin).
  // S-189/S4323: named union for the tab state.
  const [tab, setTab] = useState<AgentTab>("chat");
  const [deleting, setDeleting] = useState(false);
  // S-202: restart/reset go through the shared ConfirmDialog instead of
  // window.confirm, matching every other destructive action in the app.
  const [confirmReset, setConfirmReset] = useState(false);
  const [confirmRestart, setConfirmRestart] = useState(false);
  const [grantModal, setGrantModal] = useState<GrantModalState | null>(null);
  const [identityBusy, setIdentityBusy] = useState(false);
  const [identityError, setIdentityError] = useState("");
  const [previewEffective, setPreviewEffective] = useState(false);
  // Bumped after a successful config save so the form remounts with the
  // server's fresh values — no manual state reconciliation.
  // S-162 actions relocated by S-169 items 9a/9b; S-304 moved both to
  // slash commands in the composer — the note states survive to report the
  // outcome of /reset and /restart.
  const [chatNote, setChatNote] = useState("");
  const [restartNote, setRestartNote] = useState("");
  // S-178: thinking-level selector in the composer (immediate PATCH, not
  // part of the Configuration form).
  const [thinkingBusy, setThinkingBusy] = useState(false);
  // S-178: resolve the agent's bound model for the composer's model chip.
  const myModels = useApi<AIModel[]>("/models/me", 60000);
  // S-294: selectable flavors for the Configuration tab's flavor picker.
  const flavorOptions = useApi<AgentFlavorsPayload>("/agent-flavors");

  async function saveThinkingLevel(level: string) {
    setThinkingBusy(true);
    try {
      await apiPatch(`/agents/${agentId}`, token, { thinking_level: level });
      agents.refresh();
    } finally {
      setThinkingBusy(false);
    }
  }

  const agent = (agents.data || []).find((a) => a.id === agentId);
  const tasks = (board.data?.tasks || []).filter((t) => t.assignee_agent_id === agentId);
  const live = tasks.filter((t) => leaseState(t) === "running");
  const stalled = tasks.filter((t) => leaseState(t) === "stalled");
  const agentActivity = activityRows(parseAuditPage(audit.data).entries, 20);
  // S-301 follow-up: id → task lookup so the chat's task-group markers
  // can show the human ref (T-xxx) and title. Board tasks include done
  // ones, so markers for finished runs resolve too.
  const taskIndex = useMemo(
    () => Object.fromEntries(tasks.map((t) => [t.id, t])),
    [tasks],
  );
  // WP2 (ADR-0010) made ai_provider grants legacy: they are no longer
  // grantable and the LLM tab supersedes them, so hide any surviving
  // ai_provider rows from the permissions surface (WP8 drops the type).
  const resourceGrants = (perms.data || []).filter((p) => p.resource_type !== "ai_provider");
  // S-398: context used by the last agent turn, shown in the composer
  // against the bound model's window.
  const contextTokens = useMemo(() => chatContextTokens(chat.data || []), [chat.data]);
  // S-178/S-398: the bound model's name and window for the composer. Falls
  // back to the agent payload's model name, never to a raw id.
  // Platform admins often look at agents bound to models they were never
  // granted; GET /ai-models/{id} (admin only) resolves those.
  const boundModelHidden =
    user?.role === "platform_admin" &&
    !!agent?.ai_model_id &&
    myModels.data != null &&
    !myModels.data.some((m) => m.id === agent.ai_model_id);
  const boundModel = useApi<AIModel>(boundModelHidden ? `/ai-models/${agent?.ai_model_id}` : "", 300000);
  const modelInfo = useMemo(
    () => agentModelInfo([...(myModels.data ?? []), ...(boundModel.data ? [boundModel.data] : [])], agent),
    [agent, myModels.data, boundModel.data],
  );
  const squad = squads.data?.find((sq) => sq.id === squadId);
  const isOwner = !!user && squad?.owner_id === user.id;
  // S-455: workspace, memory and grants keep the token-mode and missing-owner
  // fallback. AI setup and identity changes require a confirmed owner.
  const ownerKnown = !user || squads.data !== null || !!squads.error;
  const ownsSquad = !user || (ownerKnown && (!squad?.owner_id || isOwner));

  // S3776: resetChat/restartAgent/identityAction now live at module scope
  // (runResetChat/runRestartAgent/runIdentityAction above).

  if (!agent && !agents.loading) {
    return (
      <EmptyState title="Agent not found" hint="It may have been removed from this squad." />
    );
  }

  return (
    <>
      <AgentHeader
        agent={agent}
        squadId={squadId}
        squadName={squad?.name}
        restartNote={restartNote}
        live={live}
        stalled={stalled}
      />

      {agent && (
        <AgentSetupNotice
          agent={agent}
          isOwner={isOwner}
          onChanged={() => {
            agents.refresh();
            myModels.refresh();
          }}
        />
      )}
      <AgentSectionTabs tab={tab} onSelect={setTab} />

      {tab === "scheduled" ? <AgentScheduledJobsPanel agentId={agentId} /> : null}
      {tab === "memory" ? <AgentMemoryPanel agentId={agentId} canAdd={ownsSquad} /> : null}

      {tab === "workspace" && !ownerKnown && <Loading block>Loading workspace…</Loading>}
      {tab === "workspace" && ownerKnown ? (
        <WorkspaceExplorer agentId={agentId} token={token} ownerOnly={!ownsSquad} />
      ) : null}

      {!agent && (tab === "chat" || tab === "config") && <Loading block>Loading agent…</Loading>}
      {tab === "chat" && agent && loadingChat && <Loading block>Loading chat…</Loading>}
      {tab === "chat" && agent && !loadingChat ? (
        <AgentChatSection
          agent={agent}
          onOpenSettings={() => setTab("config")}
          agentId={agentId}
          squadId={squadId}
          token={token}
          messages={chat.data || []}
          liveTurns={chatStream.turns}
          chatNote={chatNote}
          llmLabel={modelInfo.label}
          contextTokens={contextTokens}
          contextWindow={modelInfo.contextWindow}
          thinkingLevel={resolveThinkingLevel(agent?.thinking_level, modelInfo.thinkingLevels, modelInfo.defaultThinkingLevel)}
          thinkingLevels={modelInfo.thinkingLevels}
          thinkingBusy={thinkingBusy}
          onThinkingLevelChange={saveThinkingLevel}
          onSent={() => chat.refresh()}
          taskThread={taskThread}
          taskIndex={taskIndex}
          live={live}
          stalled={stalled}
          onOpenTaskThread={setTaskThread}
          onCloseSidePanel={() => setTaskThread(null)}
          onSlashReset={() => setConfirmReset(true)}
          onSlashWake={() => {
            // Slash "/wake": same endpoint as wake-on-typing, but the
            // user asked explicitly — report it in the chat note.
            setChatNote("Wake requested.");
            apiPost(`/agents/${agentId}/wake`, token, {}).catch((err) =>
              setChatNote(errMsg(err, "wake failed")),
            );
          }}
          onSlashRestart={() => setConfirmRestart(true)}
        />
      ) : null}

      {tab === "config" && agent ? (
        <AgentConfigPane
          key={agentId}
          agent={agent}
          ownsSquad={ownsSquad}
          canManageIdentity={isOwner}
          token={token}
          squadId={squadId}
          boundModelLabel={modelInfo.label}
          thinkingLevels={modelInfo.thinkingLevels}
          defaultThinkingLevel={modelInfo.defaultThinkingLevel}
          flavors={parseAgentFlavors(flavorOptions.data)}
          grants={resourceGrants}
          activityEntries={agentActivity}
          identityBusy={identityBusy}
          identityError={identityError}
          onGrantClick={(builtinGrantsSupported) => setGrantModal({ editing: null, builtinGrantsSupported })}
          onEditGrant={(g, builtinGrantsSupported) => setGrantModal({ editing: g, builtinGrantsSupported })}
          onRevoke={async (grant) => {
            try {
              await revokeAgentGrant(agentId, token, grant);
            } finally {
              // Success or not, re-read: a failure may mean the list is stale.
              perms.refresh();
            }
          }}
          onGrantsChanged={perms.refresh}
          onIdentityAction={() =>
            runIdentityAction(agentId, agent?.identity_id, token, agents.refresh, setIdentityBusy, setIdentityError)
          }
          onPreviewEffective={() => setPreviewEffective(true)}
          onRequestDelete={() => setDeleting(true)}
          onSaved={() => {
            agents.refresh();
            perms.refresh();
          }}
        />
      ) : null}

      <AgentProfileOverlays
        agent={agent}
        agentId={agentId}
        token={token}
        resourceGrants={resourceGrants}
        deleting={deleting}
        confirmReset={confirmReset}
        confirmRestart={confirmRestart}
        grantModal={grantModal}
        previewEffective={previewEffective}
        onDelete={async () => {
          await apiDelete(`/agents/${agentId}`, token);
          router.push(`/squads/${squadId}/agents`);
        }}
        onConfirmReset={async () => {
          setConfirmReset(false);
          await runResetChat(agentId, token, setChatNote, chat.refresh);
        }}
        onConfirmRestart={async () => {
          setConfirmRestart(false);
          await runRestartAgent(agentId, token, setRestartNote);
        }}
        onCloseDeleting={() => setDeleting(false)}
        onCloseReset={() => setConfirmReset(false)}
        onCloseRestart={() => setConfirmRestart(false)}
        onCloseGranting={() => setGrantModal(null)}
        onGranted={() => {
          setGrantModal(null);
          perms.refresh();
        }}
        onClosePreview={() => setPreviewEffective(false)}
      />
    </>
  );
}

// S-169: the Configuration tab. The old Edit-modal fields are inlined as
// sections with ONE Save for the whole form (items 5–7): role, idle
// timeout, storage, agent prompt and the LLM binding all ride a single
// PATCH /agents/{id}. Grants and runtime identity stay immediate-action
// sections (they were never part of the modal); recent activity closes the
// tab.
// S3358: tri-state self-approve → <select> value (extracted from a
// nested ternary in the Configuration form).
function selfApproveSelectValue(selfApprove: boolean | null): "inherit" | "allowed" | "blocked" {
  if (selfApprove === null) return "inherit";
  return selfApprove ? "allowed" : "blocked";
}

// S-439: what the Settings form last saved, and the agent's updated_at the
// PATCH returned for it.
type JustSaved = { readonly values: AgentConfigValues; readonly updatedAt: string };

// S-439: true once the agent the page holds is at least as new as the one
// the save returned. Compared as times: the API's timestamps trim trailing
// zeros, so the strings do not sort. Without a stamp the saved values stay
// the baseline.
function agentCaughtUp(agentUpdatedAt: string | undefined, savedUpdatedAt: string): boolean {
  const saved = Date.parse(savedUpdatedAt);
  const current = Date.parse(agentUpdatedAt ?? "");
  if (Number.isNaN(saved) || Number.isNaN(current)) return false;
  return current >= saved;
}

// The values the Settings form edits and saves together (one PATCH).
type AgentConfigValues = {
  role: string;
  prompt: string;
  idleTimeout: string;
  storageEnabled: boolean;
  storageSize: string;
  primary: string;
  fallback: string;
  selfApprove: boolean | null;
  turnBudget: string;
  chatBudget: string;
  flavor: string;
  thinking: string;
};

type UpdateConfig = (patch: Partial<AgentConfigValues>) => void;

// agentConfigInitials derives the form values from the saved agent.
function agentConfigInitials(
  agent: Agent,
  allowedThinking?: readonly string[],
  modelDefaultThinking?: string | null,
): AgentConfigValues {
  return {
    role: agent.role ?? "",
    // S-183: empty = follow the platform idle scale-to-zero setting (0).
    idleTimeout: agent.idle_timeout_sec ? String(agent.idle_timeout_sec) : "",
    storageEnabled: agent.storage_enabled ?? false,
    storageSize: agent.storage_size ? agent.storage_size : DEFAULT_AGENT_STORAGE_SIZE,
    prompt: agent.system_prompt ?? "",
    primary: agent.ai_model_id ?? "",
    fallback: agent.fallback_ai_model_id ?? "",
    // S-291 (ADR-0016 D2): tri-state self-approve override — null =
    // inherit the squad's self_approve_default, true/false = explicit
    // per-agent override. Sent in the PATCH only when changed.
    selfApprove: agent.self_approve_allowed ?? null,
    // S-298: per-agent task-subagent turn budget. "" = inherit the
    // platform default (128); 1..512 = explicit per-agent override.
    turnBudget: agent.task_subagent_max_turns ? String(agent.task_subagent_max_turns) : "",
    // S-439: per-agent chat tool budget. "" = inherit the platform default.
    chatBudget: agent.chat_max_tool_steps ? String(agent.chat_max_tool_steps) : "",
    // S-294: flavor picker. Name only; saving a change re-resolves the CR
    // image and the operator rolls the pod (the save note says so).
    flavor: agentFlavorOf(agent),
    // S-416: the default thinking level (the composer changes it too).
    // S-438/0082: resolved against the bound model's accepted levels,
    // falling back to the model's registered default when unset.
    thinking: resolveThinkingLevel(agent.thinking_level, allowedThinking, modelDefaultThinking),
  };
}

// S-416: the fields that differ from the saved agent. The save bar counts
// them ("2 unsaved changes"); none means there is nothing to save.
function agentConfigChanges(saved: AgentConfigValues, v: AgentConfigValues): string[] {
  const checks: [string, boolean][] = [
    ["role", v.role !== saved.role],
    ["prompt", v.prompt !== saved.prompt],
    ["idle timeout", Number(v.idleTimeout || 0) !== Number(saved.idleTimeout || 0)],
    ["durable workspace", v.storageEnabled !== saved.storageEnabled],
    ["workspace size", v.storageEnabled && saved.storageEnabled && v.storageSize.trim() !== saved.storageSize],
    ["model", v.primary !== saved.primary],
    ["fallback model", v.fallback !== saved.fallback],
    ["self-approve", v.selfApprove !== saved.selfApprove],
    ["turn budget", v.turnBudget !== saved.turnBudget],
    ["chat tool budget", v.chatBudget !== saved.chatBudget],
    ["flavor", v.flavor !== saved.flavor],
    ["thinking", v.thinking !== saved.thinking],
  ];
  return checks.filter(([, changed]) => changed).map(([name]) => name);
}

// The PATCH body for a save. Fields that only matter when changed (the
// self-approve override, the turn budget, the thinking level) stay out of
// it otherwise, so "inherit" never clobbers a value the form did not touch.
function agentConfigPatch(saved: AgentConfigValues, v: AgentConfigValues): Record<string, unknown> {
  // Pending agents can save instructions without touching either model slot.
  const binding = v.primary ? buildBindingPayload(v.primary, v.fallback) : {};
  const body: Record<string, unknown> = {
    role: v.role,
    system_prompt: v.prompt,
    idle_timeout_sec: v.idleTimeout.trim() === "" ? 0 : Number(v.idleTimeout),
    storage_enabled: v.storageEnabled,
    storage_size: v.storageEnabled ? v.storageSize.trim() : "",
    ...binding,
    // S-294: always send the flavor name — sending the current value is a
    // no-op server-side, and a change re-resolves the image.
    flavor: v.flavor,
  };
  if (v.selfApprove !== saved.selfApprove) body.self_approve_allowed = v.selfApprove;
  // S-298: empty sends null so the per-agent override is cleared.
  if (v.turnBudget !== saved.turnBudget) {
    body.task_subagent_max_turns = v.turnBudget.trim() === "" ? null : Number(v.turnBudget.trim());
  }
  // S-439: same for the chat tool budget.
  if (v.chatBudget !== saved.chatBudget) {
    body.chat_max_tool_steps = v.chatBudget.trim() === "" ? null : Number(v.chatBudget.trim());
  }
  if (v.thinking !== saved.thinking) body.thinking_level = v.thinking;
  return body;
}

function wordCount(text: string): number {
  return text.trim() === "" ? 0 : text.trim().split(/\s+/).length;
}

// Summary lines of the Prompt, tools & grants rows (S-416).
function promptSummary(prompt: string, edited: boolean): string {
  const words = `${wordCount(prompt).toLocaleString("en-US")} ${wordCount(prompt) === 1 ? "word" : "words"}`;
  return edited ? `${words} · unsaved` : words;
}

function builtinSummary(view: BuiltinGrantsView | null, error: string): string {
  if (error) return "Could not load";
  if (!view) return "";
  const total = new Set(view.groups.flatMap((g) => g.tools.map((t) => t.name))).size;
  return `${view.granted.length} of ${total} granted`;
}

function resourcesSummary(grants: readonly AgentPermission[], names: ReadonlyMap<string, string>): string {
  if (grants.length === 0) return "None granted";
  const labels = Array.from(
    new Set(grants.map((g) => names.get(`${g.resource_type}:${g.resource_id}`) ?? g.resource_type)),
  );
  if (labels.length <= 3) return labels.join(", ");
  return `${labels.slice(0, 3).join(", ")} +${labels.length - 3} more`;
}

function QueueSummary({ agentId }: { readonly agentId: string }) {
  const snapshot = useApi<AgentInboxSnapshot>(`/agents/${agentId}/inbox?limit=50`, 15000);
  const data = snapshot.data;
  if (snapshot.loading && !data) return <Loading compact label="Loading message queue…" />;
  if (!data) return null;
  const parts = [`${data.pending_count + data.retrying_count} queued`];
  parts.push(`${data.dead_count} dead ${data.dead_count === 1 ? "letter" : "letters"}`);
  return <>{parts.join(" · ")}</>;
}

function GeneralSettings({
  agentName,
  values,
  update,
  flavors,
}: {
  readonly agentName: string;
  readonly values: AgentConfigValues;
  readonly update: UpdateConfig;
  readonly flavors: AgentFlavor[];
}) {
  return (
    <SettingsSection id="agent-general" title="General" hint="Who the agent is and how it runs tasks.">
      <div className="settings-card">
        <div className="settings-grid cols-2">
          <label className="field">
            <span>Name</span>
            <input value={agentName} disabled />
            <span className="field-hint">Fixed: the agent&rsquo;s pod name comes from it.</span>
          </label>
          <label className="field">
            <span>Role</span>
            <input value={values.role} onChange={(e) => update({ role: e.target.value })} placeholder="e.g. implementer" />
          </label>
        </div>
        <div className="settings-grid cols-3">
          {/* S-294: toolchain flavor. Changing it rebuilds the agent pod
              with the flavor's image; the list is the deployment's
              allowlist (chart agentFlavors). */}
          <label className="field">
            <span>Flavor (toolchain)</span>
            <Select
              aria-label="Agent flavor"
              value={values.flavor}
              onChange={(v) => update({ flavor: v })}
              options={(flavors.length ? flavors : [{ name: values.flavor }]).map((f) => ({ value: f.name, label: flavorLabel(f) }))}
            />
            <span className="field-hint">Saving a change rebuilds the agent pod.</span>
          </label>
          <div className="field">
            <label htmlFor="agent-idle-timeout" className="field-label">Idle timeout</label>
            <UnitInput
              id="agent-idle-timeout"
              unit="sec"
              value={values.idleTimeout}
              onChange={(v) => update({ idleTimeout: v.replace(/\D/g, "") })}
              placeholder="Platform default (900)"
            />
            <span className="field-hint">Empty follows the platform default (15 min).</span>
          </div>
          {/* S-298: per-agent task-subagent turn budget. */}
          <div className="field">
            <label htmlFor="agent-turn-budget" className="field-label">Task turn budget</label>
            <UnitInput
              id="agent-turn-budget"
              unit="turns"
              value={values.turnBudget}
              onChange={(v) => update({ turnBudget: v.replace(/\D/g, "") })}
              placeholder="Platform default (128)"
            />
            <span className="field-hint">Turns for the sub-agent that runs a claimed task.</span>
          </div>
          {/* S-439: per-agent chat tool budget. */}
          <div className="field">
            <label htmlFor="agent-chat-budget" className="field-label">Chat tool budget</label>
            <UnitInput
              id="agent-chat-budget"
              unit="steps"
              value={values.chatBudget}
              onChange={(v) => update({ chatBudget: v.replace(/\D/g, "") })}
              placeholder="Platform default"
            />
            <span className="field-hint">Model steps for one chat reply, 2 to 128. The last step is kept for the answer.</span>
          </div>
        </div>
        {/* S-291 (ADR-0016 D2): per-agent self-approval override. Three
            states (inherit, allowed, blocked), so a select, not a switch. */}
        <div className="settings-row">
          <div className="settings-row-text">
            <label htmlFor="agent-self-approve" className="settings-row-title">
              Self-approve
            </label>
            <span className="settings-row-hint">Whether the agent may approve its own work, overriding the squad default.</span>
          </div>
          <Select
            id="agent-self-approve"
            aria-label="Self-approve allowed"
            value={selfApproveSelectValue(values.selfApprove)}
            onChange={(next) => update({ selfApprove: next === "inherit" ? null : next === "allowed" })}
            options={[
              { value: "inherit", label: "Inherit (squad default)" },
              { value: "allowed", label: "Allowed" },
              { value: "blocked", label: "Blocked" },
            ]}
          />
        </div>
      </div>
    </SettingsSection>
  );
}

// S-416: the default thinking level as a segmented control of native
// radios. S-438: only the bound model's accepted levels are offered; an
// empty list means the model has no thinking knob, so the field is hidden.
function DefaultThinkingField({
  level,
  levels,
  onChange,
}: {
  readonly level: string;
  readonly levels: readonly string[];
  readonly onChange: (level: string) => void;
}) {
  if (levels.length === 0) return null;
  return (
    <fieldset className="field">
      <legend>Default thinking</legend>
      <div className="segmented settings-segmented">
        {levels.map((l) => (
          <label key={l} className={level === l ? "segmented-btn active" : "segmented-btn"}>
            <input
              type="radio"
              name="agent-default-thinking"
              value={l}
              checked={level === l}
              onChange={() => onChange(l)}
            />
            {thinkingLevelLabel(l)}
          </label>
        ))}
      </div>
      <span className="field-hint">Where a chat starts; the composer can change it.</span>
    </fieldset>
  );
}

function WorkspaceSettings({
  values,
  update,
  storageInvalid,
  browser,
  browserGranted,
  onGrantBrowser,
}: {
  readonly values: AgentConfigValues;
  readonly update: UpdateConfig;
  readonly storageInvalid: boolean;
  readonly browser: Agent["browser"];
  readonly browserGranted: boolean;
  readonly onGrantBrowser: () => void;
}) {
  return (
    <SettingsSection id="agent-workspace" title="Workspace & browser" hint="Storage and the agent's headless browser.">
      <div className="settings-card">
        <StorageWorkspaceField
          storageEnabled={values.storageEnabled}
          storageSize={values.storageSize}
          storageInvalid={storageInvalid}
          onChangeEnabled={(v) => update({ storageEnabled: v })}
          onChangeSize={(v) => update({ storageSize: v })}
        />
        <BrowserSettingRow browser={browser} granted={browserGranted} onGrant={onGrantBrowser} />
      </div>
    </SettingsSection>
  );
}

// S-416: the browser is not a setting of its own: it comes with a grant on
// the Web Browser resource (ADR-0023). The row shows its state and leads to
// that grant, instead of a switch that would not mean anything.
function BrowserSettingRow({
  browser,
  granted,
  onGrant,
}: {
  readonly browser: Agent["browser"];
  readonly granted: boolean;
  readonly onGrant: () => void;
}) {
  const chip = browserChip(browser);
  const label = chip?.label ?? (granted ? "Granted" : "Off");
  return (
    <div className="settings-row">
      <div className="settings-row-text">
        <span className="settings-row-title">Browser</span>
        <span className="settings-row-hint">
          A headless browser the agent can drive, shown as the Browser indicator in the header. It comes with a grant on
          the Web Browser resource.
        </span>
      </div>
      <div className="settings-row-controls">
        <span className={`chip ${chip?.chipClass ?? "chip-idle"}`} title={chip?.detail}>
          {label}
        </span>
        {granted ? (
          <a className="btn btn-sm" href="#agent-resources">
            Manage
          </a>
        ) : (
          <button type="button" className="btn btn-sm" onClick={onGrant}>
            Grant browser
          </button>
        )}
      </div>
    </div>
  );
}

function AgentConfigPane({
  agent,
  canManageIdentity,
  token,
  squadId,
  boundModelLabel,
  thinkingLevels,
  defaultThinkingLevel,
  flavors,
  grants,
  activityEntries,
  identityBusy,
  identityError,
  onGrantClick,
  onEditGrant,
  onRevoke,
  onGrantsChanged,
  onIdentityAction,
  onPreviewEffective,
  onRequestDelete,
  onSaved,
  ownsSquad = true,
}: {
  readonly agent: Agent;
  readonly canManageIdentity: boolean;
  readonly token: string;
  readonly squadId: string;
  readonly boundModelLabel: string;
  // S-438: the bound model's accepted thinking levels ([] = none).
  readonly thinkingLevels: string[];
  // 0082: the model's registered default level (pre-selection).
  readonly defaultThinkingLevel: string | null;
  readonly flavors: AgentFlavor[];
  readonly grants: AgentPermission[];
  readonly activityEntries: AuditEntry[];
  readonly identityBusy: boolean;
  readonly identityError: string;
  // builtinGrantsSupported: see GrantModalState.
  readonly onGrantClick: (builtinGrantsSupported: boolean) => void;
  readonly onEditGrant: (grant: AgentPermission, builtinGrantsSupported: boolean) => void;
  readonly onRevoke: (grant: AgentPermission) => Promise<void>;
  // S-390: a built-in grant change can add or drop the system-web
  // resource grant (ADR-0023 D6): the page re-reads its grant list.
  readonly onGrantsChanged: () => void;
  readonly onIdentityAction: () => Promise<void>;
  readonly onPreviewEffective: () => void;
  readonly onRequestDelete: () => void;
  readonly onSaved: () => void;
  // False for a platform admin who does not own the squad: grants and
  // command access are shown read-only (the control plane lets them read,
  // not change).
  readonly ownsSquad?: boolean;
}) {
  const fromAgent = agentConfigInitials(agent, thinkingLevels, defaultThinkingLevel);
  // S-439: after a save the form keeps the values it saved, and they are
  // the baseline until the page's agent list re-reads this agent. The pane
  // used to remount on save and start again from the not-yet-refreshed
  // agent, so the old values came back until a page reload.
  const [justSaved, setJustSaved] = useState<JustSaved | null>(null);
  const caughtUp = justSaved !== null && agentCaughtUp(agent.updated_at, justSaved.updatedAt);
  const saved = justSaved && !caughtUp ? justSaved.values : fromAgent;
  // S-390: built-in grants, shared by the Built-in tools section and the
  // effective tools view's Grant action (one state, one write path).
  // Re-read when the resource grants change: a system-web change through
  // /permissions grants or revokes web_fetch with it.
  const resourceGrantsKey = grants.map((g) => `${g.resource_type}:${g.resource_id}`).join(",");
  const builtinGrants = useBuiltinGrants(agent.id, token, resourceGrantsKey, onGrantsChanged);
  const builtinView = builtinGrants.view;
  // ADR-0028: the exec tool's tier and allowed commands.
  const execSettings = useExecSettings(agent.id, token);
  // The control plane has built-in grants (an older one answers 404):
  // only then does system-web follow web_fetch (ADR-0023 D6).
  const builtinGrantsSupported = builtinView !== null;
  // A resource-grant revoke in flight (Granted resources). Built-in and
  // resource grant writes never overlap: each side waits for the other.
  const [resourceWriteBusy, setResourceWriteBusy] = useState(false);
  const { apply: applyBuiltin } = builtinGrants;
  const builtinGrantAction = useMemo(
    () =>
      builtinView
        ? {
            grantable: grantableBuiltinNames(builtinView),
            busy: builtinGrants.busy || resourceWriteBusy,
            grant: (name: string) => applyBuiltin({ add: [name], remove: [] }),
          }
        : undefined,
    [builtinView, builtinGrants.busy, resourceWriteBusy, applyBuiltin],
  );
  // Resource names, for the Resources summary and the grant list.
  const grantTypes = useMemo(() => Array.from(new Set(grants.map((g) => g.resource_type as string))), [grants]);
  const registry = useRegistryNames(token, grantTypes);
  // A browser the platform reports means a Web Browser grant exists, even
  // where this user cannot read the grant list itself.
  const browserGranted =
    grants.some((g) => registry.browsers.has(`${g.resource_type}:${g.resource_id}`)) ||
    (!!agent.browser && agent.browser.state !== "none");

  // A model can be connected from the notice while Settings is open.
  // Keep local edits and take untouched fields from the latest saved agent.
  const [edits, setEdits] = useState<Partial<AgentConfigValues>>({});
  const values = { ...saved, ...edits };
  const [promptBlocked, setPromptBlocked] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [savedNote, setSavedNote] = useState("");
  const update: UpdateConfig = (patch) => {
    setEdits((v) => ({ ...v, ...patch }));
    setSavedNote("");
  };

  const changes = agentConfigChanges(saved, values);
  const storageInvalid = values.storageEnabled && !isValidStorageSize(values.storageSize);
  const turnBudgetInvalid =
    values.turnBudget.trim() !== "" && (Number(values.turnBudget) < 1 || Number(values.turnBudget) > 512);
  const chatBudgetInvalid =
    values.chatBudget.trim() !== "" && (Number(values.chatBudget) < 2 || Number(values.chatBudget) > 128);

  async function saveAll() {
    setBusy(true);
    setError("");
    setSavedNote("");
    try {
      const updated = await apiPatch<Agent | null>(`/agents/${agent.id}`, token, agentConfigPatch(saved, values));
      setJustSaved({ values, updatedAt: updated?.updated_at ?? "" });
      setEdits((latest) => latest === edits ? {} : latest);
      const rebuildNote = flavorRebuildNote(agent.flavor ?? "", values.flavor);
      setSavedNote(rebuildNote ? `Changes saved. ${rebuildNote}` : "Changes saved.");
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : "save failed");
    } finally {
      setBusy(false);
    }
  }

  function discard() {
    setEdits({});
    setError("");
    setSavedNote("");
  }

  const missingPrimary = values.primary === "" && Boolean(saved.primary || values.fallback);
  const saveDisabled =
    changes.length === 0 ||
    busy ||
    promptBlocked ||
    storageInvalid ||
    turnBudgetInvalid ||
    chatBudgetInvalid ||
    missingPrimary;
  const saveBlockers = [
    promptBlocked ? "Fix the prompt errors before saving." : "",
    storageInvalid ? "Storage size is invalid." : "",
    turnBudgetInvalid ? "Turn budget must be between 1 and 512." : "",
    chatBudgetInvalid ? "Chat tool budget must be between 2 and 128." : "",
    missingPrimary ? "A primary model is required." : "",
  ].filter(Boolean);

  // S-398 (UI v3): Settings as framed sections with a section index on the
  // left. S-416 brings it to the design board: Prompt, tools & grants as
  // rows that open in place, and one save bar pinned to the bottom. The
  // form fields and the prompt save together; tools, grants and identity
  // act at once, as before.
  return (
    <div className="config-pane">
      <div className="settings-layout">
        <SettingsNav sections={SETTINGS_SECTIONS} />
        <div className="settings-body">
          <GeneralSettings agentName={agent.name} values={values} update={update} flavors={flavors} />

          <SettingsSection id="agent-model" title="Model" hint="The model the agent uses, and its default thinking level.">
            <div className="settings-card">
              <LlmBindingFields
                primary={values.primary}
                primaryRequired={Boolean(saved.primary)}
                currentLabel={boundModelLabel}
                fallback={values.fallback}
                onPrimaryChange={(id) => {
                  // A model cannot be its own fallback: clear it if it collides.
                  update(id === values.fallback ? { primary: id, fallback: "" } : { primary: id });
                }}
                onFallbackChange={(id) => update({ fallback: id })}
                aside={<DefaultThinkingField level={values.thinking} levels={thinkingLevels} onChange={(l) => update({ thinking: l })} />}
              />
            </div>
          </SettingsSection>

          <WorkspaceSettings
            values={values}
            update={update}
            storageInvalid={storageInvalid}
            browser={agent.browser}
            browserGranted={browserGranted}
            onGrantBrowser={() => onGrantClick(builtinGrantsSupported)}
          />

          <SettingsSection
            id="agent-tools"
            title="Prompt, tools & grants"
            hint="Each block opens in place. The prompt saves with the form; tools, grants and identity change at once."
          >
            <div className="settings-card">
              <SettingsDisclosure
                id="agent-prompt"
                title="Agent prompt"
                summary={promptSummary(values.prompt, values.prompt !== saved.prompt)}
              >
                <div className="settings-disclosure-actions">
                  <span className="field-hint">
                    Layer 4: the agent&rsquo;s identity and personality. It cannot relax the platform, organization or
                    squad layers above it.
                  </span>
                  <button type="button" className="btn btn-sm" onClick={onPreviewEffective}>
                    Preview effective prompt
                  </button>
                </div>
                <PromptTierEditor
                  scope="agent"
                  label="Agent prompt"
                  content={values.prompt}
                  onChange={(v) => update({ prompt: v })}
                  onSave={saveAll}
                  showSaveButton={false}
                  onBlockedChange={setPromptBlocked}
                />
                <div className="settings-subblock">
                  <PromptRevisionsPanel scope="agent" scopeId={agent.id} onRestore={(content) => update({ prompt: content })} />
                </div>
              </SettingsDisclosure>
              <SettingsDisclosure id="agent-builtin-tools" title="Built-in tools" summary={builtinSummary(builtinView, builtinGrants.error)}>
                <BuiltinGrantsSection grants={builtinGrants} blocked={resourceWriteBusy} readOnly={!ownsSquad} />
              </SettingsDisclosure>
              <CommandAccessDisclosure
                agentId={agent.id}
                token={token}
                settings={execSettings}
                execGranted={builtinView?.granted.includes("exec")}
                readOnly={!ownsSquad}
              />
              <SettingsDisclosure id="agent-resources" title="Resources" summary={resourcesSummary(grants, registry.names)}>
                <GrantedResourcesSection
                  grants={grants}
                  registry={registry}
                  agentId={agent.id}
                  token={token}
                  builtinGrantsSupported={builtinGrantsSupported}
                  blocked={builtinGrants.busy}
                  onWritingChange={setResourceWriteBusy}
                  onGrantClick={() => onGrantClick(builtinGrantsSupported)}
                  onEdit={(g) => onEditGrant(g, builtinGrantsSupported)}
                  onRevoke={onRevoke}
                  readOnly={!ownsSquad}
                />
              </SettingsDisclosure>
              <SettingsDisclosure id="agent-effective-tools" title="Effective tools" summary="What the agent can call, and why">
                <AgentToolsSection
                  agentId={agent.id}
                  grantsKey={`${resourceGrantsKey}|${(builtinView?.granted ?? []).join(",")}`}
                  builtinGrant={ownsSquad ? builtinGrantAction : undefined}
                />
              </SettingsDisclosure>
              <SettingsDisclosure
                id="agent-identity"
                title="Runtime identity"
                summary={agent.identity_id ? "Provisioned" : "Not provisioned"}
              >
                <RuntimeIdentitySection
                  hasIdentity={!!agent.identity_id}
                  hasModel={!!agent.ai_model_id}
                  isOwner={canManageIdentity}
                  busy={identityBusy}
                  error={identityError}
                  onAction={onIdentityAction}
                />
              </SettingsDisclosure>
              {/* S-398: the S-174 delivery queue moved here from its own tab. */}
              <SettingsDisclosure id="agent-queue" title="Message queue" summary={<QueueSummary agentId={agent.id} />}>
                <AgentInboxPanel agentId={agent.id} />
              </SettingsDisclosure>
              <SettingsDisclosure
                id="agent-recent-activity"
                title="Recent activity"
                summary={activityEntries.length ? `${activityEntries.length} recent events` : "None recorded"}
              >
                <ActivityFeed
                  squadId={squadId}
                  entries={activityEntries}
                  emptyTitle="No recorded activity for this agent"
                  emptyHint="Assignments, status changes and identity events show up here."
                />
              </SettingsDisclosure>
            </div>
          </SettingsSection>

          {/* S-178: the destructive delete; the ConfirmDialog (typed-name
              confirmation) still gates it. */}
          <SettingsSection id="agent-danger" title="Danger zone" danger>
            <div className="settings-card is-danger">
              <div className="settings-row">
                <div className="settings-row-text">
                  <span className="settings-row-title">Delete this agent</span>
                  <span className="settings-row-hint">
                    Removes the agent, its identity, grants and queued messages. Running work will be orphaned. This
                    cannot be undone.
                  </span>
                </div>
                <button type="button" className="btn btn-danger" onClick={onRequestDelete}>
                  Delete agent
                </button>
              </div>
            </div>
          </SettingsSection>
        </div>
      </div>
      <SettingsSaveBar
        changes={changes.length}
        savedNote={savedNote}
        blockers={saveBlockers}
        error={error}
        busy={busy}
        saveDisabled={saveDisabled}
        onDiscard={discard}
        onSave={() => {
          saveAll().catch(() => undefined);
        }}
      />
    </div>
  );
}

const SETTINGS_SECTIONS: SettingsNavSection[] = [
  { id: "agent-general", label: "General" },
  { id: "agent-model", label: "Model" },
  { id: "agent-workspace", label: "Workspace & browser" },
  { id: "agent-tools", label: "Prompt, tools & grants" },
  { id: "agent-queue", label: "Message queue" },
  { id: "agent-danger", label: "Danger zone", danger: true },
];

// Initials for chat avatars: first + last initial of a name (S-105).
function initials(name: string): string {
  const parts = name.trim().split(/\s+/).filter(Boolean);
  if (parts.length === 0) return "?";
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
  return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
}

// SonarQube S3776/S3358 (2026-10-16): extracted from ChatThread's render loop.
// Per-message derivations are plain statements here; the name variant uses
// a small helper instead of nested ternaries inside JSX.
function headName(fromUser: boolean, isMe: boolean, senderName: string, agentName: string): string {
  if (!fromUser) return agentName;
  return isMe ? "You" : senderName;
}

// "delivered" is the normal end state of a reply: only other states show.
function replyStatusText(status: string | undefined): string {
  return status && status !== "delivered" ? status : "";
}

function ChatMessageHead({
  name,
  at,
  turnError,
  statusText,
  cancelled,
}: Readonly<{ name: string; at?: string; turnError: boolean; statusText: string; cancelled: boolean }>) {
  return (
    <div className="chat-head">
      <span className="chat-name">{name}</span>
      <span className="chat-time">{formatRelativeTime(at)}</span>
      {turnError ? <span className="chat-status mono error">LLM error</span> : null}
      {statusText ? <span className="chat-status mono">{statusText}</span> : null}
      {/* S-175: surface cancelled user turns; other user statuses stay quiet. */}
      {cancelled ? <span className="chat-status mono cancelled">cancelled</span> : null}
    </div>
  );
}

function ChatMessageRow({
  msg,
  user,
  agentName,
  onShowSubagent,
}: {
  readonly msg: Message;
  readonly user?: { id?: string; name?: string } | null;
  readonly agentName: string;
  readonly onShowSubagent: (c: SubagentInfo | null) => void;
}) {
  const fromUser = msg.from_type === "user";
  // S-272: render the ACTUAL sender of each message (from_display is
  // resolved server-side), not the logged-in viewer. Messages from
  // another human — e.g. a platform admin testing someone else's
  // agent — no longer borrow your avatar and "You" label.
  const attribution = chatSenderAttribution(msg, user);
  const isMe = fromUser && attribution.isMe;
  const senderName = fromUser ? attribution.name : agentName;
  // S-265: LLM turn-failure closure gets distinct error styling.
  const turnError = !fromUser && isTurnErrorMessage(msg);
  const toolCalls = fromUser ? [] : chatToolCalls(msg);
  // S-194: image attachments render under the message text.
  const attachments = messageAttachments(msg);
  // S-189: content-derived stable keys for tool calls (no natural ids;
  // list is static message history).
  const callKeys = uniqueContentKeys(toolCalls, (c) => `${msg.id}|${c.name}|${JSON.stringify(c.arguments)}`);
  const displayName = headName(fromUser, isMe, senderName, agentName);
  // S-416 (design board): your own message is a plain bubble on the right;
  // its time is the tooltip. Another person's message keeps their name, and
  // a cancelled one says so.
  const cancelled = fromUser && msg.status === "cancelled";
  const showHead = !fromUser || !isMe || cancelled;
  const agentStatusText = fromUser ? "" : replyStatusText(msg.status);
  const thought = fromUser ? "" : thoughtForLabel(msg.payload?.thinking_ms);
  const renderChatBody = () => {
    // S-474: an agent's status marker line is for the runtime, not people.
    const text = fromUser ? msg.payload?.message : stripStatusMarker(msg.payload?.message ?? "");
    if (text) {
      return <MarkdownMessage text={text} />;
    }
    if (attachments.length > 0) {
      return null;
    }
    return <div className="chat-text">(no text)</div>;
  };
  return (
    <div className={`chat-row ${fromUser ? "mine" : "theirs"}`}>
      <div
        className={`chat-bubble${turnError ? " chat-error-bubble" : ""}`}
        title={showHead ? undefined : formatRelativeTime(msg.created_at)}
      >
        {showHead ? (
          <ChatMessageHead
            name={displayName}
            at={msg.created_at}
            turnError={turnError}
            statusText={agentStatusText}
            cancelled={cancelled}
          />
        ) : null}
        {/* S-477: how long the model reasoned (the reasoning itself is live only). */}
        {thought ? <div className="chat-thought mono">{thought}</div> : null}
        {/* S-416: the tools a turn ran come before what it says. */}
        <ChatToolCallList calls={toolCalls} callKeys={callKeys} onShowSubagent={onShowSubagent} />
        {renderChatBody()}
        <AttachmentThumbs attachments={attachments} />
      </div>
    </div>
  );
}

// S-398: the composer's context bar (2px, along its top edge) and label:
// context used by the last agent turn against the model's window.
function ContextMeter({ tokens, window }: { readonly tokens: number | null; readonly window: number | null }) {
  const usage = contextUsage(tokens, window);
  if (usage.ratio === null) return null;
  const used = tokens ?? 0;
  // The drawn bar is decoration; the visually hidden native <meter> carries
  // the value for assistive tech.
  return (
    <div className={`composer-context-bar is-${usage.level}`} title={usage.title}>
      <span aria-hidden="true" style={{ width: `${(usage.ratio * 100).toFixed(1)}%` }} />
      <meter className="sr-only" aria-label="Context used" min={0} max={Math.max(window ?? 0, used)} value={used} />
    </div>
  );
}

function ContextLabel({ tokens, window }: { readonly tokens: number | null; readonly window: number | null }) {
  const usage = contextUsage(tokens, window);
  if (!usage.label) return <span className="composer-context" aria-hidden="true" />;
  return (
    <span className={`composer-context mono is-${usage.level}`} title={usage.title} data-testid="composer-context">
      {usage.label}
    </span>
  );
}

// S-398: thinking level as a segmented control (was a select). S-438:
// the options are the BOUND MODEL's accepted effort values — an empty
// list (model has no thinking knob) hides the control entirely, so the
// runtime can never be handed a reasoning_effort the provider rejects.
function ThinkingControl({
  level,
  levels,
  busy,
  onChange,
}: {
  readonly level: string;
  readonly levels: readonly string[];
  readonly busy: boolean;
  readonly onChange: (level: string) => void;
}) {
  if (levels.length === 0) return null;
  return (
    <div className="composer-thinking" role="radiogroup" aria-label="Thinking level" title="How hard the agent thinks">
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" aria-hidden="true">
        <path d="M9 18h6M10 22h4M12 2a7 7 0 0 0-4 12.7V17h8v-2.3A7 7 0 0 0 12 2" />
      </svg>
      {levels.map((l) => (
        <label key={l} className={level === l ? "composer-thinking-option active" : "composer-thinking-option"}>
          <input
            type="radio"
            name="thinking-level"
            value={l}
            checked={level === l}
            disabled={busy}
            onChange={() => onChange(l)}
          />
          {thinkingLevelLabel(l)}
        </label>
      ))}
    </div>
  );
}

// ADR-0028 D5: something shown among the chat messages by time.
type TimedChatItem = { id: string; created_at: string; node: ReactNode };

function TimedChatItems({ items }: { readonly items?: readonly TimedChatItem[] }) {
  if (!items || items.length === 0) return null;
  return (
    <>
      {items.map((item) => (
        <Fragment key={item.id}>{item.node}</Fragment>
      ))}
    </>
  );
}

// The end of the thread: the replies being written (S-477), then the
// "<Verb>…" indicator while the turn runs, until its final reply.
function ChatThreadTail({
  views,
  working,
  verb,
  agentName,
}: {
  readonly views: readonly LiveTurnView[];
  readonly working: boolean;
  readonly verb: string;
  readonly agentName: string;
}) {
  return (
    <>
      {views.map((view) => (
        <LiveReply key={view.turn} view={view} agentName={agentName} />
      ))}
      {working ? (
        <div className="chat-row theirs chat-typing-row" data-testid="chat-working">
          <div className="chat-bubble chat-typing-bubble">
            <span className="chat-typing-label"><Loading>{verb}…</Loading></span>
          </div>
        </div>
      ) : null}
    </>
  );
}

// Beside the thinking level while a reply is in progress.
function ComposerWorking({ working, verb }: { readonly working: boolean; readonly verb: string }) {
  if (!working) return null;
  return (
    <output className="composer-working" data-testid="composer-working">
      <LoadingMark />
      {verb}…
    </output>
  );
}

// The word for the turn in progress: a new one for each turn (keyed by
// the user message being answered), kept until that turn ends.
function useWorkingVerb(turn: string | null): string {
  const [picked, setPicked] = useState(() => ({ turn, verb: pickWorkingVerb() }));
  if (picked.turn === turn) return picked.verb;
  const next = { turn, verb: pickWorkingVerb() };
  setPicked(next);
  return next.verb;
}

// The user message the agent is answering: the newest one in the thread
// (queued messages are not in it yet).
function answeringTurn(thread: readonly Message[]): string | null {
  for (let i = thread.length - 1; i >= 0; i--) {
    if (thread[i].from_type === "user") return thread[i].id;
  }
  return null;
}

// ADR-0031 (S-477): the live replies to draw, none once the user stopped the
// turn, and how much they hold (the scroll follows it).
// #612: stopped without a message id (older control plane): hide the
// in-progress indicator until the next send, as before.
const STOPPED_ANY = "*";

function useChatQueue(messages: Message[], stoppedId: string | null) {
  return useMemo(() => {
    const sorted = sortChatMessages(messages);
    const { answering, queued } = chatQueue(sorted);
    const waiting = new Set(queued.map((m) => m.id));
    const thread = inAnswerOrder(sorted).filter((m) => !waiting.has(m.id));
    const stopRequested =
      stoppedId === STOPPED_ANY || (stoppedId !== null && (answering?.id ?? stoppedId) === stoppedId);
    return { sorted, thread, queued, stopRequested };
  }, [messages, stoppedId]);
}

function ChatQueueList({
  queued,
  agentName,
  removingId,
  onRemove,
}: Readonly<{
  queued: readonly Message[];
  agentName: string;
  removingId: string | null;
  onRemove?: (id: string) => void;
}>) {
  if (queued.length === 0) return null;
  return (
    <section className="chat-queue" aria-label="Queued messages">
      <div className="chat-queue-head">
        Queued for {agentName} · {queued.length}
        <span className="chat-queue-hint">sent one at a time, after the current reply</span>
      </div>
      <ol className="chat-queue-list">
        {queued.map((m) => (
          <li key={m.id} className="chat-queue-item">
            <span className="chat-queue-text" title={m.payload?.message ?? ""}>
              {orText(m.payload?.message, "(image)")}
            </span>
            {onRemove && (
              <button
                type="button"
                className="btn btn-sm"
                disabled={removingId === m.id}
                onClick={() => onRemove(m.id)}
                aria-label="Remove this queued message"
              >
                {removingId === m.id ? <Loading>Removing…</Loading> : "Remove"}
              </button>
            )}
          </li>
        ))}
      </ol>
    </section>
  );
}

function useLiveReplies(liveTurns: LiveTurns, sorted: readonly Message[], stopped: boolean) {
  return useMemo(() => {
    const views = stopped ? [] : liveTurnViews(liveTurns, new Set(sorted.map((m) => m.id)));
    return { views, size: liveViewsSize(views) };
  }, [liveTurns, sorted, stopped]);
}

function ChatThread({
  messages,
  readOnly,
  liveTurns = {},
  agentName,
  onSent,
  agentId,
  squadId,
  token,
  llmLabel,
  contextTokens = null,
  contextWindow = null,
  thinkingLevel,
  thinkingLevels,
  thinkingBusy,
  onThinkingLevelChange,
  footer,
  timed,
  sidePanel,
  onCloseSidePanel,
  taskIndex,
  onShowTaskThread,
  openTaskId,
  onSlashReset,
  onSlashRestart,
  onSlashWake,
}: {
  readonly messages: Message[];
  readonly readOnly: boolean;
  readonly liveTurns?: LiveTurns;
  readonly agentName: string;
  readonly onSent: () => void;
  readonly agentId: string;
  readonly squadId: string;
  readonly token: string;
  // S-178: model info + thinking level surfaced at the composer.
  readonly llmLabel: string;
  // S-398: context used by the last agent turn and the model's window,
  // drawn as the thin bar on top of the composer.
  readonly contextTokens?: number | null;
  readonly contextWindow?: number | null;
  readonly thinkingLevel: string;
  readonly thinkingLevels: string[];
  readonly thinkingBusy: boolean;
  readonly onThinkingLevelChange: (level: string) => Promise<void>;
  // S-185: extra content (task lists) rendered inside the chat scroll
  // area so the page itself never scrolls past the chat viewport.
  readonly footer?: ReactNode;
  // ADR-0028 D5: items shown among the messages by time (the agent's
  // approval requests), each before the first message created after it.
  readonly timed?: readonly TimedChatItem[];
  // S-301: right-hand panel for the task-subagent thread (rendered in
  // the same side slot as the spawn_subagent chip panel; mutually
  // exclusive — opening a chip panel replaces it).
  readonly sidePanel?: ReactNode;
  readonly onCloseSidePanel?: () => void;
  // S-301 follow-up: id → task map (from the squad board) so task-group
  // markers can show the human ref + title; onShowTaskThread opens the
  // retained snapshot panel for a task group, live or finished.
  readonly taskIndex: Record<string, Task>;
  readonly onShowTaskThread: (taskId: string) => void;
  // S-416: the task whose thread is open beside the chat (its row's
  // Details reads as pressed).
  readonly openTaskId?: string;
  // S-304: "/reset" and "/restart" typed in the composer replace the old
  // Reset-chat / Restart-agent buttons. The callbacks own the confirm
  // dialog + action; the composer only routes the command.
  readonly onSlashReset: () => void;
  readonly onSlashRestart: () => void;
  // Slash "wake": pokes the agent pod immediately (same endpoint the
  // wake-on-typing warm-up uses), reported through the chat note.
  readonly onSlashWake: () => void;
}) {
  const [draft, setDraft] = useState("");
  // Slash-command autocomplete. The command list is fetched from the
  // control-plane registry (GET /agents/{id}/commands) so commands added
  // later appear in suggestions without a frontend change; if the fetch
  // fails we fall back to the legacy hardcoded pair so exact-match
  // execution (S-304) keeps working. dismissedQuery holds the token the
  // user pressed Escape on so the dropdown stays shut for that draft.
  const [slashCmds, setSlashCmds] = useState<SlashCommand[]>([]);
  const [cmdIndex, setCmdIndex] = useState(0);
  const [dismissedQuery, setDismissedQuery] = useState<string | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  // Load the command registry once per agent/token. Errors are silent by
  // design: no registry just means no dropdown, and exact-match execution
  // still works through the legacy fallback.
  useEffect(() => {
    let alive = true;
    fetchSlashCommands(agentId, token)
      .then((cmds) => {
        if (alive) setSlashCmds(cmds);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, [agentId, token]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // S-175: stop button — suppress the pending-turn indicator from the
  // moment cancel is requested, without waiting for the chat poll to
  // catch the new "cancelled" status. Cleared on the next send. #612: it
  // holds the message that was stopped, so a queued message that starts
  // next shows as in progress again.
  const [stoppedId, setStoppedId] = useState<string | null>(null);
  const [removingId, setRemovingId] = useState<string | null>(null);
  const [cancelBusy, setCancelBusy] = useState(false);
  // S-163: subagent transparency — the thread shown in the side panel.
  const [openSubagent, setOpenSubagent] = useState<SubagentInfo | null>(null);
  // S-398: the side panel's width, dragged via SplitHandle and remembered
  // per browser.
  const layoutRef = useRef<HTMLDivElement>(null);
  const [sideWidth, setSideWidth] = useState<number>(() =>
    storedSideWidth(typeof window === "undefined" ? null : window.localStorage?.getItem(SIDE_PANEL_STORAGE_KEY)),
  );
  // S-194: image attachments staged in the composer (uploaded, not yet
  // sent) and the file picker input driven by the paperclip / paste.
  const [pendingAttachments, setPendingAttachments] = useState<UploadRef[]>([]);
  const [uploadBusy, setUploadBusy] = useState(false);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const { user } = useAuth();
  const scrollRef = useRef<HTMLDivElement>(null);
  // S-175: auto-scroll only while the user is already near the bottom, so
  // reading history never gets yanked around. Set on scroll, forced on send.
  const stickToBottom = useRef(true);
  // S-154: throttle for the wake-on-typing ping (once a minute max).
  const lastWakeAt = useRef(0);

  // #612: messages sent while the agent works wait above the composer, and
  // the thread shows each one after the reply it waited for.
  const { sorted, thread, queued, stopRequested } = useChatQueue(messages, stoppedId);
  const markerViews = useMemo(() => taskMarkerViews(sorted), [sorted]);
  const placed = useMemo(() => placeByTime(thread, timed ?? []), [thread, timed]);
  // ADR-0031 (S-477): replies being written, until the chat has them.
  const { views: liveViews, size: liveSize } = useLiveReplies(liveTurns, sorted, stopRequested);
  // S-154: while the newest message is the user's (no agent reply yet),
  // the agent's turn is still in flight — lock the composer and show the
  // "<Verb>…" indicator. S-262: the turn stays pending through
  // interim progress replies too (agentTurnPending), so the indicator
  // survives the first chunk and only clears on the final reply. The lock
  // self-expires (CHAT_TURN_LOCK_MS) so a crashed agent can't disable the
  // box forever; the interval re-checks so the box unlocks even without a
  // fresh poll.
  const [generating, setGenerating] = useState(false);
  useEffect(() => {
    const check = () =>
      setGenerating(!stopRequested && agentTurnPending(sorted, Date.now()));
    check();
    const timer = window.setInterval(check, 5000);
    return () => window.clearInterval(timer);
  }, [sorted, stopRequested]);
  // A reply is in progress until its final message: the turn is pending,
  // or a reply is still streaming in. Shown as "<Verb>…" in the thread and
  // beside the thinking level.
  const working = generating || liveViews.some((view) => view.streaming);
  const verb = useWorkingVerb(answeringTurn(thread));

  // Keep the newest message in view (S-105). S-175: also re-run when the
  // "<Verb>…" row appears/disappears so it is never below the
  // fold, and only while stuck to the bottom (S-175 scroll fix).
  // S-477: and while a reply streams in. ADR-0028 D5: and when an
  // approval request arrives.
  const timedCount = timed?.length ?? 0;
  useEffect(() => {
    const el = scrollRef.current;
    if (el && stickToBottom.current) el.scrollTop = el.scrollHeight;
  }, [sorted.length, working, liveSize, timedCount]);

  function trackStickToBottom() {
    const el = scrollRef.current;
    if (!el) return;
    stickToBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 120;
  }

  function autoGrow(node: HTMLTextAreaElement | null) {
    if (!node) return;
    node.style.height = "auto";
    node.style.height = `${Math.min(node.scrollHeight, 160)}px`;
  }

  // Suggestions only cover a bare "/token" draft (see slashQuery): the
  // dropdown lists registry commands matching what has been typed so far.
  const slashQ = slashQuery(draft);
  const visibleCmds = slashQ !== null ? filterSlashCommands(slashCmds, slashQ) : [];
  const suggestOpen = slashQ !== null && visibleCmds.length > 0 && slashQ !== dismissedQuery;
  const safeCmdIndex = Math.min(cmdIndex, Math.max(visibleCmds.length - 1, 0));

  function completeSlashCommand(cmd: SlashCommand) {
    setDraft(`/${cmd.name} `);
    setDismissedQuery(null);
    const node = textareaRef.current;
    if (node) {
      node.focus();
      autoGrow(node);
    }
  }

  // Keyboard navigation for the slash-suggest dropdown (extracted to keep
  // the composer onKeyDown handler under the cognitive-complexity limit).
  // Returns true when the keystroke was consumed by the dropdown.
  function suggestKeyDown(e: React.KeyboardEvent): boolean {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setCmdIndex((i) => (i + 1) % visibleCmds.length);
      return true;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      setCmdIndex((i) => (i - 1 + visibleCmds.length) % visibleCmds.length);
      return true;
    }
    if (e.key === "Tab") {
      e.preventDefault();
      completeSlashCommand(visibleCmds[safeCmdIndex]);
      return true;
    }
    if (e.key === "Enter" && !e.shiftKey) {
      // A fully-typed exact command falls through and runs
      // (S-304 semantics); a partial token is completed first.
      const highlighted = visibleCmds[safeCmdIndex];
      if (highlighted && highlighted.name.toLowerCase() !== slashQ) {
        e.preventDefault();
        completeSlashCommand(highlighted);
        return true;
      }
    }
    if (e.key === "Escape") {
      e.preventDefault();
      setDismissedQuery(slashQ);
      return true;
    }
    return false;
  }

  // The row for one message (task markers, or a chat bubble).
  const renderChatEntry = (msg: Message): ReactNode => {
    const marker = markerViews.get(msg.id);
    if (marker) {
      if (!marker.divider && !marker.row) return null;
      const tid = chatTaskId(msg) ?? "";
      const task = taskIndex[tid];
      return (
        <Fragment key={msg.id}>
          {marker.divider ? <TaskRunDivider refLabel={taskMarkerLabel(msg, task).ref || "run"} at={msg.created_at} /> : null}
          {marker.row ? (
            <TaskRunRow
              msg={msg}
              task={task}
              taskId={tid}
              done={marker.done}
              open={openTaskId === tid}
              onShowDetails={onShowTaskThread}
            />
          ) : null}
        </Fragment>
      );
    }
    return (
      <ChatMessageRow
        key={msg.id}
        msg={msg}
        user={user}
        agentName={agentName}
        onShowSubagent={(c) => {
          setOpenSubagent(c);
          // S-301: the chip panel and the task-thread panel share
          // the side slot — opening one dismisses the other.
          if (c) onCloseSidePanel?.();
        }}
      />
    );
  };

  const sideOpen = openSubagent !== null || sidePanel != null;
  return (
    <div
      ref={layoutRef}
      className={sideOpen ? "chat-layout with-side" : "chat-layout"}
      style={sideOpen ? ({ "--side-width": `${sideWidth}px` } as CSSProperties) : undefined}
    >
    <div className="chat">
      <div className="chat-scroll" ref={scrollRef} onScroll={trackStickToBottom}>
        {!readOnly && sorted.length === 0 && !timedCount && !liveViews.length ? (
          <div className="chat-empty">
            <div className="chat-avatar agent">{initials(agentName)}</div>
            <div className="chat-empty-title">{agentName} is listening</div>
            <p className="chat-empty-hint">
              Send a message below. If the agent is asleep it will pick your message up when it
              wakes; replies appear right here.
            </p>
          </div>
        ) : (
          thread.map((msg) => (
            <Fragment key={msg.id}>
              <TimedChatItems items={placed.before.get(msg.id)} />
              {renderChatEntry(msg)}
            </Fragment>
          ))
        )}
        <TimedChatItems items={placed.tail} />
        <ChatThreadTail views={liveViews} working={working} verb={verb} agentName={agentName} />
        {footer}
      </div>
      {error ? <div className="notice error" style={{ margin: "var(--space-2) var(--space-3) 0" }}>{error}</div> : null}
      <ChatQueueList
        queued={queued}
        agentName={agentName}
        removingId={removingId}
        onRemove={readOnly ? undefined : removeQueued}
      />
      {!readOnly && <>
      <form
        className="chat-composer composer-box"
        onSubmit={(e) => {
          e.preventDefault();
          send();
        }}
      >
        {suggestOpen ? (
          <div className="slash-suggest" role="menu" aria-label="Slash commands">
            {visibleCmds.map((c, i) => (
              <button
                key={c.name}
                type="button"
                role="menuitem"
                aria-current={i === safeCmdIndex}
                className={`slash-suggest-item${i === safeCmdIndex ? " active" : ""}`}
                onMouseEnter={() => setCmdIndex(i)}
                onClick={() => completeSlashCommand(c)}
              >
                <span className="slash-suggest-name">/{c.name}</span>
                <span className="slash-suggest-desc">{c.description}</span>
                {c.destructive ? <span className="slash-suggest-flag">destructive</span> : null}
              </button>
            ))}
            <div className="slash-suggest-hint">Tab completes · Enter runs · ↑↓ navigate · Esc dismisses</div>
          </div>
        ) : null}
        <ContextMeter tokens={contextTokens} window={contextWindow} />
        <textarea
          ref={textareaRef}
          value={draft}
          rows={1}
          onChange={(e) => {
            // S-154: start warming a scaled-to-zero agent as soon as the
            // user begins typing, so the pod is up by send time.
            // S-304: skip the wake for slash commands ("/reset",
            // "/restart") — they are control-plane actions and never need
            // the agent's pod running.
            if (
              draft === "" &&
              e.target.value !== "" &&
              !e.target.value.startsWith("/") &&
              !generating
            ) {
              const now = Date.now();
              if (now - lastWakeAt.current > 60_000) {
                lastWakeAt.current = now;
                apiPost(`/agents/${agentId}/wake`, token, {}).catch(() => undefined);
              }
            }
            setDraft(e.target.value);
            autoGrow(e.target);
          }}
          placeholder={
            generating
              ? `Message ${agentName}… it waits until the current reply is done`
              : `Message ${agentName}… (/reset, /restart)`
          }
          onKeyDown={(e) => {
            // While the suggestion dropdown is open: arrows navigate, Tab
            // or Enter completes the highlighted command into the box
            // (a second Enter sends it, which executes it), Escape
            // dismisses the dropdown for the current token.
            if (suggestOpen && suggestKeyDown(e)) {
              return;
            }
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              send();
            }
          }}
          onPaste={(e) => {
            // S-200 follow-up: pasting an image from the clipboard stages it
            // exactly like the paperclip picker. Plain-text pastes fall
            // through untouched.
            const images = extractPastedImages(e.clipboardData?.items);
            if (images.length > 0) {
              e.preventDefault();
              void attachFiles(images);
            }
          }}
        />
        {/* S-194: paperclip opens the file picker. S-200 follow-up: this
            hidden input was missing from the chat page (only the task page
            had one), so fileInputRef was always null and the paperclip
            click did nothing. */}
        <input
          ref={fileInputRef}
          type="file"
          multiple
          accept="image/png,image/jpeg,image/gif,image/webp"
          style={{ display: "none" }}
          aria-hidden="true"
          tabIndex={-1}
          onChange={(e) => {
            const files = e.target.files;
            if (files && files.length > 0) void attachFiles(files);
            // Reset so re-picking the same file fires onChange again.
            e.target.value = "";
          }}
        />
        {/* S-194: staged attachments shown as removable chips until sent. */}
        {pendingAttachments.length > 0 ? (
          <div className="composer-attachments">
            {pendingAttachments.map((att) => (
              <span key={att.id} className="attachment-chip">
                {/* eslint-disable-next-line @next/next/no-img-element */}
                <img src={att.url} alt={att.filename} />
                <span className="attachment-chip-name">{att.filename}</span>
                <button
                  type="button"
                  className="attachment-chip-remove"
                  aria-label={`Remove ${att.filename}`}
                  onClick={() => setPendingAttachments((prev) => withoutAttachment(prev, att.id))}
                >
                  ×
                </button>
              </span>
            ))}
          </div>
        ) : null}
        {/* S-398: one toolbar: attach, the model, the thinking level
            (S-178, saved at once via PATCH /agents/{id}), context, send. */}
        <div className="composer-toolbar">
          <button
            type="button"
            className="chat-attach-btn"
            disabled={uploadBusy || pendingAttachments.length >= MAX_MESSAGE_ATTACHMENTS}
            onClick={() => fileInputRef.current?.click()}
            aria-label="Attach image"
            title={uploadBusy ? "Uploading…" : "Attach image (or paste)"}
          >
            {uploadBusy ? <Loading compact label="Uploading…" /> : (
              <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                <path d="M10.5 4.5L5 10a2.1 2.1 0 003 3l5.6-5.6a3.6 3.6 0 10-5.1-5.1L2.8 8a5.1 5.1 0 007.2 7.2l4-4" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
              </svg>
            )}
          </button>
          <span className="composer-model" title="The model this agent uses. Change it in Settings.">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" aria-hidden="true">
              <rect x="5" y="5" width="14" height="14" rx="2" />
              <path d="M9 1v4M15 1v4M9 19v4M15 19v4M1 9h4M1 15h4M19 9h4M19 15h4" />
            </svg>
            <span className="composer-model-name">{llmLabel}</span>
          </span>
          <ThinkingControl
            level={thinkingLevel}
            levels={thinkingLevels}
            busy={thinkingBusy}
            onChange={(level) => {
              onThinkingLevelChange(level).catch(() => setError("could not save thinking level"));
            }}
          />
          <ComposerWorking working={working} verb={verb} />
          <ContextLabel tokens={contextTokens} window={contextWindow} />
          {generating ? (
            /* S-175: while a turn is in flight a STOP button cancels the
               active chat turn server-side. #612: Send stays beside it, so
               the next message can wait its turn. */
            <button
              type="button"
              className="chat-send stop"
              disabled={cancelBusy}
              onClick={() => {
                void cancelTurn();
              }}
              aria-label="Stop agent turn"
              title="Stop — cancel this turn"
            >
              {cancelBusy ? <Loading compact label="Stopping…" /> : (
                <svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                  <rect x="3" y="3" width="10" height="10" rx="1.5" fill="currentColor" />
                </svg>
              )}
              Stop
            </button>
          ) : null}
          <button
            type="submit"
            className="chat-send"
            disabled={busy || (draft.trim() === "" && pendingAttachments.length === 0)}
            aria-label="Send message"
            title={generating ? "Send — it waits until the current reply is done" : "Send"}
          >
            Send
            {busy ? <Loading compact label="Sending…" /> : (
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
                <path d="M5 12h14M13 6l6 6-6 6" />
              </svg>
            )}
          </button>
        </div>
      </form>
      <div className="chat-hint">Enter to send · Shift+Enter for a new line</div>
      </>}
    </div>
    {sideOpen ? (
      <SplitHandle
        width={sideWidth}
        containerRef={layoutRef}
        onChange={setSideWidth}
        onCommit={(w) => {
          try {
            window.localStorage?.setItem(SIDE_PANEL_STORAGE_KEY, String(w));
          } catch {
            // Storage can be unavailable (private mode); the width just isn't remembered.
          }
        }}
        label="Resize the sub-agent thread"
      />
    ) : null}
    {openSubagent ? (
      <SubagentThreadPanel info={openSubagent} onClose={() => setOpenSubagent(null)} />
    ) : (
      sidePanel
    )}
    </div>
  );

  async function send() {
    // S-304: slash commands in the composer. A lone "/reset" or
    // "/restart" (no attachments) runs the corresponding agent action
    // via the parent's confirm flow instead of sending a chat message.
    // The known-command list is now registry-driven (with a legacy
    // fallback when the registry fetch failed), so new control-plane
    // chat commands execute without touching this branch.
    const knownCmds = slashCmds.length > 0 ? slashCmds : LEGACY_COMPOSER_COMMANDS;
    const cmd = pendingAttachments.length === 0 ? matchSlashCommand(draft, knownCmds) : null;
    if (cmd) {
      setDraft("");
      if (cmd.name === "reset") onSlashReset();
      else if (cmd.name === "restart") onSlashRestart();
      else if (cmd.name === "wake") onSlashWake();
      return;
    }
    // S-194: an image with no text is still a message (the runtime
    // synthesizes the attachment reference for the agent).
    if (busy || (draft.trim() === "" && pendingAttachments.length === 0)) return;
    setBusy(true);
    setError("");
    // S-175: a fresh send re-arms the pending-turn indicator and forces
    // the thread to scroll to the new message.
    setStoppedId(null);
    stickToBottom.current = true;
    try {
      await apiPost(`/agents/${agentId}/chat`, token, {
        message: draft.trim(),
        // S-194: bind the staged uploads to this message by id.
        attachments: pendingAttachments.map((a) => a.id),
      });
      setDraft("");
      setPendingAttachments([]);
      onSent();
    } catch (err) {
      setError(err instanceof Error ? err.message : "send failed");
    } finally {
      setBusy(false);
    }
  }

  // S-194: validate + upload picked/pasted images, staging them for the
  // next send. Per-file errors surface in the composer error line; the
  // server re-validates content by sniffing bytes regardless.
  async function attachFiles(files: File[] | FileList) {
    const room = MAX_MESSAGE_ATTACHMENTS - pendingAttachments.length;
    if (room <= 0) {
      setError(`At most ${MAX_MESSAGE_ATTACHMENTS} images per message.`);
      return;
    }
    setUploadBusy(true);
    setError("");
    for (const file of Array.from(files).slice(0, room)) {
      const invalid = validateImageFile(file);
      if (invalid) {
        setError(invalid);
        continue;
      }
      try {
        const up = await apiUploadImage("/uploads", token, file, `?squad_id=${encodeURIComponent(squadId)}`);
        setPendingAttachments((prev) => (prev.some((a) => a.id === up.id) ? prev : [...prev, up]));
      } catch (err) {
        setError(err instanceof Error ? err.message : "upload failed");
      }
    }
    setUploadBusy(false);
  }

  // S-175: stop the in-flight agent turn. The control plane marks the
  // newest live user message cancelled; the runtime notices between LLM
  // steps and stops replying. Locally we drop the pending indicator right
  // away so the composer unlocks without waiting for the poll.
  async function cancelTurn() {
    setCancelBusy(true);
    setError("");
    try {
      const res = await apiPost<{ cancelled?: boolean; message_id?: string }>(`/agents/${agentId}/chat/cancel`, token, {});
      setStoppedId(orText(res?.message_id, STOPPED_ANY));
      onSent();
    } catch (err) {
      setError(err instanceof Error ? err.message : "cancel failed");
    } finally {
      setCancelBusy(false);
    }
  }

  // #612: take one queued message out of the line before the agent gets
  // to it. The server marks it cancelled; the runtime skips it.
  async function removeQueued(messageId: string) {
    setRemovingId(messageId);
    setError("");
    try {
      await apiPost(`/agents/${agentId}/chat/cancel`, token, { message_id: messageId });
      onSent();
    } catch (err) {
      setError(err instanceof Error ? err.message : "could not remove the message");
    } finally {
      setRemovingId(null);
    }
  }
}

// WP7 (S-112) — LLM model binding fields (ADR-0010 D4): once bound,
// the primary must stay set. Options come from the caller's granted+
// active models (/models/me); the selected primary is excluded from the
// fallback list. Warnings are soft — never blocking.
//
// S-169: converted to a controlled component. The Configuration tab owns
// the values and the single Save; this renders selects + soft warnings
// only (the old "Save binding" button folded into "Save configuration").
function LlmBindingFields({
  primary,
  primaryRequired,
  currentLabel,
  fallback,
  onPrimaryChange,
  onFallbackChange,
  aside,
}: {
  readonly primary: string;
  readonly primaryRequired: boolean;
  /** Display name of the agent's bound model, used when it is not in /models/me. */
  readonly currentLabel: string;
  readonly fallback: string;
  readonly onPrimaryChange: (id: string) => void;
  readonly onFallbackChange: (id: string) => void;
  /** S-416: the field beside the primary model (the default thinking level). */
  readonly aside?: ReactNode;
}) {
  const myModels = useApi<AIModel[]>("/models/me", 60000);

  const models = myModels.data ?? [];
  const primaryOpts = withCurrentOption(selectableModels(models), models, primary);
  const fallbackOpts = fallbackChoices(models, primary);
  const primaryModel = findModelById(models, primary);
  const fallbackModel = findModelById(models, fallback);
  const warnings = bindingWarnings(primaryModel, fallbackModel);
  const noModels = !myModels.loading && models.length === 0;

  if (myModels.loading && !myModels.data) return <Loading>Loading models…</Loading>;

  return (
    <>
      {myModels.error || noModels ? (
        <div className="settings-card-notices">
          {myModels.error ? <div className="notice error">{myModels.error}</div> : null}
          {noModels ? (
            <div className="notice">
              You have no granted AI Models. Ask a platform admin to grant you models in Settings → Users before
              binding this agent.
            </div>
          ) : null}
        </div>
      ) : null}
      <div className="settings-grid cols-2">
        <div className="field">
          <label htmlFor="agent-primary-model" className="field-label">
            Primary model {primaryRequired ? "(required)" : "(optional)"}
          </label>
          <Select
            id="agent-primary-model"
            value={primary}
            onChange={onPrimaryChange}
            options={[
              { value: "", label: "— choose a model —" },
              ...primaryOpts.models.map((m) => ({ value: m.id, label: modelLabel(m) })),
              ...(primaryOpts.staleCurrent ? [{ value: primary, label: `${currentLabel} (current)` }] : []),
            ]}
          />
          <span className="field-hint">
            {primaryOpts.staleCurrent
              ? "This model is not granted to you or is inactive. Keep it, or pick another model to rebind."
              : primaryRequired
                ? "Saving a change re-provisions the agent’s gateway key."
                : "You can save your settings now and connect AI later."}
          </span>
        </div>
        {aside}
      </div>
      <div className="settings-grid cols-2">
        <div className="field">
          <label htmlFor="agent-fallback-model" className="field-label">
            Fallback model (optional)
          </label>
          <Select
            id="agent-fallback-model"
            value={fallback}
            disabled={!primary}
            onChange={onFallbackChange}
            options={[{ value: "", label: "— none —" }, ...fallbackOpts.map((m) => ({ value: m.id, label: modelLabel(m) }))]}
          />
          <span className="field-hint">
            {primary && fallbackOpts.length === 0 && !myModels.loading
              ? "No other granted model available for fallback."
              : "Used when the primary model is unavailable."}
          </span>
        </div>
        {fallback && warnings.length > 0 ? (
          <div className="settings-grid-notes">
            {warnings.map((w) => (
              <div key={w.code} className="notice warn">
                ⚠ {w.message}
              </div>
            ))}
          </div>
        ) : null}
      </div>
    </>
  );
}

// S-189/S2004: helper keeps the attachment-chip remove handler under
// the function-nesting depth limit.
function withoutAttachment(list: UploadRef[], id: string): UploadRef[] {
  return list.filter((a) => a.id !== id);
}

// Initial constraint fields when editing a grant (S-358).
function listOf(v: unknown): string[] {
  return Array.isArray(v) ? (v as string[]) : [];
}

function joinedList(v: unknown): string {
  return listOf(v).join(", ");
}

// The grant-level constraints the dialog's fields describe (TG-4 for rest,
// S-356 for git). Empty when nothing narrows the ceiling.
function draftGrantConstraints(
  kind: { readonly isRest: boolean; readonly isGit: boolean },
  fields: { readonly methods: string[]; readonly pathAllow: string; readonly ratePerMin: string; readonly gitAllowPush: boolean; readonly gitPushRefs: string },
): RestCeiling & GitGrantConstraints {
  const draft: RestCeiling & GitGrantConstraints = {};
  if (kind.isRest) {
    if (fields.methods.length > 0) draft.methods = fields.methods;
    const paths = splitList(fields.pathAllow);
    if (paths.length > 0) draft.path_allow = paths;
    if (fields.ratePerMin.trim() !== "" && Number(fields.ratePerMin) > 0) draft.rate_per_min = Number(fields.ratePerMin);
  }
  if (kind.isGit) Object.assign(draft, buildGitGrantConstraints(fields.gitAllowPush, fields.gitPushRefs) ?? {});
  return draft;
}

// A grant entry carrying the draft constraints, or none when the draft is
// empty (full-ceiling inheritance).
function grantWithDraft(type: string, id: string, draft: RestCeiling & GitGrantConstraints): GrantEntry {
  return Object.keys(draft).length > 0
    ? { resource_type: type, resource_id: id, constraints: draft }
    : { resource_type: type, resource_id: id };
}

// S-358/TG-2 notice for a plain MCP server: what the grant gives the agent.
function McpGrantNotice({ resource }: { readonly resource: RegistryResource }) {
  const { approved, pending, allowEntries } = mcpApprovalSummary(resource);
  const pendingText = pending > 0 ? ` ${pending} pending review.` : "";
  if (approved === 0 || (approved === null && allowEntries === 0)) {
    return (
      <div className="notice warn">
        No tools approved on this MCP server yet — the grant does nothing until an admin approves tools.
        {pendingText}
      </div>
    );
  }
  let approvedText = "An allowlist is set on this MCP server, but its tools have not been enumerated.";
  if (approved !== null) approvedText = `${approved} tool${approved === 1 ? "" : "s"} approved on this MCP server.`;
  // S-387: the runtime lists the tools the control plane publishes for the
  // grant (mcp_tools), so the agent sees the approved tools in mcp_list.
  return (
    <div className="notice">
      {approvedText}
      {pendingText} The agent sees the tools it can call in mcp_list.
    </div>
  );
}

// TG-4: optional grant-level narrowing for rest (BYO) resources.
function RestGrantFields({
  ceiling,
  methods,
  onToggleMethod,
  pathAllow,
  onPathAllow,
  ratePerMin,
  onRatePerMin,
  draft,
}: {
  readonly ceiling: RestCeiling | undefined;
  readonly methods: string[];
  readonly onToggleMethod: (m: string) => void;
  readonly pathAllow: string;
  readonly onPathAllow: (v: string) => void;
  readonly ratePerMin: string;
  readonly onRatePerMin: (v: string) => void;
  readonly draft: RestCeiling & GitGrantConstraints;
}) {
  const ceilingMethods = ceiling?.methods ?? [];
  return (
    <>
      <div className="notice">Resource ceiling: {restCeilingSummary(ceiling)}</div>
      <div className="field">
        <span>Narrow methods (optional — must stay within the ceiling)</span>
        <div className="field-checks">
          {ceilingMethods.map((m) => (
            <label key={m} className="field-checkbox">
              <input type="checkbox" checked={methods.includes(m)} onChange={() => onToggleMethod(m)} />
              {m}
            </label>
          ))}
        </div>
        {ceilingMethods.length === 0 ? (
          <span className="field-hint">Ceiling allows no methods — this resource cannot be usefully granted.</span>
        ) : null}
      </div>
      <div className="field-row">
        <label className="field">
          <span>Narrow path allow (optional)</span>
          <input value={pathAllow} onChange={(e) => onPathAllow(e.target.value)} placeholder="/issues/**" />
        </label>
        <label className="field">
          <span>Rate / min (optional)</span>
          <input value={ratePerMin} onChange={(e) => onRatePerMin(e.target.value)} placeholder="30" />
        </label>
      </div>
      {Object.keys(draft).length > 0 ? (
        <div className="notice">Effective for this agent: {restCeilingSummary(foldRestConstraints(ceiling, draft))}</div>
      ) : (
        <div className="notice">No grant narrowing — agent gets the full resource ceiling.</div>
      )}
    </>
  );
}

// S-356: grant-level push opt-in and ref allow-list for git resources.
function GitGrantFields({
  ceiling,
  allowPush,
  onAllowPush,
  pushRefs,
  onPushRefs,
  draft,
}: {
  readonly ceiling: GitCeiling | undefined;
  readonly allowPush: boolean;
  readonly onAllowPush: (v: boolean) => void;
  readonly pushRefs: string;
  readonly onPushRefs: (v: string) => void;
  readonly draft: RestCeiling & GitGrantConstraints;
}) {
  const ceilingAllowsPush = ceiling?.allow_push === true;
  return (
    <>
      <div className="notice">Resource ceiling: {gitCeilingSummary(ceiling)}</div>
      <div className="field">
        <label className="field-checkbox">
          <input
            type="checkbox"
            checked={allowPush}
            disabled={!ceilingAllowsPush}
            onChange={(e) => onAllowPush(e.target.checked)}
          />{" "}
          Allow push
        </label>
        {ceilingAllowsPush ? (
          <span className="field-hint">Push is an explicit opt-in: without this box the agent can fetch but never push.</span>
        ) : (
          <span className="field-hint">This resource&apos;s ceiling blocks push — the agent stays read-only.</span>
        )}
      </div>
      {allowPush ? (
        <label className="field">
          <span>Push refs allow-list (optional, comma-separated globs)</span>
          <input value={pushRefs} onChange={(e) => onPushRefs(e.target.value)} placeholder="refs/heads/feat/**, refs/heads/fix/**" />
          <span className="field-hint">Empty inherits the ceiling&apos;s ref policy; entries must stay within it.</span>
        </label>
      ) : null}
      {Object.keys(draft).length > 0 ? (
        <div className="notice">Effective for this agent: {gitGrantConstraintsLabel(draft) || "no narrowing"}</div>
      ) : (
        <div className="notice">No grant narrowing — agent gets the full ceiling, but push stays blocked until this grant allows it.</div>
      )}
    </>
  );
}

type GrantCategory = (typeof GRANT_CATEGORIES)[number];

/** The hints under the grant modal's Resource picker. */
function GrantResourceHints({
  category,
  error,
  showEmpty,
  showAllGranted,
}: {
  readonly category: GrantCategory;
  readonly error: string;
  readonly showEmpty: boolean;
  readonly showAllGranted: boolean;
}) {
  return (
    <>
      {error ? <span className="field-hint">{error}</span> : null}
      {showEmpty ? <span className="field-hint">{category.emptyHint}</span> : null}
      {showAllGranted ? (
        <span className="field-hint">
          This agent already has every registered {category.label.toLowerCase()} — revoke one under Granted
          resources to grant it again.
        </span>
      ) : null}
    </>
  );
}

/** The grant modal's notes on what the picked grant does. */
function GrantNotices({
  category,
  isEdit,
  builtinGrantsSupported,
  isBrowser,
  plainMcp,
}: {
  readonly category: GrantCategory;
  readonly isEdit: boolean;
  readonly builtinGrantsSupported: boolean;
  readonly isBrowser: boolean;
  // The picked resource when it is an MCP server other than the browser.
  readonly plainMcp: RegistryResource | undefined;
}) {
  return (
    <>
      {category.key === "tools" && !isEdit && builtinGrantsSupported ? (
        // S-390: system-web follows the web_fetch built-in grant.
        <p className="field-hint">
          Web fetch (system-web) is not granted here: it follows the web_fetch built-in, under Built-in tools → Web
          Permissions.
        </p>
      ) : null}
      {isBrowser ? (
        <div className="notice">
          Web Browser: the agent gets the browser tool within this resource&apos;s ceiling. Where the platform runs
          per-agent browsers, granting starts a dedicated browser pod for this agent.
        </div>
      ) : null}
      {plainMcp ? <McpGrantNotice resource={plainMcp} /> : null}
    </>
  );
}

/**
 * The agent's grant set after the grant modal's submit, built from a fresh
 * read of its current grants.
 * - Edit (S-358): replaces ONLY the edited grant's constraints; clearing
 *   every field resets the grant to full-ceiling inheritance. Types without
 *   a constraints form (Tools) keep theirs. Throws if the grant was revoked
 *   meanwhile.
 * - Add: every other grant keeps its constraints (TG-2); the picked row's
 *   own type (a Tools row is mcp / ssh / web / tool). Throws
 *   GrantAlreadyHeldError if the agent already holds it.
 */
function nextGrantSet(
  current: AgentPermission[],
  editing: AgentPermission | null,
  hasForm: boolean,
  picked: { readonly type: Parameters<typeof grantWithDraft>[0]; readonly resourceId: string },
  draft: Parameters<typeof grantWithDraft>[2],
): GrantEntry[] {
  if (editing) {
    return withEditedGrant(current, editing, (p) =>
      hasForm ? grantWithDraft(p.resource_type, p.resource_id, draft) : grantEntry(p),
    );
  }
  return withAddedGrant(current, grantWithDraft(picked.type, picked.resourceId, draft));
}

/**
 * nextGrantSetOnRetry (S-385): on the re-read after a lost race or a PUT
 * whose outcome was unknown, an add that finds the grant already held
 * exactly as asked (`wanted`) means our own write landed, or an equal one
 * did: keep the set as it is, which updateGrantSet then leaves unwritten.
 * A grant held with other constraints is reported, never overwritten.
 */
function nextGrantSetOnRetry(
  current: AgentPermission[],
  retry: boolean,
  wanted: GrantEntry | null,
  compute: () => GrantEntry[],
): GrantEntry[] {
  try {
    return compute();
  } catch (err) {
    const held = wanted ? current.find((p) => sameGrant(p, wanted)) : undefined;
    if (retry && err instanceof GrantAlreadyHeldError && held && sameGrantEntry(grantEntry(held), wanted)) {
      return current.map(grantEntry);
    }
    throw err;
  }
}

function sameGrantEntry(a: GrantEntry, b: GrantEntry | null): boolean {
  return b !== null && sameGrant(a, b) && JSON.stringify(a.constraints ?? null) === JSON.stringify(b.constraints ?? null);
}

function GrantModal({
  existing,
  agentId,
  token,
  editing = null,
  builtinGrantsSupported = false,
  onClose,
  onGranted,
}: {
  readonly existing: AgentPermission[];
  readonly agentId: string;
  readonly token: string;
  readonly editing?: AgentPermission | null;
  // S-390: see GrantModalState. On an older control plane system-web stays
  // offered: it is the only way to give an agent web fetch there.
  readonly builtinGrantsSupported?: boolean;
  readonly onClose: () => void;
  readonly onGranted: () => void;
}) {
  // S-358: edit mode re-opens the modal with an existing grant's
  // constraints pre-filled; type and resource are locked.
  const isEdit = !!editing;
  const ec = (editing?.constraints ?? {}) as Record<string, unknown>;
  // Grant dialog categories live in lib/grantCategories.ts; an existing
  // mcp / ssh / web / tool grant resolves to "Tools", rest to "APIs".
  const editTypeIdx = editing ? grantCategoryIndexFor(editing.resource_type) : 0;
  const [typeIdx, setTypeIdx] = useState(editTypeIdx >= 0 ? editTypeIdx : 0);
  const [resourceId, setResourceId] = useState(editing?.resource_id ?? "");
  // TG-4: optional grant-level constraints for rest (BYO) resources.
  const [methods, setMethods] = useState<string[]>(listOf(ec.methods));
  const [pathAllow, setPathAllow] = useState(joinedList(ec.path_allow));
  const [ratePerMin, setRatePerMin] = useState(typeof ec.rate_per_min === "number" ? String(ec.rate_per_min) : "");
  // S-356: grant-level constraints for git resources (allow_push is an
  // explicit opt-in — policy blocks push unless BOTH ceiling and grant
  // allow it; push_refs_allow narrows the ceiling's ref globs).
  const [gitAllowPush, setGitAllowPush] = useState(ec.allow_push === true);
  const [gitPushRefs, setGitPushRefs] = useState(joinedList(ec.push_refs_allow));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // The last fresh read that showed the page's grant list was stale.
  const [freshGrants, setFreshGrants] = useState<AgentPermission[] | null>(null);
  const selectedType = GRANT_CATEGORIES[typeIdx];
  // One fetch per source slot so the hook count stays fixed; an empty path
  // is a no-op in useApi. "Tools" fans out over mcp, ssh, web and tool.
  const sourcePath = (i: number) => (selectedType.sources[i] ? `/registry/${selectedType.sources[i].path}` : "");
  // MAX_GRANT_SOURCES (4) slots in lib/grantCategories.ts; its test pins
  // that no category is wider. resetOnPathChange: after a category switch
  // a slot reads as loading, never as the previous category's rows.
  const sourceResults = [
    useApi<RegistryResource[]>(sourcePath(0), 0, { resetOnPathChange: true }),
    useApi<RegistryResource[]>(sourcePath(1), 0, { resetOnPathChange: true }),
    useApi<RegistryResource[]>(sourcePath(2), 0, { resetOnPathChange: true }),
    useApi<RegistryResource[]>(sourcePath(3), 0, { resetOnPathChange: true }),
  ];
  const activeResults = sourceResults.slice(0, selectedType.sources.length);
  const resourcesLoading = activeResults.some((r) => r.loading);
  const resourcesError = activeResults.map((r) => r.error).filter(Boolean).join("; ");
  // Edit mode keeps the locked resource even if it has since been
  // deprecated; new grants are offered active resources only.
  const candidates = grantCandidates(selectedType, activeResults.map((r) => r.data), editing?.resource_id ?? "", {
    hideSystemWeb: builtinGrantsSupported,
  });
  // A fresh read that found the page's copy stale also hides what it holds.
  const offered = candidates.filter(
    (c) => isEdit || !(isAlreadyGranted(existing, c) || (freshGrants !== null && isAlreadyGranted(freshGrants, c))),
  );
  // "None registered" only when every source answered; a failed source
  // shows its error instead.
  const showEmptyHint = !resourcesLoading && !resourcesError && candidates.length === 0;
  const showAllGrantedHint = !resourcesLoading && candidates.length > 0 && offered.length === 0;
  const selectedCandidate = candidates.find((c) => c.resource.id === resourceId);
  const selectedResource = selectedCandidate?.resource;
  const ceiling = (selectedResource?.policy_ceiling ?? undefined) as RestCeiling | undefined;
  const gitCeiling = (selectedResource?.policy_ceiling ?? undefined) as GitCeiling | undefined;
  const isRest = selectedType.key === "api";
  const isGit = selectedType.key === "git";
  const isBrowser = !!selectedResource && selectedCandidate?.grantType === "mcp" && isBrowserResource({ ...selectedResource, type: "mcp" });
  const isPlainMcp = !!selectedResource && selectedCandidate?.grantType === "mcp" && !isBrowser;

  function toggleGrantMethod(m: string) {
    setMethods((prev) => (prev.includes(m) ? prev.filter((x) => x !== m) : [...prev, m]));
  }

  const draftConstraints = draftGrantConstraints({ isRest, isGit }, { methods, pathAllow, ratePerMin, gitAllowPush, gitPushRefs });

  return (
    <Modal title={isEdit ? "Edit grant" : "Grant resource access"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={isEdit ? "Save" : "Grant"}
        submitDisabled={resourceId === ""}
        onCancel={onClose}
        onSubmit={async () => {
          setBusy(true);
          setError("");
          let current: AgentPermission[] | null = null;
          try {
            // The PUT replaces the agent's whole grant set, so it is built
            // from a fresh read, never from the page's copy (empty while the
            // permissions poll is loading or has failed), and sent with that
            // read's version (If-Match, S-385). A failed read throws before
            // anything is written; a lost race is re-read and re-applied
            // once (lib/agentGrantSet).
            const newType = selectedCandidate?.grantType ?? selectedType.sources[0].type;
            const wanted = editing ? null : grantWithDraft(newType, resourceId, draftConstraints);
            await updateGrantSet(
              agentId,
              token,
              (fresh, retry) =>
                nextGrantSetOnRetry(fresh, retry, wanted, () =>
                  nextGrantSet(fresh, editing, isRest || isGit, { type: newType, resourceId }, draftConstraints),
                ),
              (fresh) => {
                current = fresh;
              },
            );
            onGranted();
          } catch (err) {
            // The page's copy was stale and offered a grant the agent
            // holds: stop offering it (its stored constraints stay).
            if (err instanceof GrantAlreadyHeldError && current) {
              setFreshGrants(current);
              setResourceId("");
            }
            setError(err instanceof Error ? err.message : "grant failed");
            setBusy(false);
          }
        }}
      >
        <label className="field">
          <span>Resource type</span>
          <Select
            disabled={isEdit}
            value={String(typeIdx)}
            onChange={(v) => {
              setTypeIdx(Number(v));
              setResourceId("");
            }}
            options={GRANT_CATEGORIES.map((t, i) => ({ value: String(i), label: t.label }))}
          />
        </label>
        <label className="field">
          <span>Resource</span>
          <Select
            disabled={isEdit}
            value={resourceId}
            onChange={setResourceId}
            options={[{ value: "", label: "— choose one —" }, ...offered.map((c) => ({ value: c.resource.id, label: c.label }))]}
          />
          {resourcesLoading && !candidates.length && <Loading>Loading resources…</Loading>}
          <GrantResourceHints
            category={selectedType}
            error={resourcesError}
            showEmpty={showEmptyHint}
            showAllGranted={showAllGrantedHint}
          />
        </label>
        <GrantNotices
          category={selectedType}
          isEdit={isEdit}
          builtinGrantsSupported={builtinGrantsSupported}
          isBrowser={isBrowser}
          plainMcp={isPlainMcp ? selectedResource : undefined}
        />
        {isRest && selectedResource ? (
          <RestGrantFields
            ceiling={ceiling}
            methods={methods}
            onToggleMethod={toggleGrantMethod}
            pathAllow={pathAllow}
            onPathAllow={setPathAllow}
            ratePerMin={ratePerMin}
            onRatePerMin={setRatePerMin}
            draft={draftConstraints}
          />
        ) : null}
        {isGit && selectedResource ? (
          <GitGrantFields
            ceiling={gitCeiling}
            allowPush={gitAllowPush}
            onAllowPush={setGitAllowPush}
            pushRefs={gitPushRefs}
            onPushRefs={setGitPushRefs}
            draft={draftConstraints}
          />
        ) : null}
      </ModalForm>
    </Modal>
  );
}

// S-189/S4323: shared shape for the two metering fetch states.

function AgentSectionTabs({
  tab,
  onSelect,
}: {
  readonly tab: AgentTab;
  readonly onSelect: (tab: AgentTab) => void;
}) {
  return (
    <nav className="squad-tabs agent-tabs" aria-label="Agent sections">
      {AGENT_TABS.map((t) => (
        <button
          key={t.id}
          type="button"
          className={tab === t.id ? "squad-tab active" : "squad-tab"}
          aria-current={tab === t.id ? "page" : undefined}
          onClick={() => onSelect(t.id)}
        >
          {t.label}
        </button>
      ))}
    </nav>
  );
}

// S-189/S3776: durable-storage field extracted from AgentConfigPane.
// S-416: one row, as the design draws it: the size in GiB beside the switch.
function StorageWorkspaceField({
  storageEnabled,
  storageSize,
  storageInvalid,
  onChangeEnabled,
  onChangeSize,
}: {
  readonly storageEnabled: boolean;
  readonly storageSize: string;
  readonly storageInvalid: boolean;
  readonly onChangeEnabled: (v: boolean) => void;
  readonly onChangeSize: (v: string) => void;
}) {
  return (
    <div className="settings-row settings-row-wrap">
      <div className="settings-row-text">
        <label htmlFor="agent-storage-enabled" className="settings-row-title">
          Durable workspace
        </label>
        <span className="settings-row-hint">
          Keep /workspace on a persistent volume across restarts. The platform caps the size.
        </span>
      </div>
      <div className="settings-row-controls">
        <div className="settings-size-input">
          <UnitInput
            label="Storage size"
            unit={storageInputIsGiB(storageSize) ? "GiB" : null}
            value={storageSizeInput(storageSize)}
            onChange={(v) => onChangeSize(storageSizeFromInput(v))}
            disabled={!storageEnabled}
            invalid={storageInvalid}
          />
        </div>
        <input
          id="agent-storage-enabled"
          type="checkbox"
          role="switch"
          className="switch-input"
          checked={storageEnabled}
          onChange={(e) => onChangeEnabled(e.target.checked)}
        />
      </div>
      {storageInvalid ? (
        <span className="field-error">Must be a positive size: a number of GiB, or a quantity like 500Mi.</span>
      ) : null}
    </div>
  );
}

// S-189/S3776: the two tool-call render branches extracted from
// ChatToolCallList; render output identical to the inline JSX.
function SubagentCallChip({
  call,
  subagent,
  onShowSubagent,
}: {
  readonly call: ChatToolCall;
  readonly subagent: SubagentInfo;
  readonly onShowSubagent: (c: SubagentInfo | null) => void;
}) {
  return (
    <div className={`chat-tool subagent-chip${call.ok ? "" : " failed"}`}>
      <div className="chat-tool-summary">
        <span className="chat-tool-name">Sub-agent</span>
        <span className="chat-tool-args mono">{subagentSummary(subagent)}</span>
        <span className="chat-tool-state">{call.ok ? "ok" : "failed"}</span>
        <button
          type="button"
          className="btn ghost small"
          onClick={() => onShowSubagent(subagent)}
        >
          Details
        </button>
      </div>
      {call.result ? (
        <div className="chat-subagent-final">{truncateText(call.result, 400)}</div>
      ) : null}
    </div>
  );
}

function PlainToolCall({ call }: { readonly call: ChatToolCall }) {
  const argsSummary = summarizeToolArgs(call.arguments);
  return (
    <details className={`chat-tool${call.ok ? "" : " failed"}`}>
      <summary className="chat-tool-summary">
        <span className="chat-tool-name">{call.name}</span>
        {argsSummary ? <span className="chat-tool-args mono">{argsSummary}</span> : null}
        <span className="chat-tool-state">{call.ok ? "ok" : "failed"}</span>
      </summary>
      <pre className="chat-tool-detail mono">{prettyToolArgs(call.arguments)}</pre>
      {call.result ? (
        <pre className="chat-tool-detail mono result">{truncateText(call.result, 4000)}</pre>
      ) : null}
    </details>
  );
}

// S-416 (design board): a turn's plain tool calls fold into one line,
// "Ran 4 tools · git, ticketboard, sonarqube", that opens to the calls.
// Sub-agent calls stay out as their own chips (they open the thread panel).
function toolRunSummary(calls: readonly ChatToolCall[]): string {
  const names = Array.from(new Set(calls.map((c) => c.name)));
  const shown = names.length > 3 ? `${names.slice(0, 3).join(", ")} +${names.length - 3}` : names.join(", ");
  const failed = calls.filter((c) => !c.ok).length;
  const failedNote = failed ? ` · ${failed} failed` : "";
  return `Ran ${plural(calls.length, "tool")} · ${shown}${failedNote}`;
}

function ChatToolCallList({
  calls,
  callKeys,
  onShowSubagent,
}: {
  readonly calls: ChatToolCall[];
  readonly callKeys: string[];
  readonly onShowSubagent: (c: SubagentInfo | null) => void;
}) {
  const keyed = calls.map((call, idx) => ({ call, key: callKeys[idx] }));
  const subagents = keyed.filter(({ call }) => call.name === "spawn_subagent" && call.subagent);
  const plain = keyed.filter(({ call }) => !(call.name === "spawn_subagent" && call.subagent));
  if (calls.length === 0) {
    return null;
  }
  return (
    <div className="chat-tools">
      {plain.length > 0 ? (
        <details className="chat-tools-group">
          <summary className="chat-tools-run mono">
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
              <path d="m9 18 6-6-6-6" />
            </svg>
            {toolRunSummary(plain.map(({ call }) => call))}
          </summary>
          <div className="chat-tools-list">
            {plain.map(({ call, key }) => (
              <PlainToolCall key={key} call={call} />
            ))}
          </div>
        </details>
      ) : null}
      {subagents.map(({ call, key }) =>
        call.subagent ? (
          <SubagentCallChip key={`sub-${key}`} call={call} subagent={call.subagent} onShowSubagent={onShowSubagent} />
        ) : null,
      )}
    </div>
  );
}
