// Server-only OIDC helpers (UIv2-13). Generic authorization-code + PKCE flow:
// everything comes from the IdP's .well-known/openid-configuration, so any
// compliant provider (Dex, Keycloak, Entra, Authelia…) works unchanged.
//
// Env (set on the web deployment):
//   SKQUAD_OIDC_ISSUER        e.g. https://idp.example.com/auth
//   SKQUAD_OIDC_CLIENT_ID     e.g. skquad
//   SKQUAD_OIDC_CLIENT_SECRET
//   SKQUAD_OIDC_REDIRECT_URL  e.g. https://skquad.example.com/auth/callback
//   SKQUAD_OIDC_SCOPES        default "openid profile email offline_access"

import { NextResponse } from "next/server";
import { EncryptJWT, createRemoteJWKSet, jwtDecrypt, jwtVerify } from "jose";
import { createHash, randomBytes } from "node:crypto";

export type OidcConfig = {
  issuer: string;
  clientId: string;
  clientSecret: string;
  redirectUrl: string;
  scopes: string;
};

export type OidcDiscovery = {
  authorization_endpoint: string;
  token_endpoint: string;
  jwks_uri: string;
  end_session_endpoint?: string;
  [key: string]: unknown;
};

export function oidcEnabled(): boolean {
  return Boolean(
    process.env.SKQUAD_OIDC_ISSUER &&
      process.env.SKQUAD_OIDC_CLIENT_ID &&
      process.env.SKQUAD_OIDC_CLIENT_SECRET &&
      process.env.SKQUAD_OIDC_REDIRECT_URL,
  );
}

export function oidcConfig(): OidcConfig {
  const cfg = {
    issuer: (process.env.SKQUAD_OIDC_ISSUER ?? "").replace(/\/$/, ""),
    clientId: process.env.SKQUAD_OIDC_CLIENT_ID ?? "",
    clientSecret: process.env.SKQUAD_OIDC_CLIENT_SECRET ?? "",
    redirectUrl: process.env.SKQUAD_OIDC_REDIRECT_URL ?? "",
    scopes: process.env.SKQUAD_OIDC_SCOPES || "openid profile email offline_access",
  };
  if (!cfg.issuer || !cfg.clientId || !cfg.clientSecret || !cfg.redirectUrl) {
    throw new Error("OIDC is not fully configured");
  }
  return cfg;
}

export function randomUrlToken(bytes = 32): string {
  return randomBytes(bytes).toString("base64url");
}

export async function pkcePair(): Promise<{ verifier: string; challenge: string }> {
  const verifier = randomBytes(48).toString("base64url");
  const challenge = createHash("sha256").update(verifier).digest("base64url");
  return { verifier, challenge };
}

const DISCOVERY_TTL_MS = 60 * 60 * 1000;
let discoveryCache: { issuer: string; config: OidcDiscovery; fetchedAt: number } | null = null;

export async function discover(issuer: string): Promise<OidcDiscovery> {
  if (discoveryCache && discoveryCache.issuer === issuer && Date.now() - discoveryCache.fetchedAt < DISCOVERY_TTL_MS) {
    return discoveryCache.config;
  }
  const url = `${issuer}/.well-known/openid-configuration`;
  const res = await fetch(url, { cache: "no-store" });
  if (!res.ok) {
    throw new Error(`OIDC discovery failed (${res.status}) from ${url}`);
  }
  const config = (await res.json()) as OidcDiscovery;
  if (!config.authorization_endpoint || !config.token_endpoint || !config.jwks_uri) {
    throw new Error(`OIDC discovery document at ${url} is missing required endpoints`);
  }
  discoveryCache = { issuer, config, fetchedAt: Date.now() };
  return config;
}

const jwksCache = new Map<string, ReturnType<typeof createRemoteJWKSet>>();

export async function verifyIdToken(idToken: string, nonce: string): Promise<Record<string, unknown>> {
  const cfg = oidcConfig();
  const disc = await discover(cfg.issuer);
  let jwks = jwksCache.get(disc.jwks_uri);
  if (!jwks) {
    jwks = createRemoteJWKSet(new URL(disc.jwks_uri));
    jwksCache.set(disc.jwks_uri, jwks);
  }
  const { payload } = await jwtVerify(idToken, jwks, {
    issuer: cfg.issuer,
    audience: cfg.clientId,
  });
  if (payload.nonce !== nonce) {
    throw new Error("ID token nonce mismatch");
  }
  return payload as Record<string, unknown>;
}

export type TokenSet = {
  access_token: string;
  id_token?: string;
  refresh_token?: string;
  expires_in?: number;
  [key: string]: unknown;
};

function stringClaim(v: unknown): string | undefined {
  return typeof v === "string" ? v : undefined;
}

// sessionIdentity reads the session's display name (the name claim, else
// preferred_username) and email from verified ID-token claims. A claim
// that is not a string is ignored.
export function sessionIdentity(claims: Record<string, unknown>): { name?: string; email?: string } {
  return {
    name: stringClaim(claims.name) ?? stringClaim(claims.preferred_username),
    email: stringClaim(claims.email),
  };
}

// sessionExpiry: the session must end no later than the credential we
// actually present upstream, so take the tighter of the OAuth `expires_in`
// (300 s when absent) and the ID token's own `exp`. Otherwise we could keep
// sending a JWT the control-plane rejects.
export function sessionExpiry(
  expiresIn: number | undefined,
  idTokenExp: unknown,
  nowSeconds: number = Math.floor(Date.now() / 1000),
): number {
  const oauthExpiry = nowSeconds + (expiresIn ?? 300);
  const idTokenExpiry = typeof idTokenExp === "number" ? idTokenExp : oauthExpiry;
  return Math.min(oauthExpiry, idTokenExpiry);
}

export async function exchangeCode(code: string, verifier: string): Promise<TokenSet> {
  const cfg = oidcConfig();
  const disc = await discover(cfg.issuer);
  const body = new URLSearchParams({
    grant_type: "authorization_code",
    code,
    client_id: cfg.clientId,
    client_secret: cfg.clientSecret,
    redirect_uri: cfg.redirectUrl,
    code_verifier: verifier,
  });
  const res = await fetch(disc.token_endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: body.toString(),
    cache: "no-store",
  });
  const json = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(`token exchange failed (${res.status}): ${(json as { error_description?: string }).error_description ?? "unknown"}`);
  }
  return json as TokenSet;
}

export async function refreshTokens(refreshToken: string): Promise<TokenSet> {
  const cfg = oidcConfig();
  const disc = await discover(cfg.issuer);
  const body = new URLSearchParams({
    grant_type: "refresh_token",
    client_id: cfg.clientId,
    client_secret: cfg.clientSecret,
    refresh_token: refreshToken,
  });
  const res = await fetch(disc.token_endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: body.toString(),
    cache: "no-store",
  });
  const json = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(`refresh failed (${res.status})`);
  }
  return json as TokenSet;
}

// --- Session cookie model -----------------------------------------------------
// Which token do we present to the control-plane?
// Dex issues OPAQUE access tokens (no JWT structure, no introspection endpoint),
// while the control-plane authenticates humans with a go-oidc *ID-token* verifier
// keyed on audience == client_id. Dex ID tokens are signed JWTs with
// aud = <client_id>, iss = <dex issuer> — exactly what that verifier accepts.
// So the upstream bearer is the ID token, not the access token (UIv2-13 fix).
// Ref: https://dexidp.io/docs/configuration/tokens/  (ID tokens are JWTs; "aud" = the client id)
//      https://dexidp.io/docs/openid-connect/         (access tokens are opaque references)
export type Session = {
  access_token: string;
  id_token?: string;
  refresh_token?: string;
  expiry: number; // epoch seconds
  name?: string;
  email?: string;
};

// apiBearer is the credential the control-plane will actually verify.
export function apiBearer(s: Session): string {
  // An empty id_token must not shadow the access token — keep falsy fallback.
  return s.id_token ? s.id_token : s.access_token;
}

export const SESSION_COOKIE = "skquad_v2_session";
export const STATE_COOKIE = "skquad_oidc_state";
export const VERIFIER_COOKIE = "skquad_oidc_verifier";
export const NONCE_COOKIE = "skquad_oidc_nonce";

/**
 * requestIsHttps reports the protocol the request actually arrived on.
 *
 * sessionCookieOpts() derives `secure` from the configured OIDC redirect URL,
 * which is the public https hostname. Break-glass (and any internal access via
 * a plain-HTTP internal hostname or VPN address) arrives over plain HTTP,
 * where a Secure cookie is silently dropped by the browser — which shows up as the session
 * dying after the first proxied call, because the proxy re-writes the cookie.
 */
export function requestIsHttps(req?: Request): boolean {
  const forwarded = (req?.headers?.get("x-forwarded-proto") ?? "").split(",")[0].trim();
  if (forwarded) return forwarded === "https";
  try {
    return new URL(req?.url ?? "").protocol === "https:";
  } catch {
    return false;
  }
}

export function sessionCookieOpts() {
  const secure = oidcEnabled() && oidcConfig().redirectUrl.startsWith("https://");
  return {
    httpOnly: true,
    sameSite: "lax" as const,
    secure,
    path: "/",
  };
}

// --- Sealed session cookie (S-405) -------------------------------------------
// The cookie carries the ID token and the refresh token, so it is encrypted
// and authenticated: a compact JWE (alg "dir", enc "A256GCM") with the key id
// in the protected header and an `exp` claim that jwtDecrypt enforces.
//
// Keys come from SKQUAD_SESSION_KEYS: "kid:base64url-32-bytes[,kid:key...]".
// The first key encrypts; every listed key decrypts, so a rotation adds the
// new key first, keeps the old one until the cookies it sealed have expired
// (SESSION_MAX_AGE_SECONDS), then drops it. Fail closed: with no usable key,
// encodeSession throws (no cookie is issued, in any mode) and decodeSession
// returns null. Cookies from before S-405 (plain base64url JSON) are not
// accepted: the user signs in again.
export const SESSION_MAX_AGE_SECONDS = 8 * 3600;
const SESSION_KID_RE = /^[A-Za-z0-9._-]{1,32}$/;

export class SessionKeyError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "SessionKeyError";
  }
}

type SessionKey = { kid: string; key: Uint8Array };

// sessionKeys parses SKQUAD_SESSION_KEYS. Throws SessionKeyError when it is
// unset or any entry is malformed (a half-valid list is refused whole).
export function sessionKeys(raw = process.env.SKQUAD_SESSION_KEYS): SessionKey[] {
  const entries = (raw ?? "").split(",").map((e) => e.trim()).filter((e) => e !== "");
  if (entries.length === 0) {
    throw new SessionKeyError("SKQUAD_SESSION_KEYS is not set: refusing to issue or read session cookies");
  }
  const seen = new Set<string>();
  return entries.map((entry, i) => {
    const sep = entry.indexOf(":");
    const kid = sep > 0 ? entry.slice(0, sep) : "";
    if (!SESSION_KID_RE.test(kid) || seen.has(kid)) {
      throw new SessionKeyError(`SKQUAD_SESSION_KEYS entry ${i + 1}: needs a unique key id ([A-Za-z0-9._-], at most 32) before ':'`);
    }
    seen.add(kid);
    const key = new Uint8Array(Buffer.from(entry.slice(sep + 1), "base64url"));
    if (key.length !== 32) {
      throw new SessionKeyError(`SKQUAD_SESSION_KEYS entry ${kid}: the key must be 32 bytes, base64url`);
    }
    return { kid, key };
  });
}

export async function encodeSession(s: Session): Promise<string> {
  const [current] = sessionKeys();
  return new EncryptJWT({ s })
    .setProtectedHeader({ alg: "dir", enc: "A256GCM", kid: current.kid })
    .setIssuedAt()
    .setExpirationTime(Math.floor(Date.now() / 1000) + SESSION_MAX_AGE_SECONDS)
    .encrypt(current.key);
}

export async function decodeSession(raw: string | undefined): Promise<Session | null> {
  if (!raw) return null;
  let keys: SessionKey[];
  try {
    keys = sessionKeys();
  } catch {
    return null;
  }
  try {
    const { payload } = await jwtDecrypt(
      raw,
      (header) => {
        const match = keys.find((k) => k.kid === header.kid);
        if (!match) throw new Error("unknown session key id");
        return match.key;
      },
      { keyManagementAlgorithms: ["dir"], contentEncryptionAlgorithms: ["A256GCM"], requiredClaims: ["exp"] },
    );
    const parsed = payload.s as Record<string, unknown> | undefined;
    const bearer = typeof parsed?.id_token === "string" ? parsed.id_token : parsed?.access_token;
    if (typeof bearer === "string" && bearer !== "" && typeof parsed?.expiry === "number") {
      return parsed as unknown as Session;
    }
    return null;
  } catch {
    return null;
  }
}

export function sessionValid(s: Session | null): boolean {
  return !!s && s.expiry > Math.floor(Date.now() / 1000) + 5;
}

// --- Public origin for user-facing redirects ---------------------------------
// NEVER build a redirect from `request.url`. Behind our proxy chain (Cloudflare
// Tunnel -> Traefik -> pod) Next.js 16 resolves the request's absolute URL from
// its own bind address, so `new URL("/", request.url)` becomes
// `http://localhost:3000/` for every caller — verified live: the Location header
// leaked localhost:3000 regardless of the incoming Host header.
//
// Resolution order:
//   1. SKQUAD_PUBLIC_BASE_URL (explicit, what the chart sets)
//   2. x-forwarded-proto + x-forwarded-host (proxy-provided)
//   3. Host header (unless it is the internal localhost bind)
//   4. the OIDC redirect URL's own origin
//   5. give up -> relative Location (browser resolves it against the current URL)
function isPublicHost(host: string): boolean {
  return !!host && !host.startsWith("localhost") && !host.startsWith("127.0.0.1");
}

function forwardedOrigin(req: Request): string {
  const fwdHost = req.headers.get("x-forwarded-host");
  if (!fwdHost) {
    return "";
  }
  const host = fwdHost.split(",")[0].trim();
  if (!isPublicHost(host)) {
    return "";
  }
  const proto = (req.headers.get("x-forwarded-proto") ?? "https").split(",")[0].trim();
  return `${proto}://${host}`;
}

export function publicOrigin(req?: Request): string {
  const env = (process.env.SKQUAD_PUBLIC_BASE_URL ?? "").replace(/\/$/, "");
  if (env) return env;

  if (req) {
    const fwd = forwardedOrigin(req);
    if (fwd) {
      return fwd;
    }
    const host = req.headers.get("host");
    if (isPublicHost(host ?? "")) {
      return `https://${host}`;
    }
  }

  if (oidcEnabled()) {
    try {
      return new URL(oidcConfig().redirectUrl).origin;
    } catch {
      /* fall through */
    }
  }
  return "";
}

// Redirect the browser to an app path without ever leaking the internal origin.
// Falls back to a relative Location when no public origin is known.
export function appRedirect(req: Request | undefined, path = "/"): NextResponse {
  const origin = publicOrigin(req);
  if (origin) {
    return NextResponse.redirect(new URL(path, origin));
  }
  return new NextResponse(null, { status: 302, headers: { Location: path } });
}
