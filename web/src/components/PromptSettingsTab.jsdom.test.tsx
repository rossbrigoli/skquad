// S-439: the organization prompt editor keeps what was saved on screen
// while its settings re-read is still in flight.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  settings: null as Record<string, unknown> | null,
  apiPut: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ user: { id: "u1" }, token: "tok", mode: "token", logout: vi.fn() }),
}));

vi.mock("../lib/api", () => ({
  apiPut: (...args: unknown[]) => env.apiPut(...args),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({ data: env.settings, loading: false, error: "", refresh: env.refresh }),
}));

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
  PromptRevisionsPanel: () => null,
}));

import { OrganizationPromptTab } from "./PromptSettingsTab";

beforeEach(() => {
  env.settings = {
    org_name: "Acme",
    org_prompt: "old prompt",
    tokens: 2,
    soft_warn: 0,
    hard_cap: 0,
    updated_at: "2026-12-15T00:00:00Z",
    updated_by: "ross",
  };
  env.apiPut = vi.fn().mockResolvedValue(null);
  env.refresh = vi.fn();
});

describe("OrganizationPromptTab save", () => {
  it("prefills from the loaded settings", async () => {
    render(<OrganizationPromptTab />);
    await waitFor(() => expect(screen.getByLabelText("tier-editor")).toHaveValue("old prompt"));
    expect(screen.getByPlaceholderText("Acme Corp")).toHaveValue("Acme");
  });

  it("keeps the saved text while the re-read has not landed", async () => {
    const user = userEvent.setup();
    const view = render(<OrganizationPromptTab />);
    await waitFor(() => expect(screen.getByLabelText("tier-editor")).toHaveValue("old prompt"));
    await user.clear(screen.getByLabelText("tier-editor"));
    await user.type(screen.getByLabelText("tier-editor"), "new prompt");
    await user.clear(screen.getByPlaceholderText("Acme Corp"));
    await user.type(screen.getByPlaceholderText("Acme Corp"), " Acme Ltd ");
    await user.click(screen.getByRole("button", { name: "Save org prompt" }));
    await vi.waitFor(() => expect(env.refresh).toHaveBeenCalled());
    expect(env.apiPut).toHaveBeenCalledWith("/settings/prompt", "tok", { org_name: "Acme Ltd", org_prompt: "new prompt" });
    // The hook still answers with the old settings.
    view.rerender(<OrganizationPromptTab />);
    expect(screen.getByLabelText("tier-editor")).toHaveValue("new prompt");
    expect(screen.getByPlaceholderText("Acme Corp")).toHaveValue("Acme Ltd");
  });
});
