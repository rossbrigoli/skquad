// S-416: the Add MCP server dialog. Fake token values only.
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({ apiPost: vi.fn() }));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return { ...mod, apiPost: (...args: unknown[]) => env.apiPost(...args) };
});
vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "dev", authed: true, user: { id: "u1", role: "platform_admin" } }),
}));

import { McpServerModal } from "./McpServerModal";
import { chooseOption } from "../test/select";

beforeEach(() => {
  env.apiPost = vi.fn(async () => ({ id: "m9", name: "linear" }));
});

async function fillRequired(user: ReturnType<typeof userEvent.setup>) {
  await user.type(screen.getByLabelText("Name"), "linear");
  await user.type(screen.getByLabelText("Server URL"), "https://mcp.example.com/mcp");
  await user.type(screen.getByLabelText("Access token"), "tok-fake");
}

describe("McpServerModal", () => {
  it("keeps Add server off until name, URL and token are filled", async () => {
    const user = userEvent.setup();
    render(<McpServerModal onClose={vi.fn()} onSaved={vi.fn()} />);
    expect(screen.getByRole("dialog", { name: "Add MCP server" })).toBeInTheDocument();
    const submit = screen.getByRole("button", { name: "Add server" });
    expect(submit).toBeDisabled();
    await fillRequired(user);
    expect(submit).toBeEnabled();
    expect(screen.getByLabelText("Access token")).toHaveAttribute("type", "password");
  });

  it("posts the server and hands back the created row", async () => {
    const user = userEvent.setup();
    const onSaved = vi.fn();
    render(<McpServerModal onClose={vi.fn()} onSaved={onSaved} />);
    await fillRequired(user);
    await chooseOption(screen.getByLabelText("Network"), "internal");
    await user.click(screen.getByRole("button", { name: "Add server" }));
    expect(env.apiPost).toHaveBeenCalledWith(
      "/registry/mcp",
      "tok",
      expect.objectContaining({
        name: "linear",
        endpoint_config: { url: "https://mcp.example.com/mcp", auth_kind: "bearer" },
        auth: { token: "tok-fake" },
        egress_class: "internal",
      }),
    );
    expect(onSaved).toHaveBeenCalledWith({ id: "m9", name: "linear" });
  });

  it("folds the optional limits until asked", async () => {
    const user = userEvent.setup();
    render(<McpServerModal onClose={vi.fn()} onSaved={vi.fn()} />);
    const toggle = screen.getByRole("button", { name: /Limits and billing/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByLabelText("Allow these tools now")).not.toBeInTheDocument();
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByLabelText("Allow these tools now")).toBeInTheDocument();
    expect(screen.queryByLabelText("Price per call (USD)")).not.toBeInTheDocument();
    await user.click(screen.getByLabelText("Charge per call"));
    expect(screen.getByLabelText("Price per call (USD)")).toBeInTheDocument();
  });

  it("shows the control plane's error and keeps the dialog open", async () => {
    const user = userEvent.setup();
    env.apiPost = vi.fn(async () => {
      throw new Error("the MCP server could not be reached");
    });
    const onSaved = vi.fn();
    render(<McpServerModal onClose={vi.fn()} onSaved={onSaved} />);
    await fillRequired(user);
    await user.click(screen.getByRole("button", { name: "Add server" }));
    expect(await screen.findByText("the MCP server could not be reached")).toBeInTheDocument();
    expect(onSaved).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Add server" })).toBeEnabled();
  });

  it("explains a bad URL before sending", async () => {
    const user = userEvent.setup();
    render(<McpServerModal onClose={vi.fn()} onSaved={vi.fn()} />);
    await user.type(screen.getByLabelText("Name"), "linear");
    await user.type(screen.getByLabelText("Server URL"), "mcp.example.com");
    await user.type(screen.getByLabelText("Access token"), "tok-fake");
    await user.click(screen.getByRole("button", { name: "Add server" }));
    expect(screen.getByText(/full address/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });
});
