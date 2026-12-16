// ADR-0028 (S-457): the agent's command access form.
import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../lib/api";
import { parseExecSettingsView, type ExecSettingsView } from "../lib/execSettings";
import { SQUAD_OWNER_ONLY_NOTE } from "../lib/builtinGrants";
import type { ExecSettingsState } from "../lib/useExecSettings";

const env = vi.hoisted(() => ({ apiPut: vi.fn() }));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return { ...mod, apiPut: (...args: unknown[]) => env.apiPut(...args) };
});

import {
  CommandAccessDisclosure,
  ExecSettingsLoadError,
  ExecSettingsSection,
  MinTierHint,
  TierPicker,
} from "./ExecSettingsSection";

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
  it("shows a read-only view to someone who may not change it", () => {
    render(<ExecSettingsSection agentId="a1" token="tok" settings={state()} readOnly />);
    expect(screen.getByRole("radio", { name: "Medium" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "High" })).toBeDisabled();
    expect(screen.getByLabelText("Allowed commands")).toHaveAttribute("readonly");
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(screen.getByText(SQUAD_OWNER_ONLY_NOTE)).toBeInTheDocument();
  });

  it("shows the tier, its explanation and the list", () => {
    renderSection(state());
    expect(screen.getByRole("radio", { name: "Medium" })).toBeChecked();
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
    expect(screen.getByRole("radio", { name: "Low" })).toBeChecked();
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
    expect(low).toBeDisabled();
    expect(screen.getByTestId("exec-min-tier")).toHaveTextContent("The platform requires at least Medium. This agent runs at Medium.");
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "High" }));
    await user.click(low);
    expect(screen.getByRole("radio", { name: "High" })).toBeChecked();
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
    expect(screen.getByRole("radio", { name: "Medium" })).toBeChecked();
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

// S-478: the parts split out of the section for Sonar's complexity limit.
describe("ExecSettingsLoadError", () => {
  it("offers Retry except for a non-owner", async () => {
    const reload = vi.fn().mockResolvedValue(undefined);
    const { rerender } = render(<ExecSettingsLoadError error="x" status={403} reload={reload} />);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Only the squad owner can see and change this agent's command access.",
    );
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    rerender(<ExecSettingsLoadError error="boom" status={500} reload={reload} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load this agent's command access: boom");
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    expect(reload).toHaveBeenCalledTimes(1);
  });
});

describe("TierPicker", () => {
  it("checks the tier, disables those below the minimum, and reports picks", async () => {
    const onPick = vi.fn();
    render(<TierPicker tier="medium" minTier="medium" saving={false} describedBy="h" onPick={onPick} />);
    expect(screen.getByRole("radio", { name: "Medium" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "Low" })).toBeDisabled();
    expect(screen.getByRole("radio", { name: "High" })).toBeEnabled();
    expect(screen.getByRole("radio", { name: "Low" }).closest("label")).toHaveAttribute(
      "title",
      "The platform requires at least Medium",
    );
    await userEvent.setup().click(screen.getByRole("radio", { name: "High" }));
    expect(onPick).toHaveBeenCalledWith("high");
  });

  it("disables every tier while saving", () => {
    render(<TierPicker tier="low" minTier="" saving describedBy="h" onPick={vi.fn()} />);
    for (const name of ["Low", "Medium", "High"]) expect(screen.getByRole("radio", { name })).toBeDisabled();
  });
});

describe("CommandAccessDisclosure", () => {
  it("shows the section under Command access with its summary", () => {
    render(<CommandAccessDisclosure agentId="a1" token="tok" settings={state()} />);
    expect(screen.getByText("Command access")).toBeTruthy();
    expect(screen.getByText("Medium · 1 command")).toBeTruthy();
  });

  it("renders nothing on an older control plane (404)", () => {
    const { container } = render(
      <CommandAccessDisclosure
        agentId="a1"
        token="tok"
        settings={state({ view: null, error: "not found", errorStatus: 404 })}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });
});

describe("MinTierHint", () => {
  it("says nothing without a minimum, else names it and whether it raises the tier", () => {
    const { container, rerender } = render(<MinTierHint minTier="" raised={false} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<MinTierHint minTier="high" raised={false} />);
    expect(screen.getByTestId("exec-min-tier")).toHaveTextContent(/^The platform requires at least High\.$/);
    rerender(<MinTierHint minTier="high" raised />);
    expect(screen.getByTestId("exec-min-tier")).toHaveTextContent(
      "The platform requires at least High. This agent runs at High.",
    );
  });
});
