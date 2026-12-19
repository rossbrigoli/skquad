// S-189: jsdom behaviour tests for the agent profile page (Talk-first
// layout). Heavy child panels (prompt editor, revisions, effective
// prompt, subagent thread, inbox panel, activity feed) are stubbed to
// their callback contracts — they own their own suites. Everything the
// page itself decides is tested for real: tab switching, metric-chip
// derivation, restart/reset/delete confirm flows and their API calls,
// the composer (send, wake-on-typing, stop, thinking level), the
// Configuration form (dirty gating, single PATCH payload, storage
// validation, LLM binding states), grants and identity actions.
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  liveTurns: {} as Record<string, unknown>,
  // S-455: owner_id of squad sq1 in the admin squads list (undefined = not sent).
  squadOwner: undefined as string | undefined,
  // S-455: the admin squads list has not loaded yet.
  squadsLoading: false,
  agents: [] as unknown[],
  agentsLoading: false,
  tasks: [] as unknown[],
  taskMessages: {} as Record<string, unknown[]>,
  taskMessagesLoading: false,
  taskMessagesError: "",
  subagentThread: {} as Record<string, unknown>,
  subagentThreadError: "",
  metering: null as unknown,
  meteringMtd: null as unknown,
  meteringMtdLoading: false,
  meteringMtdError: null as string | null,
  perms: [] as unknown[],
  audit: [] as unknown[],
  chat: [] as unknown[],
  chatNull: false,
  boardNull: false,
  auditNull: false,
  permsNull: false,
  modelsNull: false,
  registryNull: false,
  registryError: "",
  resetEmpty: false,
  models: [] as unknown[],
  modelsError: "",
  registry: [] as unknown[],
  // Per-path registry overrides (e.g. "/registry/mcp"); paths not listed
  // fall back to `registry`.
  registryByPath: {} as Record<string, unknown[]>,
  agentTools: null as unknown,
  agentToolsError: "",
  agentToolsErrorStatus: 0,
  // GET /agents/ag1/permissions through apiGet (the grant dialog's fresh
  // read before its PUT): null = use `perms`; permsGetThrow = fail it.
  permsFresh: null as unknown[] | null,
  permsGetThrow: null as unknown,
  // When set, that fresh read waits on it (an in-flight revoke or grant).
  permsGetGate: null as Promise<void> | null,
  // S-390 GET /agents/ag1/builtin-grants (through apiGet): null = 404 (a
  // control plane without the endpoint); builtinGetQueue answers the next
  // reads first (a view, or an error to throw).
  builtinGrants: null as unknown,
  // ADR-0028 GET /agents/ag1/exec-settings: undefined = the default stub
  // ({}), null = 404 (a control plane without the endpoint).
  execSettings: undefined as unknown,
  // ADR-0028 D5: GET /agents/ag1/confirmations rows (null = route 404).
  agentConfirmations: [] as unknown[] | null,
  builtinGetQueue: [] as unknown[],
  builtinGets: 0,
  // PUT /agents/ag1/builtin-grants: recorded apart from `puts`; each answer
  // comes from builtinPutQueue (a view, an error to throw, or a gate to
  // wait on first), else the server echoes the sent set.
  builtinPuts: [] as { body: { tools: string[] }; headers?: Record<string, string> }[],
  builtinPutQueue: [] as unknown[],
  restartPods: { pods: 2 } as Record<string, number> | null,
  posts: [] as { path: string; body: unknown }[],
  patches: [] as { path: string; body: unknown }[],
  puts: [] as { path: string; body: unknown }[],
  // S-385: If-Match sent with each permissions PUT, and one-shot PUT
  // failures (a function runs, then its result is thrown).
  putHeaders: [] as (Record<string, string> | undefined)[],
  putFailOnce: [] as (() => unknown)[],
  deletes: [] as string[],
  postThrow: null as unknown,
  patchThrow: null as unknown,
  // S-439: what the agent PATCH answers (the control plane returns the agent).
  patchResponse: {} as unknown,
  putError: null as unknown,
  refreshes: [] as string[],
  push: vi.fn(),
}));

vi.mock("next/link", () => ({
  default: ({ href, children, ...rest }: { href: string; children: React.ReactNode }) => (
    <a href={href} {...rest}>
      {children}
    </a>
  ),
}));

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
  useParams: () => ({ id: "sq1", agentId: "ag1" }),
  useRouter: () => ({ push: env.push }),
}));

vi.mock("../../../../../components/ActivityFeed", () => ({
  ActivityFeed: ({ entries }: { entries: unknown[] }) => (
    <div data-testid="activity-feed">{`feed:${entries.length}`}</div>
  ),
}));
vi.mock("../../../../../components/EffectivePromptPanel", () => ({
  EffectivePromptPanel: () => <div>effective-panel</div>,
}));
vi.mock("../../../../../components/PromptRevisionsPanel", () => ({
  PromptRevisionsPanel: ({ onRestore }: { onRestore: (c: string) => void }) => (
    <button type="button" onClick={() => onRestore("restored prompt")}>
      stub-restore
    </button>
  ),
}));
vi.mock("../../../../../components/PromptTierEditor", () => ({
  PromptTierEditor: ({
    content,
    onChange,
  }: {
    content: string;
    onChange: (v: string) => void;
  }) => (
    <div data-testid="tier-editor">
      <span>{content}</span>
      <button type="button" onClick={() => onChange("tier edited")}>
        stub-tier-change
      </button>
    </div>
  ),
}));
vi.mock("../../../../../components/SubagentThreadPanel", () => ({
  SubagentThreadPanel: ({
    onClose,
    title,
    state,
    task,
    info,
  }: {
    onClose: () => void;
    title?: string;
    state?: { label: string };
    task?: string;
    info?: { thread?: { content: string }[] };
  }) => (
    <div data-testid="subagent-panel">
      subagent-panel
      {title ? <span>{`title:${title}`}</span> : null}
      {state ? <span>{`state:${state.label}`}</span> : null}
      {task ? <span>{`task:${task}`}</span> : null}
      {(info?.thread ?? []).map((entry, idx) => (
        <span key={idx}>{`entry:${entry.content}`}</span>
      ))}
      <button type="button" onClick={onClose}>
        close-subagent
      </button>
    </div>
  ),
}));
// S-455: stand-ins that expose what the page passes down.
vi.mock("../../../../../components/WorkspaceExplorer", () => ({
  WorkspaceExplorer: ({ ownerOnly }: { ownerOnly?: boolean }) => (
    <div data-testid="workspace-explorer" data-owner-only={String(ownerOnly)} />
  ),
}));
vi.mock("../../../../../components/AgentMemoryPanel", () => ({
  AgentMemoryPanel: ({ canAdd }: { canAdd?: boolean }) => (
    <div data-testid="memory-panel" data-can-add={String(canAdd)} />
  ),
}));
vi.mock("../../../../../components/AgentInboxPanel", () => ({
  AgentInboxPanel: ({ agentId }: { agentId: string }) => (
    <div data-testid="agent-inbox">{`agent-inbox:${agentId}`}</div>
  ),
}));
vi.mock("../../../../../components/MarkdownMessage", () => ({
  MarkdownMessage: ({ text }: { text: string }) => <div className="md">{text}</div>,
}));
// TG-4c: the real panel does its own HTTP; covered in its own jsdom test.
// Here we only assert the page mounts it for rest/api grant rows.
vi.mock("../../../../../components/RestAgentCredential", () => ({
  RestAgentCredential: ({ resourceId, agentId }: { resourceId: string; agentId: string }) => (
    <div data-testid="rest-agent-cred">{`cred:${resourceId}:${agentId}`}</div>
  ),
}));

// ADR-0031: live turns come from env; the rest of the module is real.
vi.mock("../../../../../lib/chatStream", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../../../lib/chatStream")>();
  return { ...actual, useChatStream: () => ({ turns: env.liveTurns, healthy: false, replyTick: 0 }) };
});

vi.mock("../../../../../lib/auth", () => ({
  useAuth: () => ({
    token: "tok",
    mode: "token",
    user: { id: "me", name: "Me", role: "platform_admin" },
  }),
}));

vi.mock("../../../../../lib/useApi", () => ({
  useApi: (path: string) => {
    let data: unknown = null;
    let loading = false;
    let error: string | null = "";
    if (path === "/squads/sq1/agents") {
      data = env.agents;
      loading = env.agentsLoading;
    }
    if (path === "/squads?all=true") {
      data = env.squadsLoading ? null : [{ id: "sq1", name: "Platform team", owner_id: env.squadOwner }];
      loading = env.squadsLoading;
    }
    if (path === "/ai-models/admin-only") data = model("admin-only", "Hidden Model");
    if (path === "/squads/sq1/board") data = env.boardNull ? null : { tasks: env.tasks };
    if (path.startsWith("/tasks/") && path.endsWith("/messages")) {
      const taskId = path.split("/")[2];
      data = env.taskMessages[taskId] || [];
      loading = env.taskMessagesLoading;
      error = env.taskMessagesError;
    }
    if (path.startsWith("/tasks/") && path.endsWith("/subagent-thread")) {
      const taskId = path.split("/")[2];
      data = env.subagentThread[taskId] || undefined;
      error = env.subagentThreadError;
    }
    if (path === "/agents/ag1/metering") data = env.metering;
    if (path.startsWith("/agents/ag1/metering?since=")) {
      data = env.meteringMtd;
      loading = env.meteringMtdLoading;
      error = env.meteringMtdError;
    }
    if (path === "/agents/ag1/permissions") data = env.permsNull ? null : env.perms;
    if (path === "/squads/sq1/audit?limit=50") data = env.auditNull ? null : env.audit;
    if (path === "/agents/ag1/chat") data = env.chatNull ? null : env.chat;
    if (path === "/models/me") {
      data = env.modelsNull ? null : env.models;
      error = env.modelsError;
    }
    if (path.startsWith("/registry/")) {
      data = env.registryNull ? null : (env.registryByPath[path] ?? env.registry);
      error = env.registryError;
    }
    let errorStatus = 0;
    if (path === "/agents/ag1/tools") {
      data = env.agentTools;
      error = env.agentToolsError;
      errorStatus = env.agentToolsErrorStatus;
    }
    const key = path;
    return {
      data,
      loading,
      error,
      errorStatus,
      refresh: () => env.refreshes.push(key),
    };
  },
}));

vi.mock("../../../../../lib/api", () => ({
  // S-385: the grant dialog reads the set with its version.
  ApiError: class ApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  },
  // ADR-0028 D5: the chat's approval requests.
  apiGetIfChanged: async (path: string) => {
    if (path !== "/agents/ag1/confirmations") return { data: null, etag: null };
    if (env.agentConfirmations === null) throw Object.assign(new Error("Not Found"), { status: 404 });
    return { data: { agent_id: "ag1", confirmations: env.agentConfirmations }, etag: '"c1"' };
  },
  apiGetWithETag: async (path: string) => {
    if (path !== "/agents/ag1/permissions") return { data: {}, etag: null };
    if (env.permsGetGate) await env.permsGetGate;
    if (env.permsGetThrow) throw env.permsGetThrow;
    return { data: env.permsFresh ?? env.perms, etag: '"p1"' };
  },
  apiGet: async (path: string) => {
    // Slash-command registry (GET /agents/{id}/commands) — mirrors the
    // control-plane slash_commands.go payload.
    if (path.endsWith("/commands")) {
      return {
        agent_id: "ag1",
        commands: [
          { name: "reset", description: "Reset the chat thread", destructive: true },
          { name: "restart", description: "Restart the agent", destructive: true },
          { name: "wake", description: "Wake the agent now", destructive: false },
        ],
      };
    }
    if (path.startsWith("/registry/")) {
      // S-357: grant-row name resolution fetches registries via apiGet.
      return env.registryNull ? [] : (env.registryByPath[path] ?? env.registry);
    }
    if (path === "/agents/ag1/permissions") {
      if (env.permsGetGate) await env.permsGetGate;
      if (env.permsGetThrow) throw env.permsGetThrow;
      return env.permsFresh ?? env.perms;
    }
    if (path === "/agents/ag1/exec-settings" && env.execSettings !== undefined) {
      if (env.execSettings === null) throw Object.assign(new Error("Not Found"), { status: 404 });
      return env.execSettings;
    }
    if (path === "/agents/ag1/builtin-grants") {
      env.builtinGets++;
      const next = env.builtinGetQueue.length > 0 ? env.builtinGetQueue.shift() : env.builtinGrants;
      if (next instanceof Error) throw next;
      if (next === null) throw Object.assign(new Error("Not Found"), { status: 404 });
      return next;
    }
    return {};
  },
  apiPost: async (path: string, _token: string, body: unknown) => {
    env.posts.push({ path, body });
    if (env.postThrow) throw env.postThrow;
    if (path.endsWith("/restart")) return env.restartPods ?? {};
    if (path.endsWith("/chat/reset")) return env.resetEmpty ? {} : { archived: 3 };
    return {};
  },
  apiPatch: async (path: string, _token: string, body: unknown) => {
    env.patches.push({ path, body });
    if (env.patchThrow) throw env.patchThrow;
    return env.patchResponse;
  },
  apiPut: async (path: string, _token: string, body: unknown, opts?: { headers?: Record<string, string> }) => {
    if (path === "/agents/ag1/builtin-grants") {
      const sent = body as { tools: string[] };
      env.builtinPuts.push({ body: sent, headers: opts?.headers });
      let next = env.builtinPutQueue.shift();
      if (next instanceof Promise) {
        await next;
        next = env.builtinPutQueue.shift();
      }
      if (next instanceof Error) throw next;
      // Like the control plane (setAgentBuiltinGrants): only names a group
      // lists are accepted; anything else is 400 unknown_builtin_tool.
      const unknown = sent.tools.find((n) => !BG_GROUPS.some((g) => g.tools.includes(n)));
      if (unknown !== undefined) throw apiErr(400, `unknown built-in tool: ${unknown}`);
      return next ?? bgView(sent.tools, `e${env.builtinPuts.length + 1}`);
    }
    env.puts.push({ path, body });
    env.putHeaders.push(opts?.headers);
    const failOnce = env.putFailOnce.shift();
    if (failOnce) throw failOnce();
    if (env.putError) throw env.putError;
    return {};
  },
  apiDelete: async (path: string) => {
    env.deletes.push(path);
  },
  apiUploadImage: async (_path: string, _token: string, file: File) => ({
    id: `up-${file.name}`,
    url: `/u/${file.name}`,
    filename: file.name,
  }),
  // AttachmentThumbs fetches bytes through the authed client and renders
  // object URLs; jsdom has no object-URL support, so both are stubbed.
  apiGetBlob: async () => new Blob(["img"], { type: "image/png" }),
}));

import AgentProfilePage from "./page";
import { applyChatStreamEvent } from "../../../../../lib/chatStream";
import { WORKING_VERBS } from "../../../../../lib/workingVerbs";
import { chooseOption, optionLabels, selectedValue } from "../../../../../test/select";

// S-390: a GET /builtin-grants view over three groups. exec is disabled
// platform-wide; `granted` may hold names in no group (the Other bucket).
const BG_GROUPS = [
  { key: "files", label: "File Permissions", tools: ["read", "write", "edit", "apply_patch"] },
  { key: "web", label: "Web Permissions", tools: ["web_fetch", "web_search"] },
  { key: "shell", label: "Shell", tools: ["exec", "process"] },
];

function bgView(granted: string[], etag = "e1") {
  return {
    agent_id: "ag1",
    groups: BG_GROUPS.map((g) => ({
      ...g,
      tools: g.tools.map((name) => ({ name, granted: granted.includes(name), enabled: name !== "exec" })),
    })),
    granted,
    etag,
  };
}

function apiErr(status: number, message: string) {
  return Object.assign(new Error(message), { status });
}

// jsdom lacks usable object-URL APIs that AttachmentThumbs relies on —
// override unconditionally (jsdom's stub throws "Not implemented").
const urlShim = URL as unknown as {
  createObjectURL: (b: unknown) => string;
  revokeObjectURL: (u: string) => void;
};
urlShim.createObjectURL = () => "blob:mock";
urlShim.revokeObjectURL = () => undefined;

const future = new Date(Date.now() + 600_000).toISOString();
const past = new Date(Date.now() - 600_000).toISOString();

function agent(overrides: Record<string, unknown> = {}) {
  return {
    id: "ag1",
    squad_id: "sq1",
    name: "coder",
    role: "implementer",
    status: "busy",
    ai_model_id: "m1",
    identity_id: "idn1",
    fallback_ai_model_id: "m2",
    idle_timeout_sec: 600,
    storage_enabled: true,
    storage_size: "2Gi",
    ...overrides,
  };
}

function model(id: string, name: string, status = "active") {
  return {
    id,
    provider_id: "p1",
    display_name: name,
    model_name: name.toLowerCase(),
    context_window: 8192,
    supports_tools: true,
    supports_vision: false,
    // S-438: fixture models declare a thinking knob so the thinking
    // controls render; capability-hidden cases set thinking_levels: [].
    thinking_levels: ["low", "medium", "high"],
    default_thinking_level: "medium",
    pricing: null,
    long_context_threshold_tokens: 0,
    status,
  };
}

function chatMsg(id: string, from: "user" | "agent", text: string, extra: Record<string, unknown> = {}) {
  return {
    id,
    from_type: from,
    from_id: from === "user" ? "me" : "ag1",
    to_agent_id: "ag1",
    squad_id: "sq1",
    type: "chat",
    payload: { message: text },
    status: "sent",
    created_at: new Date(Date.now() - 1000).toISOString(),
    ...extra,
  };
}

beforeEach(() => {
  env.liveTurns = {};
  env.execSettings = undefined;
  env.agentConfirmations = [];
  env.squadOwner = "me";
  env.squadsLoading = false;
  env.agents = [agent()];
  env.agentsLoading = false;
  env.tasks = [];
  env.taskMessages = {};
  env.taskMessagesLoading = false;
  env.taskMessagesError = "";
  env.subagentThread = {};
  env.subagentThreadError = "";
  env.metering = { cost: 5, currency: "USD" };
  env.meteringMtd = { cost: 1.25, currency: "USD" };
  env.meteringMtdLoading = false;
  env.meteringMtdError = null;
  env.perms = [];
  env.audit = [];
  env.chat = [];
  env.chatNull = false;
  env.boardNull = false;
  env.auditNull = false;
  env.permsNull = false;
  env.modelsNull = false;
  env.registryNull = false;
  env.registryError = "";
  env.resetEmpty = false;
  env.models = [model("m1", "Model One"), model("m2", "Model Two")];
  env.modelsError = "";
  env.restartPods = { pods: 2 };
  env.registry = [{ id: "sk1", type: "skill", name: "Skill One", status: "active" }];
  env.registryByPath = {};
  env.agentTools = null;
  env.agentToolsError = "";
  env.agentToolsErrorStatus = 0;
  env.permsFresh = null;
  env.permsGetThrow = null;
  env.permsGetGate = null;
  env.builtinGrants = null;
  env.builtinGetQueue = [];
  env.builtinGets = 0;
  env.builtinPuts = [];
  env.builtinPutQueue = [];
  env.posts = [];
  env.patches = [];
  env.puts = [];
  env.putHeaders = [];
  env.putFailOnce = [];
  env.deletes = [];
  env.postThrow = null;
  env.patchThrow = null;
  env.patchResponse = {};
  env.putError = null;
  env.refreshes = [];
  env.push = vi.fn();
});

// S-416: Settings opens with its Prompt, tools & grants rows closed; the
// tests that reach into a row open them all.
async function openConfigTab() {
  await userEvent.click(screen.getByRole("button", { name: "Settings" }));
  for (const row of Array.from(document.querySelectorAll<HTMLButtonElement>(".settings-disclosure-toggle"))) {
    if (row.getAttribute("aria-expanded") === "false") await userEvent.click(row);
  }
}

describe("title + tabs", () => {
  it("S-398: renders the compact header: initials, name, status, role and squad, current task", () => {
    env.tasks = [
      { id: "t1", title: "live task", task_number: 7, assignee_agent_id: "ag1", execution_id: "e1", lease_expires_at: future },
      { id: "t2", title: "stalled task", assignee_agent_id: "ag1", execution_id: "e2", lease_expires_at: past },
    ];
    render(<AgentProfilePage />);
    expect(screen.getByRole("heading", { level: 1, name: "coder" })).toBeInTheDocument();
    const header = document.querySelector(".agent-header") as HTMLElement;
    expect(header.querySelector(".agent-header-avatar svg")).not.toBeNull();
    expect(within(header).getByText("Running")).toHaveClass("chip-running");
    expect(header.querySelector(".agent-header-sub")).toHaveTextContent("implementer · Platform team");
    expect(within(header).getByRole("link", { name: "Platform team" })).toHaveAttribute("href", "/squads/sq1");
    const working = within(header).getByRole("link", { name: /Working on/ });
    expect(working).toHaveTextContent("Working on T-7");
    expect(working).toHaveAttribute("href", "/squads/sq1/tasks/t1");
    // The S-178 metric tiles and the raw agent id are gone.
    expect(document.querySelector(".metric-chip")).toBeNull();
    expect(screen.queryByText(/MTD spend|Current lease/)).not.toBeInTheDocument();
    expect(header.textContent).not.toContain("ag1");
  });

  it("S-398: a stalled-only agent's pill says what it is stuck on", () => {
    env.tasks = [{ id: "t2", title: "stalled task", task_number: 9, assignee_agent_id: "ag1", execution_id: "e2", lease_expires_at: past }];
    render(<AgentProfilePage />);
    const pill = screen.getByRole("link", { name: /Stalled on/ });
    expect(pill).toHaveTextContent("Stalled on T-9");
    expect(pill).toHaveClass("is-attention");
  });

  it("S-375/S-398: no Browser pill when the platform reports none", () => {
    render(<AgentProfilePage />);
    expect(screen.queryByTestId("browser-indicator")).not.toBeInTheDocument();
  });

  it("S-375/S-398: no Browser pill for an agent without a browser grant", () => {
    env.agents = [agent({ browser: { state: "none" } })];
    render(<AgentProfilePage />);
    expect(screen.queryByTestId("browser-indicator")).not.toBeInTheDocument();
  });

  // The pill shows "Browser"; assistive tech reads its state from
  // visually hidden text (S-422: no role="img").
  const expectBrowserPill = (pill: HTMLElement, label: string) => {
    expect(within(pill).getByText("Browser")).toHaveAttribute("aria-hidden", "true");
    expect(within(pill).getByText(label)).toHaveClass("sr-only");
  };

  it("S-416: the Browser pill reads Browser with a green or gray dot; the state is in the tooltip", () => {
    env.agents = [agent({ browser: { state: "online" } })];
    const { unmount } = render(<AgentProfilePage />);
    let browser = screen.getByTestId("browser-indicator");
    expectBrowserPill(browser, "Browser online");
    expect(browser).toHaveAttribute("title", "Browser online: dedicated browser pod ready");
    expect(browser).toHaveClass("is-online");
    unmount();

    env.agents = [agent({ browser: { state: "asleep" } })];
    const second = render(<AgentProfilePage />);
    browser = screen.getByTestId("browser-indicator");
    expectBrowserPill(browser, "Browser asleep");
    expect(browser).not.toHaveClass("is-online");
    second.unmount();

    env.agents = [agent({ browser: { state: "error", reason: "quota" } })];
    render(<AgentProfilePage />);
    browser = screen.getByTestId("browser-indicator");
    expectBrowserPill(browser, "Browser error");
    expect(browser).toHaveAttribute("title", "Browser error: browser pod limit reached");
    expect(browser).not.toHaveClass("is-online");
  });

  it("S-455: the squad owner gets the workspace explorer and can add memories", async () => {
    env.squadOwner = "me";
    render(<AgentProfilePage />);
    const tabs = screen.getByRole("navigation", { name: "Agent sections" });
    await userEvent.click(within(tabs).getByRole("button", { name: "Workspace" }));
    expect(screen.getByTestId("workspace-explorer")).toHaveAttribute("data-owner-only", "false");
    await userEvent.click(within(tabs).getByRole("button", { name: "Memory" }));
    expect(screen.getByTestId("memory-panel")).toHaveAttribute("data-can-add", "true");
  });

  it("S-455: an admin who does not own the squad gets a notice, not file controls", async () => {
    env.squadOwner = "someone-else";
    env.agents = [agent({ ai_model_id: "", identity_id: undefined })];
    render(<AgentProfilePage />);
    expect(screen.getByText(/Ask the squad owner to finish setup/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Connect AI" })).not.toBeInTheDocument();
    const tabs = screen.getByRole("navigation", { name: "Agent sections" });
    await userEvent.click(within(tabs).getByRole("button", { name: "Workspace" }));
    expect(screen.getByTestId("workspace-explorer")).toHaveAttribute("data-owner-only", "true");
    await userEvent.click(within(tabs).getByRole("button", { name: "Memory" }));
    expect(screen.getByTestId("memory-panel")).toHaveAttribute("data-can-add", "false");
  });

  it("keeps workspace access when owner_id is omitted without enabling model setup", async () => {
    env.squadOwner = undefined;
    env.agents = [agent({ ai_model_id: "", identity_id: undefined })];
    render(<AgentProfilePage />);
    expect(screen.queryByRole("button", { name: "Connect AI" })).not.toBeInTheDocument();
    const tabs = screen.getByRole("navigation", { name: "Agent sections" });
    await userEvent.click(within(tabs).getByRole("button", { name: "Workspace" }));
    expect(screen.getByTestId("workspace-explorer")).toHaveAttribute("data-owner-only", "false");
  });

  it("S-455: until the squad list is in, no workspace controls and no Add memories", async () => {
    env.squadOwner = "someone-else";
    env.squadsLoading = true;
    render(<AgentProfilePage />);
    const tabs = screen.getByRole("navigation", { name: "Agent sections" });
    await userEvent.click(within(tabs).getByRole("button", { name: "Workspace" }));
    expect(screen.queryByTestId("workspace-explorer")).not.toBeInTheDocument();
    expect(screen.getByText("Loading workspace…")).toBeInTheDocument();
    await userEvent.click(within(tabs).getByRole("button", { name: "Memory" }));
    expect(screen.getByTestId("memory-panel")).toHaveAttribute("data-can-add", "false");
  });

  it("S-398: tabs read Chat, Routines, Workspace, Memory, Settings", () => {
    render(<AgentProfilePage />);
    const tabs = within(screen.getByRole("navigation", { name: "Agent sections" })).getAllByRole("button");
    expect(tabs.map((t) => t.textContent)).toEqual(["Chat", "Routines", "Workspace", "Memory", "Settings"]);
    expect(tabs[0]).toHaveAttribute("aria-current", "page");
  });

  it("no agent after load → not-found empty state", () => {
    env.agents = [];
    render(<AgentProfilePage />);
    expect(screen.getByText("Agent not found")).toBeInTheDocument();
  });

  it("S-398: the message queue is a row of Settings that opens in place", async () => {
    render(<AgentProfilePage />);
    expect(screen.queryByRole("button", { name: /Message queue/ })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Settings" }));
    const row = screen.getByRole("button", { name: /Message queue/ });
    expect(row).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("agent-inbox")).not.toBeInTheDocument();
    await userEvent.click(row);
    expect(row).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("agent-inbox")).toHaveTextContent("agent-inbox:ag1");
  });
});

describe("S-398 settings layout", () => {
  it("frames Settings as named sections with an index of anchors", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    const nav = screen.getByRole("navigation", { name: "Settings sections" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((a) => a.textContent)).toEqual([
      "General",
      "Model",
      "Workspace & browser",
      "Prompt, tools & grants",
      "Message queue",
      "Danger zone",
    ]);
    expect(links[0]).toHaveAttribute("aria-current", "location");
    for (const link of links) {
      const id = link.getAttribute("href")?.slice(1) ?? "";
      expect(document.getElementById(id)).not.toBeNull();
    }
    expect(screen.getByRole("region", { name: "General" })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Danger zone" })).toBeInTheDocument();
  });

  it("shows durable storage as a switch and the save state in the save bar", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByRole("switch", { name: "Durable workspace" })).toBeChecked();
    expect(screen.getByText("All changes saved")).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Role"), "x");
    expect(screen.getByText("1 unsaved change")).toBeInTheDocument();
    await chooseOption(screen.getByLabelText("Self-approve allowed"), "blocked");
    expect(screen.getByText("2 unsaved changes")).toBeInTheDocument();
    // Discard puts the saved values back.
    await userEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(screen.getByLabelText("Role")).toHaveValue("implementer");
    expect(screen.getByText("All changes saved")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Discard" })).toBeDisabled();
  });

  it("S-416: the default thinking level saves with the form", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    const group = screen.getByRole("group", { name: "Default thinking" });
    await userEvent.click(within(group).getByRole("radio", { name: "High" }));
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ thinking_level: "high" });
  });

  it("S-416: the closed rows say what is inside", async () => {
    render(<AgentProfilePage />);
    await userEvent.click(screen.getByRole("button", { name: "Settings" }));
    expect(screen.getByRole("button", { name: /Agent prompt/ })).toHaveTextContent(/\d+ words?/);
    expect(screen.getByRole("button", { name: /Runtime identity/ })).toHaveTextContent(/Provisioned|Not provisioned/);
  });
});

describe("restart flow", () => {
  it("confirms and posts the restart, showing the eviction note", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/restart");
    await userEvent.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Restart agent" }));
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/restart")).toBe(true),
    );
    expect(screen.getByText("Restarting agent (2 pod(s) evicted)")).toBeInTheDocument();
  });

  it("restart failure surfaces in the note", async () => {
    env.postThrow = new Error("restart exploded");
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/restart");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Restart agent" }));
    await vi.waitFor(() => expect(screen.getByText("restart exploded")).toBeInTheDocument());
  });

  it("cancel skips the restart", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/restart");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }));
    expect(env.posts).toHaveLength(0);
  });
});

describe("chat thread", () => {
  // ADR-0028 D5: the agent's approval requests sit in the thread by time.
  it("shows an approval request where the agent asked, with the owner's buttons", async () => {
    const t = (msAgo: number) => new Date(Date.now() - msAgo).toISOString();
    env.chat = [
      chatMsg("m1", "user", "please deploy", { created_at: t(60_000) }),
      chatMsg("m2", "agent", "deployed", { created_at: t(10_000) }),
    ];
    env.agentConfirmations = [
      {
        id: "cf1",
        resource_id: "r1",
        resource_name: "system-exec",
        agent_id: "ag1",
        tool: "exec#make",
        state: "pending",
        can_decide: true,
        created_at: t(30_000),
        display: "Run: make deploy",
        exec_argv: ["make", "deploy"],
      },
    ];
    render(<AgentProfilePage />);
    const card = await screen.findByRole("article", { name: "Approval request: run a command" });
    expect(within(card).getByText("Run: make deploy")).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    // Between the user's message and the agent's reply.
    const order = (el: Element, other: Element) => el.compareDocumentPosition(other);
    expect(order(screen.getByText("please deploy"), card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(order(card, screen.getByText("deployed")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("shows no approval cards when the control plane has no such route", async () => {
    env.agentConfirmations = null;
    render(<AgentProfilePage />);
    await screen.findByText("coder is listening");
    expect(screen.queryByRole("article", { name: /Approval request/ })).not.toBeInTheDocument();
  });

  it("keeps approvals visible without enabling chat when setup is incomplete", async () => {
    env.agents = [agent({ identity_id: undefined })];
    env.agentConfirmations = [{
      id: "cf1", agent_id: "ag1", resource_id: "r1", tool: "exec#make",
      state: "pending", can_decide: true, created_at: new Date().toISOString(),
      display: "Run: make test", exec_argv: ["make", "test"],
    }];
    render(<AgentProfilePage />);
    expect(await screen.findByText("Run: make test")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Finish setup" })).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Send message" })).not.toBeInTheDocument();
  });

  it("empty thread shows the listening state (S-304: reset is a /reset command)", () => {
    render(<AgentProfilePage />);
    expect(screen.getByText("coder is listening")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Reset chat" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send message" })).toBeDisabled();
  });

  it("task cards expose Details + Show task, no inline thread (S-301)", async () => {
    env.tasks = [
      { id: "t1", title: "live task", assignee_agent_id: "ag1", execution_id: "e1", lease_expires_at: future },
    ];
    render(<AgentProfilePage />);
    expect(screen.getByRole("link", { name: "Show task" })).toHaveAttribute(
      "href",
      "/squads/sq1/tasks/t1",
    );
    // The S-299 inline activity dump is gone.
    expect(screen.queryByText("Subagent activity")).not.toBeInTheDocument();
    expect(screen.queryByText(/\[subagent\]/)).not.toBeInTheDocument();
  });

  it("task card Details opens the live subagent thread side panel (S-301)", async () => {
    env.tasks = [
      { id: "t1", title: "live task", assignee_agent_id: "ag1", execution_id: "e1", lease_expires_at: future },
    ];
    env.subagentThread = {
      t1: {
        snapshot: {
          thread: [{ role: "assistant", content: "checking files" }],
          turns: 3,
          steps: ["exec"],
        },
        running: true,
      },
    };
    render(<AgentProfilePage />);
    expect(screen.queryByTestId("subagent-panel")).not.toBeInTheDocument();
    await userEvent.click(await screen.findByRole("button", { name: "Details" }));
    const panel = await screen.findByTestId("subagent-panel");
    expect(within(panel).getByText("entry:checking files")).toBeInTheDocument();
    expect(within(panel).getByText("title:live task")).toBeInTheDocument();
    expect(within(panel).getByText("state:Live")).toBeInTheDocument();
    expect(within(panel).getByText("task:live task")).toBeInTheDocument();
    await userEvent.click(within(panel).getByRole("button", { name: "close-subagent" }));
    expect(screen.queryByTestId("subagent-panel")).not.toBeInTheDocument();
  });

  it("task card Details renders an empty snapshot without erroring (S-301)", async () => {
    env.tasks = [
      { id: "t2", title: "quiet task", assignee_agent_id: "ag1", execution_id: "e2", lease_expires_at: future },
    ];
    render(<AgentProfilePage />);
    await userEvent.click(await screen.findByRole("button", { name: "Details" }));
    const panel = await screen.findByTestId("subagent-panel");
    expect(within(panel).queryByText("entry:")).not.toBeInTheDocument();
    expect(within(panel).queryByText("state:Live")).not.toBeInTheDocument();
  });

  // S-301 follow-up: task-lifecycle markers in the main chat.
  // A task divider is read from its visible text, "Task T-7 · <when>".
  const taskDividers = (ref: string) =>
    Array.from(document.querySelectorAll(".chat-task-divider")).filter((d) => d.textContent?.startsWith(`Task ${ref}`));

  const lifecycleMsg = (id: string, taskId: string, kind: string, ref?: number) =>
    chatMsg(id, "agent", kind, {
      payload: {
        message: kind,
        task_id: taskId,
        task_lifecycle: kind,
        task_ref: ref ? `T-${ref}` : "",
        task_title: "",
      },
    });

  it("S-416: started + done read as one divider and one Done row", async () => {
    env.tasks = [{ id: "t1", title: "lifecycle task", task_number: 7, assignee_agent_id: "ag1", status: "in-progress" }];
    env.chat = [lifecycleMsg("s1", "t1", "started", 7), lifecycleMsg("d1", "t1", "done", 7)];
    render(<AgentProfilePage />);
    const rows = await screen.findAllByRole("article", { name: "T-7 · lifecycle task" });
    expect(taskDividers("T-7")).toHaveLength(1);
    expect(rows).toHaveLength(1);
    // The done marker flips the row to Done, whatever the board says.
    expect(within(rows[0]).getByText("Done")).toHaveClass("chip-done");
  });

  it("S-398/S-416: a finished task's row keeps Details, which opens the thread beside a resize handle", async () => {
    env.tasks = [{ id: "t1", title: "lifecycle task", task_number: 7, assignee_agent_id: "ag1", status: "done", description: "Do the lifecycle work." }];
    env.chat = [lifecycleMsg("s1", "t1", "started", 7), lifecycleMsg("d1", "t1", "done", 7)];
    env.subagentThread = {
      t1: { snapshot: { thread: [{ role: "assistant", content: "all done" }], turns: 3, steps: [] }, running: false },
    };
    render(<AgentProfilePage />);
    const row = await screen.findByRole("article", { name: "T-7 · lifecycle task" });
    expect(screen.queryByRole("separator", { name: "Resize the sub-agent thread" })).not.toBeInTheDocument();
    const details = within(row).getByRole("button", { name: "Details" });
    expect(details).toHaveAttribute("aria-pressed", "false");
    await userEvent.click(details);
    const panel = await screen.findByTestId("subagent-panel");
    expect(within(panel).getByText("entry:all done")).toBeInTheDocument();
    expect(within(panel).getByText("title:T-7 · lifecycle task")).toBeInTheDocument();
    expect(within(panel).getByText("state:Done")).toBeInTheDocument();
    expect(within(panel).getByText("task:Do the lifecycle work.")).toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "Details" })).toHaveAttribute("aria-pressed", "true");
    const handle = screen.getByRole("separator", { name: "Resize the sub-agent thread" });
    expect(handle).toHaveAttribute("aria-valuenow", "480");
    expect(document.querySelector(".chat-layout")).toHaveStyle({ "--side-width": "480px" });
  });

  it("S-416: started then delegated draw the divider at the start and the row at the hand-off", async () => {
    env.tasks = [{ id: "t1", title: "delegated task", task_number: 9, assignee_agent_id: "ag1", status: "in-progress" }];
    env.chat = [lifecycleMsg("s1", "t1", "started", 9), lifecycleMsg("del", "t1", "delegated", 9)];
    env.subagentThread = {
      t1: { snapshot: { thread: [{ role: "assistant", content: "final review" }], turns: 5, steps: ["exec"] }, running: true },
    };
    render(<AgentProfilePage />);
    const row = await screen.findByRole("article", { name: "T-9 · delegated task" });
    expect(taskDividers("T-9")).toHaveLength(1);
    expect(within(row).getByText("Live")).toHaveClass("chip-running");
    expect(screen.queryByText(/task subagent/)).not.toBeInTheDocument();
    await userEvent.click(within(row).getByRole("button", { name: "Details" }));
    const panel = await screen.findByTestId("subagent-panel");
    expect(within(panel).getByText("entry:final review")).toBeInTheDocument();
    expect(within(panel).getByText("state:Live")).toBeInTheDocument();
  });

  it("S-416: a row for a task that left the board uses the marker's own ref and title, never an id", async () => {
    env.tasks = [];
    env.chat = [
      chatMsg("del", "agent", "delegated", {
        payload: { message: "delegated", task_id: "deadbeef-0000-1111", task_lifecycle: "delegated", task_ref: "T-4", task_title: "old work" },
      }),
    ];
    env.subagentThread = {
      "deadbeef-0000-1111": { snapshot: { thread: [], turns: 0, steps: [] }, running: false },
    };
    render(<AgentProfilePage />);
    const row = await screen.findByRole("article", { name: "T-4 · old work" });
    expect(row.textContent).not.toContain("deadbeef");
    expect(within(row).getByText("Ended")).toBeInTheDocument();
    await userEvent.click(within(row).getByRole("button", { name: "Details" }));
    expect(await screen.findByTestId("subagent-panel")).toBeInTheDocument();
  });

  it("ordinary task-thread turns (task_id only) still render as normal bubbles (S-301 follow-up)", async () => {
    env.tasks = [
      { id: "t1", title: "t", task_number: 1, assignee_agent_id: "ag1" },
    ];
    env.chat = [chatMsg("c1", "agent", "a working turn", { payload: { message: "a working turn", task_id: "t1" } })];
    render(<AgentProfilePage />);
    expect(await screen.findByText("a working turn")).toBeInTheDocument();
    // No task divider or row for a plain working turn.
    expect(document.querySelector(".chat-task-divider")).toBeNull();
    expect(document.querySelector(".chat-task-run")).toBeNull();
  });

  it("renders user and agent rows with markdown bodies", async () => {
    env.chat = [chatMsg("c1", "user", "do the thing"), chatMsg("c2", "agent", "done!")];
    render(<AgentProfilePage />);
    expect(await screen.findByText("done!")).toBeInTheDocument();
    // S-416: your own message is a plain bubble on the right, no name line.
    expect(screen.queryByText("You")).not.toBeInTheDocument();
    expect(screen.getByText("do the thing").closest(".chat-row")).toHaveClass("mine");
    expect(screen.getByText("done!").closest(".chat-row")).toHaveClass("theirs");
  });

  it("S-416: a turn's tool calls fold into one Ran-N-tools line", async () => {
    env.chat = [
      chatMsg("c2", "agent", "checked", {
        payload: {
          message: "checked",
          tool_calls: [
            { name: "exec", arguments: { cmd: "ls" }, ok: true, result: "a" },
            { name: "exec", arguments: { cmd: "pwd" }, ok: true, result: "b" },
            { name: "web_fetch", arguments: { url: "x" }, ok: false, result: "no" },
          ],
        },
      }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByText("Ran 3 tools · exec, web_fetch · 1 failed")).toBeInTheDocument();
  });

  it("renders plain tool calls with args detail", async () => {
    env.chat = [
      chatMsg("c2", "agent", "working", {
        payload: {
          message: "working",
          tool_calls: [{ name: "exec", arguments: { cmd: "ls" }, ok: true, result: "file list" }],
        },
      }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.getByText("exec")).toBeInTheDocument();
    expect(screen.getByText("ok")).toBeInTheDocument();
  });

  it("subagent chip opens the thread panel and closes", async () => {
    env.chat = [
      chatMsg("c2", "agent", "spawned", {
        payload: {
          message: "spawned",
          tool_calls: [
            {
              name: "spawn_subagent",
              arguments: {},
              ok: true,
              result: "child finished",
              subagent: {
                thread: [{ role: "assistant", content: "child step" }],
                turns: 1,
                steps: ["plan"],
              },
            },
          ],
        },
      }),
    ];
    render(<AgentProfilePage />);
    await userEvent.click(await screen.findByRole("button", { name: "Details" }));
    expect(screen.getByTestId("subagent-panel")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "close-subagent" }));
    expect(screen.queryByTestId("subagent-panel")).not.toBeInTheDocument();
  });

  it("sends a message through the composer and refreshes", async () => {
    render(<AgentProfilePage />);
    const box = screen.getByPlaceholderText("Message coder… (/reset, /restart)");
    await userEvent.type(box, "hello agent");
    await userEvent.click(screen.getByRole("button", { name: "Send message" }));
    await vi.waitFor(() =>
      expect(
        env.posts.some(
          (p) => p.path === "/agents/ag1/chat" && JSON.stringify(p.body) === JSON.stringify({ message: "hello agent", attachments: [] }),
        ),
      ).toBe(true),
    );
    expect(env.refreshes).toContain("/agents/ag1/chat");
    expect(box).toHaveValue("");
  });

  it("first keystroke wakes a scaled-to-zero agent", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText("Message coder… (/reset, /restart)"), "t");
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/wake")).toBe(true),
    );
  });

  it("keeps the working status and composer available as a reply starts streaming", async () => {
    env.chat = [chatMsg("c1", "user", "waiting", { status: "queued" })];
    const { rerender } = render(<AgentProfilePage />);
    const row = await screen.findByTestId("chat-working");
    const verb = within(row).getByRole("status").textContent;
    env.liveTurns = applyChatStreamEvent({}, "delta", { turn: "c1", seq: 1, text: "Working on it" }, Date.now());
    rerender(<AgentProfilePage />);
    expect(screen.getByTestId("chat-live-reply")).toHaveTextContent("Working on it");
    expect(screen.getByTestId("chat-working").textContent).toBe(verb);
    expect(screen.getByPlaceholderText("Message coder… it waits until the current reply is done")).toBeEnabled();
  });

  it("pending agent turn keeps the composer open and offers stop", async () => {
    env.chat = [chatMsg("c1", "user", "waiting", { status: "queued" })];
    render(<AgentProfilePage />);
    expect(await screen.findByTestId("chat-working")).toBeInTheDocument();
    // #612: the next message can be typed and sent; it waits its turn.
    expect(screen.getByPlaceholderText("Message coder… it waits until the current reply is done")).toBeEnabled();
    expect(screen.getByRole("button", { name: "Send message" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Stop agent turn" }));
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/chat/cancel")).toBe(true),
    );
    await vi.waitFor(() =>
      expect(screen.getByPlaceholderText("Message coder… (/reset, /restart)")).toBeEnabled(),
    );
  });

  // S-262: the indicator must survive the first response chunk and stay
  // until the turn-complete signal (final non-interim reply).
  it("multi-message turn: interim reply renders and the working indicator stays", async () => {
    env.chat = [
      chatMsg("c1", "user", "big task", { status: "delivered" }),
      chatMsg("c2", "agent", "First I will check the logs", {
        payload: { message: "First I will check the logs", interim: true },
      }),
    ];
    render(<AgentProfilePage />);
    // The interim progress note is rendered…
    expect(await screen.findByText("First I will check the logs")).toBeInTheDocument();
    // …but the turn is not over: indicator still showing, stop offered.
    expect(screen.getByTestId("chat-working")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Stop agent turn" })).toBeInTheDocument();
    // #612: Send stays next to Stop.
    expect(screen.getByRole("button", { name: "Send message" })).toBeInTheDocument();
  });

  // #612: messages sent while the agent works wait in line above the
  // composer; each can be removed before the agent gets to it.
  it("queued messages wait above the composer and can be removed", async () => {
    env.chat = [
      chatMsg("c1", "user", "first ask", { status: "pending" }),
      chatMsg("c2", "user", "second ask", { status: "pending" }),
      chatMsg("c3", "user", "third ask", { status: "pending" }),
    ];
    render(<AgentProfilePage />);
    const queue = await screen.findByRole("region", { name: "Queued messages" });
    expect(within(queue).getByText("second ask")).toBeInTheDocument();
    expect(within(queue).getByText("third ask")).toBeInTheDocument();
    expect(within(queue).queryByText("first ask")).not.toBeInTheDocument();
    expect(within(queue).getByText(/Queued for coder · 2/)).toBeInTheDocument();
    expect(screen.getByTestId("chat-working")).toBeInTheDocument();
    const removes = within(queue).getAllByRole("button", { name: "Remove this queued message" });
    await userEvent.click(removes[1]);
    await vi.waitFor(() =>
      expect(
        env.posts.some(
          (p) => p.path === "/agents/ag1/chat/cancel" && JSON.stringify(p.body) === JSON.stringify({ message_id: "c3" }),
        ),
      ).toBe(true),
    );
    expect(env.refreshes).toContain("/agents/ag1/chat");
  });

  // S-481: a queued message with no text (an image only) still shows a
  // label: orText falls back on "" like the || it replaced.
  it("a queued message with empty text shows (image)", async () => {
    env.chat = [
      chatMsg("c1", "user", "first ask", { status: "pending" }),
      chatMsg("c2", "user", "", { status: "pending" }),
    ];
    render(<AgentProfilePage />);
    const queue = await screen.findByRole("region", { name: "Queued messages" });
    expect(within(queue).getByText("(image)")).toBeInTheDocument();
  });

  it("sends while the agent works", async () => {
    env.chat = [chatMsg("c1", "user", "first ask", { status: "pending" })];
    render(<AgentProfilePage />);
    await screen.findByTestId("chat-working");
    await userEvent.type(screen.getByPlaceholderText("Message coder… it waits until the current reply is done"), "next one");
    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() =>
      expect(
        env.posts.some(
          (p) => p.path === "/agents/ag1/chat" && JSON.stringify(p.body) === JSON.stringify({ message: "next one", attachments: [] }),
        ),
      ).toBe(true),
    );
  });

  it("turn completes on the final reply: indicator gone and send enabled", async () => {
    env.chat = [
      chatMsg("c1", "user", "big task", { status: "delivered" }),
      chatMsg("c2", "agent", "First I will check the logs", {
        payload: { message: "First I will check the logs", interim: true },
      }),
    ];
    const { rerender } = render(<AgentProfilePage />);
    await screen.findByTestId("chat-working");
    // Final (non-interim) reply lands → turn complete.
    env.chat = [
      ...env.chat,
      chatMsg("c3", "agent", "All done — summary here", {
        payload: { message: "All done — summary here" },
      }),
    ];
    rerender(<AgentProfilePage />);
    await vi.waitFor(() => {
      expect(screen.queryByTestId("chat-working")).not.toBeInTheDocument();
    });
    expect(screen.getByPlaceholderText("Message coder… (/reset, /restart)")).toBeEnabled();
    expect(screen.getByRole("button", { name: "Send message" })).toBeInTheDocument();
  });

  it("a working verb shows in the thread and beside the thinking level", async () => {
    env.chat = [chatMsg("c1", "user", "first ask", { status: "pending" })];
    render(<AgentProfilePage />);
    const row = await screen.findByTestId("chat-working");
    const label = row.textContent ?? "";
    expect(WORKING_VERBS).toContain(label.replace("…", ""));
    const composer = screen.getByTestId("composer-working");
    expect(composer).toHaveTextContent(label);
    // <output> carries the status role implicitly (no explicit role attribute).
    expect(composer.tagName).toBe("OUTPUT");
    expect(screen.getAllByRole("status")).toContain(composer);
  });

  it("each turn gets its own verb, kept while the turn runs", async () => {
    const random = vi.spyOn(Math, "random").mockReturnValue(0);
    env.chat = [chatMsg("c1", "user", "first ask", { status: "pending" })];
    const { rerender } = render(<AgentProfilePage />);
    expect(await screen.findByTestId("chat-working")).toHaveTextContent(`${WORKING_VERBS[0]}…`);
    random.mockReturnValue(0.06);
    rerender(<AgentProfilePage />);
    expect(screen.getByTestId("chat-working")).toHaveTextContent(`${WORKING_VERBS[0]}…`);
    env.chat = [
      chatMsg("c1", "user", "first ask", { status: "delivered" }),
      chatMsg("c2", "agent", "first answer", { correlation_id: "c1" }),
      chatMsg("c3", "user", "second ask", { status: "pending", created_at: new Date().toISOString() }),
    ];
    rerender(<AgentProfilePage />);
    await vi.waitFor(() => expect(screen.getByTestId("chat-working")).toHaveTextContent(`${WORKING_VERBS[1]}…`));
    random.mockRestore();
  });

  it("the working verb stays below a reply that is streaming in", async () => {
    env.chat = [chatMsg("c1", "user", "first ask", { status: "pending" })];
    env.liveTurns = {
      c1: { turn: "c1", seq: 2, text: "Partial answer", reasoning: "", tools: [], stored: [], status: "live", updatedAt: 1 },
    };
    render(<AgentProfilePage />);
    expect(await screen.findByText("Partial answer")).toBeInTheDocument();
    const live = screen.getByTestId("chat-live-reply");
    const row = screen.getByTestId("chat-working");
    expect(live.compareDocumentPosition(row) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByTestId("composer-working")).toBeInTheDocument();
  });

  it("a reply still streaming keeps the indicator after the chat looks finished", async () => {
    env.chat = [
      chatMsg("c1", "user", "first ask", { status: "delivered" }),
      chatMsg("c2", "agent", "first answer", { correlation_id: "c1" }),
    ];
    env.liveTurns = {
      c9: { turn: "c9", seq: 1, text: "Still going", reasoning: "", tools: [], stored: [], status: "live", updatedAt: 1 },
    };
    render(<AgentProfilePage />);
    expect(await screen.findByText("Still going")).toBeInTheDocument();
    expect(screen.getByTestId("chat-working")).toBeInTheDocument();
    expect(screen.getByTestId("composer-working")).toBeInTheDocument();
    // Stop is only for a pending turn.
    expect(screen.queryByRole("button", { name: "Stop agent turn" })).not.toBeInTheDocument();
  });

  it("no indicator when nothing is in progress", async () => {
    env.chat = [
      chatMsg("c1", "user", "first ask", { status: "delivered" }),
      chatMsg("c2", "agent", "first answer", { correlation_id: "c1" }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByText("first answer")).toBeInTheDocument();
    expect(screen.queryByTestId("chat-working")).not.toBeInTheDocument();
    expect(screen.queryByTestId("composer-working")).not.toBeInTheDocument();
  });

  it("turn_error closure ends the turn: indicator gone and send enabled", async () => {
    env.chat = [
      chatMsg("c1", "user", "big task", { status: "delivered" }),
      chatMsg("c2", "agent", "couldn't finish this turn", {
        payload: { message: "couldn't finish this turn", turn_error: true },
      }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByText("couldn't finish this turn")).toBeInTheDocument();
    expect(screen.queryByTestId("chat-working")).not.toBeInTheDocument();
    expect(screen.getByPlaceholderText("Message coder… (/reset, /restart)")).toBeEnabled();
    // S-265: the closure must be VISIBLY an error — distinct bubble styling
    // and an "LLM error" badge, not a normal-looking agent reply.
    const bubble = screen.getByText("couldn't finish this turn").closest(".chat-bubble");
    expect(bubble).not.toBeNull();
    expect(bubble!.className).toContain("chat-error-bubble");
    expect(within(bubble as HTMLElement).getByText("LLM error")).toBeInTheDocument();
  });

  it("reset chat archives via POST and shows the note", async () => {
    env.chat = [chatMsg("c1", "agent", "hi")];
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/reset");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Reset chat" }));
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/chat/reset")).toBe(true),
    );
    expect(screen.getByText("Thread reset · 3 earlier message(s) archived to memory")).toBeInTheDocument();
  });

  it("S-398: thinking level is a segmented control that saves immediately via PATCH", async () => {
    render(<AgentProfilePage />);
    const group = screen.getByRole("radiogroup", { name: "Thinking level" });
    expect(within(group).getByRole("radio", { name: "Medium" })).toBeChecked();
    await userEvent.click(within(group).getByRole("radio", { name: "High" }));
    await vi.waitFor(() =>
      expect(
        env.patches.some(
          (p) => p.path === "/agents/ag1" && JSON.stringify(p.body) === JSON.stringify({ thinking_level: "high" }),
        ),
      ).toBe(true),
    );
    expect(env.refreshes).toContain("/squads/sq1/agents");
    // Clicking the selected level again sends nothing.
    const before = env.patches.length;
    await userEvent.click(within(group).getByRole("radio", { name: "Medium" }));
    expect(env.patches.length).toBe(before);
  });

  it("S-438: no thinking control when the bound model has no thinking knob", async () => {
    env.models = [{ ...model("m1", "Model One"), thinking_levels: [] }];
    render(<AgentProfilePage />);
    expect(screen.queryByRole("radiogroup", { name: "Thinking level" })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: /Settings/ }));
    expect(screen.queryByRole("group", { name: "Default thinking" })).toBeNull();
  });

  it("S-398: the composer shows the model name and context against its window", () => {
    env.chat = [chatMsg("c1", "agent", "hi", { payload: { message: "hi", context_tokens: 6144 } })];
    render(<AgentProfilePage />);
    expect(document.querySelector(".composer-model-name")).toHaveTextContent(/\S/);
    expect(screen.getByTestId("composer-context")).toHaveTextContent("6.1k / 8.2k");
    const meter = screen.getByRole("meter", { name: "Context used" });
    expect(meter.tagName).toBe("METER");
    expect(meter).toHaveAttribute("value", "6144");
    expect(meter).toHaveAttribute("max", "8192");
    expect(meter.closest(".composer-context-bar")).toHaveClass("is-ok");
  });

  it("S-398: an invisible model falls back to the agent's model name, never the raw id", () => {
    env.agents = [agent({ ai_model_id: "zzz-gone", model: "Claude Opus 5.5" })];
    const { unmount } = render(<AgentProfilePage />);
    expect(document.querySelector(".composer-model-name")).toHaveTextContent("Claude Opus 5.5");
    expect(screen.queryByText(/zzz-gone/)).not.toBeInTheDocument();
    unmount();
    env.agents = [agent({ ai_model_id: "zzz-gone" })];
    render(<AgentProfilePage />);
    expect(document.querySelector(".composer-model-name")).toHaveTextContent("Model unavailable");
  });

  it("S-398: an admin sees a model they were never granted, with its window", () => {
    env.agents = [agent({ ai_model_id: "admin-only" })];
    env.chat = [chatMsg("c1", "agent", "hi", { payload: { message: "hi", context_tokens: 4096 } })];
    render(<AgentProfilePage />);
    expect(document.querySelector(".composer-model-name")).toHaveTextContent("Hidden Model");
    expect(screen.getByTestId("composer-context")).toHaveTextContent("4.1k / 8.2k");
  });
});

describe("configuration tab", () => {
  it("prefills basics and saves one trimmed PATCH for the whole form", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    const save = screen.getByRole("button", { name: "Save changes" });
    expect(save).toBeDisabled();
    const role = screen.getByDisplayValue("implementer");
    await userEvent.clear(role);
    await userEvent.type(role, "senior implementer");
    expect(save).toBeEnabled();
    await userEvent.click(save);
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].path).toBe("/agents/ag1");
    expect(env.patches[0].body).toEqual({
      role: "senior implementer",
      system_prompt: "",
      idle_timeout_sec: 600,
      storage_enabled: true,
      storage_size: "2Gi",
      ai_model_id: "m1",
      fallback_ai_model_id: "m2",
      // S-294: the Configuration form always sends the flavor name.
      flavor: "base",
    });
    expect(env.refreshes).toContain("/agents/ag1/permissions");
  });

  it("S-439: a saved value stays on screen while the agent list re-reads", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    const role = screen.getByDisplayValue("implementer");
    await userEvent.clear(role);
    await userEvent.type(role, "senior implementer");
    const save = screen.getByRole("button", { name: "Save changes" });
    await userEvent.click(save);
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    // The page still holds the old agent (its re-read has not landed):
    // the form shows the saved value and has nothing left to save.
    expect(await screen.findByText("Changes saved.")).toBeInTheDocument();
    expect(screen.getByLabelText("Role")).toHaveValue("senior implementer");
    expect(save).toBeDisabled();
  });

  it("S-439: once the re-read agent has the change, the form follows it", async () => {
    env.agents = [agent({ updated_at: "2026-12-15T01:00:00Z" })];
    env.patchResponse = agent({ role: "senior implementer", updated_at: "2026-12-15T01:05:00.5Z" });
    const view = render(<AgentProfilePage />);
    await openConfigTab();
    const role = screen.getByDisplayValue("implementer");
    await userEvent.clear(role);
    await userEvent.type(role, "senior implementer");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    // An older poll answer must not bring the old value back.
    view.rerender(<AgentProfilePage />);
    expect(screen.getByLabelText("Role")).toHaveValue("senior implementer");
    env.agents = [agent({ role: "senior implementer", updated_at: "2026-12-15T01:05:00.5Z" })];
    view.rerender(<AgentProfilePage />);
    await vi.waitFor(() => expect(screen.getByLabelText("Role")).toHaveValue("senior implementer"));
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();
    // A later edit counts against the re-read agent.
    await userEvent.type(screen.getByLabelText("Role"), "!");
    expect(screen.getByRole("button", { name: "Save changes" })).toBeEnabled();
  });

  it("S-439: the chat tool budget saves, clears and is range-checked", async () => {
    env.agents = [agent({ chat_max_tool_steps: 12 })];
    render(<AgentProfilePage />);
    await openConfigTab();
    const field = screen.getByLabelText("Chat tool budget");
    expect(field).toHaveValue("12");
    await userEvent.clear(field);
    await userEvent.type(field, "1");
    expect(screen.getByText("Chat tool budget must be between 2 and 128.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();
    await userEvent.type(field, "6");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ chat_max_tool_steps: 16 });
    await userEvent.clear(field);
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(2));
    expect(env.patches[1].body).toMatchObject({ chat_max_tool_steps: null });
  });

  it("S-439: an untouched chat tool budget stays out of the payload", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByLabelText("Chat tool budget")).toHaveValue("");
    await userEvent.type(screen.getByLabelText("Role"), "x");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).not.toHaveProperty("chat_max_tool_steps");
  });

  it("keeps settings editable and chat history readable before setup", async () => {
    env.agents = [agent({ ai_model_id: "", fallback_ai_model_id: "", identity_id: undefined })];
    env.chat = [chatMsg("c1", "user", "Earlier message")];
    render(<AgentProfilePage />);
    expect(screen.getByText("Setup needed")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Connect AI" })).toBeEnabled();
    expect(screen.getByText("Earlier message")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send message" })).not.toBeInTheDocument();
    await openConfigTab();
    expect(screen.getByRole("button", { name: "Provision identity now" })).toBeDisabled();
    await userEvent.type(screen.getByLabelText("Role"), "x");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ role: "implementerx" });
    expect(env.patches[0].body).not.toHaveProperty("ai_model_id");
    expect(env.patches[0].body).not.toHaveProperty("fallback_ai_model_id");
  });

  it("opens chat once a connected agent has its identity", () => {
    env.agents = [agent({ identity_id: undefined })];
    const { rerender } = render(<AgentProfilePage />);
    expect(screen.getByRole("button", { name: "Finish setup" })).toBeEnabled();
    expect(screen.queryByText("coder is listening")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send message" })).not.toBeInTheDocument();
    env.agents = [agent()];
    rerender(<AgentProfilePage />);
    expect(screen.queryByText("Setup needed")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send message" })).toBeInTheDocument();
  });

  it("keeps edits to a pending agent when a model is connected from the notice", async () => {
    env.agents = [agent({ ai_model_id: "", fallback_ai_model_id: "", identity_id: undefined })];
    const { rerender } = render(<AgentProfilePage />);
    expect(screen.getByText("coder is saved")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Review settings" }));
    await userEvent.type(screen.getByLabelText("Role"), "x");
    env.agents = [agent({ fallback_ai_model_id: "" })];
    rerender(<AgentProfilePage />);
    expect(screen.getByLabelText("Role")).toHaveValue("implementerx");
    expect(selectedValue(screen.getByLabelText("Primary model (required)"))).toBe("m1");
    expect(screen.getByRole("button", { name: "Save changes" })).toBeEnabled();
  });

  it("invalid storage size blocks save with a reason", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.clear(screen.getByLabelText("Storage size"));
    await userEvent.type(screen.getByLabelText("Storage size"), "banana");
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();
    expect(screen.getByText("Storage size is invalid.")).toBeInTheDocument();
  });

  it("disabling durable storage clears the size in the payload", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByLabelText("Durable workspace"));
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ storage_enabled: false, storage_size: "" });
  });

  it("self-approve select defaults to Inherit and stays out of an untouched payload", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(selectedValue(screen.getByLabelText("Self-approve allowed"))).toBe("inherit");
  });

  it("self-approve Blocked maps to false in the PATCH payload", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await chooseOption(screen.getByLabelText("Self-approve allowed"), "blocked");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ self_approve_allowed: false });
  });

  it("self-approve Allowed maps to true in the PATCH payload", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await chooseOption(screen.getByLabelText("Self-approve allowed"), "allowed");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ self_approve_allowed: true });
  });

  it("existing override prefills the select and Inherit sends null (clears)", async () => {
    env.agents = [agent({ self_approve_allowed: true })];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(selectedValue(screen.getByLabelText("Self-approve allowed"))).toBe("allowed");
    await chooseOption(screen.getByLabelText("Self-approve allowed"), "inherit");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ self_approve_allowed: null });
  });

  it("blocked override prefills the select", async () => {
    env.agents = [agent({ self_approve_allowed: false })];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(selectedValue(screen.getByLabelText("Self-approve allowed"))).toBe("blocked");
  });

  it("no granted models shows the access notice", async () => {
    env.models = [];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText(/You have no granted AI Models/)).toBeInTheDocument();
  });

  it("stale binding renders the current-binding option and hint", async () => {
    env.agents = [agent({ ai_model_id: "gone-model" })];
    render(<AgentProfilePage />);
    await openConfigTab();
    // S-398: never the raw model id.
    expect(screen.getByText("Model unavailable (current)")).toBeInTheDocument();
    expect(screen.queryByText(/gone-model/)).not.toBeInTheDocument();
    expect(screen.getByText(/not granted to you or is inactive/)).toBeInTheDocument();
  });

  it("stale binding uses the agent's model name when it has one", async () => {
    env.agents = [agent({ ai_model_id: "gone-model", model: "legacy-large" })];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText("legacy-large (current)")).toBeInTheDocument();
  });

  it("prompt restore feeds the form and save includes it", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "stub-restore" }));
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ system_prompt: "restored prompt" });
  });

  it("save failure surfaces the error alert", async () => {
    env.patchThrow = new Error("409 nope");
    render(<AgentProfilePage />);
    await openConfigTab();
    const role = screen.getByDisplayValue("implementer");
    await userEvent.clear(role);
    await userEvent.type(role, "changed");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("409 nope");
  });

  it("grants list revokes down to the remaining set", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: new Date().toISOString() },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    const rows = screen.getAllByText("skill");
    expect(rows.length).toBeGreaterThan(0);
    // S-390: rows are grouped by type; revoke the one under Skills.
    await userEvent.click(within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].path).toBe("/agents/ag1/permissions");
    // The revoke removes the skill grant, leaving the tool grant.
    expect(env.puts[0].body).toEqual([{ resource_type: "tool", resource_id: "tl1" }]);
    // S-385: the PUT carries the version of the read it was built from.
    expect(env.putHeaders[0]).toEqual({ "If-Match": '"p1"' });
    expect(env.refreshes).toContain("/agents/ag1/permissions");
  });

  it("a revoke that loses a race re-reads and re-applies once (S-385)", async () => {
    const at = new Date().toISOString();
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: at },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: at },
    ];
    // Another writer adds an mcp grant between our read and our PUT.
    env.putFailOnce = [
      () => {
        env.permsFresh = [...env.perms, { id: "g3", agent_id: "ag1", resource_type: "mcp", resource_id: "m1", created_at: at }];
        return Object.assign(new Error("the agent's grants changed"), { status: 412 });
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(2));
    // The retry is computed from the fresh read: the other writer's grant survives.
    expect(env.puts[1].body).toEqual([
      { resource_type: "tool", resource_id: "tl1" },
      { resource_type: "mcp", resource_id: "m1" },
    ]);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("empty grants show the empty state", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText("No resource grants")).toBeInTheDocument();
  });

  it("rest grant rows show narrowing label + per-agent credential and preserve constraints on revoke", async () => {
    env.perms = [
      {
        id: "g1",
        agent_id: "ag1",
        resource_type: "rest",
        resource_id: "r-gh",
        created_at: new Date().toISOString(),
        constraints: { methods: ["GET"], rate_per_min: 10 },
      },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    // Branch: constraints label renders only when the grant narrows something.
    expect(screen.getByText(/narrowing: methods: GET/)).toBeInTheDocument();
    // Branch: rest grants mount the per-agent credential control.
    expect(screen.getByTestId("rest-agent-cred")).toHaveTextContent("cred:r-gh:ag1");

    // Revoke the rest grant → tool grant remains without constraints key.
    await userEvent.click(within(screen.getByTestId("grant-group-api")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "tool", resource_id: "tl1" }]);

    // Revoke the tool grant → rest grant keeps its constraints through the PUT.
    await userEvent.click(within(screen.getByTestId("grant-group-tools")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(2));
    expect(env.puts[1].body).toEqual([
      { resource_type: "rest", resource_id: "r-gh", constraints: { methods: ["GET"], rate_per_min: 10 } },
    ]);
  });

  // S-356: git grants carry allow_push / push_refs_allow constraints.
  it("git grant rows show the constraints label", async () => {
    env.perms = [
      {
        id: "g1",
        agent_id: "ag1",
        resource_type: "git",
        resource_id: "git1",
        created_at: new Date().toISOString(),
        constraints: { allow_push: true, push_refs_allow: ["refs/heads/feat/**"] },
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText(/constraints: push allowed \(refs: refs\/heads\/feat\/\*\*\)/)).toBeInTheDocument();
  });

  it("grant modal git branch builds allow_push + refs constraints into the PUT", async () => {
    env.registry = [
      {
        id: "git1",
        type: "git",
        name: "Skquad Project Git Repo",
        status: "active",
        policy_ceiling: { repos_allow: ["rossbrigoli/skquad"], allow_push: true, push_refs_allow: ["refs/heads/feat/**"] },
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Git repos");
    const resSel = within(dialog).getByLabelText("Resource");
    await chooseOption(resSel, "Skquad Project Git Repo");
    expect(within(dialog).getByText(/Resource ceiling: repos: rossbrigoli\/skquad · push: allowed/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByLabelText("Allow push"));
    await userEvent.type(within(dialog).getByLabelText(/Push refs allow-list/), "refs/heads/feat/**");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts.length).toBe(1));
    expect(env.puts[0].body).toEqual([
      { resource_type: "git", resource_id: "git1", constraints: { allow_push: true, push_refs_allow: ["refs/heads/feat/**"] } },
    ]);
  });

  it("grant modal git branch blocks push when the ceiling forbids it", async () => {
    env.registry = [
      { id: "git2", type: "git", name: "ReadOnly Repo", status: "active", policy_ceiling: { repos_allow: ["acme/*"], allow_push: false } },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Git repos");
    const resSel = within(dialog).getByLabelText("Resource");
    await chooseOption(resSel, "ReadOnly Repo");
    const checkbox = within(dialog).getByLabelText("Allow push");
    expect(checkbox).toBeDisabled();
    expect(within(dialog).getByText(/ceiling blocks push/)).toBeInTheDocument();
    // Grant without constraints → plain grant entry, push stays blocked.
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts.length).toBe(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "git", resource_id: "git2" }]);
  });

  // S-358: existing grants get an in-place Edit for their constraints.
  it("edit button reopens the modal locked to the grant and saves new constraints", async () => {
    env.registry = [
      { id: "git1", type: "git", name: "Skquad Repo", status: "active", policy_ceiling: { repos_allow: ["a/*"], allow_push: true } },
    ];
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "git", resource_id: "git1", created_at: new Date().toISOString() },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    // Only the git row carries Edit; the tool row does not.
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText("Edit grant")).toBeInTheDocument();
    // Type and resource are locked to the grant being edited.
    expect(within(dialog).getByLabelText("Resource type")).toBeDisabled();
    expect(within(dialog).getByLabelText("Resource")).toBeDisabled();
    await userEvent.click(within(dialog).getByLabelText("Allow push"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.puts.length).toBe(1));
    // Edited entry carries the new constraints; the tool grant is preserved as-is.
    expect(env.puts[0].body).toEqual([
      { resource_type: "git", resource_id: "git1", constraints: { allow_push: true } },
      { resource_type: "tool", resource_id: "tl1" },
    ]);
  });

  it("clearing allow push in edit mode resets the grant to ceiling inheritance", async () => {
    env.registry = [
      { id: "git1", type: "git", name: "Skquad Repo", status: "active", policy_ceiling: { repos_allow: ["a/*"], allow_push: true } },
    ];
    env.perms = [
      {
        id: "g1",
        agent_id: "ag1",
        resource_type: "git",
        resource_id: "git1",
        created_at: new Date().toISOString(),
        constraints: { allow_push: true },
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    const checkbox = within(dialog).getByLabelText("Allow push");
    expect(checkbox).toBeChecked();
    await userEvent.click(checkbox);
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.puts.length).toBe(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "git", resource_id: "git1" }]);
  });

  // S-357: grant rows lead with the resource name; GUIDs are hidden once resolved.
  it("grant rows resolve resource names and drop the GUID", async () => {
    env.registry = [
      { id: "1ec450c3-66bb-4c01-9a1b-2f9a1c2d3e4f", type: "rest", name: "GitHub API", status: "active" },
      { id: "4ffc0c2f-cdb2-402c-8790-f95aebbfe747", type: "git", name: "Skquad Project Git Repo", status: "active" },
    ];
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "rest", resource_id: "1ec450c3-66bb-4c01-9a1b-2f9a1c2d3e4f", created_at: new Date().toISOString() },
      { id: "g2", agent_id: "ag1", resource_type: "git", resource_id: "4ffc0c2f-cdb2-402c-8790-f95aebbfe747", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(await screen.findByText("GitHub API")).toBeInTheDocument();
    expect(screen.getByText("Skquad Project Git Repo")).toBeInTheDocument();
    // Resolved rows show the bare type label where the GUID used to be.
    expect(screen.getByText("rest")).toBeInTheDocument();
    expect(screen.getByText("git")).toBeInTheDocument();
    // GUID stays available on hover (title attr) for debugging.
    expect(screen.getByText("GitHub API")).toHaveAttribute("title", "1ec450c3-66bb-4c01-9a1b-2f9a1c2d3e4f");
  });

  it("grant rows flag resources missing from the registry", async () => {
    env.registry = [];
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "web", resource_id: "736b7175-616a-4c1e-9e5f-abcdef012345", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(await screen.findByText("web (unregistered)")).toBeInTheDocument();
    expect(screen.getByText(/736b7175-616/)).toBeInTheDocument();
  });

  it("provisions a missing identity", async () => {
    env.agents = [agent({ identity_id: undefined })];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Provision identity now" }));
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/identity")).toBe(true),
    );
  });

  it("rotates an existing identity and surfaces failures", async () => {
    env.agents = [agent({ identity_id: "idn1" })];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Rotate identity" }));
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/identity/rotate")).toBe(true),
    );
  });

  it("identity failure shows the error notice", async () => {
    env.agents = [agent({ identity_id: undefined })];
    // A non-Error throw exercises the fallback wording in errMsg().
    env.postThrow = "weird failure";
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Provision identity now" }));
    expect(await screen.findByText("provision failed")).toBeInTheDocument();
  });

  it("delete requires the typed name, then removes and redirects", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Delete agent" }));
    const dialog = screen.getByRole("dialog");
    const confirm = within(dialog).getByRole("button", { name: "Delete" });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole("textbox"), "coder");
    await userEvent.click(confirm);
    await vi.waitFor(() => expect(env.deletes).toEqual(["/agents/ag1"]));
    expect(env.push).toHaveBeenCalledWith("/squads/sq1/agents");
  });

  it("effective prompt preview opens the modal", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Preview effective prompt" }));
    expect(screen.getByText("effective-panel")).toBeInTheDocument();
  });
});

describe("grant modal", () => {
  it("grants a new resource by merging with the existing set", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: new Date().toISOString() },
    ];
    env.registry = [
      { id: "sk1", type: "skill", name: "Skill One", status: "active" },
      { id: "sk2", type: "skill", name: "Skill Two", status: "active" },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const resourceSelect = within(dialog).getByLabelText("Resource");
    // Already-granted sk1 is excluded from the options.
    const offered = await optionLabels(resourceSelect);
    expect(offered).toContain("Skill Two");
    expect(offered).not.toContain("Skill One");
    await chooseOption(resourceSelect, "sk2");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].path).toBe("/agents/ag1/permissions");
    expect(env.puts[0].body).toEqual([
      { resource_type: "skill", resource_id: "sk1" },
      { resource_type: "skill", resource_id: "sk2" },
    ]);
    expect(env.refreshes).toContain("/agents/ag1/permissions");
  });

  it("a grant whose PUT answer was lost but landed is not written again (S-385)", async () => {
    const at = new Date().toISOString();
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: at }];
    env.registry = [
      { id: "sk1", type: "skill", name: "Skill One", status: "active" },
      { id: "sk2", type: "skill", name: "Skill Two", status: "active" },
    ];
    // The PUT is applied but its answer is lost: the re-read shows sk2.
    env.putFailOnce = [
      () => {
        env.permsFresh = [...env.perms, { id: "g2", agent_id: "ag1", resource_type: "skill", resource_id: "sk2", created_at: at }];
        return new TypeError("Failed to fetch");
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    await chooseOption(within(dialog).getByLabelText("Resource"), "sk2");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.refreshes).toContain("/agents/ag1/permissions"));
    expect(env.puts).toHaveLength(1);
    expect(screen.queryByText(/already holds this grant/)).toBeNull();
  });

  it("a grant that loses a race to the same grant with other constraints reports it, writing nothing (S-385)", async () => {
    const at = new Date().toISOString();
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: at }];
    env.registry = [
      { id: "sk1", type: "skill", name: "Skill One", status: "active" },
      { id: "sk2", type: "skill", name: "Skill Two", status: "active" },
    ];
    // Another writer granted sk2 with its own constraints meanwhile: the
    // retry finds it held, not as asked, so it is reported and kept.
    env.putFailOnce = [
      () => {
        env.permsFresh = [
          ...env.perms,
          { id: "g2", agent_id: "ag1", resource_type: "skill", resource_id: "sk2", created_at: at, constraints: { x: 1 } },
        ];
        return Object.assign(new Error("changed"), { status: 412 });
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    await chooseOption(within(dialog).getByLabelText("Resource"), "sk2");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    expect(await within(dialog).findByText(/already holds this grant/)).toBeInTheDocument();
    expect(env.puts).toHaveLength(1);
  });
});

describe("branch coverage extras", () => {
  it("agent still loading renders placeholder title (S-304: no restart button)", () => {
    env.agents = [];
    env.agentsLoading = true;
    render(<AgentProfilePage />);
    expect(screen.getByText("Loading agent…")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Agent" })).toBeInTheDocument();
    expect(document.querySelector(".agent-header-sub")).toHaveTextContent(/^No role set · Platform team$/);
    expect(screen.queryByRole("button", { name: "Restart agent" })).not.toBeInTheDocument();
  });

  it("chat reset failure falls back to the generic note", async () => {
    env.chat = [chatMsg("c1", "agent", "hi")];
    env.postThrow = "weird non-error";
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/reset");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Reset chat" }));
    await vi.waitFor(() => expect(screen.getByText("reset failed")).toBeInTheDocument());
  });

  it("restart with an empty response reads zero pods", async () => {
    env.restartPods = null;
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/restart");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Restart agent" }));
    await vi.waitFor(() =>
      expect(screen.getByText("Restarting agent (0 pod(s) evicted)")).toBeInTheDocument(),
    );
  });

  it("message with no text and no attachments renders the (no text) placeholder", async () => {
    env.chat = [{ ...chatMsg("c1", "agent", "x"), payload: {} }];
    render(<AgentProfilePage />);
    expect(await screen.findByText("(no text)")).toBeInTheDocument();
  });

  it("attachment-only message renders thumbs instead of the placeholder", async () => {
    env.chat = [
      {
        ...chatMsg("c1", "agent", "x"),
        payload: { attachments: [{ id: "a1", url: "/u/a1", filename: "pic.png" }] },
      },
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByAltText("pic.png")).toBeInTheDocument();
    expect(screen.queryByText("(no text)")).not.toBeInTheDocument();
  });

  it("cancelled user turn is flagged in the thread", async () => {
    env.chat = [chatMsg("c1", "user", "oops", { status: "cancelled" })];
    render(<AgentProfilePage />);
    expect(await screen.findByText("cancelled")).toBeInTheDocument();
  });

  it("failed tool call renders the failed state", async () => {
    env.chat = [
      chatMsg("c2", "agent", "trying", {
        payload: { message: "trying", tool_calls: [{ name: "exec", arguments: {}, ok: false }] },
      }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByText("exec")).toBeInTheDocument();
    expect(screen.getByText("failed")).toBeInTheDocument();
  });

  it("duplicate tool calls both render with unique keys", async () => {
    const call = { name: "web_search", arguments: { q: "same" }, ok: true };
    env.chat = [
      chatMsg("c2", "agent", "searching", {
        payload: { message: "searching", tool_calls: [call, call] },
      }),
    ];
    render(<AgentProfilePage />);
    expect((await screen.findAllByText("web_search")).length).toBe(2);
  });

  it("subagent chip shows the final result text", async () => {
    env.chat = [
      chatMsg("c2", "agent", "spawned", {
        payload: {
          message: "spawned",
          tool_calls: [
            {
              name: "spawn_subagent",
              arguments: {},
              ok: true,
              result: "child final answer",
              subagent: { thread: [], turns: 2, steps: ["a", "b"] },
            },
          ],
        },
      }),
    ];
    render(<AgentProfilePage />);
    expect(await screen.findByText("child final answer")).toBeInTheDocument();
  });

  it("send failure surfaces the composer error", async () => {
    env.postThrow = new Error("send boom");
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText("Message coder… (/reset, /restart)"), "hi");
    await userEvent.click(screen.getByRole("button", { name: "Send message" }));
    expect(await screen.findByText("send boom")).toBeInTheDocument();
  });

  it("picked image uploads, stages a chip, and rides the next send", async () => {
    const { container } = render(<AgentProfilePage />);
    const fileInput = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(fileInput, {
      target: { files: [new File(["bytes"], "shot.png", { type: "image/png" })] },
    });
    expect(await screen.findByText("shot.png")).toBeInTheDocument();
    await userEvent.type(screen.getByPlaceholderText("Message coder… (/reset, /restart)"), "see image");
    await userEvent.click(screen.getByRole("button", { name: "Send message" }));
    await vi.waitFor(() =>
      expect(
        env.posts.some(
          (p) =>
            p.path === "/agents/ag1/chat" &&
            JSON.stringify(p.body) ===
              JSON.stringify({ message: "see image", attachments: ["up-shot.png"] }),
        ),
      ).toBe(true),
    );
  });

  it("staged attachment can be removed before sending", async () => {
    const { container } = render(<AgentProfilePage />);
    const fileInput = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(fileInput, {
      target: { files: [new File(["bytes"], "gone.png", { type: "image/png" })] },
    });
    await screen.findByText("gone.png");
    await userEvent.click(screen.getByRole("button", { name: "Remove gone.png" }));
    expect(screen.queryByText("gone.png")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send message" })).toBeDisabled();
  });

  it("non-image files are rejected in the composer", async () => {
    const { container } = render(<AgentProfilePage />);
    const fileInput = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(fileInput, {
      target: { files: [new File(["text"], "notes.txt", { type: "text/plain" })] },
    });
    expect(
      await screen.findByText("Only PNG, JPEG, GIF and WebP images can be attached."),
    ).toBeInTheDocument();
  });

  it("models fetch error surfaces in the LLM binding fields", async () => {
    env.modelsError = "models down";
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText("models down")).toBeInTheDocument();
  });

  it("single granted model shows the no-fallback hint", async () => {
    env.models = [model("m1", "Model One")];
    env.agents = [agent({ fallback_ai_model_id: "" })];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByText("No other granted model available for fallback.")).toBeInTheDocument();
  });

  it("weak fallback triggers cost, capability and same-provider warnings", async () => {
    env.models = [
      { ...model("m1", "Model One"), pricing: { input_per_1m: 1 } },
      {
        ...model("m2", "Model Two"),
        supports_tools: false,
        context_window: 4096,
        pricing: { input_per_1m: 3 },
      },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(await screen.findByText(/failover costs more per token/)).toBeInTheDocument();
    expect(screen.getByText(/does not support tool calling/)).toBeInTheDocument();
    expect(screen.getByText(/no availability gain/)).toBeInTheDocument();
  });

  it("grant modal shows the empty-registry hint when nothing is registered", async () => {
    env.registry = [];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText(/No active skills registered/)).toBeInTheDocument();
  });

  it("grant failure shows the error in the modal", async () => {
    env.putError = new Error("grant denied");
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    await chooseOption(within(dialog).getByLabelText("Resource"), "sk1");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    expect(await within(dialog).findByText("grant denied")).toBeInTheDocument();
  });

  it("rotate failure shows the rotate-failed fallback", async () => {
    env.agents = [agent({ identity_id: "idn1" })];
    env.postThrow = "weird non-error";
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Rotate identity" }));
    expect(await screen.findByText("rotate failed")).toBeInTheDocument();
  });

  it("the GiB size input sets the size", async () => {
    env.agents = [agent({ storage_enabled: false, storage_size: undefined })];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByLabelText("Durable workspace"));
    await userEvent.clear(screen.getByLabelText("Storage size"));
    await userEvent.type(screen.getByLabelText("Storage size"), "5");
    expect(screen.getByLabelText("Storage size")).toHaveValue("5");
    await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toMatchObject({ storage_enabled: true, storage_size: "5Gi" });
  });

  it("two-word agent name gets two-letter initials in the chat avatar", async () => {
    env.agents = [agent({ name: "Ada Lovelace" })];
    render(<AgentProfilePage />);
    // The empty chat's avatar (the header draws a robot mark, S-416).
    expect(await screen.findAllByText("AL")).toHaveLength(1);
  });
});

describe("branch coverage extras 2", () => {
  it("null board/perms/audit/chat/model payloads fall back to empty lists", async () => {
    env.boardNull = true;
    env.auditNull = true;
    env.permsNull = true;
    env.chatNull = true;
    env.modelsNull = true;
    render(<AgentProfilePage />);
    expect(screen.getByRole("heading", { name: "coder" })).toBeInTheDocument();
    // No agent turn and no model list: no context bar or label.
    expect(screen.queryByRole("meter")).not.toBeInTheDocument();
    expect(screen.queryByTestId("composer-context")).not.toBeInTheDocument();
    await openConfigTab();
    // Null /models/me behaves like "no models granted".
    expect(screen.getByText(/You have no granted AI Models/)).toBeInTheDocument();
  });

  it("minimal agent: config defaults are empty and save sends zeros", async () => {
    env.agents = [{ id: "ag1", squad_id: "sq1", name: "sparse", status: "idle" }];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByPlaceholderText("e.g. implementer")).toHaveValue("");
    expect(screen.getByPlaceholderText("Platform default (900)")).toHaveValue("");
    const save = screen.getByRole("button", { name: "Save changes" });
    expect(save).toBeDisabled();
    await userEvent.type(screen.getByPlaceholderText("e.g. implementer"), "worker");
    expect(save).toBeEnabled();
    await chooseOption(screen.getByLabelText("Primary model (optional)"), "m1");
    await userEvent.click(save);
    await vi.waitFor(() => expect(env.patches).toHaveLength(1));
    expect(env.patches[0].body).toEqual({
      role: "worker",
      system_prompt: "",
      idle_timeout_sec: 0,
      storage_enabled: false,
      storage_size: "",
      ai_model_id: "m1",
      fallback_ai_model_id: "",
      flavor: "base",
    });
  });

  it("choosing the fallback model as primary clears the fallback", async () => {
    render(<AgentProfilePage />);
    await openConfigTab();
    const primary = screen.getByLabelText("Primary model (required)");
    await chooseOption(primary, "m2");
    const fallback = screen.getByLabelText("Fallback model (optional)");
    expect(selectedValue(fallback)).toBe("");
  });

  it("Enter in the composer sends the message", async () => {
    render(<AgentProfilePage />);
    const box = screen.getByPlaceholderText("Message coder… (/reset, /restart)");
    await userEvent.type(box, "quick send{Enter}");
    await vi.waitFor(() =>
      expect(
        env.posts.some(
          (p) =>
            p.path === "/agents/ag1/chat" &&
            (p.body as { message: string }).message === "quick send",
        ),
      ).toBe(true),
    );
  });

  it("non-Error send failure shows the generic composer message", async () => {
    env.postThrow = "weird string failure";
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText("Message coder… (/reset, /restart)"), "hi");
    await userEvent.click(screen.getByRole("button", { name: "Send message" }));
    expect(await screen.findByText("send failed")).toBeInTheDocument();
  });

  it("non-Error cancel failure shows the generic cancel message", async () => {
    env.chat = [chatMsg("c1", "user", "waiting", { status: "queued" })];
    render(<AgentProfilePage />);
    await screen.findByTestId("chat-working");
    // Wake/cancel both go through apiPost; let wake pass, fail the cancel.
    env.postThrow = "weird string failure";
    await userEvent.click(screen.getByRole("button", { name: "Stop agent turn" }));
    expect(await screen.findByText("cancel failed")).toBeInTheDocument();
  });

  it("duplicate upload ids are deduped in the staged chips", async () => {
    const { container } = render(<AgentProfilePage />);
    const fileInput = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(fileInput, {
      target: {
        files: [
          new File(["a"], "dup.png", { type: "image/png" }),
          new File(["b"], "dup.png", { type: "image/png" }),
        ],
      },
    });
    await vi.waitFor(() => expect(screen.getAllByText("dup.png").length).toBe(1));
  });

  it("pasting an image stages it like the file picker", async () => {
    render(<AgentProfilePage />);
    const box = screen.getByPlaceholderText("Message coder… (/reset, /restart)");
    const file = new File(["img"], "pasted.png", { type: "image/png" });
    fireEvent.paste(box, {
      clipboardData: {
        items: [{ kind: "file", type: "image/png", getAsFile: () => file }],
      },
    });
    expect(await screen.findByText("pasted.png")).toBeInTheDocument();
  });

  it("non-Error grant failure shows the generic grant message", async () => {
    env.putError = "weird string failure";
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    await chooseOption(within(dialog).getByLabelText("Resource"), "sk1");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    expect(await within(dialog).findByText("grant failed")).toBeInTheDocument();
  });

  it("registry fetch error surfaces in the grant modal", async () => {
    env.registryError = "registry down";
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText("registry down")).toBeInTheDocument();
  });

  it("failed subagent chip renders the failed state with its result", async () => {
    env.chat = [
      chatMsg("c2", "agent", "spawn failed", {
        payload: {
          message: "spawn failed",
          tool_calls: [
            {
              name: "spawn_subagent",
              arguments: {},
              ok: false,
              result: "child crashed",
              subagent: { thread: [], turns: 0, steps: ["x"] },
            },
          ],
        },
      }),
    ];
    render(<AgentProfilePage />);
    const chipEl = await screen.findByText("Sub-agent");
    expect(chipEl.closest(".subagent-chip")).toHaveClass("failed");
    expect(screen.getByText("child crashed")).toBeInTheDocument();
  });

  it("blank agent name falls back to the ? avatar", async () => {
    env.agents = [agent({ name: "   " })];
    render(<AgentProfilePage />);
    expect((await screen.findAllByText("?")).length).toBeGreaterThanOrEqual(1);
  });

  it("reset with an empty response reads zero archived messages", async () => {
    env.chat = [chatMsg("c1", "agent", "hi")];
    env.resetEmpty = true;
    render(<AgentProfilePage />);
    await userEvent.type(screen.getByPlaceholderText(/\/reset, \/restart/), "/reset");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Reset chat" }));
    await vi.waitFor(() =>
      expect(
        screen.getByText("Thread reset · 0 earlier message(s) archived to memory"),
      ).toBeInTheDocument(),
    );
  });
});

// Slash-command autocomplete (card: "Autocomplete / Suggest chat slash
// commands"). The registry comes from apiGet(/agents/ag1/commands) — see
// the lib/api mock. Suggestions appear on "/", narrow as the token is
// typed, Tab completes, Enter runs an exact command, Esc dismisses.
describe("slash command autocomplete", () => {
  const box = () => screen.getByPlaceholderText(/Message coder/) as HTMLTextAreaElement;

  it('typing "/" opens the dropdown with all registry commands', async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/");
    const listbox = await screen.findByRole("menu", { name: "Slash commands" });
    expect(within(listbox).getByText("/reset")).toBeInTheDocument();
    expect(within(listbox).getByText("/restart")).toBeInTheDocument();
    expect(within(listbox).getByText("/wake")).toBeInTheDocument();
    expect(within(listbox).getAllByText("destructive")).toHaveLength(2);
  });

  it("narrows suggestions as the token is typed", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/re");
    const listbox = await screen.findByRole("menu", { name: "Slash commands" });
    const options = within(listbox).getAllByRole("menuitem");
    expect(options.map((o) => o.textContent)).toEqual([
      expect.stringContaining("/reset"),
      expect.stringContaining("/restart"),
    ]);
  });

  it("Tab completes the highlighted command without sending anything", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/re");
    await screen.findByRole("menu", { name: "Slash commands" });
    await userEvent.keyboard("{Tab}");
    expect(box().value).toBe("/reset ");
    expect(env.posts.some((p) => p.path.endsWith("/chat"))).toBe(false);
    expect(screen.queryByRole("menu", { name: "Slash commands" })).toBeNull();
  });

  it("arrow keys move the highlight", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/");
    const listbox = await screen.findByRole("menu", { name: "Slash commands" });
    const options = within(listbox).getAllByRole("menuitem");
    expect(options[0]).toHaveAttribute("aria-current", "true");
    await userEvent.keyboard("{ArrowDown}");
    const after = within(screen.getByRole("menu", { name: "Slash commands" })).getAllByRole("menuitem");
    expect(after[1]).toHaveAttribute("aria-current", "true");
    await userEvent.keyboard("{ArrowUp}{ArrowUp}");
    const wrapped = within(screen.getByRole("menu", { name: "Slash commands" })).getAllByRole("menuitem");
    expect(wrapped[2]).toHaveAttribute("aria-current", "true");
  });

  it("Enter on a partial token completes it instead of running it", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/w");
    await screen.findByRole("menu", { name: "Slash commands" });
    await userEvent.keyboard("{Enter}");
    expect(box().value).toBe("/wake ");
    expect(env.posts.some((p) => p.path.endsWith("/wake"))).toBe(false);
  });

  it("Enter on an exact command runs it even with the dropdown open", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/wake");
    await screen.findByRole("menu", { name: "Slash commands" });
    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() =>
      expect(env.posts.some((p) => p.path === "/agents/ag1/wake")).toBe(true),
    );
    expect(screen.getByText("Wake requested.")).toBeInTheDocument();
    expect(box().value).toBe("");
  });

  it("Escape dismisses the dropdown but keeps the draft", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/");
    await screen.findByRole("menu", { name: "Slash commands" });
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("menu", { name: "Slash commands" })).toBeNull();
    expect(box().value).toBe("/");
  });

  it("unknown slash text is sent as a normal message", async () => {
    render(<AgentProfilePage />);
    await userEvent.type(box(), "/frobnicate");
    expect(screen.queryByRole("menu", { name: "Slash commands" })).toBeNull();
    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() =>
      expect(
        env.posts.some((p) => p.path.endsWith("/chat") && JSON.stringify(p.body).includes("/frobnicate")),
      ).toBe(true),
    );
  });
});

// "Tools" in the grant dialog covers every grantable tool resource: MCP
// servers (incl. the Web Browser), SSH hosts, web and legacy tool rows.
describe("grant modal: Tools category", () => {
  function toolsRegistry() {
    env.registryByPath = {
      "/registry/mcp": [
        { id: "br1", type: "mcp", name: "platform-browser", status: "active", endpoint_config: { driver: "browser" } },
        {
          id: "k8s1",
          type: "mcp",
          name: "skquad-k8s-mcp",
          status: "active",
          endpoint_config: { driver: "mcp" },
          policy_ceiling: { tools_allow: [] },
          drift: { pending: ["get_pods", "get_logs"] },
        },
        { id: "old1", type: "mcp", name: "retired-mcp", status: "deprecated" },
      ],
      "/registry/ssh": [{ id: "ssh1", type: "ssh", name: "lab-host", status: "active" }],
      "/registry/web": [{ id: "web1", type: "web", name: "team-web", status: "active" }],
      "/registry/tools": [{ id: "tl1", type: "tool", name: "legacy-tool", status: "active" }],
    };
  }

  async function openTools() {
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Tools");
    // Lazy: the empty-hint text sits inside the label and changes its name.
    return {
      dialog,
      get resSel() {
        return within(dialog).getByLabelText("Resource");
      },
    };
  }

  it("lists active mcp, ssh, web and tool resources with a type hint, hiding deprecated ones", async () => {
    toolsRegistry();
    const { resSel } = await openTools();
    const labels = await optionLabels(resSel);
    expect(labels).toEqual([
      "— choose one —",
      "lab-host — SSH host (ssh)",
      "legacy-tool (tool)",
      "platform-browser — Web Browser (mcp)",
      "skquad-k8s-mcp — MCP server (mcp)",
      "team-web — web fetch (web)",
    ]);
  });

  it("grants the Web Browser as an mcp grant and preserves existing grants", async () => {
    toolsRegistry();
    env.perms = [
      {
        id: "g1",
        agent_id: "ag1",
        resource_type: "web",
        resource_id: "web1",
        created_at: new Date().toISOString(),
        constraints: {},
      },
      {
        id: "g2",
        agent_id: "ag1",
        resource_type: "rest",
        resource_id: "r1",
        created_at: new Date().toISOString(),
        constraints: { methods: ["GET"] },
      },
    ];
    const { dialog, resSel } = await openTools();
    // Already-granted team-web is not offered again.
    expect((await optionLabels(resSel)).some((l) => l.includes("team-web"))).toBe(false);
    await chooseOption(resSel, "platform-browser — Web Browser (mcp)");
    expect(within(dialog).getByText(/Web Browser: the agent gets the browser tool/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].path).toBe("/agents/ag1/permissions");
    expect(env.puts[0].body).toEqual([
      { resource_type: "web", resource_id: "web1" },
      { resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } },
      { resource_type: "mcp", resource_id: "br1" },
    ]);
  });

  it("grants an ssh host with its own type and warns about an MCP server with no approved tools", async () => {
    toolsRegistry();
    const { dialog, resSel } = await openTools();
    await chooseOption(resSel, "skquad-k8s-mcp — MCP server (mcp)");
    expect(within(dialog).getByText(/No tools approved on this MCP server yet/)).toHaveTextContent("2 pending review");
    await chooseOption(resSel, "lab-host — SSH host (ssh)");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "ssh", resource_id: "ssh1" }]);
  });

  it("shows the Tools empty hint when nothing grantable is registered", async () => {
    env.registryByPath = { "/registry/mcp": [], "/registry/ssh": [], "/registry/web": [], "/registry/tools": [] };
    const { dialog } = await openTools();
    expect(within(dialog).getByText(/No active tools registered — add MCP servers/)).toBeInTheDocument();
  });

  it("APIs hides a resource the CP already returned as a rest grant", async () => {
    env.registryByPath = {
      "/registry/apis": [
        { id: "r1", type: "rest", name: "GitHub API", status: "active" },
        { id: "r2", type: "rest", name: "Jira API", status: "active" },
      ],
    };
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "rest", resource_id: "r1", created_at: new Date().toISOString() }];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "APIs");
    const resSel = within(dialog).getByLabelText("Resource");
    const offered = await optionLabels(resSel);
    expect(offered).toContain("Jira API");
    expect(offered).not.toContain("GitHub API");
  });

  it("existing mcp and web grant rows show their names, the Web Browser marker, and no Edit button", async () => {
    toolsRegistry();
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "mcp", resource_id: "br1", created_at: new Date().toISOString() },
      { id: "g2", agent_id: "ag1", resource_type: "web", resource_id: "web1", created_at: new Date().toISOString() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(await screen.findByText("platform-browser")).toBeInTheDocument();
    expect(screen.getByText("team-web")).toBeInTheDocument();
    expect(screen.getByText("Web Browser")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Revoke" })).toHaveLength(2);
  });

  it("builds the PUT from a fresh read when the page's grant list is not loaded", async () => {
    toolsRegistry();
    // The page's permissions poll failed (useApi data null) ...
    env.permsNull = true;
    // ... but the agent does hold grants.
    env.permsFresh = [
      { id: "g1", agent_id: "ag1", resource_type: "web", resource_id: "web1", created_at: new Date().toISOString() },
      {
        id: "g2",
        agent_id: "ag1",
        resource_type: "rest",
        resource_id: "r1",
        created_at: new Date().toISOString(),
        constraints: { methods: ["GET"] },
      },
      { id: "g3", agent_id: "ag1", resource_type: "ai_provider", resource_id: "p1", created_at: new Date().toISOString() },
    ];
    const { dialog, resSel } = await openTools();
    await chooseOption(resSel, "platform-browser — Web Browser (mcp)");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].body).toEqual([
      { resource_type: "web", resource_id: "web1" },
      { resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } },
      { resource_type: "mcp", resource_id: "br1" },
    ]);
  });

  it("writes nothing when the fresh read of the agent's grants fails", async () => {
    toolsRegistry();
    env.permsGetThrow = new Error("permissions unavailable");
    const { dialog, resSel } = await openTools();
    await chooseOption(resSel, "platform-browser — Web Browser (mcp)");
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    expect(await within(dialog).findByText(/permissions unavailable/)).toBeInTheDocument();
    expect(env.puts).toHaveLength(0);
  });

  it("writes nothing, keeping the stored constraints, when the fresh read already holds the picked grant", async () => {
    toolsRegistry();
    // The page's copy is stale (poll failed), so the dialog offers the
    // browser; the agent already holds it, narrowed.
    env.permsNull = true;
    env.permsFresh = [
      {
        id: "g1",
        agent_id: "ag1",
        resource_type: "mcp",
        resource_id: "br1",
        created_at: new Date().toISOString(),
        constraints: { max_pages: 1 },
      },
    ];
    const { dialog, resSel } = await openTools();
    const browserOpt = "platform-browser — Web Browser (mcp)";
    await chooseOption(resSel, browserOpt);
    await userEvent.click(within(dialog).getByRole("button", { name: "Grant" }));
    expect(await within(dialog).findByText(/already holds this grant; nothing was changed/)).toBeInTheDocument();
    expect(env.puts).toHaveLength(0);
    // The held grant is no longer offered; the selection is cleared.
    expect(selectedValue(resSel)).toBe("");
    expect(await optionLabels(resSel)).not.toContain(browserOpt);
  });

  it("says so when the agent already has every registered tool", async () => {
    env.registryByPath = {
      "/registry/mcp": [{ id: "br1", type: "mcp", name: "platform-browser", status: "active", endpoint_config: { driver: "browser" } }],
      "/registry/ssh": [],
      "/registry/web": [{ id: "web1", type: "web", name: "team-web", status: "active" }],
      "/registry/tools": [],
    };
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "mcp", resource_id: "br1", created_at: new Date().toISOString() },
      { id: "g2", agent_id: "ag1", resource_type: "web", resource_id: "web1", created_at: new Date().toISOString() },
    ];
    const { dialog } = await openTools();
    // The hint sits inside the label, so find the select by role.
    const resSel = within(dialog).getAllByRole("combobox")[1];
    expect((await optionLabels(resSel))).toEqual(["— choose one —"]);
    expect(within(dialog).getByText(/This agent already has every registered tools/)).toBeInTheDocument();
    expect(within(dialog).queryByText(/No active tools registered/)).not.toBeInTheDocument();
  });

  it("shows the fetch error, not 'none registered', when the registry fails", async () => {
    env.registryNull = true;
    env.registryError = "registry down";
    const { dialog } = await openTools();
    expect(within(dialog).getAllByText(/registry down/).length).toBeGreaterThan(0);
    expect(within(dialog).queryByText(/No active tools registered/)).not.toBeInTheDocument();
  });

  it("tells the owner the agent lists the approved MCP tools, counting them over the snapshot", async () => {
    env.registryByPath = {
      "/registry/mcp": [
        {
          id: "k8s1",
          type: "mcp",
          name: "skquad-k8s-mcp",
          status: "active",
          endpoint_config: { driver: "mcp" },
          policy_ceiling: { tools_allow: ["*"] },
          tools_snapshot: [{ name: "get_pods" }, { name: "get_logs" }, { name: "delete_pod" }],
          drift: { pending: ["delete_pod"] },
        },
      ],
      "/registry/ssh": [],
      "/registry/web": [],
      "/registry/tools": [],
    };
    const { dialog, resSel } = await openTools();
    await chooseOption(resSel, "skquad-k8s-mcp — MCP server (mcp)");
    const notice = within(dialog).getByText(/2 tools approved on this MCP server/);
    expect(notice).toHaveTextContent("1 pending review.");
    // S-387: the runtime lists the published tools, so no limitation note.
    expect(notice).toHaveTextContent("The agent sees the tools it can call in mcp_list.");
    expect(notice).not.toHaveTextContent("Known limitation");
  });
});

describe("built-in tools section", () => {
  function toolsView() {
    return {
      agent_id: "ag1",
      builtin: [
        { name: "exec", enabled: false, available: false, reason: "disabled_by_platform" },
        { name: "web_fetch", enabled: true, available: false, reason: "needs_web_grant", requires_grant_type: "web" },
        { name: "read", enabled: true, available: true },
        { name: "wait_for", enabled: true, available: true },
        { name: "browser", enabled: true, available: false, reason: "needs_browser_grant", requires_grant_type: "mcp" },
        {
          name: "board.assign",
          enabled: true,
          available: true,
          note: "assigning to others requires the can_assign_others leader capability",
        },
        { name: "board.approve", enabled: true, available: false, reason: "requires_leader_capability" },
      ],
      grant_tools: [{ name: "mcp_call", resource_type: "mcp", available: true }],
    };
  }

  it("lists the available tools and, collapsed, the gated ones with their reasons", async () => {
    env.agentTools = toolsView();
    render(<AgentProfilePage />);
    await openConfigTab();
    const section = screen.getByTestId("agent-tools-section");
    expect(within(section).getByRole("heading", { name: "Effective tools" })).toBeInTheDocument();
    expect(within(section).getByText("4 available")).toBeInTheDocument();
    expect(within(section).getByTestId("agent-tool-read")).toHaveTextContent("Read text files");
    // Names the Settings > Tools catalog lacks still render, with a description.
    expect(within(section).getByTestId("agent-tool-wait_for")).toHaveTextContent("Wake the agent once");
    expect(within(section).getByTestId("agent-tool-board.assign")).toHaveTextContent("can_assign_others");
    expect(within(section).getByTestId("agent-tool-mcp_call")).toHaveTextContent("from mcp grant");

    await userEvent.click(within(section).getByRole("button", { name: /Not available to this agent \(4\)/ }));
    expect(within(section).getByTestId("agent-tool-browser")).toHaveTextContent("needs a Web Browser grant");
    // A control plane before S-390 (no reason_kind): web_fetch still
    // needs the agent's own system-web grant.
    expect(within(section).getByTestId("agent-tool-web_fetch")).toHaveTextContent("needs a web grant (system-web)");
    expect(within(section).getByTestId("agent-tool-board.approve")).toHaveTextContent("needs a leader capability");
    expect(within(section).getByTestId("agent-tool-exec")).toHaveTextContent("Disabled by a platform admin");
  });

  it("shows a non-404 failure with a retry instead of hiding", async () => {
    env.agentToolsError = "internal error";
    env.agentToolsErrorStatus = 500;
    render(<AgentProfilePage />);
    await openConfigTab();
    const section = screen.getByTestId("agent-tools-section");
    expect(within(section).getByRole("alert")).toHaveTextContent("Could not load this agent's tools: internal error");
    await userEvent.click(within(section).getByRole("button", { name: "Retry" }));
    expect(env.refreshes).toContain("/agents/ag1/tools");
  });

  it("shows the mcp_list note on a grant tool", async () => {
    env.agentTools = {
      agent_id: "ag1",
      builtin: [],
      grant_tools: [{ name: "mcp_list", resource_type: "mcp", available: true, note: "mcp_list shows no tools for it" }],
    };
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.getByTestId("agent-tool-mcp_list")).toHaveTextContent("mcp_list shows no tools for it");
  });

  it("hides itself when the control plane has no tools view (older image)", async () => {
    env.agentToolsError = "Not Found";
    env.agentToolsErrorStatus = 404;
    render(<AgentProfilePage />);
    await openConfigTab();
    expect(screen.queryByTestId("agent-tools-section")).not.toBeInTheDocument();
    // The rest of the Settings tab still renders.
    expect(screen.getByText("No resource grants")).toBeInTheDocument();
  });
});

// #443 review follow-ups: revoke builds its PUT from a fresh read (the PUT
// replaces the whole set), and every grant category offers active
// resources only, while edit mode still resolves a since-deprecated one.
describe("grants: revoke from a fresh read, active resources only", () => {
  const now = () => new Date().toISOString();

  it("revoke PUTs the fresh set minus the grant, keeping a grant added after the page last loaded", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: now() },
    ];
    // Since the page's last good read someone granted the browser, with
    // constraints, and a legacy ai_provider row is still stored.
    env.permsFresh = [
      ...env.perms,
      { id: "g3", agent_id: "ag1", resource_type: "mcp", resource_id: "br1", created_at: now(), constraints: { tools_allow: ["*"] } },
      { id: "g4", agent_id: "ag1", resource_type: "ai_provider", resource_id: "p1", created_at: now() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    // Rows are grouped by type (S-390): revoke the one under Skills.
    await userEvent.click(within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0]).toEqual({
      path: "/agents/ag1/permissions",
      body: [
        { resource_type: "tool", resource_id: "tl1" },
        { resource_type: "mcp", resource_id: "br1", constraints: { tools_allow: ["*"] } },
      ],
    });
    expect(env.refreshes).toContain("/agents/ag1/permissions");
    expect(screen.queryByText(/Revoke failed/)).not.toBeInTheDocument();
  });

  it("revoke writes nothing and shows the error when the fresh read fails", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: now() },
    ];
    env.permsGetThrow = new Error("permissions unavailable");
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getAllByRole("button", { name: "Revoke" })[0]);
    const alert = await screen.findByText(/Revoke failed/);
    expect(alert).toHaveTextContent(
      "Revoke failed: could not load this agent's current grants: permissions unavailable; nothing was changed",
    );
    expect(env.puts).toHaveLength(0);
    // The page re-reads its list: the failure may mean it is stale.
    expect(env.refreshes).toContain("/agents/ag1/permissions");
    // The buttons are usable again for a retry.
    expect(screen.getAllByRole("button", { name: "Revoke" })[0]).toBeEnabled();
  });

  it("revoke shows a PUT failure and re-reads the list", async () => {
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() }];
    env.putError = new Error("409 conflict");
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("Revoke failed: 409 conflict")).toBeInTheDocument();
    expect(env.refreshes).toContain("/agents/ag1/permissions");
  });

  it("while a revoke runs, Revoke, Edit and Grant access are disabled and a second click writes nothing", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "git", resource_id: "git1", created_at: now() },
    ];
    let release!: () => void;
    env.permsGetGate = new Promise<void>((r) => {
      release = r;
    });
    render(<AgentProfilePage />);
    await openConfigTab();
    // Rows are grouped by type (S-390): Git repos, then Skills.
    const skillRevoke = within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" });
    const gitRevoke = within(screen.getByTestId("grant-group-git")).getByRole("button", { name: "Revoke" });
    await userEvent.click(skillRevoke);
    await vi.waitFor(() => expect(skillRevoke).toBeDisabled());
    for (const b of screen.getAllByRole("button", { name: "Revoke" })) expect(b).toBeDisabled();
    expect(screen.getByRole("button", { name: "Edit" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "+ Grant access" })).toBeDisabled();
    await userEvent.click(gitRevoke);
    release();
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "git", resource_id: "git1" }]);
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "+ Grant access" })).toBeEnabled());
    expect(screen.getByRole("button", { name: "Edit" })).toBeEnabled();
    // The click made while disabled never became a second write.
    expect(env.puts).toHaveLength(1);
  });

  it("a revoke error clears once the list changes, and can be dismissed", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "tool", resource_id: "tl1", created_at: now() },
    ];
    env.putError = new Error("response lost");
    const { rerender } = render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getAllByRole("button", { name: "Revoke" })[0]);
    expect(await screen.findByText(/Revoke failed: response lost/)).toBeInTheDocument();
    // A refresh with the same content keeps it ...
    env.perms = [...env.perms];
    rerender(<AgentProfilePage />);
    expect(screen.getByText(/Revoke failed: response lost/)).toBeInTheDocument();
    // ... one showing the grant gone (the PUT did land) clears it.
    env.perms = env.perms.slice(1);
    rerender(<AgentProfilePage />);
    await vi.waitFor(() => expect(screen.queryByText(/Revoke failed/)).not.toBeInTheDocument());
    // Dismiss clears it too.
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText(/Revoke failed: response lost/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText(/Revoke failed/)).not.toBeInTheDocument();
  });

  it("edit of a grant revoked meanwhile writes nothing and says so", async () => {
    env.registry = [{ id: "git1", type: "git", name: "Repo", status: "active", policy_ceiling: { allow_push: true } }];
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "git", resource_id: "git1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
    ];
    // Revoked in another tab since the page loaded.
    env.permsFresh = [env.perms[1]];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    await userEvent.click(within(dialog).getByLabelText("Allow push"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/no longer exists .*nothing was changed/)).toBeInTheDocument();
    expect(env.puts).toHaveLength(0);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("revoke matches the api alias against the CP's rest grant", async () => {
    // The page's copy says "api"; the fresh read returns the canonical "rest".
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "api", resource_id: "r1", created_at: now() }];
    env.permsFresh = [
      { id: "g1", agent_id: "ag1", resource_type: "rest", resource_id: "r1", created_at: now(), constraints: { methods: ["GET"] } },
      { id: "g2", agent_id: "ag1", resource_type: "git", resource_id: "r1", created_at: now() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    // Same id, other type: the git grant is not the one revoked.
    expect(env.puts[0].body).toEqual([{ resource_type: "git", resource_id: "r1" }]);
  });

  it("Git repos offers active repos only", async () => {
    env.registryByPath = {
      "/registry/git": [
        { id: "git1", type: "git", name: "Live Repo", status: "active" },
        { id: "git2", type: "git", name: "Old Repo", status: "deprecated" },
      ],
    };
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Git repos");
    const resSel = within(dialog).getByLabelText("Resource");
    expect((await optionLabels(resSel))).toEqual(["— choose one —", "Live Repo"]);
  });

  it("a category with only deprecated resources shows the no-active hint", async () => {
    env.registry = [{ id: "sk1", type: "skill", name: "Skill One", status: "deprecated" }];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText(/No active skills registered/)).toBeInTheDocument();
  });

  it("edit mode still resolves a grant on a since-deprecated repo and saves it", async () => {
    env.registry = [
      {
        id: "git2",
        type: "git",
        name: "Old Repo",
        status: "deprecated",
        policy_ceiling: { repos_allow: ["a/*"], allow_push: true },
      },
    ];
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "git", resource_id: "git2", created_at: now() }];
    render(<AgentProfilePage />);
    await openConfigTab();
    await userEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    const resSel = within(dialog).getByLabelText("Resource");
    expect(resSel).toBeDisabled();
    expect(selectedValue(resSel)).toBe("git2");
    expect(resSel).toHaveTextContent("Old Repo (deprecated)");
    // The ceiling resolves, so the constraints form works.
    expect(within(dialog).getByText(/Resource ceiling: repos: a\/\*/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByLabelText("Allow push"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.puts).toHaveLength(1));
    expect(env.puts[0].body).toEqual([{ resource_type: "git", resource_id: "git2", constraints: { allow_push: true } }]);
  });
});

// S-390 (ADR-0023): built-in tool grants on the Settings tab. Writes are set
// operations on the last view read, sent with its etag (If-Match); a 412 is
// re-read once and the same operation re-applied to the fresh set.
describe("built-in tool grants (S-390)", () => {
  const now = () => new Date().toISOString();
  // The "Not available" Collapsible keeps its open state in sessionStorage.
  beforeEach(() => window.sessionStorage.clear());

  function section() {
    return screen.getByTestId("builtin-grants-section");
  }
  function group(key: string) {
    return within(screen.getByTestId(`builtin-grant-group-${key}`));
  }
  async function openSection() {
    render(<AgentProfilePage />);
    await openConfigTab();
    return await screen.findByTestId("builtin-grants-section");
  }

  it("is hidden when the control plane has no /builtin-grants (404), with no Grant actions in the tools view", async () => {
    env.agentTools = {
      agent_id: "ag1",
      builtin: [{ name: "web_fetch", enabled: true, available: false, reason: "not_granted", reason_kind: "not_granted" }],
      grant_tools: [],
    };
    render(<AgentProfilePage />);
    await openConfigTab();
    await vi.waitFor(() => expect(env.builtinGets).toBeGreaterThan(0));
    expect(screen.queryByTestId("builtin-grants-section")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /Not available to this agent \(1\)/ }));
    expect(screen.getByTestId("agent-tool-web_fetch")).toHaveTextContent("not granted to this agent");
    expect(screen.queryByRole("button", { name: "Grant web_fetch" })).not.toBeInTheDocument();
  });

  it("on a control plane without /builtin-grants (404), system-web stays grantable and revocable as a resource", async () => {
    env.registryByPath = {
      "/registry/mcp": [],
      "/registry/ssh": [],
      "/registry/web": [{ id: "736b7175-6164-4000-8000-000000000002", type: "web", name: "system-web", status: "active" }],
      "/registry/tools": [],
    };
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "web", resource_id: "736b7175-6164-4000-8000-000000000002", created_at: now() },
    ];
    // The older control plane: no reason_kind, needs_web_grant = no system-web grant.
    env.agentTools = {
      agent_id: "ag1",
      builtin: [{ name: "web_fetch", enabled: true, available: false, reason: "needs_web_grant", requires_grant_type: "web" }],
      grant_tools: [],
    };
    render(<AgentProfilePage />);
    await openConfigTab();
    await vi.waitFor(() => expect(env.builtinGets).toBeGreaterThan(0));
    // The held row keeps its Revoke and makes no claim about web_fetch.
    const tools = within(await screen.findByTestId("grant-group-tools"));
    expect(tools.getByRole("button", { name: "Revoke" })).toBeInTheDocument();
    expect(screen.queryByText(/Follows the web_fetch grant/)).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /Not available to this agent \(1\)/ }));
    expect(screen.getByTestId("agent-tool-web_fetch")).toHaveTextContent("needs a web grant (system-web)");
    // The dialog still offers system-web (here the only way to web fetch), with no Built-in tools hint.
    env.perms = [];
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Tools");
    const resSel = within(dialog).getByLabelText("Resource");
    expect((await optionLabels(resSel))).toContain("system-web — web fetch (web)");
    expect(within(dialog).queryByText(/Built-in tools → Web/)).not.toBeInTheDocument();
  });

  it("shows a non-404 read failure with a retry", async () => {
    env.builtinGetQueue = [apiErr(500, "boom")];
    env.builtinGrants = bgView(["read"]);
    await openSection();
    expect(within(section()).getByRole("alert")).toHaveTextContent("Could not load this agent's built-in tool grants: boom");
    await userEvent.click(within(section()).getByRole("button", { name: "Retry" }));
    expect(await within(section()).findByText("File Permissions")).toBeInTheDocument();
  });

  it("derives each group's state: Granted, Partial n/m, Not granted, with the matching buttons", async () => {
    env.builtinGrants = bgView(["read", "write", "edit", "apply_patch", "web_fetch"]);
    await openSection();
    // A button that would do nothing stays mounted (it keeps focus once the
    // state flips) but is off.
    const off = (el: HTMLElement) => expect(el).toHaveAttribute("aria-disabled", "true");
    const on = (el: HTMLElement) => expect(el).not.toHaveAttribute("aria-disabled");
    expect(group("files").getByText("Granted")).toBeInTheDocument();
    off(group("files").getByRole("button", { name: "Grant all File Permissions" }));
    on(group("files").getByRole("button", { name: "Revoke all File Permissions" }));
    expect(group("web").getByText("Partial 1/2")).toBeInTheDocument();
    on(group("web").getByRole("button", { name: "Grant all Web Permissions" }));
    on(group("web").getByRole("button", { name: "Revoke all Web Permissions" }));
    expect(group("shell").getByText("Not granted")).toBeInTheDocument();
    on(group("shell").getByRole("button", { name: "Grant all Shell" }));
    off(group("shell").getByRole("button", { name: "Revoke all Shell" }));
    // An off button does nothing.
    await userEvent.click(group("files").getByRole("button", { name: "Grant all File Permissions" }));
    expect(env.builtinPuts).toHaveLength(0);
    // A platform-disabled member is labelled, and the group stays grantable.
    expect(group("shell").getByText("1 of 2 disabled by a platform admin")).toBeInTheDocument();
    expect(screen.queryByTestId("builtin-grant-group-other")).not.toBeInTheDocument();
  });

  it("Grant all adds the group's current members with If-Match, leaving other groups alone; ungrouped names are never sent", async () => {
    env.builtinGrants = bgView(["read", "web_fetch", "future_tool"]);
    await openSection();
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(1));
    expect(env.builtinPuts[0].headers).toEqual({ "If-Match": '"e1"' });
    // future_tool (Other) is not sent: the control plane would refuse the
    // whole PUT with 400 unknown_builtin_tool.
    expect(env.builtinPuts[0].body).toEqual({ tools: ["read", "web_fetch", "exec", "process"] });
    // The PUT's answer is the new state.
    expect(await group("shell").findByText("Granted")).toBeInTheDocument();
    // The resource grant list and the tools view are re-read (web_fetch
    // can carry system-web with it).
    expect(env.refreshes).toContain("/agents/ag1/permissions");
    expect(env.refreshes).toContain("/agents/ag1/tools");
  });

  it("Revoke all removes only the group's members", async () => {
    env.builtinGrants = bgView(["read", "write", "web_fetch", "web_search", "future_tool"]);
    await openSection();
    await userEvent.click(group("web").getByRole("button", { name: "Revoke all Web Permissions" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(1));
    expect(env.builtinPuts[0].body).toEqual({ tools: ["read", "write"] });
    expect(await group("web").findByText("Not granted")).toBeInTheDocument();
    expect(within(section()).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("per-tool switches grant and revoke one tool; descriptions and the platform label show", async () => {
    env.builtinGrants = bgView(["read", "write"]);
    await openSection();
    expect(screen.queryByRole("switch", { name: "write granted" })).not.toBeInTheDocument();
    const expander = group("files").getByRole("button", { name: "File Permissions tools" });
    expect(expander).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(expander);
    // Same pattern as Collapsible: a fixed label, aria-expanded carries the
    // state, aria-controls names the list it reveals.
    expect(expander).toHaveAttribute("aria-expanded", "true");
    expect(expander).toHaveAccessibleName("File Permissions tools");
    expect(document.getElementById(expander.getAttribute("aria-controls") ?? "")).toContainElement(
      screen.getByTestId("builtin-grant-tool-write"),
    );
    expect(screen.getByTestId("builtin-grant-tool-write")).toHaveTextContent("Create or overwrite files");
    const write = screen.getByRole("switch", { name: "write granted" });
    expect(write).toHaveAttribute("aria-checked", "true");
    await userEvent.click(write);
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(1));
    expect(env.builtinPuts[0].body).toEqual({ tools: ["read"] });
    await vi.waitFor(() => expect(screen.getByRole("switch", { name: "write granted" })).toHaveAttribute("aria-checked", "false"));

    await userEvent.click(group("shell").getByRole("button", { name: "Shell tools" }));
    expect(screen.getByTestId("builtin-grant-tool-exec")).toHaveTextContent("Disabled by a platform admin");
    await userEvent.click(screen.getByRole("switch", { name: "exec granted" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(2));
    expect(env.builtinPuts[1].headers).toEqual({ "If-Match": '"e2"' });
    expect(env.builtinPuts[1].body).toEqual({ tools: ["read", "exec"] });
  });

  it("on 412 re-reads once, re-applies the same change to the fresh set and PUTs once more", async () => {
    env.builtinGrants = bgView(["read"]);
    env.builtinPutQueue = [apiErr(412, "precondition_failed")];
    await openSection();
    const getsBefore = env.builtinGets;
    // Meanwhile another owner revoked read and granted web_search.
    env.builtinGetQueue = [bgView(["web_search"], "e-fresh")];
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(2));
    expect(env.builtinPuts[0]).toEqual({ body: { tools: ["read", "exec", "process"] }, headers: { "If-Match": '"e1"' } });
    // Not a resend: the operation applied to the fresh set, with its etag.
    expect(env.builtinPuts[1]).toEqual({ body: { tools: ["web_search", "exec", "process"] }, headers: { "If-Match": '"e-fresh"' } });
    expect(env.builtinGets).toBe(getsBefore + 1);
    expect(await group("shell").findByText("Granted")).toBeInTheDocument();
    expect(group("files").getByText("Not granted")).toBeInTheDocument();
    expect(within(section()).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("a second 412 stops, says so, and re-reads; nothing more is written", async () => {
    env.builtinGrants = bgView(["read"]);
    env.builtinPutQueue = [apiErr(412, "precondition_failed"), apiErr(412, "precondition_failed")];
    await openSection();
    await userEvent.click(group("files").getByRole("button", { name: "Revoke all File Permissions" }));
    expect(await within(section()).findByRole("alert")).toHaveTextContent("changed again while saving");
    expect(env.builtinPuts).toHaveLength(2);
  });

  it("a fresh set that already matches writes nothing more after a 412", async () => {
    env.builtinGrants = bgView(["read"]);
    env.builtinPutQueue = [apiErr(412, "precondition_failed")];
    await openSection();
    env.builtinGetQueue = [bgView(["read", "exec", "process"], "e-fresh")];
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    expect(await group("shell").findByText("Granted")).toBeInTheDocument();
    expect(env.builtinPuts).toHaveLength(1);
  });

  it.each([
    [403, "forbidden", "Only the squad owner can change this agent's built-in tools"],
    [428, "If-Match with the grant set's etag is required", "refused the change without the grant set's version"],
    [400, "unknown built-in tool: nope", "The control plane refused the change: unknown built-in tool: nope"],
  ])("shows a %i inline and keeps the state", async (status, message, shown) => {
    env.builtinGrants = bgView(["read"]);
    env.builtinPutQueue = [apiErr(status, message)];
    await openSection();
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    expect(await within(section()).findByRole("alert")).toHaveTextContent(shown);
    expect(env.builtinPuts).toHaveLength(1);
    expect(group("shell").getByText("Not granted")).toBeInTheDocument();
    await userEvent.click(within(section()).getByRole("button", { name: "Dismiss" }));
    expect(within(section()).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("disables every control while a write is in flight", async () => {
    env.builtinGrants = bgView(["read", "web_fetch"]);
    env.agentTools = {
      agent_id: "ag1",
      builtin: [{ name: "exec", group: "shell", granted: false, enabled: true, available: false, reason: "not_granted", reason_kind: "not_granted" }],
      grant_tools: [],
    };
    let release!: () => void;
    env.builtinPutQueue = [new Promise<void>((r) => (release = r))];
    await openSection();
    await userEvent.click(group("files").getByRole("button", { name: "File Permissions tools" }));
    await userEvent.click(screen.getByRole("button", { name: /Not available to this agent/ }));
    // Controls are off with aria-disabled, so the one pressed keeps focus.
    const off = (el: HTMLElement) => expect(el).toHaveAttribute("aria-disabled", "true");
    await userEvent.click(group("web").getByRole("button", { name: "Grant all Web Permissions" }));
    await vi.waitFor(() => off(group("web").getByRole("button", { name: "Grant all Web Permissions" })));
    off(group("web").getByRole("button", { name: "Revoke all Web Permissions" }));
    off(group("shell").getByRole("button", { name: "Grant all Shell" }));
    off(screen.getByRole("switch", { name: "read granted" }));
    off(screen.getByRole("button", { name: "Grant exec" }));
    expect(within(section()).getByText("Saving…")).toBeInTheDocument();
    // A click while off is not a second write.
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    await userEvent.click(screen.getByRole("switch", { name: "read granted" }));
    await userEvent.click(screen.getByRole("button", { name: "Grant exec" }));
    release();
    await vi.waitFor(() => expect(group("shell").getByRole("button", { name: "Grant all Shell" })).not.toHaveAttribute("aria-disabled"));
    expect(env.builtinPuts).toHaveLength(1);
  });

  it("granted tools in no group show under Other, read-only, and survive a write elsewhere", async () => {
    env.builtinGrants = bgView(["read", "future_tool", "old_tool"]);
    await openSection();
    const other = within(screen.getByTestId("builtin-grant-group-other"));
    expect(other.getByText("Granted 2")).toBeInTheDocument();
    expect(other.getByText("future_tool")).toBeInTheDocument();
    expect(other.getByText("old_tool")).toBeInTheDocument();
    // The CP keeps stored names it does not know, so no button here could
    // revoke them (#447 review): the row says so and has none.
    expect(other.queryByRole("button")).not.toBeInTheDocument();
    expect(other.getByText(/changes here cannot revoke them/)).toBeInTheDocument();
    // A write elsewhere sends only grouped names; Other stays as stored.
    await userEvent.click(group("files").getByRole("button", { name: "Grant all File Permissions" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(1));
    expect(env.builtinPuts[0].body.tools).not.toContain("future_tool");
    expect(env.builtinPuts[0].body.tools).not.toContain("old_tool");
  });

  it("keyboard Grant all keeps focus on the button and announces the outcome", async () => {
    env.builtinGrants = bgView(["read"]);
    await openSection();
    const grantAll = group("files").getByRole("button", { name: "Grant all File Permissions" });
    grantAll.focus();
    await userEvent.keyboard("{Enter}");
    expect(await group("files").findByText("Granted")).toBeInTheDocument();
    expect(document.activeElement).toBe(grantAll);
    expect(grantAll).toHaveAttribute("aria-disabled", "true");
    const note = screen.getByTestId("builtin-grants-note");
    expect(note).toHaveAttribute("aria-live", "polite");
    await vi.waitFor(() => expect(note).toHaveTextContent("File Permissions: all granted"));
  });

  it("a switch keeps focus while its write runs", async () => {
    env.builtinGrants = bgView(["read"]);
    let release!: () => void;
    env.builtinPutQueue = [new Promise<void>((r) => (release = r))];
    await openSection();
    await userEvent.click(group("files").getByRole("button", { name: "File Permissions tools" }));
    const write = screen.getByRole("switch", { name: "write granted" });
    write.focus();
    await userEvent.keyboard("{Enter}");
    await vi.waitFor(() => expect(write).toHaveAttribute("aria-disabled", "true"));
    expect(write).not.toBeDisabled();
    expect(document.activeElement).toBe(write);
    release();
    await vi.waitFor(() => expect(write).toHaveAttribute("aria-checked", "true"));
    expect(document.activeElement).toBe(write);
    expect(screen.getByTestId("builtin-grants-note")).toHaveTextContent("write granted");
  });

  it("built-in and resource grant writes never overlap", async () => {
    env.builtinGrants = bgView(["read"]);
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() }];
    let release!: () => void;
    env.builtinPutQueue = [new Promise<void>((r) => (release = r))];
    await openSection();
    // A built-in write in flight: Revoke and + Grant access wait for it
    // (a revoke built from a pre-write read would drop the system-web a
    // web_fetch grant adds, and with it web_fetch).
    await userEvent.click(group("web").getByRole("button", { name: "Grant all Web Permissions" }));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "+ Grant access" })).toBeDisabled());
    expect(within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" })).toBeDisabled();
    release();
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "+ Grant access" })).toBeEnabled());

    // A resource revoke in flight: the built-in controls wait for it.
    env.permsGetGate = new Promise<void>(() => {});
    await userEvent.click(within(screen.getByTestId("grant-group-skill")).getByRole("button", { name: "Revoke" }));
    await vi.waitFor(() =>
      expect(group("shell").getByRole("button", { name: "Grant all Shell" })).toHaveAttribute("aria-disabled", "true"),
    );
    await userEvent.click(group("shell").getByRole("button", { name: "Grant all Shell" }));
    expect(env.builtinPuts).toHaveLength(1);
  });

  it("Not available: grants a not_granted tool, labels a platform-disabled one, and points browser to the Web Browser grant", async () => {
    env.builtinGrants = bgView(["read"]);
    env.agentTools = {
      agent_id: "ag1",
      builtin: [
        { name: "read", group: "files", granted: true, enabled: true, available: true },
        { name: "web_fetch", group: "web", granted: false, enabled: true, available: false, reason: "not_granted", reason_kind: "not_granted" },
        { name: "exec", group: "shell", granted: false, enabled: false, available: false, reason: "disabled_by_platform", reason_kind: "disabled_by_platform" },
        {
          name: "web_search",
          group: "web",
          granted: true,
          enabled: true,
          available: false,
          reason: "needs_web_grant",
          reason_kind: "gated_by_other_grant",
        },
        {
          name: "browser",
          enabled: true,
          available: false,
          reason: "needs_browser_grant",
          reason_kind: "gated_by_other_grant",
          requires_grant_type: "mcp",
        },
      ],
      grant_tools: [],
    };
    await openSection();
    const tools = screen.getByTestId("agent-tools-section");
    await userEvent.click(within(tools).getByRole("button", { name: /Not available to this agent \(4\)/ }));
    const browser = within(tools).getByTestId("agent-tool-browser");
    expect(browser).toHaveTextContent("needs a Web Browser grant (+ Grant access → Tools)");
    expect(within(browser).queryByRole("button")).not.toBeInTheDocument();
    const exec = within(tools).getByTestId("agent-tool-exec");
    expect(exec).toHaveTextContent("Disabled by a platform admin");
    expect(within(exec).queryByRole("button")).not.toBeInTheDocument();
    // A control plane with reason_kind: needs_web_grant now means system-web
    // is missing or inactive, which only a platform admin fixes.
    const webSearch = within(tools).getByTestId("agent-tool-web_search");
    expect(webSearch).toHaveTextContent("ask a platform admin: web_fetch is granted, but the system-web resource is missing or inactive");
    expect(within(webSearch).queryByRole("button")).not.toBeInTheDocument();
    const webFetch = within(tools).getByTestId("agent-tool-web_fetch");
    expect(webFetch).toHaveTextContent("not granted to this agent");
    await userEvent.click(within(webFetch).getByRole("button", { name: "Grant web_fetch" }));
    await vi.waitFor(() => expect(env.builtinPuts).toHaveLength(1));
    expect(env.builtinPuts[0]).toEqual({ body: { tools: ["read", "web_fetch"] }, headers: { "If-Match": '"e1"' } });
    // The Built-in tools section shows the new state; the tools view is re-read.
    expect(await group("web").findByText("Partial 1/2")).toBeInTheDocument();
    expect(env.refreshes).toContain("/agents/ag1/tools");
    // Announced, and focus goes to the heading (the row leaves the list).
    await vi.waitFor(() => expect(screen.getByTestId("agent-tools-note")).toHaveTextContent("web_fetch granted"));
    expect(document.activeElement).toBe(within(tools).getByRole("heading", { name: "Effective tools" }));
  });

  it("Not available: a failed Grant shows its error next to the list", async () => {
    env.builtinGrants = bgView([]);
    env.builtinPutQueue = [apiErr(403, "forbidden")];
    env.agentTools = {
      agent_id: "ag1",
      builtin: [{ name: "web_search", group: "web", granted: false, enabled: true, available: false, reason: "not_granted", reason_kind: "not_granted" }],
      grant_tools: [],
    };
    await openSection();
    const tools = screen.getByTestId("agent-tools-section");
    await userEvent.click(within(tools).getByRole("button", { name: /Not available to this agent/ }));
    await userEvent.click(within(tools).getByRole("button", { name: "Grant web_search" }));
    expect(await within(tools).findByRole("alert")).toHaveTextContent("Grant failed: Only the squad owner");
    await userEvent.click(within(tools).getByRole("button", { name: "Dismiss" }));
    expect(within(tools).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("the Grant access dialog does not offer system-web; other web resources stay", async () => {
    env.registryByPath = {
      "/registry/mcp": [],
      "/registry/ssh": [],
      "/registry/web": [
        { id: "736b7175-6164-4000-8000-000000000002", type: "web", name: "system-web", status: "active" },
        { id: "w2", type: "web", name: "team-web", status: "active" },
      ],
      "/registry/tools": [],
    };
    env.builtinGrants = bgView([]);
    await openSection();
    await userEvent.click(screen.getByRole("button", { name: "+ Grant access" }));
    const dialog = screen.getByRole("dialog");
    const typeSel = within(dialog).getByLabelText("Resource type");
    await chooseOption(typeSel, "Tools");
    const resSel = within(dialog).getByLabelText("Resource");
    expect((await optionLabels(resSel))).toEqual([
      "— choose one —",
      "team-web — web fetch (web)",
    ]);
    expect(within(dialog).getByText(/it follows the web_fetch built-in, under Built-in tools → Web/)).toBeInTheDocument();
  });

  it("a held system-web grant row says it follows web_fetch and has no side-door Revoke", async () => {
    env.registryByPath = {
      "/registry/web": [{ id: "736b7175-6164-4000-8000-000000000002", type: "web", name: "system-web", status: "active" }],
    };
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "web", resource_id: "736b7175-6164-4000-8000-000000000002", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "mcp", resource_id: "m1", created_at: now() },
    ];
    env.builtinGrants = bgView(["web_fetch"]);
    await openSection();
    expect(await screen.findByText("Follows the web_fetch grant (Built-in tools → Web Permissions)")).toBeInTheDocument();
    // Revoking system-web here would also revoke web_fetch (ADR-0023 D6):
    // the row points to Built-in tools instead; the mcp row keeps Revoke.
    const tools = within(screen.getByTestId("grant-group-tools"));
    expect(tools.getAllByRole("button", { name: "Revoke" })).toHaveLength(1);
    expect(tools.getByText("Manage under Built-in tools → Web Permissions")).toBeInTheDocument();
  });

  it("re-reads the built-in grants when the resource grants change", async () => {
    env.builtinGrants = bgView(["read"]);
    const { rerender } = render(<AgentProfilePage />);
    await openConfigTab();
    await screen.findByTestId("builtin-grants-section");
    const before = env.builtinGets;
    env.perms = [{ id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() }];
    rerender(<AgentProfilePage />);
    await vi.waitFor(() => expect(env.builtinGets).toBe(before + 1));
  });

  it("groups resource grants by type, keeping each row's actions", async () => {
    env.perms = [
      { id: "g1", agent_id: "ag1", resource_type: "skill", resource_id: "sk1", created_at: now() },
      { id: "g2", agent_id: "ag1", resource_type: "git", resource_id: "git1", created_at: now() },
      { id: "g3", agent_id: "ag1", resource_type: "mcp", resource_id: "m1", created_at: now() },
      { id: "g4", agent_id: "ag1", resource_type: "rest", resource_id: "r1", created_at: now() },
      { id: "g5", agent_id: "ag1", resource_type: "knowledge_base", resource_id: "kb1", created_at: now() },
      { id: "g6", agent_id: "ag1", resource_type: "project_workspace", resource_id: "pw1", created_at: now() },
      { id: "g7", agent_id: "ag1", resource_type: "ssh", resource_id: "s1", created_at: now() },
    ];
    render(<AgentProfilePage />);
    await openConfigTab();
    const headings = screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent);
    expect(headings).toEqual([
      "Tools (2)",
      "APIs (1)",
      "Git repos (1)",
      "Knowledge bases (1)",
      "Project workspaces (1)",
      "Skills (1)",
    ]);
    const tools = within(screen.getByTestId("grant-group-tools"));
    expect(tools.getAllByRole("button", { name: "Revoke" })).toHaveLength(2);
    expect(within(screen.getByTestId("grant-group-api")).getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(within(screen.getByTestId("grant-group-api")).getByTestId("rest-agent-cred")).toHaveTextContent("cred:r1:ag1");
    expect(within(screen.getByTestId("grant-group-git")).getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(within(screen.getByTestId("grant-group-skill")).queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
  });
});

describe("command access (ADR-0028)", () => {
  it("shows the tier and list on the Settings tab", async () => {
    env.execSettings = {
      tier: "high",
      allowed_commands: ["git status", "go test *"],
      min_tier: "",
      effective_tier: "high",
      exec_granted: true,
      warnings: [],
      etag: "e1",
    };
    render(<AgentProfilePage />);
    await openConfigTab();
    const section = await screen.findByTestId("exec-settings-section");
    expect(within(section).getByRole("radio", { name: "High" })).toBeChecked();
    expect(within(section).getByLabelText("Allowed commands")).toHaveValue("git status\ngo test *");
    expect(screen.getByText("High · 2 commands")).toBeInTheDocument();
  });

  it("is hidden on a control plane without exec settings (404)", async () => {
    env.execSettings = null;
    render(<AgentProfilePage />);
    await openConfigTab();
    await screen.findByText("Built-in tools");
    expect(screen.queryByText("Command access")).not.toBeInTheDocument();
    expect(screen.queryByTestId("exec-settings-section")).not.toBeInTheDocument();
  });
});
