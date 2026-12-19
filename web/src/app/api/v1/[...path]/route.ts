import { NextRequest, NextResponse } from "next/server";
import { apiUpstream, bufferedResponse, copyConditionalHeaders, upstreamTarget } from "../../../../lib/apiForward";
import { oidcEnabled } from "../../../../lib/oidcServer";

// /api/v1/* — forwards the browser's API calls to the control plane in token
// auth mode (ADR-0032), so the console works through a port-forward of the
// web Service alone, with no ingress routing /api.
//
// It adds no credential: the caller's own Authorization header passes
// through and the control plane decides. Off unless SKQUAD_API_FORWARD=true,
// and never in OIDC mode, which uses /proxy.

function errorResponse(status: number, message: string): Response {
  return NextResponse.json({ error: { message } }, { status });
}

function upstreamHeaders(request: NextRequest, hasBody: boolean): Record<string, string> {
  const headers: Record<string, string> = { Accept: "application/json" };
  const authorization = request.headers.get("Authorization");
  if (authorization) headers.Authorization = authorization;
  if (hasBody) headers["Content-Type"] = request.headers.get("Content-Type") || "application/json";
  copyConditionalHeaders(request.headers, headers);
  return headers;
}

async function forward(request: NextRequest, ctx: { params: Promise<{ path: string[] }> }): Promise<Response> {
  if (process.env.SKQUAD_API_FORWARD !== "true" || oidcEnabled()) {
    return errorResponse(404, "not found");
  }
  const target = upstreamTarget(apiUpstream(), (await ctx.params).path || [], request.url);
  if (!target) return errorResponse(400, "invalid path");

  const method = request.method;
  const body = method === "GET" || method === "HEAD" ? undefined : await request.arrayBuffer();
  try {
    const upstream = await fetch(target, {
      method,
      headers: upstreamHeaders(request, body !== undefined),
      body,
      cache: "no-store",
    });
    return await bufferedResponse(upstream);
  } catch (err) {
    return errorResponse(502, `upstream request failed: ${err instanceof Error ? err.message : "unknown"}`);
  }
}

export { forward as GET, forward as POST, forward as PUT, forward as PATCH, forward as DELETE };
