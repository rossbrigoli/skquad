import { NextRequest, NextResponse } from "next/server";
import {
  SESSION_COOKIE,
  apiBearer,
  decodeSession,
  SESSION_MAX_AGE_SECONDS,
  encodeSession,
  oidcEnabled,
  refreshTokens,
  requestIsHttps,
  sessionCookieOpts,
  sessionValid,
  type Session,
} from "../../../lib/oidcServer";

// /proxy/* — server-side forwarder to the control-plane API (UIv2-13).
// The access token never leaves the server: the browser authenticates to this
// route with the httpOnly session cookie, and we attach the bearer header
// upstream. Expired access tokens are refreshed transparently.

const UPSTREAM = (process.env.SKQUAD_API_BASE_URL || "http://localhost:8090/api/v1").replace(/\/$/, "");

async function liveSession(request: NextRequest): Promise<Session | null> {
  const session = await decodeSession(request.cookies.get(SESSION_COOKIE)?.value);
  if (!session) return null;
  if (sessionValid(session)) return session;
  if (session.refresh_token && oidcEnabled()) {
    try {
      const tokens = await refreshTokens(session.refresh_token);
      if (!tokens.access_token) throw new Error("refresh response had no access token");
      const next: Session = {
        access_token: tokens.access_token,
        // Carry the freshly-minted ID token when present; otherwise keep the old
        // one only if it is still the credential we have.
        id_token: typeof tokens.id_token === "string" ? tokens.id_token : session.id_token,
        refresh_token: tokens.refresh_token ?? session.refresh_token,
        expiry: Math.floor(Date.now() / 1000) + (tokens.expires_in ?? 300),
        name: session.name,
        email: session.email,
      };
      // The refreshed session is persisted by the caller on the response cookie.
      return next;
    } catch {
      return null;
    }
  }
  return null;
}

const EVENT_STREAM = "text/event-stream";

function isEventStream(upstream: Response): boolean {
  return (upstream.headers.get("Content-Type") ?? "").startsWith(EVENT_STREAM);
}

// If we refreshed, roll the new session into the response cookie.
// Match the cookie to the protocol the request arrived on; see requestIsHttps.
// S-405: re-sealed on every answer, which also slides its exp.
async function setSessionCookie(res: NextResponse, request: NextRequest, session: Session) {
  res.cookies.set(SESSION_COOKIE, await encodeSession(session), {
    ...sessionCookieOpts(),
    secure: requestIsHttps(request),
    maxAge: SESSION_MAX_AGE_SECONDS,
  });
}

// ADR-0031 D4: an event stream is handed through as it arrives instead of
// being buffered. no-transform keeps the response compressor (which would
// hold bytes back) and any proxy from rewriting it. The session is checked
// once, at connect; the server ends a stream after at most 18 minutes and
// the browser reconnects through this route again.
async function streamResponse(request: NextRequest, upstream: Response, session: Session): Promise<NextResponse> {
  const res = new NextResponse(upstream.body, {
    status: upstream.status,
    headers: {
      "Content-Type": EVENT_STREAM,
      "Cache-Control": "no-cache, no-transform",
    },
  });
  await setSessionCookie(res, request, session);
  return res;
}

// The headers sent upstream: an explicit allowlist, nothing else from the
// browser.
function upstreamHeaders(
  request: NextRequest,
  session: Session,
  wantsStream: boolean,
  hasBody: boolean,
): Record<string, string> {
  const headers: Record<string, string> = {
    Accept: wantsStream ? EVENT_STREAM : "application/json",
    // ID token, not the opaque Dex access token — see oidcServer.ts#apiBearer.
    Authorization: `Bearer ${apiBearer(session)}`,
  };
  if (hasBody) {
    headers["Content-Type"] = request.headers.get("Content-Type") || "application/json";
  }
  // S-390 (ADR-0023 D4): explicit request-header allowlist, as for the
  // response side (bufferedResponse). If-Match carries the version a
  // compare-and-set write was built from (PUT /agents/{id}/builtin-grants
  // answers 428 without it). If-None-Match (ADR-0028 D5) is the version a
  // polled GET already has (GET /agents/{id}/confirmations answers 304).
  for (const name of ["If-Match", "If-None-Match"]) {
    const value = request.headers.get(name);
    if (value !== null && value.trim() !== "") {
      headers[name] = value;
    }
  }
  return headers;
}

// S-226: byte-exact passthrough. `upstream.text()` UTF-8-decodes the
// response, which corrupts binary payloads — image bytes from
// GET /uploads/{id} came back as replacement-character mush and the
// <img> never rendered. arrayBuffer preserves exactly what the API
// sent, JSON and binary alike.
async function bufferedResponse(upstream: Response): Promise<NextResponse> {
  const buf = await upstream.arrayBuffer();
  const res = new NextResponse(buf.byteLength === 0 ? null : buf, {
    status: upstream.status,
    headers: { "Content-Type": upstream.headers.get("Content-Type") ?? "application/json" },
  });
  // S-267: explicit response-header allowlist. The inbox pager reads
  // X-Total-Count (set by the control-plane's paging design, S-239), but
  // forward() only copied Content-Type, so in OIDC mode the browser saw
  // total=0 and hid the pager. Copy it through when present. We deliberately
  // do NOT blanket-forward upstream headers — hop-by-hop headers, cookies,
  // and CORS headers from the control-plane must not leak into the browser.
  // S-385: the ETag is the version a compare-and-set PUT sends back as
  // If-Match (GET /agents/{id}/permissions, /builtin-grants).
  for (const name of ["X-Total-Count", "ETag"]) {
    const value = upstream.headers.get(name);
    if (value !== null) res.headers.set(name, value);
  }
  return res;
}

async function forward(request: NextRequest, method: string, path: string[]): Promise<NextResponse> {
  if (!oidcEnabled()) {
    return NextResponse.json(
      { error: { message: "proxy is only available in OIDC mode; use direct API tokens" } },
      { status: 501 },
    );
  }
  const session = await liveSession(request);
  if (!session) {
    return NextResponse.json({ error: { message: "session expired — please sign in again" } }, { status: 401 });
  }

  const search = new URL(request.url).search;
  const target = `${UPSTREAM}/${path.map(encodeURIComponent).join("/")}${search}`;
  // ADR-0031 (S-477): an EventSource asks for text/event-stream. Only then
  // is the answer streamed through, and only then does a closed tab abort
  // the upstream request (a buffered write must not be cut off midway).
  const wantsStream = (request.headers.get("Accept") ?? "").includes(EVENT_STREAM);
  // Binary-safe body passthrough (S-200 follow-up #2): `request.text()`
  // UTF-8-decodes the body, which corrupts multipart/form-data image
  // uploads — the control-plane then fails ParseMultipartForm ("file
  // field is required") or the magic-byte sniff ("only png, jpeg...").
  // arrayBuffer() preserves the exact bytes for any content type.
  const body =
    method === "GET" || method === "HEAD" ? undefined : await request.arrayBuffer();
  const headers = upstreamHeaders(request, session, wantsStream, body !== undefined);

  try {
    const upstream = await fetch(target, {
      method,
      headers,
      body,
      cache: "no-store",
      ...(wantsStream ? { signal: request.signal } : {}),
    });
    if (wantsStream && upstream.ok && isEventStream(upstream)) {
      return streamResponse(request, upstream, session);
    }
    const res = await bufferedResponse(upstream);
    await setSessionCookie(res, request, session);
    return res;
  } catch (err) {
    return NextResponse.json(
      { error: { message: `upstream request failed: ${err instanceof Error ? err.message : "unknown"}` } },
      { status: 502 },
    );
  }
}

export async function GET(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  return forward(request, "GET", (await ctx.params).path || []);
}
export async function POST(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  return forward(request, "POST", (await ctx.params).path || []);
}
export async function PUT(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  return forward(request, "PUT", (await ctx.params).path || []);
}
export async function PATCH(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  return forward(request, "PATCH", (await ctx.params).path || []);
}
export async function DELETE(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  return forward(request, "DELETE", (await ctx.params).path || []);
}
