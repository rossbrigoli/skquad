// ADR-0032: the token-mode forwarder passes the caller's own bearer through
// and stays off unless the deployment turns it on.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NextRequest } from "next/server";

const state = vi.hoisted(() => ({ oidcEnabled: false }));

vi.mock("../../../../lib/oidcServer", () => ({ oidcEnabled: () => state.oidcEnabled }));

import { GET, POST } from "./route";

const upstream = vi.fn();
const ctx = (...path: string[]) => ({ params: Promise.resolve({ path }) });

beforeEach(() => {
  state.oidcEnabled = false;
  vi.stubEnv("SKQUAD_API_FORWARD", "true");
  vi.stubEnv("SKQUAD_API_BASE_URL", "http://api.test/api/v1/");
  upstream.mockReset();
  upstream.mockImplementation(
    async () =>
      new Response(new Uint8Array([0, 255, 10]), {
        status: 200,
        headers: { "Content-Type": "image/png", "X-Total-Count": "7", "Set-Cookie": "a=b" },
      }),
  );
  vi.stubGlobal("fetch", upstream);
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

describe("/api/v1 forwarder", () => {
  it("forwards the bearer, query and allowed headers only", async () => {
    const request = new NextRequest("http://web.test/api/v1/squads?limit=2", {
      headers: { Authorization: "Bearer t", Cookie: "s=1", "If-None-Match": "v1", "X-Skquad-Agent-ID": "x" },
    });
    const res = await GET(request, ctx("squads"));

    const [url, init] = upstream.mock.calls[0];
    expect(url).toBe("http://api.test/api/v1/squads?limit=2");
    expect(init.headers).toEqual({ Accept: "application/json", Authorization: "Bearer t", "If-None-Match": "v1" });
    expect(new Uint8Array(await res.arrayBuffer())).toEqual(new Uint8Array([0, 255, 10]));
    expect(res.headers.get("X-Total-Count")).toBe("7");
    expect(res.headers.get("Set-Cookie")).toBeNull();
  });

  it("passes a request body through byte for byte", async () => {
    const request = new NextRequest("http://web.test/api/v1/uploads", {
      method: "POST",
      headers: { "Content-Type": "multipart/form-data; boundary=x" },
      body: new Uint8Array([1, 200, 3]),
    });
    await POST(request, ctx("uploads"));

    const [, init] = upstream.mock.calls[0];
    expect(new Uint8Array(init.body)).toEqual(new Uint8Array([1, 200, 3]));
    expect(init.headers["Content-Type"]).toBe("multipart/form-data; boundary=x");
    expect(init.headers.Authorization).toBeUndefined();
  });

  it.each([
    ["not turned on", () => vi.stubEnv("SKQUAD_API_FORWARD", ""), 404],
    ["OIDC mode", () => void (state.oidcEnabled = true), 404],
  ])("is closed when %s", async (_name, arrange, status) => {
    arrange();
    const res = await GET(new NextRequest("http://web.test/api/v1/squads"), ctx("squads"));
    expect(res.status).toBe(status);
    expect(upstream).not.toHaveBeenCalled();
  });

  it("refuses dot segments", async () => {
    const res = await GET(new NextRequest("http://web.test/api/v1/x"), ctx("..", "metrics"));
    expect(res.status).toBe(400);
    expect(upstream).not.toHaveBeenCalled();
  });

  it("answers 502 when the API is unreachable", async () => {
    upstream.mockRejectedValue(new Error("refused"));
    const res = await GET(new NextRequest("http://web.test/api/v1/squads"), ctx("squads"));
    expect(res.status).toBe(502);
  });
});
