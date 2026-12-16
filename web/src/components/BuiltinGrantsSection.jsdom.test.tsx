// A platform admin who does not own the squad sees the agent's built-in
// grants read-only.
import React from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { SQUAD_OWNER_ONLY_NOTE, type BuiltinGrantsView } from "../lib/builtinGrants";
import type { BuiltinGrantsState } from "../lib/useBuiltinGrants";
import { BuiltinGrantsSection } from "./BuiltinGrantsSection";

const view: BuiltinGrantsView = {
  agent_id: "a1",
  groups: [
    {
      key: "files",
      label: "File Permissions",
      tools: [
        { name: "read", granted: true, enabled: true },
        { name: "write", granted: false, enabled: true },
      ],
    },
  ],
  granted: ["read"],
  etag: "e1",
};

function state(): BuiltinGrantsState {
  return { view, loading: false, error: "", errorStatus: 0, busy: false, reload: vi.fn(), apply: vi.fn() };
}

describe("BuiltinGrantsSection", () => {
  it("offers changes to the owner", async () => {
    render(<BuiltinGrantsSection grants={state()} />);
    expect(screen.getByRole("button", { name: "Grant all File Permissions" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "File Permissions tools" }));
    expect(screen.getByRole("switch", { name: "read granted" })).toBeInTheDocument();
    expect(screen.queryByText(SQUAD_OWNER_ONLY_NOTE)).toBeNull();
  });

  it("shows the grants read-only, with no controls that change them", async () => {
    const grants = state();
    render(<BuiltinGrantsSection grants={grants} readOnly />);
    expect(screen.getByText(SQUAD_OWNER_ONLY_NOTE)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Grant all|Revoke all/ })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "File Permissions tools" }));
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.getByTestId("builtin-grant-tool-read")).toHaveTextContent("Granted");
    expect(screen.getByTestId("builtin-grant-tool-write")).toHaveTextContent("Not granted");
    expect(grants.apply).not.toHaveBeenCalled();
  });
});
