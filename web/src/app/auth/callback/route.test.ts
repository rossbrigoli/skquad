// S-405: the OIDC callback seals the session cookie, and with no session
// key it answers 503 and issues no cookie (fail closed).
import { afterEach, describe, expect, it, vi } from "vitest";
import { NextRequest } from "next/server";

// Long, distinctive token values: a short one such as "rt" turns up by
// chance in the sealed (random-looking) cookie and made the check flaky.
const ID_TOKEN = "id-token-plaintext-marker-s405";
const REFRESH_TOKEN = "refresh-token-plaintext-marker-s405";

vi.mock("../../../lib/oidcServer", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/oidcServer")>();
  const { NextResponse } = await import("next/server");
  return {
    ...real,
    oidcEnabled: () => true,
    exchangeCode: async () => ({
      access_token: "at",
      id_token: ID_TOKEN,
      refresh_token: REFRESH_TOKEN,
      expires_in: 300,
    }),
    verifyIdToken: async () => ({ name: "Ross", email: "r@example.com", exp: Math.floor(Date.now() / 1000) + 300 }),
    appRedirect: () => new NextResponse(null, { status: 302, headers: { Location: "/" } }),
  };
});

import { GET } from "./route";
import { SESSION_COOKIE, decodeSession } from "../../../lib/oidcServer";

function callback(): NextRequest {
  return new NextRequest("https://skquad.example.com/auth/callback?code=c&state=s", {
    headers: { cookie: "skquad_oidc_state=s; skquad_oidc_verifier=v; skquad_oidc_nonce=n" },
  });
}

afterEach(() => {
  delete process.env.SKQUAD_SESSION_KEYS;
});

describe("GET /auth/callback session cookie (S-405)", () => {
  it("answers 503 and sets no session cookie without a session key", async () => {
    const res = await GET(callback());
    expect(res.status).toBe(503);
    expect(res.cookies.get(SESSION_COOKIE)).toBeUndefined();
  });

  it("sets a sealed cookie holding the tokens", async () => {
    process.env.SKQUAD_SESSION_KEYS = `k1:${Buffer.alloc(32, 3).toString("base64url")}`;
    const res = await GET(callback());
    expect(res.status).toBe(302);
    const value = res.cookies.get(SESSION_COOKIE)?.value;
    expect(value).toBeTruthy();
    // Sealed, not merely encoded: neither token shows in plain text or
    // base64url.
    for (const token of [ID_TOKEN, REFRESH_TOKEN]) {
      expect(value).not.toContain(token);
      expect(value).not.toContain(Buffer.from(token).toString("base64url").slice(0, 16));
    }
    const s = await decodeSession(value);
    expect(s).toMatchObject({ id_token: ID_TOKEN, refresh_token: REFRESH_TOKEN, name: "Ross" });
  });
});
