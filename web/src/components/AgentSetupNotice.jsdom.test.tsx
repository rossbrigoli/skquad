import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Agent } from "../lib/api";
import { AgentSetupNotice } from "./AgentSetupNotice";

const env = vi.hoisted(() => ({
  get: vi.fn(),
  patch: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  changed: vi.fn(),
  refresh: vi.fn(),
  data: {} as Record<string, unknown>,
}));

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
}));
vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", user: { id: "u1", name: "Sam", role: "platform_admin" } }),
}));
vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => ({ data: env.data[path], loading: false, error: "", refreshAsync: env.refresh }),
}));
vi.mock("../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/api")>()),
  apiGet: env.get,
  apiPatch: env.patch,
  apiPost: env.post,
  apiPut: env.put,
}));

const agent: Agent = { id: "a1", squad_id: "s1", name: "Reviewer" };
const model = { id: "m1", model_name: "example", provider_id: "p1", status: "active" };
const bound = { ...agent, ai_model_id: model.id };

beforeEach(() => {
  vi.resetAllMocks();
  window.history.replaceState(null, "", "/squads/s1/agents/a1");
  env.data = { "/models/me": [model] };
  env.patch.mockResolvedValue(bound);
});

describe("AgentSetupNotice", () => {
  it("lets a squad owner choose a granted model and provisions the missing identity", async () => {
    const user = userEvent.setup();
    render(<AgentSetupNotice agent={agent} isOwner onChanged={env.changed} />);
    await user.click(screen.getByRole("button", { name: "Connect AI" }));
    expect(env.patch).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Use model" }));
    await waitFor(() => expect(env.changed).toHaveBeenCalledOnce());
    expect(env.patch).toHaveBeenCalledWith("/agents/a1", "tok", { ai_model_id: "m1", fallback_ai_model_id: "" });
    expect(env.post).toHaveBeenCalledWith("/agents/a1/identity", "tok", {});
    expect(env.put).not.toHaveBeenCalled();
    expect(screen.queryByText("Setup needed")).not.toBeInTheDocument();
  });

  it("uses the setup deep link, keeps other query parameters and never rotates an existing identity", async () => {
    window.history.replaceState(null, "", "?connectModel=1&view=chat");
    const existing = { ...agent, identity_id: "identity" };
    env.patch.mockResolvedValue({ ...bound, identity_id: existing.identity_id });
    render(<AgentSetupNotice agent={existing} isOwner onChanged={env.changed} />);
    expect(screen.getByRole("dialog", { name: "Connect AI" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Use model" }));
    expect(env.changed).toHaveBeenCalledOnce();
    expect(env.post).not.toHaveBeenCalled();
    expect(window.location.search).toBe("?view=chat");
  });

  it("offers guidance only for visitors, including admins without ownership", () => {
    window.history.replaceState(null, "", "?connectModel=1");
    render(<AgentSetupNotice agent={agent} isOwner={false} onChanged={env.changed} />);
    expect(screen.getByText(/Ask the squad owner/)).toBeInTheDocument();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("leaves the picker open on a rejected binding without provisioning", async () => {
    env.patch.mockRejectedValueOnce(new Error("Model access revoked"));
    render(<AgentSetupNotice agent={agent} isOwner onChanged={env.changed} />);
    await userEvent.click(screen.getByRole("button", { name: "Connect AI" }));
    await userEvent.click(screen.getByRole("button", { name: "Use model" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Model access revoked");
    expect(screen.getByRole("button", { name: "Use model" })).toBeEnabled();
    expect(env.post).not.toHaveBeenCalled();
  });

  it("keeps a saved model when provisioning fails and retries only the missing identity", async () => {
    env.post.mockRejectedValueOnce(new Error("Gateway unavailable"));
    env.get.mockResolvedValue(bound);
    render(<AgentSetupNotice agent={agent} isOwner onChanged={env.changed} />);
    await userEvent.click(screen.getByRole("button", { name: "Connect AI" }));
    await userEvent.click(screen.getByRole("button", { name: "Use model" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Gateway unavailable");
    expect(env.changed).toHaveBeenCalledOnce();
    await userEvent.click(screen.getByRole("button", { name: "Retry setup" }));
    expect(env.get).toHaveBeenCalledWith("/agents/a1", "tok");
    expect(env.patch).toHaveBeenCalledOnce();
    expect(env.post).toHaveBeenCalledTimes(2);
    expect(env.changed).toHaveBeenCalledTimes(2);
  });

  it("does not create a second identity if another request already finished setup", async () => {
    env.get.mockResolvedValue({ ...bound, identity_id: "identity" });
    render(<AgentSetupNotice agent={bound} isOwner onChanged={env.changed} />);
    await userEvent.click(screen.getByRole("button", { name: "Finish setup" }));
    expect(env.changed).toHaveBeenCalledOnce();
    expect(env.patch).not.toHaveBeenCalled();
    expect(env.post).not.toHaveBeenCalled();
  });

  it("keeps new grants if binding fails, then connects the model on retry", async () => {
    env.data["/models/me"] = [];
    env.data["/registry/ai-providers"] = [{ id: "p1", name: "local", status: "active" }];
    env.data["/ai-models?status=active"] = [model];
    env.get.mockResolvedValueOnce([]).mockResolvedValueOnce([model]);
    env.patch.mockRejectedValueOnce(new Error("Try again"));
    env.refresh.mockImplementation(() => { env.data["/models/me"] = [model]; });
    render(<AgentSetupNotice agent={agent} isOwner onChanged={env.changed} />);
    await userEvent.click(screen.getByRole("button", { name: "Connect AI" }));
    expect(env.put).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole("button", { name: "Grant access and use model" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Try again");
    await userEvent.click(await screen.findByRole("button", { name: "Use model" }));
    expect(env.put).toHaveBeenCalledWith("/users/u1/models", "tok", { model_ids: ["m1"] });
    expect(env.put).toHaveBeenCalledOnce();
    expect(env.patch).toHaveBeenCalledTimes(2);
    expect(env.post).toHaveBeenCalledOnce();
    expect(env.changed).toHaveBeenCalledTimes(2);
  });
});
