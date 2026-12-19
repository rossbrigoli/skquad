import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { AgentModelSetup, useAgentModelAccess } from "./AgentModelSetup";
import { AgentFormModal } from "./AgentForm";

const env = vi.hoisted(() => ({
  role: "platform_admin",
  data: {} as Record<string, unknown>,
  error: "",
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", user: { id: "u1", name: "Sam", role: env.role } }),
}));
vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => ({ data: env.data[path], loading: false, error: env.error, refreshAsync: env.refresh }),
}));
vi.mock("../lib/usePromptValidation", () => ({ usePromptValidation: () => ({ result: null, validating: false }) }));
vi.mock("./PromptTemplatePicker", () => ({ PromptTemplatePicker: () => null }));
vi.mock("../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/api")>()),
  apiGet: env.get,
  apiPost: env.post,
  apiPut: env.put,
}));

const provider = { id: "p1", name: "local", status: "active" };
const model = { id: "m1", model_name: "example", provider_id: "p1", status: "active" };

function Setup({ ready, busy }: { ready: () => void; busy?: (value: boolean) => void }) {
  const access = useAgentModelAccess();
  return <AgentModelSetup access={access} onBack={vi.fn()} onReady={ready} onBusyChange={busy} />;
}

beforeEach(() => {
  vi.resetAllMocks();
  env.role = "platform_admin";
  env.error = "";
  env.data = { "/models/me": [] };
});

function NewAgent({ submit }: { readonly submit: () => Promise<void> }) {
  const access = useAgentModelAccess();
  return (
    <AgentFormModal title="New agent" submitLabel="Create agent" access={access} onSubmit={submit} onClose={vi.fn()} />
  );
}

describe("New agent model guidance", () => {
  it.each([
    ["Connect provider", "Connect a provider", [], []],
    ["Select model", "Register a model", [provider], []],
    ["Manage access", "Grant yourself model access", [provider], [model]],
  ] as const)("offers %s inside the notice and preserves the draft on return", async (action, heading, providers, catalog) => {
    env.data["/registry/ai-providers"] = providers;
    env.data["/ai-models?status=active"] = catalog;
    const submit = vi.fn();
    const user = userEvent.setup();
    const { container } = render(<NewAgent submit={submit} />);
    await user.type(screen.getByPlaceholderText("e.g. coder-1"), "my-agent");
    expect(screen.getByRole("button", { name: "Create agent" })).toBeEnabled();
    const notice = container.querySelector<HTMLElement>(".agent-model-notice")!;
    await user.click(within(notice).getByRole("button", { name: action }));
    expect(await screen.findByRole("heading", { name: heading })).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Back to agent" }));
    expect(screen.getByDisplayValue("my-agent")).toBeInTheDocument();
    expect(submit).not.toHaveBeenCalled();
    expect(env.put).not.toHaveBeenCalled();
    expect(env.post).not.toHaveBeenCalled();
  });

  it.each(["member", "platform_admin"])("lets a %s create before connecting a provider", async (role) => {
    env.role = role;
    const submit = vi.fn();
    render(<NewAgent submit={submit} />);
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "reviewer");
    await userEvent.click(screen.getByRole("button", { name: "Reviewer" }));
    await userEvent.click(screen.getByRole("button", { name: "Create agent" }));
    expect(submit).toHaveBeenCalledWith(expect.objectContaining({ name: "reviewer", role: "Reviewer", system_prompt: expect.stringContaining("Review") }));
    expect(submit.mock.calls[0][0]).not.toHaveProperty("ai_model_id");
    expect(env.put).not.toHaveBeenCalled();
    expect(env.post).not.toHaveBeenCalled();
  });

  it("waits for new member grants, then replaces the notice with the model picker", async () => {
    env.role = "member";
    let finish!: () => void;
    env.refresh.mockReturnValueOnce(new Promise<void>((resolve) => { finish = resolve; }));
    const submit = vi.fn();
    render(<NewAgent submit={submit} />);
    await userEvent.click(screen.getByRole("button", { name: "Check access" }));
    expect(screen.getByRole("button", { name: "Checking access…" })).toBeDisabled();
    expect(screen.queryByText("No model access yet")).not.toBeInTheDocument();
    env.data["/models/me"] = [model];
    await act(async () => finish());
    expect(await screen.findByLabelText(/Primary model/)).toBeEnabled();
    expect(screen.queryByText("No AI model available")).not.toBeInTheDocument();
    expect(submit).not.toHaveBeenCalled();
  });

  it("retries a failed lookup without suggesting a new provider or submitting the form", async () => {
    env.error = "Network unavailable";
    const submit = vi.fn();
    render(<NewAgent submit={submit} />);
    expect(screen.getByRole("alert")).toHaveTextContent(env.error);
    expect(screen.queryByText("Connect provider")).not.toBeInTheDocument();
    env.error = "";
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(env.refresh).toHaveBeenCalledOnce();
    expect(await screen.findByRole("button", { name: "Connect provider" })).toBeEnabled();
    expect(submit).not.toHaveBeenCalled();
  });
});

describe("Agent model setup", () => {
  it("registers a provider and model inline and waits for consent before adding to the current grants", async () => {
    const user = userEvent.setup();
    const ready = vi.fn();
    const busy = vi.fn();
    env.post.mockResolvedValueOnce(provider).mockResolvedValueOnce(model);
    env.get.mockImplementation(async (path: string) => {
      if (path === "/registry/ai-providers/p1/models") return { models: [model.model_name] };
      if (path === "/users/u1/models") return [{ id: "older" }];
      if (path === "/models/me") return [model];
      throw new Error(`Unexpected request to ${path}`);
    });
    render(<Setup ready={ready} busy={busy} />);
    await user.type(await screen.findByPlaceholderText("openai-prod"), provider.name);
    await user.type(screen.getByPlaceholderText("https://api.openai.com/v1"), "https://example.test");
    await user.click(screen.getByRole("button", { name: "Register provider" }));
    await user.type(await screen.findByPlaceholderText(/Select a model/), model.model_name);
    for (const rate of screen.getAllByPlaceholderText("0.00")) await user.type(rate, "1");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Register model" }));
    const confirm = await screen.findByRole("button", { name: "Grant access and use model" });
    expect(env.post).toHaveBeenCalledWith("/ai-models", "tok", expect.objectContaining({ provider_id: "p1" }));
    expect(env.put).not.toHaveBeenCalled();
    expect(ready).not.toHaveBeenCalled();
    await user.click(confirm);
    expect(env.put).toHaveBeenCalledWith("/users/u1/models", "tok", { model_ids: ["older", "m1"] });
    await waitFor(() => expect(ready).toHaveBeenCalledWith(model));
    expect(busy.mock.calls.flat()).toEqual([true, false, true, false, true, false]);
  });

  it("keeps grants unchanged when their latest state cannot be read and skips a redundant write on retry", async () => {
    const user = userEvent.setup();
    const ready = vi.fn();
    env.data["/registry/ai-providers"] = [provider];
    env.data["/ai-models?status=active"] = [model];
    env.get.mockRejectedValueOnce(new Error("Could not read grants")).mockResolvedValue([model]);
    render(<Setup ready={ready} />);
    const confirm = screen.getByRole("button", { name: "Grant access and use model" });
    await user.click(confirm);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not read grants");
    expect(ready).not.toHaveBeenCalled();
    await user.click(confirm);
    await waitFor(() => expect(ready).toHaveBeenCalledWith(model));
    expect(env.put).not.toHaveBeenCalled();
  });

  it("shows a member who to ask for access and lets them recheck without admin controls", async () => {
    const user = userEvent.setup();
    env.role = "member";
    render(<Setup ready={vi.fn()} />);
    expect(screen.getByText(/Ask your platform admin/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Grant access|Register/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check access" }));
    expect(env.refresh).toHaveBeenCalledOnce();
    expect(await screen.findByText("No model access yet")).toBeInTheDocument();
  });
});
