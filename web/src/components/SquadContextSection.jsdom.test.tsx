// T-12: jsdom behaviour tests for SquadContextSection — the former
// Squad Context page content, now a section inside the Settings tab.
// Covers the one-shot prefill from the loaded squad, the combined
// mission+context save (buildContextSavePayload → apiPatch), the
// effective-prompt preview modal, empty-agent state, and revision
// restore wiring. (Moved from the deleted prompt page test.)
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  squad: null as Record<string, unknown> | null,
  agents: [] as unknown[],
  apiPatch: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ user: { id: "u1" }, token: "tok", mode: "token", logout: vi.fn() }),
}));

vi.mock("../lib/api", () => ({
  apiPatch: (...args: unknown[]) => env.apiPatch(...args),
}));

vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => {
    let data: unknown = null;
    if (path.startsWith("/squads/sq1/agents")) data = env.agents;
    return { data, loading: false, error: "", refresh: env.refresh };
  },
}));

// The tier editor is covered by its own suite; expose its props as
// buttons so the section-level save wiring is observable.
vi.mock("./PromptTierEditor", () => ({
  PromptTierEditor: ({ content, onChange, onSave, saveLabel }: {
    content: string;
    onChange: (v: string) => void;
    onSave: () => void | Promise<void>;
    saveLabel: string;
  }) => (
    <div>
      <textarea aria-label="tier-editor" value={content} onChange={(e) => onChange(e.target.value)} />
      <button type="button" onClick={() => void onSave()}>
        {saveLabel}
      </button>
    </div>
  ),
}));

vi.mock("./PromptRevisionsPanel", () => ({
  PromptRevisionsPanel: ({ onRestore }: { onRestore: (content: string) => void }) => (
    <button type="button" onClick={() => onRestore("restored text")}>
      restore-revision
    </button>
  ),
}));

vi.mock("./EffectivePromptPanel", () => ({
  EffectivePromptPanel: ({ agentId }: { agentId: string }) => (
    <div>effective-panel:{agentId}</div>
  ),
}));

import { SquadContextSection } from "./SquadContextSection";

beforeEach(() => {
  env.squad = { id: "sq1", name: "Alpha", mission: "ship it", prompt: "squad context" };
  env.agents = [
    { id: "ag1", name: "coder", role: "builder" },
    { id: "ag2", name: "reviewer" },
  ];
  env.apiPatch = vi.fn().mockResolvedValue({});
  env.refresh = vi.fn();
});

describe("SquadContextSection prefill + save", () => {
  it("prefills mission and context from the loaded squad", async () => {
    render(<SquadContextSection squad={env.squad as never} />);
    // React 19 defers passive effects; wait for the one-shot prefill.
    await waitFor(() => expect(screen.getByLabelText(/Mission/)).toHaveValue("ship it"));
    expect(screen.getByLabelText("tier-editor")).toHaveValue("squad context");
  });

  it("save sends mission + prompt in one PATCH and notifies the parent", async () => {
    const user = userEvent.setup();
    const onSaved = vi.fn();
    render(<SquadContextSection squad={env.squad as never} onSaved={onSaved} />);
    await waitFor(() => expect(screen.getByLabelText(/Mission/)).toHaveValue("ship it"));
    await user.clear(screen.getByLabelText(/Mission/));
    await user.type(screen.getByLabelText(/Mission/), "  new mission  ");
    await user.click(screen.getByRole("button", { name: "Save context" }));
    await vi.waitFor(() =>
      expect(env.apiPatch).toHaveBeenCalledWith("/squads/sq1", "tok", {
        mission: "new mission",
        prompt: "squad context",
      }),
    );
    expect(onSaved).toHaveBeenCalled();
  });

  it("S-439: the saved text stays while the parent still holds the old squad", async () => {
    const user = userEvent.setup();
    env.apiPatch = vi.fn().mockResolvedValue({ ...env.squad, mission: "new mission", prompt: "new context" });
    const view = render(<SquadContextSection squad={env.squad as never} onSaved={env.refresh} />);
    await waitFor(() => expect(screen.getByLabelText(/Mission/)).toHaveValue("ship it"));
    await user.clear(screen.getByLabelText(/Mission/));
    await user.type(screen.getByLabelText(/Mission/), "new mission ");
    await user.clear(screen.getByLabelText("tier-editor"));
    await user.type(screen.getByLabelText("tier-editor"), "new context");
    await user.click(screen.getByRole("button", { name: "Save context" }));
    await vi.waitFor(() => expect(env.refresh).toHaveBeenCalled());
    // The refetch has not landed: the parent re-renders with the old squad.
    view.rerender(<SquadContextSection squad={{ ...env.squad } as never} onSaved={env.refresh} />);
    expect(screen.getByLabelText(/Mission/)).toHaveValue("new mission");
    expect(screen.getByLabelText("tier-editor")).toHaveValue("new context");
  });

  it("restore from revisions replaces the editor content", async () => {
    const user = userEvent.setup();
    render(<SquadContextSection squad={env.squad as never} />);
    await user.click(screen.getByRole("button", { name: "restore-revision" }));
    expect(screen.getByLabelText("tier-editor")).toHaveValue("restored text");
  });
});

describe("SquadContextSection preview section", () => {
  it("lists agents with role fallback and opens the preview modal", async () => {
    const user = userEvent.setup();
    render(<SquadContextSection squad={env.squad as never} />);
    const rows = screen.getAllByRole("button", { name: "Preview effective prompt" });
    expect(rows).toHaveLength(2);
    expect(screen.getByText("builder")).toBeInTheDocument();
    expect(screen.getByText("no role set")).toBeInTheDocument();
    await user.click(rows[0]);
    const dialog = screen.getByRole("dialog", { name: /Effective prompt — coder/ });
    expect(within(dialog).getByText("effective-panel:ag1")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows the empty state when the squad has no agents", () => {
    env.agents = [];
    render(<SquadContextSection squad={env.squad as never} />);
    expect(screen.getByText("No agents in this squad")).toBeInTheDocument();
  });
});
