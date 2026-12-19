// S-189: jsdom behaviour tests for the Settings page (admin + member
// surfaces). Covers tab resolution/dispatch, the merged AI Models
// hierarchy (groups, orphans, deprecate cascade, delete-with-conflict),
// provider create/edit modal with pre-save connection test, AI model
// register modal (provider model list, metadata prefill, duplicate
// error), and the Access tab (role promote/demote with last-admin guard,
// model grant editing with force retry).
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";

const env = vi.hoisted(() => ({
  role: "platform_admin",
  api: {} as Record<string, { data?: unknown; loading?: boolean; error?: string }>,
  refreshed: [] as string[],
  push: vi.fn(),
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  probe: vi.fn(),
  apiPatch: vi.fn(),
  apiPut: vi.fn(),
  apiDelete: vi.fn(),
}));

vi.mock("next/navigation", () => ({
  useRouter: () => ({ push: env.push }),
  useSearchParams: () => new URLSearchParams(window.location.search),
}));

// Heavy admin panels have their own suites — stub them so this file only
// exercises the settings page's own dispatch and inline logic.
vi.mock("../../components/PromptSettingsTab", () => ({
  OrganizationPromptTab: () => <div data-testid="org-prompt" />,
}));
vi.mock("../../components/DiagnosticsPanel", () => ({
  DiagnosticsPanel: () => <div data-testid="diagnostics" />,
}));
vi.mock("../../components/PermissionsPanel", () => ({
  PermissionsPanel: (props: { isAdmin: boolean }) => <div data-testid="permissions" data-admin={String(props.isAdmin)} />,
}));
vi.mock("../../components/PlatformSettingsTab", () => ({
  PlatformSettingsTab: () => <div data-testid="platform-tab" />,
}));
vi.mock("../../components/NotificationPreferencesPanel", () => ({
  NotificationPreferencesPanel: () => <div data-testid="notif-prefs" />,
}));
vi.mock("../../components/PromptTemplatesPanel", () => ({
  PromptTemplatesPanel: (props: { templates: unknown[] }) => (
    <div data-testid="templates-panel" data-count={props.templates.length} />
  ),
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({
    token: "tok",
    mode: "dev",
    authed: true,
    user: { id: "u1", name: "Ross", email: "ross@x.io", role: env.role },
  }),
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    const entry = env.api[path] ?? { data: null, loading: false, error: "" };
    return {
      data: entry.data ?? null,
      loading: entry.loading ?? false,
      error: entry.error ?? "",
      refresh: () => {
        env.refreshed.push(path);
      },
    };
  },
}));

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual, // keep the real ApiError class for instanceof checks
    apiGet: (...args: unknown[]) => env.apiGet(...(args as [string, string])),
    // S-401: the AI models tab probes each active provider on open
    // (body is exactly {provider_id}); route those to their own mock so
    // the per-test apiPost sequences stay about the flow under test.
    apiPost: (...args: unknown[]) => {
      const [path, , body] = args as [string, string, Record<string, unknown> | undefined];
      if (path === "/registry/ai-providers/test" && body && Object.keys(body).join() === "provider_id") {
        return env.probe(...(args as [string, string, unknown]));
      }
      return env.apiPost(...(args as [string, string, unknown]));
    },
    apiPatch: (...args: unknown[]) => env.apiPatch(...(args as [string, string, unknown])),
    apiPut: (...args: unknown[]) => env.apiPut(...(args as [string, string, unknown])),
    apiDelete: (...args: unknown[]) => env.apiDelete(...(args as [string, string])),
  };
});

import SettingsPage from "./page";
import { chooseOption } from "../../test/select";

const MODELS = "/ai-models?include=usage";

const provider = {
  id: "p1",
  name: "openai-prod",
  kind: "openai",
  base_url: "https://api.openai.com/v1",
  status: "active",
  has_api_key: true,
  api_key_masked: "•••••1abcd",
};
const deprecatedProvider = { ...provider, id: "p2", name: "old-ai", base_url: "https://old.ai/v1", status: "deprecated" };
const model = {
  id: "m1",
  provider_id: "p1",
  display_name: "GPT-6 Sol",
  model_name: "gpt-6-sol",
  context_window: 200000,
  supports_tools: true,
  supports_vision: false,
  pricing: {
    input_per_1m: "2.50",
    output_per_1m: "10.00",
    cached_input_per_1m: "0.25",
    cache_write_per_1m: "3.00",
  },
  long_context_threshold_tokens: 272000,
  status: "active",
};
const orphanModel = { ...model, id: "m2", provider_id: "gone", display_name: "Orphan", model_name: "orphan-1" };
const adminUser = { id: "u1", email: "ross@x.io", name: "Ross", role: "platform_admin" };
const memberUser = { id: "u2", email: "kim@x.io", name: "Kim", role: "user" };

function setApi(path: string, data: unknown, opts: { loading?: boolean; error?: string } = {}) {
  env.api[path] = { data, ...opts };
}

beforeEach(() => {
  env.role = "platform_admin";
  env.api = {};
  env.refreshed = [];
  vi.resetAllMocks();
  env.push = vi.fn();
  // Tab switches write ?tab= into the address; start each test clean.
  window.history.replaceState(null, "", "/settings");
  env.apiGet = vi.fn().mockResolvedValue({});
  env.apiPost = vi.fn().mockResolvedValue({});
  env.probe = vi.fn().mockResolvedValue({ ok: true, reason: "connected", latency_ms: 120 });
  env.apiPatch = vi.fn().mockResolvedValue({});
  env.apiPut = vi.fn().mockResolvedValue({});
  env.apiDelete = vi.fn().mockResolvedValue(undefined);
  setApi("/registry/ai-providers", [provider]);
  setApi(MODELS, [model]);
  setApi("/users", [adminUser, memberUser]);
  setApi("/ai-models?status=active", [model]);
  setApi("/users/u2/models", [model]);
});

describe("SettingsPage member (non-admin) surface", () => {
  beforeEach(() => {
    env.role = "user";
  });

  it("shows the role notice and only member tabs", () => {
    render(<SettingsPage />);
    expect(screen.getByText("Settings")).toBeInTheDocument();
    expect(screen.getByText(/signed in as/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "AI providers" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Notifications" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "AI Models" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Users" })).not.toBeInTheDocument();
  });

  it("renders the read-only provider list with status chips", () => {
    setApi("/registry/ai-providers", [provider, deprecatedProvider]);
    render(<SettingsPage />);
    expect(screen.getByText("openai-prod")).toBeInTheDocument();
    const row = screen.getByRole("article", { name: "openai-prod" });
    expect(row).toHaveTextContent("api.openai.com");
    expect(row).toHaveTextContent("OpenAI Completions");
    // No health probe for members (the probe is admin-only).
    expect(within(row).queryByText(/Not checked|Checking/)).not.toBeInTheDocument();
    expect(env.probe).not.toHaveBeenCalled();
    expect(screen.getByText("old-ai")).toBeInTheDocument();
    // Member sees no Edit/Deprecate/Delete controls.
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Deprecate" })).not.toBeInTheDocument();
  });

  it("empty + error states for the member provider list", () => {
    setApi("/registry/ai-providers", []);
    const { unmount } = render(<SettingsPage />);
    expect(screen.getByText("No AI providers registered")).toBeInTheDocument();
    unmount();
    setApi("/registry/ai-providers", null, { error: "registry down" });
    render(<SettingsPage />);
    expect(screen.getByText("registry down")).toBeInTheDocument();
  });

  it("member can open the Notifications tab", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Notifications" }));
    expect(screen.getByTestId("notif-prefs")).toBeInTheDocument();
  });
});

describe("SettingsPage admin tab dispatch", () => {
  it("waits for model data on first load and keeps cached models visible during refresh", () => {
    setApi("/registry/ai-providers", []);
    setApi(MODELS, null, { loading: true });
    const { rerender } = render(<SettingsPage />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading providers and models…");
    expect(screen.queryByText("No AI models registered")).not.toBeInTheDocument();

    setApi(MODELS, [orphanModel], { loading: true });
    rerender(<SettingsPage />);
    expect(screen.queryByText("Loading providers and models…")).not.toBeInTheDocument();
    expect(screen.getByRole("row", { name: /Orphan/ })).toBeInTheDocument();
  });

  it("follows sidebar tab changes without remounting Settings", () => {
    const { rerender } = render(<SettingsPage />);
    window.history.replaceState(null, "", "/settings?tab=users");
    rerender(<SettingsPage />);
    expect(screen.getByRole("heading", { name: "Users" })).toBeInTheDocument();
    window.history.replaceState(null, "", "/settings");
    rerender(<SettingsPage />);
    expect(screen.getByRole("heading", { name: "Model landscape" })).toBeInTheDocument();
  });

  it("maps the default providers tab to the merged AI Models view", () => {
    render(<SettingsPage />);
    expect(screen.getByRole("button", { name: "AI Models" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Model landscape" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Providers" })).toBeInTheDocument();
  });

  it("switches between all admin tabs", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    expect(screen.getByRole("heading", { name: "Users" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Permissions" }));
    expect(screen.getByTestId("permissions")).toHaveAttribute("data-admin", "true");
    await user.click(screen.getByRole("button", { name: "Organization" }));
    expect(screen.getByTestId("org-prompt")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Templates" }));
    expect(screen.getByTestId("templates-panel")).toHaveAttribute("data-count", "0");
    await user.click(screen.getByRole("button", { name: "Diagnostics" }));
    expect(screen.getByTestId("diagnostics")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Platform" }));
    expect(screen.getByTestId("platform-tab")).toBeInTheDocument();
    // S-426: the tab bar in order, with the renamed and merged tabs.
    expect(within(document.querySelector(".tabs") as HTMLElement).getAllByRole("button").map((b) => b.textContent)).toEqual([
      "AI Models",
      "Resources",
      "Users",
      "Permissions",
      "Organization",
      "Templates",
      "Platform",
      "Diagnostics",
      "Notifications",
    ]);
  });

  it("Resources tab navigates to the real resources route", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Resources" }));
    expect(env.push).toHaveBeenCalledWith("/settings/resources");
  });

  it("opens the tab named in ?tab= and keeps the address in step", async () => {
    const user = userEvent.setup();
    window.history.replaceState(null, "", "/settings?tab=platform");
    try {
      render(<SettingsPage />);
      expect(screen.getByTestId("platform-tab")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Diagnostics" }));
      expect(window.location.search).toBe("?tab=diagnostics");
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("S-426: the old tab names still open the renamed tabs", () => {
    for (const [legacy, testId] of [
      ["dead-letters", "diagnostics"],
      ["grant-requests", "permissions"],
      ["standing-grants", "permissions"],
      ["prompt", "org-prompt"],
    ]) {
      window.history.replaceState(null, "", `/settings?tab=${legacy}`);
      const { unmount } = render(<SettingsPage />);
      expect(screen.getByTestId(testId)).toBeInTheDocument();
      unmount();
    }
    window.history.replaceState(null, "", "/");
  });
});

describe("ModelHierarchyTab rendering", () => {
  it("groups models under their provider and shows orphans separately", () => {
    setApi(MODELS, [model, orphanModel]);
    render(<SettingsPage />);
    expect(screen.getByRole("region", { name: "Unassigned models" })).toHaveTextContent("Orphan");
    // Model row: name, model id, context, input and output price, supports.
    const group = screen.getByRole("region", { name: "openai-prod models" });
    const row = within(group).getByRole("row", { name: /GPT-6 Sol/ });
    expect(row).toHaveTextContent("gpt-6-sol");
    expect(row).toHaveTextContent("200K");
    expect(row).toHaveTextContent("$2.50");
    expect(row).toHaveTextContent("$10.00");
    expect(row).toHaveTextContent("Tools");
    expect(row).not.toHaveTextContent("Vision");
  });

  it("provider with no models shows the empty hint", () => {
    setApi(MODELS, []);
    render(<SettingsPage />);
    expect(screen.getByText("No models registered under this provider yet.")).toBeInTheDocument();
  });

  it("empty hierarchy shows the onboarding EmptyState", () => {
    setApi("/registry/ai-providers", []);
    setApi(MODELS, []);
    render(<SettingsPage />);
    expect(screen.getByText("No AI models registered")).toBeInTheDocument();
  });

  it("surfaces provider and model fetch errors", () => {
    setApi("/registry/ai-providers", null, { error: "prov boom" });
    setApi(MODELS, null, { error: "model boom" });
    render(<SettingsPage />);
    expect(screen.getByText("prov boom")).toBeInTheDocument();
    expect(screen.getByText("model boom")).toBeInTheDocument();
  });
});

describe("AI models tab (S-401)", () => {
  it("probes each active provider and shows health and latency", async () => {
    setApi("/registry/ai-providers", [provider, deprecatedProvider]);
    env.probe.mockResolvedValue({ ok: false, reason: "auth_failed", latency_ms: 1420, detail: "HTTP 401" });
    render(<SettingsPage />);
    const row = screen.getByRole("article", { name: "openai-prod" });
    expect(await within(row).findByText(/Auth failed/)).toBeInTheDocument();
    expect(row).toHaveTextContent("1.4 s");
    expect(env.probe).toHaveBeenCalledTimes(1);
    expect(env.probe).toHaveBeenCalledWith("/registry/ai-providers/test", "tok", { provider_id: "p1" }, expect.anything());
    // Deprecated providers are not probed and have no Recheck.
    const old = screen.getByRole("article", { name: "old-ai" });
    expect(old).toHaveTextContent("Deprecated");
    expect(old).not.toHaveTextContent("Auth failed");
    expect(within(old).queryByRole("button", { name: "Recheck" })).not.toBeInTheDocument();
  });

  it("Recheck probes the provider again", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    const row = screen.getByRole("article", { name: "openai-prod" });
    expect(await within(row).findByText(/Healthy/)).toBeInTheDocument();
    expect(row).toHaveTextContent("120 ms");
    env.probe.mockResolvedValue({ ok: true, reason: "connected", latency_ms: 80 });
    await user.click(within(row).getByRole("button", { name: "Recheck" }));
    expect(await within(row).findByText("80 ms")).toBeInTheDocument();
    expect(env.probe).toHaveBeenCalledTimes(2);
  });

  it("plots models on the landscape and lists who uses each", () => {
    setApi(MODELS, [
      { ...model, used_by: [{ agent_id: "a1", agent_name: "Alpha", squad_id: "s1", slot: "primary" }] },
      { ...model, id: "m3", display_name: "Mini", model_name: "mini-1", context_window: 0, used_by: [] },
    ]);
    render(<SettingsPage />);
    expect(screen.getByRole("figure", { name: "Model landscape" })).toBeInTheDocument();
    expect(screen.getByLabelText(/GPT-6 Sol, openai-prod: 200K context, \$10\.00 output per 1M, 1 agents/)).toBeInTheDocument();
    expect(screen.getByText(/Not plotted .*: Mini/)).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /GPT-6 Sol/ })).toHaveTextContent("Alpha");
    expect(screen.getByRole("row", { name: /Mini/ })).toHaveTextContent("No agents");
  });
});

describe("Model deprecate + delete flows", () => {
  it("deprecating a model shows the cascade report and can dismiss it", async () => {
    const user = userEvent.setup();
    env.apiPost.mockResolvedValue({ affected_users: 2, affected_agents: 1 });
    render(<SettingsPage />);
    const row = screen.getByRole("row", { name: /GPT-6 Sol/ });
    await user.click(row.querySelector("button.btn-danger") as HTMLElement);
    const report = await screen.findByText(/agent\(s\) and .* user\(s\) affected/);
    expect(report).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText(/agent\(s\) and .* user\(s\) affected/)).not.toBeInTheDocument();
  });

  it("deprecate failure surfaces the error text", async () => {
    const user = userEvent.setup();
    env.apiPost.mockRejectedValue(new Error("nope"));
    render(<SettingsPage />);
    const row = screen.getByRole("row", { name: /GPT-6 Sol/ });
    await user.click(row.querySelector("button.btn-danger") as HTMLElement);
    expect(await screen.findByText("Deprecate failed: nope")).toBeInTheDocument();
  });

  it("delete with a 409 in_use conflict asks to confirm, then retries with force", async () => {
    const user = userEvent.setup();
    const usage = [
      { user_id: "u2", user_email: "kim@x.io", agent_id: "a1", agent_name: "coder", squad_id: "s1", slot: "primary" },
    ];
    env.apiDelete
      .mockRejectedValueOnce(new ApiError(409, "model in use", { error: "in_use", usage }))
      .mockResolvedValueOnce(undefined);
    render(<SettingsPage />);
    const row = screen.getByRole("row", { name: /GPT-6 Sol/ });
    const deleteBtn = [...row.querySelectorAll("button")].find((b) => b.textContent === "Delete") as HTMLElement;
    await user.click(deleteBtn);
    const dialog = await screen.findByRole("button", { name: "Delete and revoke" });
    await user.click(dialog);
    expect(env.apiDelete).toHaveBeenLastCalledWith("/ai-models/m1?force=true", "tok");
    expect(env.refreshed).toContain(MODELS);
  });

  it("delete error that is not a conflict shows an inline alert", async () => {
    const user = userEvent.setup();
    env.apiDelete.mockRejectedValue(new Error("forbidden"));
    render(<SettingsPage />);
    const row = screen.getByRole("row", { name: /GPT-6 Sol/ });
    const deleteBtn = [...row.querySelectorAll("button")].find((b) => b.textContent === "Delete") as HTMLElement;
    await user.click(deleteBtn);
    expect(await screen.findByRole("alert")).toHaveTextContent("forbidden");
  });

  it("deprecating a provider from the group header posts the deprecate route", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    const header = screen.getByRole("article", { name: "openai-prod" });
    await user.click(within(header).getByRole("button", { name: "Deprecate" }));
    expect(env.apiPost).toHaveBeenCalledWith("/registry/ai-providers/p1/deprecate", "tok", {});
  });
});

describe("ProviderModal (register + edit + connection test)", () => {
  it("register flow: validation, test connection, and payload omits blank key", async () => {
    const user = userEvent.setup();
    env.apiPost.mockResolvedValue({ ok: true, reason: "ok", latency_ms: 42, detail: "" });
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register provider" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI provider" });
    const submit = screen.getByRole("button", { name: "Register" }) as HTMLButtonElement;
    expect(submit).toBeDisabled();
    await user.type(within(dialog).getByLabelText(/Name/), "new-ai");
    await user.type(within(dialog).getByLabelText(/Base URL/), "https://new.ai/v1");
    expect(submit).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "Test connection" }));
    expect(await screen.findByText(/42 ms/)).toBeInTheDocument();
    await user.click(submit);
    await waitFor(() =>
      expect(env.apiPost).toHaveBeenCalledWith("/registry/ai-providers", "tok", {
        name: "new-ai",
        kind: "openai",
        base_url: "https://new.ai/v1",
      }),
    );
  });

  it("edit flow sends the PATCH and includes a typed key only", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    const header = screen.getByRole("article", { name: "openai-prod" });
    await user.click(within(header).getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: /Edit provider/ });
    const nameInput = within(dialog).getByLabelText(/Name/) as HTMLInputElement;
    expect(nameInput.value).toBe("openai-prod");
    // Masked key placeholder shows the stored key tail.
    const keyInput = within(dialog).getByLabelText(/API key/) as HTMLInputElement;
    expect(keyInput.placeholder).toContain("1abcd");
    await user.clear(nameInput);
    await user.type(nameInput, "renamed");
    await user.type(keyInput, "sk-secret");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(env.apiPatch).toHaveBeenCalledWith("/registry/ai-providers/p1", "tok", {
        name: "renamed",
        kind: "openai",
        base_url: "https://api.openai.com/v1",
        api_key: "sk-secret",
      }),
    );
  });

  it("edit shows the gateway outcome of a key rotation (S-430)", async () => {
    const user = userEvent.setup();
    env.apiPatch.mockResolvedValue({
      id: "p1",
      gateway_models: { updated: ["gpt-a"], unchanged: [], missing: [], failed: [{ model: "gpt-b", error: "x" }] },
    });
    render(<SettingsPage />);
    const header = screen.getByRole("article", { name: "openai-prod" });
    await user.click(within(header).getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: /Edit provider/ });
    await user.type(within(dialog).getByLabelText(/API key/), "sk-new");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByText(/did not complete for 1 model\(s\) \(gpt-b\)/)).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: /Edit provider/ })).not.toBeInTheDocument();
  });

  it("failed save surfaces the error and keeps the modal open", async () => {
    const user = userEvent.setup();
    env.apiPost.mockRejectedValue(new Error("dup name"));
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register provider" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI provider" });
    await user.type(within(dialog).getByLabelText(/Name/), "x");
    await user.type(within(dialog).getByLabelText(/Base URL/), "https://x");
    await user.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByText("dup name")).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Register AI provider" })).toBeInTheDocument();
  });
});

describe("AIModelModal register flow", () => {
  it("selecting a provider loads its model list into the datalist", async () => {
    const user = userEvent.setup();
    env.apiGet.mockImplementation(async (path: string) => {
      if (path.includes("/models")) return { models: ["gpt-6-sol", "gpt-6-mini"] };
      return {};
    });
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register model" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI model" });
    await chooseOption(within(dialog).getByLabelText(/Provider \(credential holder\)/), "p1");
    await waitFor(() => expect(env.apiGet).toHaveBeenCalledWith("/registry/ai-providers/p1/models", "tok"));
    const datalist = await screen.findByRole("listbox", { hidden: true });
    expect(datalist).toBeInTheDocument();
    expect(within(datalist).getAllByRole("option", { hidden: true }).map((o) => o.getAttribute("value"))).toEqual([
      "gpt-6-sol",
      "gpt-6-mini",
    ]);
  });

  it("model list fetch failure falls back to a manual name input", async () => {
    const user = userEvent.setup();
    env.apiGet.mockRejectedValue(new Error("list down"));
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register model" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI model" });
    await chooseOption(within(dialog).getByLabelText(/Provider \(credential holder\)/), "p1");
    expect(await screen.findByText(/type the model name manually/)).toBeInTheDocument();
  });

  it("test model + register success, and duplicate error path", async () => {
    const user = userEvent.setup();
    env.apiPost
      .mockResolvedValueOnce({ ok: true, reason: "ok", latency_ms: 7, detail: "PONG" })
      .mockRejectedValueOnce(new ApiError(409, "exists", { error: { code: "duplicate_model" } }))
      .mockResolvedValueOnce({});
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register model" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI model" });
    await chooseOption(within(dialog).getByLabelText(/Provider \(credential holder\)/), "p1");
    const nameInput = within(dialog).getByPlaceholderText(/Select a model/) as HTMLInputElement;
    await user.type(nameInput, "gpt-6-sol");
    for (const rate of within(dialog).getAllByPlaceholderText("0.00")) {
      await user.type(rate, "1.00");
    }
    await user.click(screen.getByRole("button", { name: "Test model" }));
    expect(await screen.findByText(/PONG/)).toBeInTheDocument();
    // First save attempt hits the duplicate error.
    await user.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByText(/^Duplicate model:/)).toBeInTheDocument();
    // Second save succeeds and closes the modal.
    await user.click(screen.getByRole("button", { name: "Register" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Register AI model" })).not.toBeInTheDocument());
    expect(env.refreshed).toContain(MODELS);
  });

  it("thinking levels: one row per level, the default is tagged, and the row buttons are styled", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register model" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI model" });
    expect(within(dialog).getByText(/No thinking levels/)).toBeInTheDocument();
    const input = within(dialog).getByLabelText("New thinking level");
    for (const level of ["low", "medium", "high"]) {
      await user.type(input, `${level}{Enter}`);
    }
    const rows = within(dialog).getAllByRole("listitem");
    expect(rows.map((r) => r.className)).toEqual(Array(3).fill("thinking-level-item"));
    // The first level added is the default until another radio is picked.
    expect(within(rows[0]).getByText("Default")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("radio", { name: "Default thinking level medium" }));
    expect(within(rows[0]).queryByText("Default")).not.toBeInTheDocument();
    expect(within(rows[1]).getByText("Default")).toBeInTheDocument();
    const remove = within(dialog).getByRole("button", { name: "Remove high thinking level" });
    expect(remove).toHaveClass("btn", "btn-sm");
    expect(within(dialog).getByRole("button", { name: "Add" })).toHaveClass("btn", "btn-sm");
    await user.click(remove);
    expect(within(dialog).getAllByRole("listitem")).toHaveLength(2);
  });

  it("fetch-from-provider prefills metadata and reports what was applied", async () => {
    const user = userEvent.setup();
    env.apiGet.mockImplementation(async (path: string) => {
      if (path.includes("model-metadata")) {
        return { context_window: 128000, pricing: { input_per_1m: 1.25 } };
      }
      return { models: [] };
    });
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "+ Register model" }));
    const dialog = await screen.findByRole("dialog", { name: "Register AI model" });
    await chooseOption(within(dialog).getByLabelText(/Provider \(credential holder\)/), "p1");
    await user.type(within(dialog).getByPlaceholderText(/Select a model/), "meta-model");
    await user.click(screen.getByRole("button", { name: "Fetch from provider" }));
    const ctx = within(dialog).getByPlaceholderText("200000") as HTMLInputElement;
    await waitFor(() => expect(ctx.value).toBe("128000"));
    expect(within(dialog).getByText("Context window (tokens)")).toBeInTheDocument();
  });
});

describe("AccessTab users, roles and grants", () => {
  it("lists users with roles and marks the current user", async () => {
    render(<SettingsPage />);
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Users" }));
    expect(screen.getByText("(you)")).toBeInTheDocument();
    // S-475: the role is a tag in words, the email its own line.
    expect(screen.getByText("ross@x.io")).toBeInTheDocument();
    expect(screen.getAllByText("Platform admin")[0]).toHaveClass("tag");
    expect(screen.getByText("Member")).toHaveClass("tag");
    expect(screen.getByRole("button", { name: "Demote" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Make admin" })).toBeInTheDocument();
  });

  it("demote goes through confirm and PATCHes the role", async () => {
    const user = userEvent.setup();
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    await user.click(screen.getByRole("button", { name: "Demote" }));
    const dialog = await screen.findByRole("dialog", { name: /Demote Ross/ });
    // The self-role warning is shown in the dialog body.
    expect(within(dialog).getByText(/changing your OWN role/i)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Demote" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledWith("/users/u1/role", "tok", { role: "user" }));
  });

  it("last-admin 409 surfaces the lockout warning", async () => {
    const user = userEvent.setup();
    env.apiPatch.mockRejectedValue(new ApiError(409, "last_admin", {}));
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    await user.click(screen.getByRole("button", { name: "Demote" }));
    const dialog = await screen.findByRole("dialog", { name: /Demote Ross/ });
    await user.click(within(dialog).getByRole("button", { name: "Demote" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Last platform admin");
  });

  it("grant editor toggles models, shows the diff and saves with PUT", async () => {
    const user = userEvent.setup();
    setApi("/ai-models?status=active", [model, orphanModel]);
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    const manageBtns = screen.getAllByRole("button", { name: "Manage models" });
    await user.click(manageBtns[1]); // second row = Kim (u2)
    const dialog = screen.getByRole("dialog", { name: /Models for Kim/ });
    expect(within(dialog).getByText("1 of 2 granted")).toBeInTheDocument();
    const orphanCheck = screen.getByRole("checkbox", { name: /Orphan/ }) as HTMLInputElement;
    expect(orphanCheck.checked).toBe(false);
    await user.click(orphanCheck);
    expect(screen.getByText("1 adding · 0 removing")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save grants" }));
    await waitFor(() =>
      expect(env.apiPut).toHaveBeenCalledWith("/users/u2/models", "tok", { model_ids: ["m1", "m2"] }),
    );
    // Save closes the dialog and says so on the Users tab.
    expect(await screen.findByText(/Model access saved for Kim/)).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: /Models for Kim/ })).not.toBeInTheDocument();
  });

  it("grant removal blocked by in_use requires the force confirm", async () => {
    const user = userEvent.setup();
    const usage = [
      { user_id: "u2", user_email: "kim@x.io", agent_id: "a1", agent_name: "coder", squad_id: "s1", slot: "primary" },
    ];
    env.apiPut
      .mockRejectedValueOnce(new ApiError(409, "in use", { error: "in_use", usage }))
      .mockResolvedValueOnce({});
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    const manageBtns = screen.getAllByRole("button", { name: "Manage models" });
    await user.click(manageBtns[1]);
    const grantedCheck = screen.getByRole("checkbox", { name: /GPT-6 Sol/ }) as HTMLInputElement;
    await user.click(grantedCheck);
    await user.click(screen.getByRole("button", { name: "Save grants" }));
    const forceBtn = await screen.findByRole("button", { name: "Revoke and converge keys" });
    await user.click(forceBtn);
    await waitFor(() =>
      expect(env.apiPut).toHaveBeenLastCalledWith("/users/u2/models?force=true", "tok", { model_ids: [] }),
    );
  });

  it("empty and error states for the users list", async () => {
    const user = userEvent.setup();
    setApi("/users", []);
    const { unmount } = render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    expect(screen.getByText("No users found")).toBeInTheDocument();
    unmount();
    setApi("/users", null, { error: "db down" });
    render(<SettingsPage />);
    await user.click(screen.getByRole("button", { name: "Users" }));
    expect(screen.getByText(/Could not load users/)).toBeInTheDocument();
  });
});

