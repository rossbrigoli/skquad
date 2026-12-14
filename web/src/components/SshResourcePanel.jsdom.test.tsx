// S-349 (UI-2): jsdom behaviour tests for the BYO ssh resource panel +
// modal. Mirrors the git panel posture: admin affordances, empty/error
// states, write-only static key, default-deny host validation, and
// create/edit API wiring against /registry/ssh.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  items: [] as unknown[],
  error: "",
  loading: false,
  apiPost: vi.fn(),
  apiPatch: vi.fn(),
  refresh: vi.fn(),
  onDeleteDeleted: null as null | (() => void),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1" }, logout: vi.fn() }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({ data: env.items, loading: env.loading, error: env.error, refresh: env.refresh }),
}));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return {
    ...mod,
    apiPost: (...args: unknown[]) => env.apiPost(...args),
    apiPatch: (...args: unknown[]) => env.apiPatch(...args),
  };
});

vi.mock("./DeleteResourceButton", () => ({
  DeleteResourceButton: ({ onDeleted }: { onDeleted: () => void }) => {
    env.onDeleteDeleted = onDeleted;
    return <button type="button" onClick={onDeleted}>delete-btn</button>;
  },
}));

import { SshResourcePanel, sshFormFromResource } from "./SshResourcePanel";
import { chooseOption } from "../test/select";

const sshRow = {
  id: "s1",
  name: "prod-hosts",
  description: "prod fleet",
  status: "active",
  endpoint_config: { ssh_user: "sre", port: 2222, known_hosts: "prod-web-1 ssh-ed25519 AAAAfake", auth_mode: "ca" },
  policy_ceiling: { hosts_allow: ["prod-web-*", "prod-db-1"], cert_ttl_minutes: 30 },
};

beforeEach(() => {
  env.items = [];
  env.error = "";
  env.loading = false;
  env.apiPost = vi.fn().mockResolvedValue({});
  env.apiPatch = vi.fn().mockResolvedValue({});
  env.refresh = vi.fn();
  env.onDeleteDeleted = null;
});

describe("sshFormFromResource", () => {
  it("prefills everything except the secret key", () => {
    const f = sshFormFromResource(sshRow as never);
    expect(f.name).toBe("prod-hosts");
    expect(f.sshUser).toBe("sre");
    expect(f.port).toBe("2222");
    expect(f.knownHosts).toBe("prod-web-1 ssh-ed25519 AAAAfake");
    expect(f.authMode).toBe("ca");
    expect(f.hostsAllow).toBe("prod-web-*, prod-db-1");
    expect(f.certTtl).toBe("30");
    expect(f.secrets).toEqual({});
  });

  it("falls back safely on a bare row", () => {
    const f = sshFormFromResource({ id: "s2", name: "bare" } as never);
    expect(f.sshUser).toBe("");
    expect(f.authMode).toBe("ca");
    expect(f.hostsAllow).toBe("");
  });
});

describe("SshResourcePanel states", () => {
  it("member sees the list but no admin affordances", () => {
    env.items = [sshRow];
    render(<SshResourcePanel isAdmin={false} />);
    expect(screen.getByText("prod-hosts")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Register/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
  });

  it("admin sees register/edit/delete plus the ceiling + endpoint summary", () => {
    env.items = [sshRow];
    render(<SshResourcePanel isAdmin />);
    expect(screen.getByRole("button", { name: "+ Register ssh resource" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "delete-btn" })).toBeInTheDocument();
    env.onDeleteDeleted?.();
    expect(env.refresh).toHaveBeenCalled();
    expect(screen.getByText(/hosts: prod-web-\*, prod-db-1/)).toBeInTheDocument();
    expect(screen.getByText(/cert TTL 30m/)).toBeInTheDocument();
    expect(screen.getByText(/user: sre · port: 2222 · auth: CA certs/)).toBeInTheDocument();
  });

  it("labels a static_key row as write-only custody", () => {
    env.items = [{ ...sshRow, id: "s3", endpoint_config: { ...sshRow.endpoint_config, auth_mode: "static_key" } }];
    render(<SshResourcePanel isAdmin />);
    expect(screen.getByText(/auth: static key \(write-only\)/)).toBeInTheDocument();
  });

  it("renders fallbacks for a bare row", () => {
    env.items = [{ id: "s4", name: "bare", status: "unknown" }];
    render(<SshResourcePanel isAdmin />);
    expect(screen.getByText("user: — · port: 22 · auth: CA certs")).toBeInTheDocument();
    expect(screen.getByText(/none \(default-deny\)/)).toBeInTheDocument();
  });

  it("shows the empty state when nothing is registered", async () => {
    render(<SshResourcePanel isAdmin />);
    await waitFor(() => expect(env.loading).toBe(false));
    expect(screen.getByText("No ssh resources registered")).toBeInTheDocument();
  });

  it("surfaces the list error", () => {
    env.error = "registry unreachable";
    render(<SshResourcePanel isAdmin />);
    expect(screen.getByText("registry unreachable")).toBeInTheDocument();
  });
});

describe("SshResourceModal register flow", () => {
  it("submits the CP payload for CA mode without any auth", async () => {
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register ssh resource" }));

    await user.type(screen.getByLabelText("Name"), "prod-hosts");
    await user.type(screen.getByLabelText("Description"), "prod fleet");
    await user.type(screen.getByLabelText("SSH user"), "sre");
    await user.type(screen.getByLabelText("Known hosts (mandatory — host-key verification is never skipped)"), "prod-web-1 ssh-ed25519 AAAAfake");
    await user.type(screen.getByLabelText(/Allowed hosts/), "prod-web-*\nprod-db-1");

    await user.click(screen.getByRole("button", { name: "Register" }));

    await waitFor(() => expect(env.apiPost).toHaveBeenCalledTimes(1));
    const [path, token, body] = env.apiPost.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(path).toBe("/registry/ssh");
    expect(token).toBe("tok");
    expect(body.name).toBe("prod-hosts");
    expect(body.endpoint_config).toEqual({
      ssh_user: "sre",
      known_hosts: "prod-web-1 ssh-ed25519 AAAAfake",
      auth_mode: "ca",
    });
    expect(body.policy_ceiling).toEqual({ hosts_allow: ["prod-web-*", "prod-db-1"] });
    expect(body.risk_tier).toBe("high");
    expect(body).not.toHaveProperty("auth");
  });

  it("shows the static-key field only in static_key mode and sends it write-only", async () => {
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register ssh resource" }));

    expect(screen.queryByLabelText(/Static private key/)).not.toBeInTheDocument();
    await chooseOption(screen.getByLabelText("Auth mode"), "static_key");
    expect(screen.getByLabelText(/Static private key/)).toBeInTheDocument();

    await user.type(screen.getByLabelText("Name"), "prod-hosts");
    await user.type(screen.getByLabelText("SSH user"), "sre");
    await user.type(screen.getByLabelText(/Known hosts/), "prod-web-1 ssh-ed25519 AAAAfake");
    await user.type(screen.getByLabelText(/Allowed hosts/), "prod-*");
    await user.type(screen.getByLabelText(/Static private key/), "-----FAKE SSH KEY-----");
    await user.click(screen.getByRole("button", { name: "Register" }));

    await waitFor(() => expect(env.apiPost).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPost.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.auth).toEqual({ private_key_pem: "-----FAKE SSH KEY-----" });
    expect(body.endpoint_config).toMatchObject({ auth_mode: "static_key" });
  });

  it("blocks submit when the host allowlist is empty (default-deny)", async () => {
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register ssh resource" }));

    await user.type(screen.getByLabelText("Name"), "prod-hosts");
    await user.type(screen.getByLabelText("SSH user"), "sre");
    await user.type(screen.getByLabelText(/Known hosts/), "prod-web-1 ssh-ed25519 AAAAfake");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText(/At least one host pattern/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("blocks submit when known_hosts is missing", async () => {
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register ssh resource" }));

    await user.type(screen.getByLabelText("Name"), "prod-hosts");
    await user.type(screen.getByLabelText("SSH user"), "sre");
    await user.type(screen.getByLabelText(/Allowed hosts/), "prod-*");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText(/known_hosts is required/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("surfaces a save failure and keeps the modal open", async () => {
    env.apiPost = vi.fn(async () => {
      throw new Error("registry rejected");
    });
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register ssh resource" }));

    await user.type(screen.getByLabelText("Name"), "prod-hosts");
    await user.type(screen.getByLabelText("SSH user"), "sre");
    await user.type(screen.getByLabelText(/Known hosts/), "prod-web-1 ssh-ed25519 AAAAfake");
    await user.type(screen.getByLabelText(/Allowed hosts/), "prod-*");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText("registry rejected")).toBeInTheDocument();
  });
});

describe("SshResourceModal edit flow", () => {
  it("prefills without the key and patches WITHOUT auth when the key is left blank", async () => {
    env.items = [{ ...sshRow, endpoint_config: { ...sshRow.endpoint_config, auth_mode: "static_key" } }];
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));

    expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe("prod-hosts");
    expect((screen.getByLabelText("SSH user") as HTMLInputElement).value).toBe("sre");
    expect((screen.getByLabelText(/Allowed hosts/) as HTMLTextAreaElement).value).toBe("prod-web-*, prod-db-1");
    expect((screen.getByLabelText(/Static private key/) as HTMLTextAreaElement).value).toBe("");

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [path, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(path).toBe("/registry/ssh/s1");
    expect(body).not.toHaveProperty("auth");
  });

  it("sends a rotated key when one is entered", async () => {
    env.items = [{ ...sshRow, endpoint_config: { ...sshRow.endpoint_config, auth_mode: "static_key" } }];
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));

    await user.type(screen.getByLabelText(/Static private key/), "-----ROTATED FAKE-----");
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.auth).toEqual({ private_key_pem: "-----ROTATED FAKE-----" });
  });

  it("cancel closes the modal without any API call", async () => {
    env.items = [sshRow];
    const user = userEvent.setup();
    render(<SshResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByLabelText("SSH user")).toBeNull();
    expect(env.apiPatch).not.toHaveBeenCalled();
    expect(env.apiPost).not.toHaveBeenCalled();
  });
});
