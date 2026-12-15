export type ApiUser = {
  id: string;
  email: string;
  name: string;
  role: string;
};

export type Squad = {
  id: string;
  name: string;
  mission?: string;
  // S-PROMPT WP4: layer-3 squad prompt (mission stays as the short
  // listing summary; the two coexist per resolved decision Q4).
  prompt?: string;
  owner_id?: string;
  namespace?: string;
  status?: string;
  operating_model?: unknown;
  created_at?: string;
};

// S-294 (ADR-0016 D5): per-agent leader capability grants, keyed by
// agent id. Managed via the board-policy API; default absent = none.
export type LeaderGrant = {
  can_prioritize: boolean;
  can_assign_others: boolean;
};

// S-291 (ADR-0016 D8): squad board policy. The raw document carries
// pointer-style overrides (null/absent = platform default); effective
// values are resolved server-side at read time.
export type BoardPolicy = {
  reopen_cap_per_day?: number | null;
  unblock_cap_per_day?: number | null;
  self_approve_default?: boolean | null;
  leader_approval_allowed?: boolean | null;
  leader_grants?: Record<string, LeaderGrant> | null;
};

export type EffectiveBoardPolicy = {
  reopen_cap_per_day: number;
  unblock_cap_per_day: number;
  self_approve_default: boolean;
  leader_approval_allowed: boolean;
};

export type BoardPolicyResponse = {
  raw: BoardPolicy;
  effective: EffectiveBoardPolicy;
};

// S-242: minimal task summary embedded on agent payloads (dashboard +
// squad agent lists). Optional by contract — the UI must degrade
// gracefully when the backend has not populated them yet.
export type AgentTaskBrief = {
  id: string;
  ref?: string;
  title?: string;
  status?: string;
};

export type Agent = {
  id: string;
  squad_id: string;
  name: string;
  role?: string;
  reports_to_agent_id?: string;
  system_prompt?: string;
  identity_id?: string;
  // AI model binding (ADR-0010 D4, WP7). Bound via the agent page's
  // LLM section; PATCH /agents/{id} with "" clears a slot.
  ai_model_id?: string;
  fallback_ai_model_id?: string;
  idle_timeout_sec?: number;
  // S-178: per-agent reasoning effort ("low"|"medium"|"high"; unset =
  // provider default). Set from the composer's thinking-level selector.
  thinking_level?: string;
  // S-291 (ADR-0016 D2): per-agent override of the squad's
  // self_approve_default. null/absent = inherit the squad default;
  // true/false = explicit override. Edited via the tri-state select on
  // the agent Configuration tab.
  self_approve_allowed?: boolean | null;
  // S-298: per-agent task-subagent turn budget. null/absent = inherit
  // the platform default (128).
  task_subagent_max_turns?: number | null;
  // S-439: per-agent chat tool budget (model steps per chat reply); null = platform default.
  chat_max_tool_steps?: number | null;
  // Durable workspace PVC (S-138). storageClass is platform-admin only
  // and intentionally absent from the tenant-facing surface.
  storage_enabled?: boolean;
  storage_size?: string;
  // S-294: toolchain flavor name ("base", "node-dev", ...). Chosen at
  // creation, editable on the Configuration tab; the control plane
  // resolves it to an admin-approved image and the operator rolls the
  // pod on change. Absent (pre-S-294 payloads) means "base".
  flavor?: string;
  status?: string;
  // S-242: AI model name + current/last task shown on the reusable
  // agent tile. Optional: absent payloads simply hide those lines.
  model?: string;
  current_task?: AgentTaskBrief | null;
  last_task?: AgentTaskBrief | null;
  // S-375: the agent's dedicated browser pod. Present only when the
  // platform runs per-agent browser pods; absent (mode off, old control
  // plane, cluster unreadable) means "show nothing".
  browser?: AgentBrowser | null;
  // S-473: whether the agent's own pod is up. Absent (old control plane,
  // cluster unreadable, no CR yet) means "show nothing".
  runtime?: AgentRuntime | null;
  created_at?: string;
  updated_at?: string;
};

// S-375 (docs/browser-per-agent.md §6): browser pod state from the Agent
// CR. "none" = the agent has no browser grant.
export type AgentBrowserState = "none" | "online" | "starting" | "asleep" | "error";
export type AgentBrowserReason = "quota" | "image" | "crashloop" | "config" | "unknown";
export type AgentBrowser = {
  state: AgentBrowserState;
  reason?: AgentBrowserReason;
};

// S-473: the agent's pod, from the Agent CR status. "starting" covers a
// wake in progress; "offline" is scaled to zero.
export type AgentRuntimeState = "online" | "starting" | "offline" | "error";
export type AgentRuntimeReason = "workspace" | "credential" | "orphaned" | "unknown";
export type AgentRuntime = {
  state: AgentRuntimeState;
  reason?: AgentRuntimeReason;
};

export type AgentIdentity = {
  id: string;
  agent_id: string;
  credential_ref: string;
  virtual_key_ref?: string;
  created_by: string;
  created_at?: string;
  rotated_at?: string;
};

export type TaskStatus = "backlog" | "todo" | "in-progress" | "in-review" | "done" | "blocked";

export type Task = {
  id: string;
  board_id: string;
  squad_id: string;
  title: string;
  description?: string;
  status: TaskStatus;
  assignee_agent_id?: string;
  created_by_type?: string;
  created_by_id?: string;
  position?: number;
  // S-184: per-squad sequential display reference (rendered "T-<n>").
  task_number?: number;
  created_at?: string;
  updated_at?: string;
  execution_id?: string;
  worker_id?: string;
  fencing_token?: string;
  lease_expires_at?: string;
  // S-181: final outcome text of the latest done/blocked transition.
  result?: string;
  result_status?: string;
  result_at?: string;
  // S-278: number of unfinished depends-on tasks (blocked badge).
  blocked_by_count?: number;
};

// S-278: one edge of the task dependency graph.
export type TaskDependencyRef = {
  task_id: string;
  task_number: number;
  title: string;
  status: TaskStatus;
  satisfied: boolean;
};

export type TaskDependencies = {
  depends_on: TaskDependencyRef[];
  dependents: TaskDependencyRef[];
};

// ADR-0024 D7: GET /squads/{id}/tasks/{tid}/tool-events. Squad owner or
// platform admin only; shared-read users get 403 and the page hides it.
export type ToolEventsStatus = "pending" | "complete" | "gap" | "not_reported";

export type ToolEventsExecution = {
  execution_id: string;
  agent_id: string;
  execution_status: string;
  started_at: string;
  completed_at?: string;
  tool_events_status: ToolEventsStatus;
  tool_events_last_seq?: number;
};

export type ToolEvent = {
  execution_id: string;
  seq: number;
  kind: string;
  tool?: string;
  call_id?: string;
  origin: string;
  start_seq?: number;
  duration_ms?: number;
  ok?: boolean;
  error_class?: string;
  args_bytes?: number;
  result_bytes?: number;
  fields: Record<string, unknown> | null;
  received_at: string;
};

export type TaskToolEvents = {
  execution_id?: string;
  executions: ToolEventsExecution[];
  status: ToolEventsStatus;
  reasons: string[];
  missing_ranges: { from: number; to: number }[];
  received: number;
  calls: number;
  abandoned: number;
  invalid: number;
  events: ToolEvent[];
  next_after_seq?: number;
};

export type BoardPayload = {
  board: {
    id: string;
    squad_id: string;
    created_at?: string;
  };
  tasks: Task[];
};

export type Message = {
  id: string;
  from_type: string;
  from_id: string;
  // S-235: sender display name resolved server-side at read time
  // (current agent name / user first name, email local-part fallback).
  // Absent when unresolvable — clients fall back (see actorDisplay).
  from_display?: string;
  to_agent_id: string;
  squad_id: string;
  type: string;
  payload?: {
    message?: string;
    [key: string]: unknown;
  };
  status: string;
  correlation_id?: string;
  attempts?: number;
  max_attempts?: number;
  next_retry_at?: string;
  expires_at?: string;
  terminal_reason?: string;
  created_at?: string;
  delivered_at?: string;
};

export type InboxMessage = {
  id: string;
  squad_id: string;
  user_id?: string;
  from_agent_id?: string;
  task_id?: string;
  // S-193: "agent_message" = content an agent delivered via send_inbox
  // at the human's request. task_completed/action_required stay
  // system-emitted.
  kind: "task_completed" | "action_required" | "agent_message";
  message: string;
  // S-181: email-style richer payload; optional for older messages.
  subject?: string;
  body?: string;
  read_at?: string;
  created_at: string;
  // S-258: attachment metadata (S-216 backend). GET /inbox already
  // batch-enriches each message via enrichInboxAttachments, so the UI
  // needs no per-message fetch to render the attachment list; bytes are
  // only pulled on demand (preview/download) from the serve endpoint.
  attachments?: InboxAttachmentMeta[];
};

// S-258: one inbox attachment as serialized by the control plane
// (control-plane/internal/httpapi inboxAttachmentMeta). Shape-compatible
// with uploads.UploadRef so AttachmentThumbs can render image previews.
export type InboxAttachmentMeta = {
  id: string;
  message_id: string;
  squad_id?: string;
  filename: string;
  content_type: string;
  size_bytes: number;
  sha256?: string;
  url: string;
  created_at?: string;
};

// S-193: recipient-scoped "something went wrong" alerts for the bell.
// S-203 WP4 adds the budget types (user-level: squad_id is "").
export type NotificationType =
  | "task_failed"
  | "task_stuck"
  | "agent_died"
  | "task_blocked"
  | "budget_warning"
  | "budget_stopped";
export type NotificationSeverity = "info" | "warning" | "error";

export type AppNotification = {
  id: string;
  user_id: string;
  squad_id: string;
  task_id?: string;
  agent_id?: string;
  type: NotificationType;
  severity: NotificationSeverity;
  message: string;
  read_at?: string;
  created_at: string;
};

// "api" is the legacy alias the CP folds onto "rest"; grants come back as
// "rest". "web" and "mcp" are grantable too (mcp covers the Web Browser).
export type ResourceType =
  | "ai_provider"
  | "skill"
  | "tool"
  | "api"
  | "rest"
  | "web"
  | "mcp"
  | "knowledge_base"
  | "project_workspace"
  | "git"
  | "ssh";

export type AIProvider = {
  id: string;
  name: string;
  kind: string;
  base_url: string;
  // S-155: the key itself is write-only (pasted into `api_key` on
  // create/update, stored as a Kubernetes Secret). Reads expose only
  // the masked tail and whether a key exists.
  api_key_masked?: string;
  has_api_key?: boolean;
  // WP8 (0014): legacy default_model/models removed — model config lives
  // on AIModel rows (ADR-0010). S-128: pricing lives only on AIModel.
  status: string;
  registered_by?: string;
  created_at?: string;
};

export type RegistryResource = {
  id: string;
  type: ResourceType;
  name: string;
  description?: string;
  endpoint?: string;
  auth_ref?: string;
  manifest?: unknown;
  status: string;
  registered_by?: string;
  created_at?: string;
  // TG-2 typed egress fields (rest/web/mcp/git). Secret material is
  // never present — credentials live in managed K8s Secrets (TG-4).
  endpoint_config?: unknown;
  policy_ceiling?: unknown;
  risk_tier?: string;
  egress_class?: string;
  // S-269: optional per-resource metering. Non-metered (default)
  // means every call costs 0; metered requires price_per_call >= 0.
  metered?: boolean;
  price_per_call?: number | null;
  currency?: string;
  // S-352 / TG-5 slice B2b: MCP enumeration + drift surface (mcp
  // resources only). tools_snapshot is the gateway-enumerated tool
  // array; drift is the computed review view (pending tool names).
  tools_snapshot?: unknown;
  tools_hash?: string;
  tools_enumerated_at?: string;
  drift?: unknown;
};

export type AgentPermission = {
  id: string;
  agent_id: string;
  resource_type: ResourceType;
  resource_id: string;
  granted_by?: string;
  created_at?: string;
  // TG-2: grant-level constraints (subset of the resource ceiling).
  constraints?: unknown;
};

// GET /agents/{id}/tools (control-plane agent_tools_view.go): the tools
// one agent's runtime gets per platform policy and its grants. Squad owner
// only. Older control planes 404; callers hide the section then.
export type AgentBuiltinToolView = {
  name: string;
  // S-390: the built-in grant group key; absent for browser (no group).
  group?: string;
  // Platform-wide flag (Settings > Tools).
  enabled: boolean;
  // S-390: whether the agent holds the tool's built-in grant; absent for
  // browser (its Web Browser resource grant gates it).
  granted?: boolean;
  // enabled narrowed by this agent's grants and squad board policy.
  available: boolean;
  reason?: string;
  // S-390: not_granted | disabled_by_platform | gated_by_other_grant |
  // gateway_not_configured | squad_policy.
  reason_kind?: string;
  note?: string;
  requires_grant_type?: string;
};

export type AgentGrantToolView = {
  name: string;
  resource_type: string;
  available: boolean;
  reason?: string;
  reason_kind?: string;
  // Set when the tool is registered but limited (e.g. mcp_list shows no
  // tools for a granted MCP server whose grant has no tools_allow).
  note?: string;
};

export type AgentToolsView = {
  agent_id: string;
  builtin: AgentBuiltinToolView[];
  grant_tools: AgentGrantToolView[];
};

export type AccessGrant = {
  id: string;
  squad_id: string;
  grantee_type: "user" | "agent";
  grantee_id: string;
  permissions: string;
  granted_by?: string;
  created_at?: string;
};

export type MeteringSummary = {
  input_tokens?: number;
  output_tokens?: number;
  cost?: number;
  currency?: string;
};

export type AuditEntry = {
  id: string;
  actor_type: string;
  actor_id: string;
  // S-235: actor display name resolved server-side at read time.
  // Absent for system actors and unresolvable ids.
  actor_display?: string;
  action: string;
  resource_type: string;
  resource_id: string;
  squad_id?: string;
  // TG-9: raw audit metadata (JSON object as sent by the control plane;
  // may also arrive as a pre-encoded string in fixtures). See lib/audit.ts
  // parseAuditMetadata for normalisation.
  metadata?: unknown;
  timestamp?: string;
};

export type ApiState<T> = {
  data: T | null;
  loading: boolean;
  error: string;
};

export function apiBaseUrl(): string {
  if (apiBaseOverride) return apiBaseOverride.replace(/\/$/, "");
  const configured = process.env.NEXT_PUBLIC_SKQUAD_API_BASE_URL || "/api/v1";
  return configured.replace(/\/$/, "");
}

// OIDC mode routes all API calls through the server-side /proxy (UIv2-13).
let apiBaseOverride: string | null = null;
export function setApiBaseOverride(base: string | null): void {
  apiBaseOverride = base;
}

export class ApiError extends Error {
  status: number;
  // Parsed JSON body when available — carries the S-103 in-use usage list.
  body: unknown;

  constructor(status: number, message: string, body?: unknown) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

export async function apiGet<T>(path: string, token: string): Promise<T> {
  return apiRequest<T>(path, token, { method: "GET" });
}

// S-385: GET that also returns the response's ETag (the version a
// compare-and-set PUT sends back as If-Match), or null when the server
// sent none (older servers).
export async function apiGetWithETag<T>(path: string, token: string): Promise<{ data: T; etag: string | null }> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(`${apiBaseUrl()}${path}`, {
    method: "GET",
    headers,
    credentials: "same-origin",
    cache: "no-store",
  });
  if (!response.ok) {
    let message = response.statusText;
    let body: unknown = undefined;
    try {
      body = await response.json();
      message = extractErrorMessage(body as { error?: { message?: unknown }; message?: unknown } | null) || message;
    } catch {
      // Keep the HTTP status text when the body is not JSON.
    }
    throw new ApiError(response.status, message, body);
  }
  const etag = response.headers.get("ETag");
  return { data: (await response.json()) as T, etag: etag && etag.trim() !== "" ? etag : null };
}

// ADR-0028 D5: a polled GET that sends the last ETag as If-None-Match.
// data is null when the server answered 304 Not Modified (keep what you
// have); etag is the version to send next time.
export async function apiGetIfChanged<T>(
  path: string,
  token: string,
  etag: string | null,
): Promise<{ data: T | null; etag: string | null }> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  if (etag) {
    headers["If-None-Match"] = etag;
  }
  const response = await fetch(`${apiBaseUrl()}${path}`, {
    method: "GET",
    headers,
    credentials: "same-origin",
    cache: "no-store",
  });
  if (response.status === 304) {
    return { data: null, etag };
  }
  if (!response.ok) {
    throw await apiErrorFrom(response);
  }
  const next = response.headers.get("ETag");
  return { data: (await response.json()) as T, etag: next && next.trim() !== "" ? next : null };
}

async function apiErrorFrom(response: Response): Promise<ApiError> {
  let message = response.statusText;
  let body: unknown = undefined;
  try {
    body = await response.json();
    message = extractErrorMessage(body as { error?: { message?: unknown }; message?: unknown } | null) || message;
  } catch {
    // Keep the HTTP status text when the body is not JSON.
  }
  return new ApiError(response.status, message, body);
}

// S-239: GET for paged listings — returns the parsed body plus the
// server's X-Total-Count header (total items matching the filter,
// independent of the current page). total is 0 when the header is
// absent (older servers), so callers degrade gracefully.
export async function apiGetWithTotal<T>(
  path: string,
  token: string,
): Promise<{ items: T; total: number }> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(`${apiBaseUrl()}${path}`, {
    method: "GET",
    headers,
    credentials: "same-origin",
    cache: "no-store",
  });
  if (!response.ok) {
    let message = response.statusText;
    let body: unknown = undefined;
    try {
      body = await response.json();
      const parsed = body as { error?: { message?: unknown }; message?: unknown } | null;
      message = extractErrorMessage(parsed) || message;
    } catch {
      // Keep the HTTP status text when the body is not JSON.
    }
    throw new ApiError(response.status, message, body);
  }
  const total = Number.parseInt(response.headers.get("X-Total-Count") ?? "0", 10);
  const items = response.status === 204 ? (undefined as T) : ((await response.json()) as T);
  return { items, total: Number.isFinite(total) ? total : 0 };
}

export async function apiPost<T>(path: string, token: string, body: unknown, opts?: { timeoutMs?: number }): Promise<T> {
  return apiRequest<T>(path, token, { method: "POST", body, timeoutMs: opts?.timeoutMs });
}

export async function apiPatch<T>(path: string, token: string, body: unknown): Promise<T> {
  return apiRequest<T>(path, token, { method: "PATCH", body });
}

// opts.headers adds request headers, e.g. If-Match for a compare-and-set
// PUT (S-390 /builtin-grants). The OIDC proxy forwards If-Match upstream.
export async function apiPut<T>(
  path: string,
  token: string,
  body: unknown,
  opts?: { headers?: Record<string, string> },
): Promise<T> {
  return apiRequest<T>(path, token, { method: "PUT", body, headers: opts?.headers });
}

export async function apiDelete(path: string, token: string): Promise<void> {
  await apiRequest<void>(path, token, { method: "DELETE" });
}

// S-214: DELETE with a JSON body — used by bulk-delete routes.
export async function apiDeleteWithBody<T>(path: string, token: string, body: unknown): Promise<T> {
  return apiRequest<T>(path, token, { method: "DELETE", body });
}

// S-226: GET binary content (image attachments) with the same auth
// semantics as apiRequest. The browser cannot attach an Authorization
// header to <img src> / link navigations, so attachment viewers fetch
// the bytes here and render them via URL.createObjectURL instead.
export async function apiGetBlob(path: string, token: string): Promise<Blob> {
  const headers: Record<string, string> = { Accept: "image/*" };
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(`${apiBaseUrl()}${path}`, {
    method: "GET",
    headers,
    credentials: "same-origin",
    cache: "no-store",
  });
  if (!response.ok) {
    let message = response.statusText;
    try {
      const parsed = (await response.json()) as { error?: { message?: unknown } } | null;
      if (typeof parsed?.error?.message === "string" && parsed.error.message !== "") message = parsed.error.message;
    } catch {
      // Keep the HTTP status text when the body is not JSON.
    }
    throw new ApiError(response.status, message);
  }
  return await response.blob();
}

// S-194: multipart image upload for the chat composer and task threads.
// Kept separate from apiRequest because the body is FormData (the JSON
// Content-Type header must NOT be set — the browser adds the boundary).
export async function apiUploadImage(path: string, token: string, file: File, query = ""): Promise<import("./uploads").UploadRef> {
  const form = new FormData();
  form.append("file", file);
  const headers: Record<string, string> = { Accept: "application/json" };
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(`${apiBaseUrl()}${path}${query}`, {
    method: "POST",
    headers,
    body: form,
    credentials: "same-origin",
    cache: "no-store",
  });
  if (!response.ok) {
    let message = response.statusText;
    try {
      const parsed = (await response.json()) as { error?: { message?: unknown } } | null;
      if (typeof parsed?.error?.message === "string" && parsed.error.message !== "") message = parsed.error.message;
    } catch {
      // Keep the HTTP status text when the body is not JSON.
    }
    throw new ApiError(response.status, message);
  }
  return (await response.json()) as import("./uploads").UploadRef;
}

function extractErrorMessage(
  parsed: { error?: { message?: unknown }; message?: unknown } | null,
): string {
  if (typeof parsed?.error?.message === "string") {
    return parsed.error.message;
  }
  if (typeof parsed?.message === "string") {
    return parsed.message;
  }
  return "";
}

async function apiRequest<T>(
  path: string,
  token: string,
  options: { method: string; body?: unknown; timeoutMs?: number; headers?: Record<string, string> },
): Promise<T> {
  const headers: Record<string, string> = {
    ...options.headers,
    Accept: "application/json",
  };
  if (options.body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }

  const response = await fetch(`${apiBaseUrl()}${path}`, {
    method: options.method,
    headers,
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    credentials: "same-origin",
    cache: "no-store",
    // S-180 follow-up: callers can bound the request client-side; the
    // abort surfaces as a TimeoutError/AbortError the test logic maps
    // to the "timeout" reason instead of a generic failure.
    signal:
      options.timeoutMs && options.timeoutMs > 0
        ? AbortSignal.timeout(options.timeoutMs)
        : undefined,
  });
  if (!response.ok) {
    let message = response.statusText;
    let body: unknown = undefined;
    try {
      body = await response.json();
      const parsed = body as { error?: { message?: unknown }; message?: unknown } | null;
      const parsedMessage = extractErrorMessage(parsed);
      message = parsedMessage || message;
    } catch {
      // Keep the HTTP status text when the body is not JSON.
    }
    throw new ApiError(response.status, message, body);
  }
  if (response.status === 204) {
    return undefined as T;
  }
  return response.json() as Promise<T>;
}
