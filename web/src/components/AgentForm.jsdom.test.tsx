// S-189: jsdom behaviour tests for AgentFormModal (previously 0%).
// Covers: create-mode gating (name required, model optional), edit-mode
// name lock, model loading/empty hints, storage toggle + size
// validation, submit payload shaping (idle default, storage off),
// prompt-validation blocking, and submit error surfacing.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const promptState = vi.hoisted(() => ({
  result: null as null | {
    valid: boolean;
    scope: string;
    tokens: number;
    soft_warn: number;
    hard_cap: number;
    warnings?: string[];
    error?: { code: string; message: string };
  },
  validating: false,
}));

vi.mock("../lib/usePromptValidation", () => ({
  usePromptValidation: () => promptState,
}));

vi.mock("./PromptTemplatePicker", () => ({
  PromptTemplatePicker: () => <div data-testid="template-picker" />,
}));

import { AgentFormModal } from "./AgentForm";
import { agentFormInitials } from "../lib/agentDraft";
import type { AgentModelAccess } from "./AgentModelSetup";
import type { AIModel } from "../lib/aimodels";
import { chooseOption, selectedValue } from "../test/select";

const MODELS = [
  { id: "m1", provider: "anthropic", model_name: "claude-x" },
  { id: "m2", provider: "openai", model_name: "gpt-y" },
] as unknown as AIModel[];

beforeEach(() => {
  promptState.result = null;
  promptState.validating = false;
});

function renderCreate(onSubmit = vi.fn().mockResolvedValue(undefined)) {
  render(
    <AgentFormModal
      title="New Agent"
      submitLabel="Create"
      models={MODELS}
      onSubmit={onSubmit}
      onClose={() => undefined}
    />,
  );
  return onSubmit;
}

describe("AgentFormModal create mode", () => {
  it("can report to a manager before either agent has a model", async () => {
    const onSubmit = vi.fn();
    render(
      <AgentFormModal
        title="New agent"
        submitLabel="Create"
        agents={[
          { id: "pm", name: "Project Manager", squad_id: "sq" },
          { id: "lead", name: "Team Lead", squad_id: "sq", ai_model_id: "m1", identity_id: "lead-id" },
        ]}
        onSubmit={onSubmit}
        onClose={vi.fn()}
      />,
    );
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "Backend Engineer");
    const manager = screen.getByRole("combobox", { name: "Reports to" });
    expect(selectedValue(manager)).toBe("");
    expect(screen.getByText(/Choose who this agent can ask/)).toBeInTheDocument();
    await chooseOption(manager, "lead");
    expect(screen.getByText(/With AI and messaging enabled/)).toBeInTheDocument();
    await chooseOption(manager, "pm");
    expect(screen.getByText(/Finish AI setup for Project Manager/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({ name: "Backend Engineer", reports_to_agent_id: "pm" }));
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("ai_model_id");
  });

  it("requires a decision when a draft's manager is removed", async () => {
    const onSubmit = vi.fn();
    render(
      <AgentFormModal
        title="New agent"
        submitLabel="Create"
        draft={{ ...agentFormInitials(), name: "Engineer", reportsToAgentId: "removed" }}
        onSubmit={onSubmit}
        onClose={vi.fn()}
      />,
    );
    const submit = screen.getByRole("button", { name: "Create" });
    expect(submit).toBeDisabled();
    await chooseOption(screen.getByRole("combobox", { name: "Reports to" }), "");
    await userEvent.click(submit);
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("reports_to_agent_id");
  });

  it("creates an agent with a name and no model when Connect later is selected", async () => {
    const onSubmit = renderCreate();
    const submit = screen.getByRole("button", { name: "Create" });
    expect(submit).toBeDisabled();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "   ");
    expect(submit).toBeDisabled();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "coder-1");
    expect(submit).toBeEnabled();
    await userEvent.click(submit);
    expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({ name: "coder-1" }));
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("ai_model_id");
  });

  it("passes through the primary model when selected at creation", async () => {
    const onSubmit = renderCreate();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "coder-1");
    const select = screen.getByLabelText(/Primary model/);
    expect(select).toHaveValue("");
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();
    await chooseOption(select, "m2");
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith(
        expect.objectContaining({ name: "coder-1", ai_model_id: "m2" }),
      ),
    );
  });

  it("shows the model loading hint", () => {
    render(
      <AgentFormModal
        title="New Agent"
        submitLabel="Create"
        modelsLoading
        onSubmit={vi.fn()}
        onClose={() => undefined}
      />,
    );
    expect(screen.getByText("loading models…")).toBeInTheDocument();
  });

  it("warns when the user has no granted models", () => {
    render(
      <AgentFormModal
        title="New Agent"
        submitLabel="Create"
        models={[]}
        modelsLoading={false}
        onSubmit={vi.fn()}
        onClose={() => undefined}
      />,
    );
    expect(screen.getByText(/no granted AI models/)).toBeInTheDocument();
    expect(screen.getByText(/You can create this agent now/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("S-476: the template picker sits on the prompt's label row", () => {
    renderCreate();
    const prompt = screen.getByLabelText(/Instructions/);
    expect(prompt.tagName).toBe("TEXTAREA");
    const row = document.querySelector(".field-label-row");
    expect(row).toHaveTextContent("Instructions");
    expect(row?.querySelector("[data-testid=template-picker]")).not.toBeNull();
  });

  it("shapes the submit payload: idle blank → 0, storage off → empty size", async () => {
    const onSubmit = renderCreate();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), " agent-9 ");
    await userEvent.type(screen.getByPlaceholderText("e.g. implementer"), " reviewer ");
    await chooseOption(screen.getByLabelText(/Primary model/), "m1");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith({
        name: "agent-9",
        role: "reviewer",
        system_prompt: "",
        idle_timeout_sec: 0,
        storage_enabled: false,
        storage_size: "",
        ai_model_id: "m1",
        // S-294: create payloads always carry the flavor name (base default).
        flavor: "base",
      }),
    );
  });

  it("strips non-digits from the idle timeout input", async () => {
    renderCreate();
    await userEvent.click(screen.getByText("Advanced settings"));
    const idle = screen.getByPlaceholderText("Platform default");
    await userEvent.type(idle, "12ab34");
    expect(idle).toHaveValue("1234");
  });
});

describe("AgentFormModal storage", () => {
  it("toggles presets, validates the size and includes it in the payload", async () => {
    const onSubmit = renderCreate();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "a1");
    await chooseOption(screen.getByLabelText(/Primary model/), "m1");
    await userEvent.click(screen.getByText("Advanced settings"));
    // S-476: durable storage is a switch, labelled by its row title.
    const toggle = screen.getByRole("switch", { name: "Durable workspace storage" });
    expect(screen.queryByLabelText("Storage size")).not.toBeInTheDocument();
    await userEvent.click(toggle);
    expect(toggle).toBeChecked();
    const size = screen.getByLabelText("Storage size");
    // Default size is valid; type garbage → submit disabled + hint.
    await userEvent.clear(size);
    await userEvent.type(size, "banana");
    expect(screen.getByText(/Must be a positive quantity/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
    // Preset fixes it.
    await userEvent.click(screen.getByRole("button", { name: "2Gi" }));
    expect(size).toHaveValue("2Gi");
    expect(screen.getByRole("button", { name: "2Gi" })).toHaveAttribute("aria-pressed", "true");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith(
        expect.objectContaining({ storage_enabled: true, storage_size: "2Gi" }),
      ),
    );
  });

  it("surfaces a submit failure as an inline error and stays open", async () => {
    const onSubmit = vi.fn().mockRejectedValue(new Error("name taken"));
    render(
      <AgentFormModal
        title="New Agent"
        submitLabel="Create"
        models={MODELS}
        onSubmit={onSubmit}
        onClose={() => undefined}
      />,
    );
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "dup");
    await chooseOption(screen.getByLabelText(/Primary model/), "m1");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText("name taken")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();
  });
});

describe("AgentFormModal edit mode", () => {
  it("locks the name and hides the model picker + template picker", () => {
    render(
      <AgentFormModal
        initial={{ name: "old-agent", role: "worker", idle_timeout_sec: 300 }}
        title="Edit Agent"
        submitLabel="Save"
        onSubmit={vi.fn()}
        onClose={() => undefined}
      />,
    );
    const name = screen.getByDisplayValue("old-agent");
    expect(name).toHaveAttribute("readonly");
    expect(screen.getByText(/name cannot change after it is created/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/Primary model/)).not.toBeInTheDocument();
    expect(screen.queryByTestId("template-picker")).not.toBeInTheDocument();
  });

  it("blocks save while prompt validation reports invalid", async () => {
    promptState.result = {
      valid: false,
      scope: "agent",
      tokens: 9999,
      soft_warn: 800,
      hard_cap: 1200,
      error: { code: "hard_cap_exceeded", message: "prompt is over the hard cap" },
    };
    render(
      <AgentFormModal
        initial={{ name: "a1" }}
        title="Edit Agent"
        submitLabel="Save"
        onSubmit={vi.fn()}
        onClose={() => undefined}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent("prompt is over the hard cap");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it("renders prompt warnings when present", () => {
    promptState.result = {
      valid: true,
      scope: "agent",
      tokens: 900,
      soft_warn: 800,
      hard_cap: 1200,
      warnings: ["approaching the soft warning threshold"],
    };
    render(
      <AgentFormModal
        initial={{ name: "a1" }}
        title="Edit Agent"
        submitLabel="Save"
        onSubmit={vi.fn()}
        onClose={() => undefined}
      />,
    );
    expect(screen.getByText("approaching the soft warning threshold")).toBeInTheDocument();
  });
});

// S-294: flavor picker — defaults to base, lists the deployment's
// allowed flavors, and submits the flavor NAME with the create payload.
describe("AgentFormModal flavor picker (S-294)", () => {
  it("defaults to base and submits the selected flavor name", async () => {
    const onSubmit = renderCreate();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "coder-1");
    await chooseOption(screen.getByLabelText(/Primary model/), "m1");
    await userEvent.click(screen.getByText("Advanced settings"));
    const flavor = screen.getByLabelText("Agent flavor");
    expect(selectedValue(flavor)).toBe("base");
    expect(screen.getByRole("button", { name: "Create" })).toBeEnabled();
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({ flavor: "base" })),
    );
  });

  it("renders configured flavors and passes the choice through", async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    render(
      <AgentFormModal
        title="New Agent"
        submitLabel="Create"
        models={MODELS}
        flavors={[
          { name: "base", default: true },
          { name: "node-dev", image: "img@sha256:aa" },
        ]}
        onSubmit={onSubmit}
        onClose={() => undefined}
      />,
    );
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "coder-1");
    await chooseOption(screen.getByLabelText(/Primary model/), "m1");
    await userEvent.click(screen.getByText("Advanced settings"));
    const flavor = screen.getByLabelText("Agent flavor");
    await chooseOption(flavor, "node-dev");
    expect(flavor).toHaveTextContent("Node Dev");
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() =>
      expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({ flavor: "node-dev" })),
    );
  });
});

describe("AgentFormModal onboarding", () => {
  it("fills in instructions for a preset and keeps custom text when roles change", async () => {
    renderCreate();
    const instructions = screen.getByLabelText(/Instructions/);
    await userEvent.click(screen.getByRole("button", { name: "Developer" }));
    expect((instructions as HTMLTextAreaElement).value).toContain("Implement");
    await userEvent.click(screen.getByRole("button", { name: "Reviewer" }));
    expect((instructions as HTMLTextAreaElement).value).toContain("Review");
    await userEvent.clear(instructions);
    await userEvent.type(instructions, "Keep this text");
    await userEvent.click(screen.getByRole("button", { name: "Planner" }));
    expect(instructions).toHaveValue("Keep this text");
    expect(screen.getByRole("button", { name: "Planner" })).toHaveAttribute("aria-pressed", "true");
  });

  it("warns about revoked grants and omits the stale model from the submitted draft", async () => {
    const onSubmit = vi.fn();
    render(
      <AgentFormModal
        title="New agent"
        submitLabel="Create"
        models={MODELS}
        draft={{ ...agentFormInitials(), name: "existing", aiModelId: "revoked" }}
        onSubmit={onSubmit}
        onClose={vi.fn()}
      />,
    );
    expect(selectedValue(screen.getByLabelText(/Primary model/))).toBe("");
    expect(screen.getByText(/previous model is unavailable/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Create" }));
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty("ai_model_id");
  });

  it("lets members recheck access and save their work without provisioning anything", async () => {
    const access: AgentModelAccess = {
      status: "grant", isAdmin: false, providers: [], models: [], catalog: [], error: "", checkState: "idle", refresh: vi.fn(),
    };
    const onSaveDraft = vi.fn();
    const onSubmit = vi.fn();
    const onClose = vi.fn();
    render(
      <AgentFormModal
        title="New agent"
        submitLabel="Create"
        access={access}
        onSaveDraft={onSaveDraft}
        onSubmit={onSubmit}
        onClose={onClose}
      />,
    );
    expect(screen.getByText(/Ask your platform admin/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Check access" }));
    expect(access.refresh).toHaveBeenCalledOnce();
    await userEvent.type(screen.getByPlaceholderText("e.g. coder-1"), "draft");
    await userEvent.click(screen.getByRole("button", { name: "Save draft" }));
    expect(onSaveDraft).toHaveBeenCalledWith({ ...agentFormInitials(), name: "draft" });
    expect(onSubmit).not.toHaveBeenCalled();
    expect(onClose).toHaveBeenCalledOnce();
  });
});
