// ADR-0028 (S-457): the agent's command access form.
import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../lib/api";
import { parseExecSettingsView, type ExecSettingsView } from "../lib/execSettings";
import type { ExecSettingsState } from "../lib/useExecSettings";

const env = vi.hoisted(() => ({ apiPut: vi.fn() }));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return { ...mod, apiPut: (...args: unknown[]) => env.apiPut(...args) };
});

import { ExecSettingsSection } from "./ExecSettingsSection";

function view(over: Record<string, unknown> = {}): ExecSettingsView {
  return parseExecSettingsView({
    tier: "medium",
    allowed_commands: ["git status"],
    min_tier: "",
    effective_tier: "medium",
    exec_granted: true,
    warnings: [],
    etag: "e1",
    ...over,
  });
}

function state(over: Partial<ExecSettingsState> = {}): ExecSettingsState {
  return { view: view(), error: "", errorStatus: 0, reload: vi.fn().mockResolvedValue(undefined), accept: vi.fn(), ...over };
}

function renderSection(s: ExecSettingsState, execGranted?: boolean) {
  return render(<ExecSettingsSection agentId="a1" token="tok" settings={s} execGranted={execGranted} />);
}

beforeEach(() => {
  env.apiPut = vi.fn();
});

describe("ExecSettingsSection", () => {
  it("shows the tier, its explanation and the list", () => {
    renderSection(state());
    expect(screen.getByRole("radio", { name: "Medium" })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByText(/Runs only the commands listed below/)).toBeInTheDocument();
    expect(screen.getByLabelText("Allowed commands")).toHaveValue("git status");
    expect(screen.getByRole("button", { name: "Save" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.queryByTestId("exec-not-granted")).toBeNull();
  });

  it("saves the whole settings with the version", async () => {
    const s = state();
    const saved = view({ tier: "high", effective_tier: "high", allowed_commands: ["git status", "go test *"], etag: "e2" });
    env.apiPut = vi.fn().mockResolvedValue({
      tier: "high",
      effective_tier: "high",
      allowed_commands: ["git status", "go test *"],
      exec_granted: true,
      etag: "e2",
    });
    renderSection(s);
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "High" }));
    expect(screen.getByText(/waits for your approval in the Inbox/)).toBeInTheDocument();
    await user.type(screen.getByLabelText("Allowed commands"), "\n  go   test *  ");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(env.apiPut).toHaveBeenCalledWith(
      "/agents/a1/exec-settings",
      "tok",
      { tier: "high", allowed_commands: ["git status", "go test *"] },
      { headers: { "If-Match": '"e1"' } },
    );
    expect(s.accept).toHaveBeenCalledWith(saved);
    expect(screen.getByTestId("exec-settings-note")).toHaveTextContent(/Saved/);
  });

  it("keeps the edits and reloads when someone else saved first", async () => {
    const s = state();
    env.apiPut = vi.fn().mockRejectedValue(new ApiError(412, "stale"));
    renderSection(s);
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "Low" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByRole("alert")).toHaveTextContent(/your edits were kept/);
    expect(s.reload).toHaveBeenCalled();
    expect(screen.getByRole("radio", { name: "Low" })).toHaveAttribute("aria-checked", "true");
  });

  it("shows a refusal from the control plane", async () => {
    env.apiPut = vi.fn().mockRejectedValue(new ApiError(400, "allowed command \"a|b\" has shell syntax"));
    renderSection(state());
    const user = userEvent.setup();
    await user.type(screen.getByLabelText("Allowed commands"), "\na|b");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByRole("alert")).toHaveTextContent('Not saved: allowed command "a|b" has shell syntax.');
  });

  it("does not offer tiers below the platform minimum", async () => {
    const s = state({ view: view({ tier: "low", min_tier: "medium", effective_tier: "medium" }) });
    renderSection(s);
    const low = screen.getByRole("radio", { name: "Low" });
    expect(low).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByTestId("exec-min-tier")).toHaveTextContent("The platform requires at least Medium. This agent runs at Medium.");
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "High" }));
    await user.click(low);
    expect(screen.getByRole("radio", { name: "High" })).toHaveAttribute("aria-checked", "true");
  });

  it("says when the agent does not hold exec, preferring the grants' answer", () => {
    const { rerender } = renderSection(state(), false);
    expect(screen.getByTestId("exec-not-granted")).toBeInTheDocument();
    rerender(<ExecSettingsSection agentId="a1" token="tok" settings={state({ view: view({ exec_granted: false }) })} execGranted />);
    expect(screen.queryByTestId("exec-not-granted")).toBeNull();
  });

  it("shows the control plane's warnings in plain words, not while editing", async () => {
    renderSection(state({ view: view({ allowed_commands: [], warnings: ["allowed_commands is empty: at tier medium every command is refused"] }) }));
    expect(screen.getByTestId("exec-warnings")).toHaveTextContent("No commands are listed, so at Medium every command is refused.");
    await userEvent.setup().type(screen.getByLabelText("Allowed commands"), "git status");
    expect(screen.queryByTestId("exec-warnings")).toBeNull();
  });

  it("discards a draft", async () => {
    renderSection(state());
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "High" }));
    await user.click(screen.getByRole("button", { name: "Discard changes" }));
    expect(screen.getByRole("radio", { name: "Medium" })).toHaveAttribute("aria-checked", "true");
  });

  it("hides on an older control plane and explains other load errors", async () => {
    const { container, rerender } = renderSection(state({ view: null, error: "not found", errorStatus: 404 }));
    expect(container).toBeEmptyDOMElement();
    rerender(<ExecSettingsSection agentId="a1" token="tok" settings={state({ view: null, error: "x", errorStatus: 403 })} />);
    expect(screen.getByRole("alert")).toHaveTextContent(/Only the squad owner/);
    const s = state({ view: null, error: "boom", errorStatus: 500 });
    rerender(<ExecSettingsSection agentId="a1" token="tok" settings={s} />);
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    expect(s.reload).toHaveBeenCalled();
  });
});
