// Shared by the two server-side forwarders to the control-plane API:
// /proxy/* (OIDC: the session cookie becomes a bearer) and /api/v1/* (token
// auth mode: the browser's own bearer passes through).

export function apiUpstream(): string {
  return (process.env.SKQUAD_API_BASE_URL || "http://localhost:8090/api/v1").replace(/\/$/, "");
}

// The target URL, or null for a path that would climb out of the API prefix.
export function upstreamTarget(base: string, path: string[], requestUrl: string): string | null {
  if (path.some((segment) => segment === "." || segment === "..")) return null;
  return `${base}/${path.map(encodeURIComponent).join("/")}${new URL(requestUrl).search}`;
}

// S-390 (ADR-0023 D4): explicit request-header allowlist. If-Match carries
// the version a compare-and-set write was built from; If-None-Match
// (ADR-0028 D5) is the version a polled GET already has.
export function copyConditionalHeaders(from: Headers, to: Record<string, string>): void {
  for (const name of ["If-Match", "If-None-Match"]) {
    const value = from.get(name);
    if (value !== null && value.trim() !== "") {
      to[name] = value;
    }
  }
}

// S-226: byte-exact passthrough. `upstream.text()` UTF-8-decodes the
// response, which corrupts binary payloads (image bytes from
// GET /uploads/{id}). S-267: explicit response-header allowlist:
// X-Total-Count drives paging, ETag (S-385) drives compare-and-set.
// Hop-by-hop, cookie and CORS headers never reach the browser.
export async function bufferedResponse(upstream: Response): Promise<Response> {
  const buf = await upstream.arrayBuffer();
  const headers = new Headers({
    "Content-Type": upstream.headers.get("Content-Type") ?? "application/json",
  });
  for (const name of ["X-Total-Count", "ETag"]) {
    const value = upstream.headers.get(name);
    if (value !== null) headers.set(name, value);
  }
  const bodyless = buf.byteLength === 0 || upstream.status === 204 || upstream.status === 304;
  return new Response(bodyless ? null : buf, { status: upstream.status, headers });
}
