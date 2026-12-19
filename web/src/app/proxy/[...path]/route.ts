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
import { apiUpstream, bufferedResponse, copyConditionalHeaders, upstreamTarget } from "../../../lib/apiForward";

// /proxy/* — server-side forwarder to the control-plane API (UIv2-13).
// The access token never leaves the server: the browser authenticates to this
// route with the httpOnly session cookie, and we attach the bearer header
// upstream. Expired access tokens are refreshed transparently.

const UPSTREAM = apiUpstream();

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
  copyConditionalHeaders(request.headers, headers);
  return headers;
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

  const target = upstreamTarget(UPSTREAM, path, request.url);
  if (!target) {
    return NextResponse.json({ error: { message: "invalid path" } }, { status: 400 });
  }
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
    const buffered = await bufferedResponse(upstream);
    const res = new NextResponse(buffered.body, buffered);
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
