// S-189: jsdom behaviour tests for the merged Platform settings tab.
// The lib/platformSettings diff/merge logic is real here (unit-tested in
// its own suite); the transport (apiGet/apiPut) is mocked so we can lock
// the WIRE contract: one PUT carrying ONLY the changed keys, the
// post-save confirmation text, load/save error surfacing, and the
// dirty-state gating of the single Save button.
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => {
  // Hoisted with the mock factory: the component imports ApiError from
  // lib/api and our mock must expose a real class for `instanceof`.
  class FakeApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  }
  return {
    token: "tok",
    mode: "token" as string,
    loadResponse: null as Record<string, unknown> | null,
    loadError: null as Error | null,
    putCalls: [] as { path: string; token: string; body: unknown }[],
    putError: null as Error | null,
    postCalls: [] as { path: string; token: string; body: unknown }[],
    postResponse: null as Record<string, unknown> | null,
    postError: null as Error | null,
    postGate: null as Promise<void> | null,
    FakeApiError,
  };
});

const FakeApiError = env.FakeApiError;

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: env.token, mode: env.mode }),
}));

vi.mock("../lib/api", () => ({
  ApiError: env.FakeApiError,
  apiGet: async (path: string, token: string) => {
    if (env.loadError) throw env.loadError;
    void path;
    void token;
    return env.loadResponse ?? {};
  },
  apiPut: async (path: string, token: string, body: unknown) => {
    env.putCalls.push({ path, token, body });
    if (env.putError) throw env.putError;
    return body;
  },
  apiPost: async (path: string, token: string, body: unknown) => {
    env.postCalls.push({ path, token, body });
    if (env.postGate) await env.postGate;
    if (env.postError) throw env.postError;
    return env.postResponse ?? {};
  },
}));

import { PlatformSettingsTab } from "./PlatformSettingsTab";
import { chooseOption, selectedValue } from "../test/select";

beforeEach(() => {
  env.token = "tok";
  env.mode = "token";
  env.loadResponse = { idle_scale_to_zero_minutes: 20, embedder_runtime: "cuda" };
  env.loadError = null;
  env.putCalls = [];
  env.putError = null;
  env.postCalls = [];
  env.postResponse = null;
  env.postError = null;
  env.postGate = null;
});

async function mount() {
  render(<PlatformSettingsTab />);
  await screen.findByText("Current platform setting: 20 minute(s).");
}

describe("PlatformSettingsTab load", () => {
  it("starts disabled and shows current values once loaded", async () => {
    render(<PlatformSettingsTab />);
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    await screen.findByText("Current platform setting: 20 minute(s).");
    expect(screen.getByLabelText("Scale to zero after minutes of inactivity")).toHaveValue("20");
    expect(selectedValue(screen.getByLabelText("Embedder compute runtime"))).toBe("cuda");
    expect(screen.getByText("Current platform setting: CUDA (NVIDIA).")).toBeInTheDocument();
    // Clean form → Save stays disabled.
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it("missing keys fall back to platform defaults", async () => {
    env.loadResponse = {};
    render(<PlatformSettingsTab />);
    await screen.findByText("Current platform setting: 15 minute(s).");
    expect(selectedValue(screen.getByLabelText("Embedder compute runtime"))).toBe("auto");
  });

  it("load failure surfaces a role=alert error", async () => {
    env.loadError = new Error("boom");
    render(<PlatformSettingsTab />);
    // S-353: the drift panel fetches independently and may render its
    // own alert from the same failing transport mock — scope the check
    // to the tab's settings-load alert.
    const alerts = await screen.findAllByRole("alert");
    expect(alerts.some((el) => el.textContent?.includes("Load failed: boom"))).toBe(true);
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it("oidc mode sends the empty bearer token (cookie session)", async () => {
    env.mode = "oidc";
    // Re-mock capture isn't possible post-import; assert via the PUT path instead.
    env.loadResponse = { idle_scale_to_zero_minutes: 5, embedder_runtime: "cpu" };
    render(<PlatformSettingsTab />);
    await screen.findByText("Current platform setting: 5 minute(s).");
    await userEvent.clear(screen.getByLabelText("Scale to zero after minutes of inactivity"));
    await userEvent.type(screen.getByLabelText("Scale to zero after minutes of inactivity"), "7");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    const seenToken = env.putCalls[0].token;
    expect(seenToken).toBe("");
  });
});

describe("PlatformSettingsTab save", () => {
  it("sends ONE PUT with only the changed idle minutes and confirms", async () => {
    await mount();
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "30");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    expect(env.putCalls[0].path).toBe("/admin/settings");
    expect(env.putCalls[0].body).toEqual({ idle_scale_to_zero_minutes: 30 });
    expect(screen.getByText("Saved: agents scale to zero after 30 minute(s) without activity.")).toBeInTheDocument();
    expect(screen.queryByText("Unsaved changes")).not.toBeInTheDocument();
  });

  it("runtime change to auto confirms with the detection wording", async () => {
    await mount();
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "auto");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    expect(env.putCalls[0].body).toEqual({ embedder_runtime: "auto" });
    expect(screen.getByText(/whatever GPU it detects/)).toBeInTheDocument();
  });

  it("explicit runtime change confirms with the runtime name", async () => {
    await mount();
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "vulkan");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    expect(env.putCalls[0].body).toEqual({ embedder_runtime: "vulkan" });
    expect(screen.getByText("Saved: the embedder rolls onto the VULKAN runtime.")).toBeInTheDocument();
  });

  it("both changes ride the same PUT", async () => {
    await mount();
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "45");
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "cpu");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    expect(env.putCalls[0].body).toEqual({ idle_scale_to_zero_minutes: 45, embedder_runtime: "cpu" });
  });

  it("save failure surfaces the ApiError message", async () => {
    await mount();
    env.putError = new FakeApiError(500, "kaboom");
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "60");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Save failed: kaboom");
  });

  it("non-ApiError save failure gets the generic message", async () => {
    await mount();
    env.putError = new TypeError("network went away");
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "90");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Save failed.");
  });

  it("out-of-range minutes blocks submit with the validation error", async () => {
    await mount();
    // Make the form dirty via runtime so Save is enabled while minutes are invalid.
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "cpu");
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "999");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Must be between 1 and 240 minutes.");
    // Nothing was PUT — validation stopped the request.
    expect(env.putCalls).toHaveLength(0);
  });

  it("typing clears a stale error and note", async () => {
    await mount();
    env.putError = new FakeApiError(500, "kaboom");
    const input = screen.getByLabelText("Scale to zero after minutes of inactivity");
    await userEvent.clear(input);
    await userEvent.type(input, "60");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("alert");
    env.putError = null;
    await userEvent.type(input, "5");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

// S-287: agent pod resources fields on the Platform tab.
describe("PlatformSettingsTab agent pod resources", () => {
  it("shows the four resource inputs with loaded values and defaults", async () => {
    env.loadResponse = {
      agent_resources: { cpu_request: "250m", cpu_limit: "1", memory_request: "256Mi", memory_limit: "1Gi" },
    };
    render(<PlatformSettingsTab />);
    await screen.findByText(/Current platform setting: 250m \/ 1 CPU/);
    expect(screen.getByLabelText("Agent pod CPU request")).toHaveValue("250m");
    expect(screen.getByLabelText("Agent pod CPU limit")).toHaveValue("1");
    expect(screen.getByLabelText("Agent pod memory request")).toHaveValue("256Mi");
    expect(screen.getByLabelText("Agent pod memory limit")).toHaveValue("1Gi");
  });

  it("missing agent_resources fall back to the built-in defaults", async () => {
    env.loadResponse = {};
    render(<PlatformSettingsTab />);
    await screen.findByText("Current platform setting: 15 minute(s).");
    expect(screen.getByLabelText("Agent pod CPU request")).toHaveValue("100m");
    expect(screen.getByLabelText("Agent pod CPU limit")).toHaveValue("500m");
    expect(screen.getByLabelText("Agent pod memory request")).toHaveValue("128Mi");
    expect(screen.getByLabelText("Agent pod memory limit")).toHaveValue("512Mi");
  });

  it("a resource edit sends one PUT with only the agent_resources block and confirms", async () => {
    await mount();
    const input = screen.getByLabelText("Agent pod CPU limit");
    await userEvent.clear(input);
    await userEvent.type(input, "750m");
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(env.putCalls).toHaveLength(1));
    expect(env.putCalls[0].body).toEqual({
      agent_resources: {
        cpu_request: "100m",
        cpu_limit: "750m",
        memory_request: "128Mi",
        memory_limit: "512Mi",
      },
    });
    expect(screen.getByText(/agent pods get 100m CPU request \/ 750m limit/)).toBeInTheDocument();
  });

  it("request over limit blocks submit with a validation error", async () => {
    await mount();
    // Dirty the form with a valid change so Save is enabled, then make
    // the resources invalid (invalid-only changes keep Save disabled,
    // same pattern as the out-of-range minutes test above).
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "cpu");
    const req = screen.getByLabelText("Agent pod CPU request");
    await userEvent.clear(req);
    await userEvent.type(req, "2");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CPU request must not exceed CPU limit.");
    expect(env.putCalls).toHaveLength(0);
  });

  it("a malformed quantity blocks submit", async () => {
    await mount();
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "cpu");
    const mem = screen.getByLabelText("Agent pod memory limit");
    await userEvent.clear(mem);
    await userEvent.type(mem, "512MB");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Memory limit must be a Kubernetes memory quantity");
    expect(env.putCalls).toHaveLength(0);
  });

  it("clearing a required field blocks submit", async () => {
    await mount();
    await chooseOption(screen.getByLabelText("Embedder compute runtime"), "cpu");
    const memReq = screen.getByLabelText("Agent pod memory request");
    await userEvent.clear(memReq);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Memory request is required.");
    expect(env.putCalls).toHaveLength(0);
  });
});

// S-351: gateway convergence buttons — wire contract (POST path + token),
// success summaries, failure alerts, and in-flight disabled state.
describe("PlatformSettingsTab gateway reconcile", () => {
  it("keys button POSTs the keys endpoint with the token and renders the summary", async () => {
    env.postResponse = { checked: 4, provisioned: 1, updated: 2, revoked: 0, adopted: 0, none: 1, errors: 0 };
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway keys" }));
    await vi.waitFor(() => expect(env.postCalls).toHaveLength(1));
    expect(env.postCalls[0].path).toBe("/admin/gateway/keys/reconcile");
    expect(env.postCalls[0].token).toBe("tok");
    expect(
      await screen.findByText("Gateway keys: checked 4 agent(s) — 1 provisioned, 2 updated, 0 revoked, 0 adopted, 1 unchanged."),
    ).toBeInTheDocument();
  });

  it("keys result surfaces per-agent failures", async () => {
    env.postResponse = { checked: 2, errors: 1, failures: [{ agent_id: "agent-9", error: "gateway 502" }] };
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway keys" }));
    expect(await screen.findByText(/1 failure\(s\): agent-9: gateway 502/)).toBeInTheDocument();
  });

  it("keys reconcile ApiError surfaces a role=alert with the detail", async () => {
    env.postError = new FakeApiError(500, "keys exploded");
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway keys" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Reconcile failed: keys exploded");
  });

  it("models button POSTs the models endpoint and renders the summary", async () => {
    env.postResponse = { registered: ["llama"], already_present: ["gpt"], rekeyed: [], failed: [], extras: [] };
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway models" }));
    await vi.waitFor(() => expect(env.postCalls).toHaveLength(1));
    expect(env.postCalls[0].path).toBe("/admin/gateway/models/reconcile");
    expect(env.postCalls[0].token).toBe("tok");
    expect(await screen.findByText("Gateway models: 1 registered, 0 re-keyed, 1 already present.")).toBeInTheDocument();
  });

  it("models result surfaces failures and extras", async () => {
    env.postResponse = {
      registered: [],
      rekeyed: ["a"],
      already_present: [],
      failed: [{ model: "b", error: "no provider" }],
      extras: [{ model_name: "ghost", deployment_id: "d1" }],
    };
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway models" }));
    expect(await screen.findByText(/1 failure\(s\): b: no provider/)).toBeInTheDocument();
    expect(screen.getByText(/1 extra gateway deployment\(s\) left as-is: ghost\./)).toBeInTheDocument();
  });

  it("models reconcile ApiError (gateway_unavailable) surfaces the detail", async () => {
    env.postError = new FakeApiError(503, "LLM gateway is not configured; model reconcile is unavailable");
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway models" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Reconcile failed: LLM gateway is not configured");
  });

  it("both buttons disable while a reconcile is in flight", async () => {
    let release!: () => void;
    env.postGate = new Promise<void>((res) => {
      release = res;
    });
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Reconcile gateway keys" }));
    await vi.waitFor(() => expect(env.postCalls).toHaveLength(1));
    expect(screen.getByRole("button", { name: "Reconciling…" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Reconcile gateway models" })).toBeDisabled();
    release();
    await vi.waitFor(() =>
      expect(screen.getByRole("button", { name: "Reconcile gateway keys" })).not.toBeDisabled(),
    );
  });
});
