import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GET } from "./route";

const local = new Request("http://127.0.0.1:3000/auth/config", { headers: { host: "127.0.0.1:3000" } });

beforeEach(() => {
  vi.stubEnv("NODE_ENV", "development");
  vi.stubEnv("SKQUAD_LOCAL_DEV", "true");
  vi.stubEnv("SKQUAD_API_BASE_URL", "http://127.0.0.1:8080/api/v1");
  vi.stubEnv("NEXT_PUBLIC_SKQUAD_API_BASE_URL", "");
  vi.stubEnv("SKQUAD_OIDC_ISSUER", "");
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllEnvs();
});

describe("GET /auth/config local administrator option", () => {
  it("requires the loopback API to return an admin without credentials", async () => {
    const probe = vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(Response.json({ id: "local", role: "platform_admin" }));
    expect(await (await GET(local)).json()).toEqual({ mode: "token" });
    expect(await (await GET(local)).json()).toEqual({ mode: "token", localAdmin: true });
    expect(probe).toHaveBeenCalledWith("http://127.0.0.1:8080/api/v1/auth/me",
      expect.objectContaining({ credentials: "omit", redirect: "error" }));
  });

  it("skips the probe for production, remote hosts, remote APIs or an unset flag", async () => {
    const probe = vi.spyOn(globalThis, "fetch");
    const remote = new Request("https://example.com/auth/config", { headers: { host: "example.com" } });
    expect(await (await GET(remote)).json()).toEqual({ mode: "token" });
    vi.stubEnv("SKQUAD_LOCAL_DEV", "");
    expect(await (await GET(local)).json()).toEqual({ mode: "token" });
    vi.stubEnv("SKQUAD_LOCAL_DEV", "true");
    vi.stubEnv("NODE_ENV", "production");
    expect(await (await GET(local)).json()).toEqual({ mode: "token" });
    vi.stubEnv("NODE_ENV", "development");
    vi.stubEnv("SKQUAD_API_BASE_URL", "https://api.example.com/api/v1");
    expect(await (await GET(local)).json()).toEqual({ mode: "token" });
    expect(probe).not.toHaveBeenCalled();
  });
});
