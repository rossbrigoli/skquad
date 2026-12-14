import { describe, it, expect, afterEach, vi } from "vitest";
import {
  appRedirect,
  apiBearer,
  decodeSession,
  discover,
  encodeSession,
  exchangeCode,
  oidcConfig,
  oidcEnabled,
  refreshTokens,
  publicOrigin,
  requestIsHttps,
  sessionCookieOpts,
  sessionExpiry,
  sessionIdentity,
  sessionValid,
  SESSION_MAX_AGE_SECONDS,
  SessionKeyError,
  sessionKeys,
  type Session,
} from "./oidcServer";

const OIDC_ENV = {
  SKQUAD_OIDC_ISSUER: "https://idp.example.com/auth",
  SKQUAD_OIDC_CLIENT_ID: "skquad",
  SKQUAD_OIDC_CLIENT_SECRET: "***",
  SKQUAD_OIDC_REDIRECT_URL: "https://skquad.example.com/auth/callback",
};

function clearEnv() {
  for (const k of [
    "SKQUAD_PUBLIC_BASE_URL",
    ...Object.keys(OIDC_ENV),
  ]) {
    delete process.env[k];
  }
}

afterEach(clearEnv);
afterEach(() => {
  vi.restoreAllMocks();
});

// UIv2-13 fix: the control-plane verifies Dex *ID-token* JWTs (Dex access tokens
// are opaque), so the session must be able to carry and prefer the id_token.

describe("apiBearer", () => {
  it("prefers the ID token over the access token", () => {
    const s: Session = {
      access_token: "opaque-access",
      id_token: "jwt-id-token",
      expiry: 9_000_000_000,
    };
    expect(apiBearer(s)).toBe("jwt-id-token");
  });

  it("falls back to the access token when no ID token is stored", () => {
    const s: Session = { access_token: "opaque-access", expiry: 9_000_000_000 };
    expect(apiBearer(s)).toBe("opaque-access");
  });
});

describe("sealed session cookie (S-405)", () => {
  const key = (byte: number) => Buffer.alloc(32, byte).toString("base64url");
  const full: Session = {
    access_token: "a",
    id_token: "b",
    refresh_token: "c",
    expiry: 123_456,
    name: "Ross",
    email: "ross@example.com",
  };
  const withKeys = (value: string | undefined) => {
    if (value === undefined) delete process.env.SKQUAD_SESSION_KEYS;
    else process.env.SKQUAD_SESSION_KEYS = value;
  };
  afterEach(() => {
    delete process.env.SKQUAD_SESSION_KEYS;
    vi.useRealTimers();
  });

  it("round-trips a full session and hides the tokens", async () => {
    withKeys(`k1:${key(1)}`);
    const raw = await encodeSession(full);
    expect(raw.split(".")).toHaveLength(5); // compact JWE
    for (const secret of ["refresh", '"c"', "ross@example.com"]) {
      expect(Buffer.from(raw.replaceAll(".", ""), "base64url").toString("latin1")).not.toContain(secret);
    }
    const header = JSON.parse(Buffer.from(raw.split(".")[0], "base64url").toString("utf8"));
    expect(header).toMatchObject({ alg: "dir", enc: "A256GCM", kid: "k1" });
    expect(await decodeSession(raw)).toEqual(full);
  });

  it("fails closed without keys: no cookie is issued and none is read", async () => {
    withKeys(`k1:${key(1)}`);
    const raw = await encodeSession(full);
    withKeys(undefined);
    await expect(encodeSession(full)).rejects.toBeInstanceOf(SessionKeyError);
    expect(await decodeSession(raw)).toBeNull();
  });

  it("refuses a malformed key list whole", async () => {
    for (const bad of ["nokid", `:${key(1)}`, "k1:short", `k1:${key(1)},k1:${key(2)}`, `bad kid:${key(1)}`]) {
      withKeys(bad);
      expect(() => sessionKeys(), bad).toThrow(SessionKeyError);
      await expect(encodeSession(full), bad).rejects.toBeInstanceOf(SessionKeyError);
    }
  });

  it("rotates: the first key seals, every listed key opens, a dropped key no longer does", async () => {
    withKeys(`old:${key(1)}`);
    const sealedOld = await encodeSession(full);
    withKeys(`new:${key(2)},old:${key(1)}`);
    expect(await decodeSession(sealedOld)).toEqual(full);
    const sealedNew = await encodeSession(full);
    expect(JSON.parse(Buffer.from(sealedNew.split(".")[0], "base64url").toString("utf8")).kid).toBe("new");
    withKeys(`new:${key(2)}`);
    expect(await decodeSession(sealedOld)).toBeNull();
    expect(await decodeSession(sealedNew)).toEqual(full);
  });

  it("rejects a cookie sealed with another key under the same id, or tampered", async () => {
    withKeys(`k1:${key(1)}`);
    const raw = await encodeSession(full);
    withKeys(`k1:${key(9)}`);
    expect(await decodeSession(raw)).toBeNull();
    withKeys(`k1:${key(1)}`);
    const parts = raw.split(".");
    parts[3] = (parts[3][0] === "A" ? "B" : "A") + parts[3].slice(1);
    expect(await decodeSession(parts.join("."))).toBeNull();
  });

  it("enforces exp: a cookie older than the session lifetime is refused", async () => {
    withKeys(`k1:${key(1)}`);
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-15T00:00:00Z"));
    const raw = await encodeSession(full);
    vi.setSystemTime(new Date(Date.parse("2026-12-15T00:00:00Z") + (SESSION_MAX_AGE_SECONDS - 60) * 1000));
    expect(await decodeSession(raw)).toEqual(full);
    vi.setSystemTime(new Date(Date.parse("2026-12-15T00:00:00Z") + (SESSION_MAX_AGE_SECONDS + 60) * 1000));
    expect(await decodeSession(raw)).toBeNull();
  });

  it("does not accept pre-S-405 plain cookies", async () => {
    withKeys(`k1:${key(1)}`);
    const plain = Buffer.from(JSON.stringify(full), "utf8").toString("base64url");
    expect(await decodeSession(plain)).toBeNull();
  });

  it("rejects payloads with no usable bearer or a non-numeric expiry, and garbage", async () => {
    withKeys(`k1:${key(1)}`);
    expect(await decodeSession(await encodeSession({ expiry: 1 } as Session))).toBeNull();
    expect(await decodeSession(await encodeSession({ id_token: "b", expiry: "soon" } as unknown as Session))).toBeNull();
    const idOnly = await decodeSession(await encodeSession({ id_token: "b", expiry: 1 } as Session));
    expect(apiBearer(idOnly as Session)).toBe("b");
    expect(await decodeSession("not-a-session")).toBeNull();
    expect(await decodeSession(undefined)).toBeNull();
    expect(await decodeSession("")).toBeNull();
  });
});

describe("sessionValid", () => {  const now = () => Math.floor(Date.now() / 1000);

  it("is true comfortably inside the lifetime", () => {
    expect(sessionValid({ access_token: "a", expiry: now() + 60 })).toBe(true);
  });

  it("is false inside the 5s safety margin", () => {
    expect(sessionValid({ access_token: "a", expiry: now() + 2 })).toBe(false);
  });

  it("is false once expired", () => {
    expect(sessionValid({ access_token: "a", expiry: now() - 1 })).toBe(false);
  });

  it("is false for a null session", () => {
    expect(sessionValid(null)).toBe(false);
  });
});

describe("OIDC configuration helpers", () => {
  it("reports disabled until all required settings are present", () => {
    expect(oidcEnabled()).toBe(false);
    process.env.SKQUAD_OIDC_ISSUER = OIDC_ENV.SKQUAD_OIDC_ISSUER;
    process.env.SKQUAD_OIDC_CLIENT_ID = OIDC_ENV.SKQUAD_OIDC_CLIENT_ID;
    process.env.SKQUAD_OIDC_CLIENT_SECRET = OIDC_ENV.SKQUAD_OIDC_CLIENT_SECRET;
    expect(oidcEnabled()).toBe(false);
  });

  it("normalizes a complete config and applies default scopes", () => {
    Object.assign(process.env, OIDC_ENV);
    process.env.SKQUAD_OIDC_ISSUER = "https://idp.example.com/auth/";
    expect(oidcEnabled()).toBe(true);
    expect(oidcConfig()).toEqual({
      issuer: "https://idp.example.com/auth",
      clientId: "skquad",
      clientSecret: "***",
      redirectUrl: "https://skquad.example.com/auth/callback",
      scopes: "openid profile email offline_access",
    });
  });

  it("throws when config is incomplete", () => {
    expect(() => oidcConfig()).toThrow("OIDC is not fully configured");
  });

  it("sets secure session cookies only for public https redirects", () => {
    Object.assign(process.env, OIDC_ENV);
    expect(sessionCookieOpts()).toMatchObject({ httpOnly: true, sameSite: "lax", secure: true, path: "/" });

    process.env.SKQUAD_OIDC_REDIRECT_URL = "http://skquad.example.internal/auth/callback";
    expect(sessionCookieOpts().secure).toBe(false);
  });
});

describe("requestIsHttps", () => {
  it("trusts x-forwarded-proto first", () => {
    const req = new Request("http://internal", { headers: { "x-forwarded-proto": "https,http" } });
    expect(requestIsHttps(req)).toBe(true);
  });

  it("falls back to the request URL protocol", () => {
    expect(requestIsHttps(new Request("https://skquad.example.test/path"))).toBe(true);
    expect(requestIsHttps(new Request("http://skquad.example.test/path"))).toBe(false);
  });

  it("returns false when no usable request URL exists", () => {
    expect(requestIsHttps()).toBe(false);
  });
});

describe("discovery and token endpoints", () => {
  const discovery = {
    authorization_endpoint: "https://idp.example.test/auth",
    token_endpoint: "https://idp.example.test/token",
    jwks_uri: "https://idp.example.test/jwks",
  };

  it("discovers and caches provider metadata", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify(discovery)));

    const first = await discover("https://idp-cache.example.test");
    const second = await discover("https://idp-cache.example.test");

    expect(first).toEqual(discovery);
    expect(second).toEqual(discovery);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("rejects failed and incomplete discovery documents", async () => {
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response("no", { status: 500 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ authorization_endpoint: "x" })));

    await expect(discover("https://idp-fail.example.test")).rejects.toThrow("OIDC discovery failed");
    await expect(discover("https://idp-incomplete.example.test")).rejects.toThrow("missing required endpoints");
  });

  it("exchanges authorization codes using PKCE form fields", async () => {
    Object.assign(process.env, OIDC_ENV);
    process.env.SKQUAD_OIDC_ISSUER = "https://idp-exchange.example.test";
    const fetchMock = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(JSON.stringify(discovery)))
      .mockResolvedValueOnce(new Response(JSON.stringify({ access_token: "a", id_token: "i" })));

    const tokens = await exchangeCode("code-1", "verifier-1");

    expect(tokens).toMatchObject({ access_token: "a", id_token: "i" });
    const request = fetchMock.mock.calls[1][1] as RequestInit;
    expect(request.method).toBe("POST");
    expect(String(request.body)).toContain("code_verifier=verifier-1");
  });

  it("reports token endpoint failures", async () => {
    Object.assign(process.env, OIDC_ENV);
    process.env.SKQUAD_OIDC_ISSUER = "https://idp-token-fail.example.test";
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(JSON.stringify(discovery)))
      .mockResolvedValueOnce(new Response(JSON.stringify({ error_description: "bad code" }), { status: 400 }));

    await expect(exchangeCode("bad", "verifier")).rejects.toThrow("bad code");
  });

  it("refreshes tokens and reports refresh failures", async () => {
    Object.assign(process.env, OIDC_ENV);
    process.env.SKQUAD_OIDC_ISSUER = "https://idp-refresh.example.test";
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(JSON.stringify(discovery)))
      .mockResolvedValueOnce(new Response(JSON.stringify({ access_token: "new" })))
      .mockResolvedValueOnce(new Response(JSON.stringify({}), { status: 401 }));

    await expect(refreshTokens("refresh-1")).resolves.toMatchObject({ access_token: "new" });
    await expect(refreshTokens("refresh-2")).rejects.toThrow("refresh failed (401)");
  });
});

describe("publicOrigin (redirect-origin leak fix)", () => {
  const req = (headers: Record<string, string>) =>
    new Request("http://127.0.0.1:3000/auth/callback", { headers });

  it("explicit SKQUAD_PUBLIC_BASE_URL wins over everything", () => {
    process.env.SKQUAD_PUBLIC_BASE_URL = "https://skquad.example.com/";
    const o = publicOrigin(req({ "x-forwarded-host": "elsewhere.example.com" }));
    expect(o).toBe("https://skquad.example.com");
  });

  it("uses x-forwarded-host + x-forwarded-proto when no env is set", () => {
    const o = publicOrigin(
      req({ "x-forwarded-host": "skquad.example.com", "x-forwarded-proto": "https" }),
    );
    expect(o).toBe("https://skquad.example.com");
  });

  it("takes the first value of a comma-separated forwarded host chain", () => {
    const o = publicOrigin(
      req({ "x-forwarded-host": "skquad.example.com, internal.corp", "x-forwarded-proto": "https,http" }),
    );
    expect(o).toBe("https://skquad.example.com");
  });

  it("falls back to the Host header when there is no forwarded header", () => {
    const o = publicOrigin(req({ host: "skquad.example.com" }));
    expect(o).toBe("https://skquad.example.com");
  });

  it("refuses to echo a localhost Host (the exact bug we hit)", () => {
    process.env.SKQUAD_OIDC_REDIRECT_URL = "https://skquad.example.com/auth/callback";
    process.env.SKQUAD_OIDC_ISSUER = "https://idp.example.com/auth";
    process.env.SKQUAD_OIDC_CLIENT_ID = "c";
    process.env.SKQUAD_OIDC_CLIENT_SECRET = "s";
    const o = publicOrigin(req({ host: "localhost:3000" }));
    expect(o).not.toContain("localhost");
    expect(o).toBe("https://skquad.example.com");
  });

  it("refuses a 127.0.0.1 forwarded host too", () => {
    process.env.SKQUAD_OIDC_REDIRECT_URL = "https://skquad.example.com/auth/callback";
    process.env.SKQUAD_OIDC_ISSUER = "https://idp.example.com/auth";
    process.env.SKQUAD_OIDC_CLIENT_ID = "c";
    process.env.SKQUAD_OIDC_CLIENT_SECRET = "s";
    const o = publicOrigin(req({ "x-forwarded-host": "127.0.0.1:3000" }));
    expect(o).toBe("https://skquad.example.com");
  });

  it("returns empty string when nothing usable is configured", () => {
    expect(publicOrigin(req({ host: "localhost:3000" }))).toBe("");
    expect(publicOrigin()).toBe("");
  });
});

describe("appRedirect", () => {
  it("redirects through the public origin when available", () => {
    const res = appRedirect(
      new Request("http://127.0.0.1:3000", {
        headers: { "x-forwarded-host": "skquad.example.com", "x-forwarded-proto": "https" },
      }),
      "/squads/1",
    );
    expect(res.status).toBe(307);
    expect(res.headers.get("location")).toBe("https://skquad.example.com/squads/1");
  });

  it("falls back to a relative redirect when no origin is known", () => {
    const res = appRedirect(undefined, "/login");
    expect(res.status).toBe(302);
    expect(res.headers.get("location")).toBe("/login");
  });
});

// S-453: the callback's claim and expiry logic, split out of GET /auth/callback.
describe("sessionIdentity", () => {
  it("prefers name, falls back to preferred_username, and reads email", () => {
    expect(sessionIdentity({ name: "Ross", preferred_username: "ross", email: "r@x" })).toEqual({
      name: "Ross",
      email: "r@x",
    });
    expect(sessionIdentity({ preferred_username: "ross" })).toEqual({ name: "ross", email: undefined });
  });

  it("keeps an empty string name, and ignores claims that are not strings", () => {
    expect(sessionIdentity({ name: "", preferred_username: "ross" }).name).toBe("");
    expect(sessionIdentity({ name: 7, preferred_username: ["x"], email: true })).toEqual({
      name: undefined,
      email: undefined,
    });
  });
});

describe("sessionExpiry", () => {
  const now = 1_000_000;
  it("takes the tighter of expires_in and the ID token exp", () => {
    expect(sessionExpiry(600, now + 120, now)).toBe(now + 120);
    expect(sessionExpiry(60, now + 120, now)).toBe(now + 60);
  });

  it("defaults expires_in to 300 s and ignores a non-number exp", () => {
    expect(sessionExpiry(undefined, undefined, now)).toBe(now + 300);
    expect(sessionExpiry(undefined, "soon", now)).toBe(now + 300);
    expect(sessionExpiry(0, now + 120, now)).toBe(now);
  });
});
