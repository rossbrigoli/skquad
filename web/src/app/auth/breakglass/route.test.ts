// S-405: break-glass issues a session cookie, so it seals it like the OIDC
// callback and fails closed (503, no cookie) without a session key.
import { afterEach, describe, expect, it, vi } from "vitest";
import { POST } from "./route";
import { SESSION_COOKIE, decodeSession } from "../../../lib/oidcServer";

const key = Buffer.alloc(32, 7).toString("base64url");

function login(): Request {
  return new Request("http://skquad.internal/auth/breakglass", {
    method: "POST",
    headers: { "Content-Type": "application/json", "x-real-ip": "10.0.0.5" },
    body: JSON.stringify({ username: "admin", password: "pw" }),
  });
}

function stubUpstream() {
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(
      JSON.stringify({ token: "bg-token", expires_at: new Date(Date.now() + 3600_000).toISOString(), user: { name: "Admin" } }),
      { status: 200, headers: { "Content-Type": "application/json" } },
    ),
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  delete process.env.SKQUAD_SESSION_KEYS;
});

describe("POST /auth/breakglass session cookie (S-405)", () => {
  it("answers 503 and sets no cookie without a session key", async () => {
    stubUpstream();
    const res = await POST(login());
    expect(res.status).toBe(503);
    expect(await res.json()).toEqual({ error: "break-glass sign-in is unavailable: the session key is not configured" });
    expect(res.headers.get("set-cookie")).toBeNull();
  });

  it("sets a sealed cookie that decodes to the break-glass session", async () => {
    process.env.SKQUAD_SESSION_KEYS = `k1:${key}`;
    stubUpstream();
    const res = await POST(login());
    expect(res.status).toBe(200);
    const cookie = res.headers.get("set-cookie") ?? "";
    const value = cookie.match(new RegExp(`${SESSION_COOKIE}=([^;]+)`))?.[1];
    expect(value).toBeTruthy();
    expect(value).not.toContain("bg-token");
    expect((await decodeSession(value))?.id_token).toBe("bg-token");
  });
});
