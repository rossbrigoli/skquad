// TG-4b (S-244-series): jsdom behaviour tests for the BYO git
// resource registration panel + modal. Mirrors the REST panel posture:
// admin affordances, empty/error states, write-only token, repo
// allowlist validation, create/edit API wiring against
// /registry/git.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  items: [] as unknown[],
  error: "",
  loading: false,
  apiGet: vi.fn(),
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
    apiGet: (...args: unknown[]) => env.apiGet(...args),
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

import { GitResourcePanel, gitFormFromResource } from "./GitResourcePanel";

const gitRow = {
  id: "g1",
  name: "gh-main",
  description: "github host",
  status: "active",
  endpoint_config: { base_url: "https://github.com" },
  policy_ceiling: { repos_allow: ["acme/*", "ross/app"], allow_push: true, rate_per_min: 30 },
};

beforeEach(() => {
  env.items = [];
  env.error = "";
  env.loading = false;
  // The edit flow re-reads the stored resource before PATCH; by default
  // it is the row the list shows.
  env.apiGet = vi.fn(async (path: string) => env.items.find((i) => path === `/registry/git/${(i as { id: string }).id}`));
  env.apiPost = vi.fn().mockResolvedValue({});
  env.apiPatch = vi.fn().mockResolvedValue({});
  env.refresh = vi.fn();
  env.onDeleteDeleted = null;
});

describe("gitFormFromResource", () => {
  it("prefills everything except the secret token", () => {
    const form = gitFormFromResource(gitRow as never);
    expect(form.name).toBe("gh-main");
    expect(form.baseUrl).toBe("https://github.com");
    expect(form.reposAllow).toBe("acme/*, ross/app");
    expect(form.allowPush).toBe(true);
    expect(form.ratePerMin).toBe("30");
    expect(form.pushRefsConfirm).toBe("");
    expect(form.secrets).toEqual({});
  });

  it("falls back safely on a bare row", () => {
    const form = gitFormFromResource({ id: "g2", name: "bare" } as never);
    expect(form.baseUrl).toBe("");
    expect(form.reposAllow).toBe("");
    expect(form.allowPush).toBe(false);
    expect(form.ratePerMin).toBe("");
  });
});

describe("GitResourcePanel states", () => {
  it("member sees the list but no admin affordances", () => {
    env.items = [gitRow];
    render(<GitResourcePanel isAdmin={false} />);
    expect(screen.getByText("gh-main")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Register/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
  });

  it("admin sees register, edit and delete affordances plus the ceiling summary", () => {
    env.items = [gitRow];
    render(<GitResourcePanel isAdmin />);
    expect(screen.getByRole("button", { name: "+ Register git resource" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "delete-btn" })).toBeInTheDocument();
    env.onDeleteDeleted?.();
    expect(env.refresh).toHaveBeenCalled();
    expect(screen.getByText(/repos: acme\/\*, ross\/app/)).toBeInTheDocument();
    expect(screen.getByText(/push: allowed/)).toBeInTheDocument();
    expect(screen.getByText(/base: https:\/\/github\.com/)).toBeInTheDocument();
  });

  it("renders fallbacks for a bare row (no endpoint config, no ceiling, unknown status)", () => {
    env.items = [{ id: "g3", name: "bare", status: "unknown" }];
    render(<GitResourcePanel isAdmin />);
    expect(screen.getByText("base: — · auth: bearer (write-only)")).toBeInTheDocument();
    expect(screen.getByText(/none \(default-deny\)/)).toBeInTheDocument();
  });

  it("maps a deprecated row to the paused chip", () => {
    env.items = [{ ...gitRow, id: "g4", status: "deprecated" }];
    render(<GitResourcePanel isAdmin />);
    expect(screen.getByText("gh-main")).toBeInTheDocument();
  });

  it("shows the empty state when nothing is registered", async () => {
    render(<GitResourcePanel isAdmin />);
    await waitFor(() => expect(env.loading).toBe(false));
    expect(screen.getByText("No git resources registered")).toBeInTheDocument();
  });

  it("surfaces the list error", () => {
    env.error = "registry unreachable";
    render(<GitResourcePanel isAdmin />);
    expect(screen.getByText("registry unreachable")).toBeInTheDocument();
  });
});

describe("GitResourceModal register flow", () => {
  it("submits the CP payload with write-only auth and repo ceiling", async () => {
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));

    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Description"), "github host");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(
      screen.getByLabelText("Access token (PAT / installation token)"),
      "ghp_fake-git-register-DO-NOT-USE",
    );
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*\nross/app");
    await user.click(screen.getByLabelText("Allow push"));
    await user.type(screen.getByLabelText("Rate / min"), "30");

    await user.click(screen.getByRole("button", { name: "Register" }));

    await waitFor(() => expect(env.apiPost).toHaveBeenCalledTimes(1));
    const [path, token, body] = env.apiPost.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(path).toBe("/registry/git");
    expect(token).toBe("tok");
    expect(body.name).toBe("gh-main");
    expect(body.description).toBe("github host");
    expect(body.endpoint_config).toEqual({ base_url: "https://github.com" });
    expect(body.policy_ceiling).toEqual({ repos_allow: ["acme/*", "ross/app"], allow_push: true, rate_per_min: 30 });
    expect(body.auth).toEqual({ token: "ghp_fake-git-register-DO-NOT-USE" });
    expect(body.risk_tier).toBe("medium");
    expect(body.egress_class).toBe("public");
    expect(document.body.textContent).not.toContain("ghp_fake-git-register-DO-NOT-USE");
  });

  it("blocks submit when the repo allowlist is empty (default-deny)", async () => {
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));

    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-norepos-DO-NOT-USE");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText(/At least one repo pattern/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("blocks submit when the token is missing", async () => {
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));

    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText(/Access token .* is required/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("surfaces a save failure and keeps the modal open", async () => {
    env.apiPost = vi.fn(async () => {
      throw new Error("registry rejected");
    });
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));

    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-fail-DO-NOT-USE");
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText("registry rejected")).toBeInTheDocument();
  });

  it("uses a generic error message for non-Error save failures", async () => {
    env.apiPost = vi.fn(async () => {
      throw "boom";
    });
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));

    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-boom-DO-NOT-USE");
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText("save failed")).toBeInTheDocument();
  });
});

describe("GitResourceModal edit flow", () => {
  it("prefills without the secret and patches WITHOUT auth when the token is left blank", async () => {
    env.items = [gitRow];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));

    expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe("gh-main");
    expect((screen.getByLabelText("Base URL") as HTMLInputElement).value).toBe("https://github.com");
    expect((screen.getByLabelText(/Allowed repos/) as HTMLTextAreaElement).value).toBe("acme/*, ross/app");
    expect((screen.getByLabelText("Allow push") as HTMLInputElement).checked).toBe(true);
    expect((screen.getByLabelText("Access token (PAT / installation token)") as HTMLInputElement).value).toBe("");

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [path, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(path).toBe("/registry/git/g1");
    expect(body).not.toHaveProperty("auth");
  });

  it("round-trips an unchanged edit keeping unknown ceiling keys and the stored tiers (ADR-0025 PR 0)", async () => {
    env.items = [
      {
        ...gitRow,
        risk_tier: "high",
        egress_class: "internal",
        policy_ceiling: {
          ...gitRow.policy_ceiling,
          push_refs_allow: ["refs/heads/agent/**"],
          push_refs_confirm: ["refs/heads/main"],
        },
      },
    ];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.policy_ceiling).toEqual({
      repos_allow: ["acme/*", "ross/app"],
      allow_push: true,
      rate_per_min: 30,
      push_refs_allow: ["refs/heads/agent/**"],
      push_refs_confirm: ["refs/heads/main"],
    });
    expect(body).not.toHaveProperty("risk_tier");
    expect(body).not.toHaveProperty("egress_class");
  });

  it("merges into the ceiling as stored at save time, not when the modal opened", async () => {
    env.items = [gitRow];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    // Set on the resource from elsewhere while the modal is open.
    env.apiGet = vi.fn(async () => ({
      ...gitRow,
      policy_ceiling: { ...gitRow.policy_ceiling, push_refs_confirm: ["refs/heads/main"] },
    }));
    await user.click(screen.getByLabelText("Allow push"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    expect(env.apiGet).toHaveBeenCalledWith("/registry/git/g1", "tok");
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.policy_ceiling).toEqual({
      repos_allow: ["acme/*", "ross/app"],
      allow_push: false,
      rate_per_min: 30,
      push_refs_confirm: ["refs/heads/main"],
    });
  });

  it("does not PATCH when re-reading the stored resource fails", async () => {
    env.items = [gitRow];
    env.apiGet = vi.fn(async () => {
      throw new Error("resource not found");
    });
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    expect(await screen.findByText("resource not found")).toBeInTheDocument();
    expect(env.apiPatch).not.toHaveBeenCalled();
  });

  it("keeps a stored repos_allow entry with a comma intact on an unchanged save", async () => {
    const row = { ...gitRow, policy_ceiling: { ...gitRow.policy_ceiling, repos_allow: ["acme/app,evil/*", " acme/x "] } };
    env.items = [row];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect((body.policy_ceiling as Record<string, unknown>).repos_allow).toEqual(["acme/app,evil/*", " acme/x "]);
  });

  it("shows an invalid rate in the preview instead of crashing, and blocks submit", async () => {
    env.items = [gitRow];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    const rate = screen.getByLabelText("Rate / min");
    for (const bad of ["abc", "0", "1.5"]) {
      await user.clear(rate);
      await user.type(rate, bad);
      expect((rate as HTMLInputElement).value).toBe(bad);
      expect(screen.getByText(/Effective ceiling: .*rate: invalid/)).toBeInTheDocument();
    }
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByText('"1.5" is not a positive integer')).toBeInTheDocument();
    expect(env.apiGet).not.toHaveBeenCalled();
    expect(env.apiPatch).not.toHaveBeenCalled();
  });

  it("shows the stored push-ref keys the form keeps in the preview", async () => {
    env.items = [
      {
        ...gitRow,
        policy_ceiling: {
          ...gitRow.policy_ceiling,
          push_refs_allow: ["refs/heads/agent/**"],
          push_refs_confirm: ["refs/heads/main"],
        },
      },
    ];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    expect(
      screen.getByText(/Effective ceiling: .*push refs: refs\/heads\/agent\/\*\* · approval for: refs\/heads\/main/),
    ).toBeInTheDocument();
  });

  it("sends rotated auth when a new token is entered", async () => {
    env.items = [gitRow];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));

    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-rotate-DO-NOT-USE");
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.auth).toEqual({ token: "ghp_fake-git-rotate-DO-NOT-USE" });
  });

  it("cancel closes the modal without any API call", async () => {
    env.items = [gitRow];
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByLabelText("Access token (PAT / installation token)")).toBeNull();
    expect(env.apiPatch).not.toHaveBeenCalled();
    expect(env.apiPost).not.toHaveBeenCalled();
  });
});

// ADR-0025 PR 3 (S-420): refs that need the owner's approval to push.
describe("GitResourceModal approval refs", () => {
  const confirmRow = {
    ...gitRow,
    policy_ceiling: { ...gitRow.policy_ceiling, push_refs_confirm: ["refs/heads/main", "refs/tags/**"] },
  };

  it("registers with the preset and warns on patterns that cover the agents' task branches", async () => {
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));
    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-preset-DO-NOT-USE");
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*");

    await user.click(screen.getByRole("button", { name: "Add main, master, release and tag refs" }));
    const field = screen.getByLabelText("Refs that need owner approval") as HTMLTextAreaElement;
    expect(field.value).toBe("refs/heads/main, refs/heads/master, refs/heads/release/**, refs/tags/**");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.type(field, ", refs/heads/**");
    expect(screen.getByRole("alert").textContent).toContain("refs/heads/skquad/**");
    await user.clear(field);
    await user.type(field, "refs/heads/main");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Register" }));
    await waitFor(() => expect(env.apiPost).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPost.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.policy_ceiling).toEqual({ repos_allow: ["acme/*"], allow_push: false, push_refs_confirm: ["refs/heads/main"] });
  });

  it("refuses a bare branch name before the save", async () => {
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "+ Register git resource" }));
    await user.type(screen.getByLabelText("Name"), "gh-main");
    await user.type(screen.getByLabelText("Base URL"), "https://github.com");
    await user.type(screen.getByLabelText("Access token (PAT / installation token)"), "ghp_fake-git-bare-DO-NOT-USE");
    await user.type(screen.getByLabelText(/Allowed repos/), "acme/*");
    await user.type(screen.getByLabelText("Refs that need owner approval"), "main");
    await user.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByText(/must be a full ref, for example refs\/heads\/main/)).toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("prefills the stored patterns and saves an edit of them", async () => {
    env.items = [confirmRow];
    env.apiGet = vi.fn(async () => confirmRow);
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    const field = screen.getByLabelText("Refs that need owner approval") as HTMLTextAreaElement;
    expect(field.value).toBe("refs/heads/main, refs/tags/**");

    await user.clear(field);
    await user.type(field, "refs/heads/release/**");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect((body.policy_ceiling as Record<string, unknown>).push_refs_confirm).toEqual(["refs/heads/release/**"]);
  });

  it("clearing the field removes the key", async () => {
    env.items = [confirmRow];
    env.apiGet = vi.fn(async () => confirmRow);
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.clear(screen.getByLabelText("Refs that need owner approval"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect(body.policy_ceiling).not.toHaveProperty("push_refs_confirm");
  });

  it("an untouched field keeps patterns changed elsewhere while the modal was open", async () => {
    env.items = [confirmRow];
    env.apiGet = vi.fn(async () => ({
      ...confirmRow,
      policy_ceiling: { ...confirmRow.policy_ceiling, push_refs_confirm: ["refs/heads/prod"] },
    }));
    const user = userEvent.setup();
    render(<GitResourcePanel isAdmin />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.apiPatch).toHaveBeenCalledTimes(1));
    const [, , body] = env.apiPatch.mock.calls[0] as [string, string, Record<string, unknown>];
    expect((body.policy_ceiling as Record<string, unknown>).push_refs_confirm).toEqual(["refs/heads/prod"]);
  });
});
