// S-331: jsdom tests for the grant creation forms. Locks: the collapsed
// toggle, required-field validation, scope-JSON validation, the
// auto-approved vs pending banners, the standing-grant submit body
// (incl. tool datalist from the resource snapshot), and refresh-on-create.
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  createRequest: vi.fn(),
  createGrant: vi.fn(),
  onCreated: vi.fn(),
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

import { GrantRequestForm, StandingGrantCreateForm } from "./GrantForms";

beforeEach(() => {
  env.createRequest = vi.fn().mockResolvedValue({ id: "gr1", state: "pending_owner" });
  env.createGrant = vi.fn().mockResolvedValue({
    id: "sg1", resource_id: "res1", agent_id: "ag1", tool: "deploy",
    expires_at: "2027-03-01T00:00:00Z", created_by: "u1", created_at: "2026-12-04T00:00:00Z",
  });
  env.onCreated = vi.fn();
});

describe("GrantRequestForm", () => {
  it("is collapsed until toggled, then shows resource groups and agents", async () => {
    render(<GrantRequestForm onCreated={env.onCreated} />);
    expect(screen.queryByLabelText("Requested scope JSON")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    const resource = await screen.findByLabelText("Resource") as HTMLSelectElement;
    expect(resource.querySelector("optgroup[label='Tools']")).not.toBeNull();
    expect(screen.getByText("Tool One · high tier", { selector: "option" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "worker (squad-a)" })).toBeInTheDocument();
  });

  it("requires resource and agent before submitting", async () => {
    render(<GrantRequestForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    await userEvent.click(screen.getByRole("button", { name: "Submit request" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Pick a resource and an agent.");
    expect(env.createRequest).not.toHaveBeenCalled();
  });

  it("rejects invalid scope JSON", async () => {
    render(<GrantRequestForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    await userEvent.selectOptions(screen.getByLabelText("Agent"), "ag1");
    fireEvent.change(screen.getByLabelText("Requested scope JSON"), { target: { value: "{not json}" } });
    await userEvent.click(screen.getByRole("button", { name: "Submit request" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("valid JSON");
    expect(env.createRequest).not.toHaveBeenCalled();
  });

  it("submits a pending request and reports owner review", async () => {
    render(<GrantRequestForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    await userEvent.selectOptions(screen.getByLabelText("Agent"), "ag1");
    fireEvent.change(screen.getByLabelText("Requested scope JSON"), { target: { value: '{"tools_allow":["search"]}' } });
    await userEvent.click(screen.getByRole("button", { name: "Submit request" }));
    await waitFor(() => expect(env.createRequest).toHaveBeenCalledWith("tok", {
      resource_id: "res1",
      agent_id: "ag1",
      requested_scope: { tools_allow: ["search"] },
    }));
    expect(await screen.findByRole("status")).toHaveTextContent("gr1 submitted");
    expect(env.onCreated).toHaveBeenCalled();
  });

  it("shows the auto-approved banner when the backend skips the workflow", async () => {
    env.createRequest = vi.fn().mockResolvedValue({ auto_approved: true, state: "approved" });
    render(<GrantRequestForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "Request access" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    await userEvent.selectOptions(screen.getByLabelText("Agent"), "ag1");
    await userEvent.click(screen.getByRole("button", { name: "Submit request" }));
    expect(await screen.findByRole("status")).toHaveTextContent("Auto-approved");
  });
});

describe("StandingGrantCreateForm", () => {
  it("requires resource, agent and tool", async () => {
    render(<StandingGrantCreateForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "New standing grant" }));
    await userEvent.click(screen.getByRole("button", { name: "Create standing grant" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("required");
    expect(env.createGrant).not.toHaveBeenCalled();
  });

  it("offers tool suggestions from the selected resource snapshot", async () => {
    render(<StandingGrantCreateForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "New standing grant" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    // jsdom keeps <datalist> options out of the a11y tree — assert the DOM.
    const tool = screen.getByLabelText("Tool");
    expect(tool).toHaveAttribute("list", "standing-grant-tool-suggestions");
    const names = [...document.querySelectorAll("#standing-grant-tool-suggestions option")].map((o) => o.getAttribute("value"));
    expect(names).toEqual(["deploy", "rollback"]);
  });

  it("submits with the default expiry and refreshes the list", async () => {
    render(<StandingGrantCreateForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "New standing grant" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    await userEvent.selectOptions(screen.getByLabelText("Agent"), "ag1");
    await userEvent.type(screen.getByLabelText("Tool"), "deploy");
    await userEvent.click(screen.getByRole("button", { name: "Create standing grant" }));
    await waitFor(() => {
      const [, body] = env.createGrant.mock.calls[0] as [string, Record<string, string>];
      expect(body).toMatchObject({ resource_id: "res1", agent_id: "ag1", tool: "deploy" });
      expect(body.expires_at).toBeTruthy(); // prefilled +90d default
    });
    expect(await screen.findByRole("status")).toHaveTextContent("sg1 active until 2027-03-01");
    expect(env.onCreated).toHaveBeenCalled();
  });

  it("surfaces server errors (e.g. 403 non-owner)", async () => {
    env.createGrant = vi.fn().mockRejectedValue(new Error("forbidden"));
    render(<StandingGrantCreateForm onCreated={env.onCreated} />);
    await userEvent.click(screen.getByRole("button", { name: "New standing grant" }));
    await userEvent.selectOptions(screen.getByLabelText("Resource"), "res1");
    await userEvent.selectOptions(screen.getByLabelText("Agent"), "ag1");
    await userEvent.type(screen.getByLabelText("Tool"), "deploy");
    await userEvent.click(screen.getByRole("button", { name: "Create standing grant" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("forbidden");
  });
});
