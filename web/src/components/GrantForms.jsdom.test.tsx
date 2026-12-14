// S-331: jsdom tests for the grant creation forms. Locks: required-field
// validation, scope-JSON validation, the auto-approved vs pending notes,
// the standing-grant submit body (incl. tool datalist from the resource
// snapshot), and the created callback. S-426: both forms are dialogs.
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  createRequest: vi.fn(),
  createGrant: vi.fn(),
  onCreated: vi.fn(),
  onClose: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1", role: "member" } }),
}));

vi.mock("../lib/grantPickers", () => ({
  useGrantPickers: () => ({
    resources: [
      { id: "res1", name: "Tool One", category: "Tools", riskTier: "high", tools: ["deploy", "rollback"] },
      { id: "res2", name: "Repo Two", category: "Git repos", riskTier: undefined, tools: [] },
    ],
    agents: [{ id: "ag1", name: "worker", squadName: "squad-a" }],
    loading: false,
    error: "",
  }),
}));

vi.mock("../lib/grantsApi", () => ({
  createGrantRequest: (...args: unknown[]) => env.createRequest(...args),
  createStandingGrant: (...args: unknown[]) => env.createGrant(...args),
}));

import { GrantRequestModal, StandingGrantModal } from "./GrantForms";
import { chooseOption, optionLabels } from "../test/select";

beforeEach(() => {
  env.createRequest = vi.fn().mockResolvedValue({ id: "gr1", state: "pending_owner" });
  env.createGrant = vi.fn().mockResolvedValue({
    id: "sg1", resource_id: "res1", agent_id: "ag1", tool: "deploy",
    expires_at: "2027-03-01T00:00:00Z", created_by: "u1", created_at: "2026-12-04T00:00:00Z",
  });
  env.onCreated = vi.fn();
  env.onClose = vi.fn();
});

const openRequest = () => render(<GrantRequestModal onClose={env.onClose} onCreated={env.onCreated} />);
const openGrant = () => render(<StandingGrantModal onClose={env.onClose} onCreated={env.onCreated} />);

describe("GrantRequestModal", () => {
  it("is a dialog with resource groups and agents", async () => {
    openRequest();
    expect(screen.getByRole("dialog", { name: "Request access" })).toBeInTheDocument();
    const resource = await screen.findByLabelText("Resource");
    await userEvent.click(resource);
    expect(screen.getByText("Tools", { selector: ".select-group" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Tool One · high tier" })).toBeInTheDocument();
    await userEvent.click(resource);
    expect(await optionLabels(screen.getByLabelText("Agent"))).toContain("worker (squad-a)");
  });

  it("requires resource and agent before submitting", async () => {
    openRequest();
    await userEvent.click(screen.getByRole("button", { name: "Send request" }));
    expect(await screen.findByText("Pick a resource and an agent.")).toBeInTheDocument();
    expect(env.createRequest).not.toHaveBeenCalled();
  });

  it("rejects invalid scope JSON", async () => {
    openRequest();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    await chooseOption(screen.getByLabelText("Agent"), "ag1");
    fireEvent.change(screen.getByLabelText("Requested scope JSON"), { target: { value: "{not json}" } });
    await userEvent.click(screen.getByRole("button", { name: "Send request" }));
    expect(await screen.findByText(/valid JSON/)).toBeInTheDocument();
    expect(env.createRequest).not.toHaveBeenCalled();
  });

  it("submits a pending request and reports owner review", async () => {
    openRequest();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    await chooseOption(screen.getByLabelText("Agent"), "ag1");
    fireEvent.change(screen.getByLabelText("Requested scope JSON"), { target: { value: '{"tools_allow":["search"]}' } });
    await userEvent.click(screen.getByRole("button", { name: "Send request" }));
    await waitFor(() =>
      expect(env.createRequest).toHaveBeenCalledWith("tok", {
        resource_id: "res1",
        agent_id: "ag1",
        requested_scope: { tools_allow: ["search"] },
      }),
    );
    await waitFor(() => expect(env.onCreated).toHaveBeenCalledWith(expect.stringContaining("owner's decision")));
  });

  it("reports an automatic approval when the backend skips the workflow", async () => {
    env.createRequest = vi.fn().mockResolvedValue({ auto_approved: true, state: "approved" });
    openRequest();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    await chooseOption(screen.getByLabelText("Agent"), "ag1");
    await userEvent.click(screen.getByRole("button", { name: "Send request" }));
    await waitFor(() => expect(env.onCreated).toHaveBeenCalledWith(expect.stringContaining("approved automatically")));
  });

  it("Cancel closes without sending", async () => {
    openRequest();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(env.onClose).toHaveBeenCalled();
    expect(env.createRequest).not.toHaveBeenCalled();
  });
});

describe("StandingGrantModal", () => {
  it("requires resource, agent and tool", async () => {
    openGrant();
    await userEvent.click(screen.getByRole("button", { name: "Create grant" }));
    expect(await screen.findByText(/required/)).toBeInTheDocument();
    expect(env.createGrant).not.toHaveBeenCalled();
  });

  it("offers tool suggestions from the selected resource snapshot", async () => {
    openGrant();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    // jsdom keeps <datalist> options out of the a11y tree — assert the DOM.
    const tool = screen.getByLabelText("Tool");
    expect(tool).toHaveAttribute("list", "standing-grant-tool-suggestions");
    const names = [...document.querySelectorAll("#standing-grant-tool-suggestions option")].map((o) => o.getAttribute("value"));
    expect(names).toEqual(["deploy", "rollback"]);
  });

  it("submits with the default expiry and reports the end date", async () => {
    openGrant();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    await chooseOption(screen.getByLabelText("Agent"), "ag1");
    await userEvent.type(screen.getByLabelText("Tool"), "deploy");
    await userEvent.click(screen.getByRole("button", { name: "Create grant" }));
    await waitFor(() => {
      const [, body] = env.createGrant.mock.calls[0] as [string, Record<string, string>];
      expect(body).toMatchObject({ resource_id: "res1", agent_id: "ag1", tool: "deploy" });
      expect(body.expires_at).toBeTruthy(); // prefilled +90d default
    });
    await waitFor(() => expect(env.onCreated).toHaveBeenCalledWith("Standing grant active until 2027-03-01."));
  });

  it("surfaces server errors (e.g. 403 non-owner)", async () => {
    env.createGrant = vi.fn().mockRejectedValue(new Error("forbidden"));
    openGrant();
    await chooseOption(screen.getByLabelText("Resource"), "res1");
    await chooseOption(screen.getByLabelText("Agent"), "ag1");
    await userEvent.type(screen.getByLabelText("Tool"), "deploy");
    await userEvent.click(screen.getByRole("button", { name: "Create grant" }));
    expect(await screen.findByText("forbidden")).toBeInTheDocument();
    expect(env.onCreated).not.toHaveBeenCalled();
  });
});
