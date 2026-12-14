// S-394: `next dev` on a laptop has no /api/v1 route in dev or token auth
// mode (the browser calls the API on its own origin; in the cluster the
// chart's ingress routes /api). With SKQUAD_API_BASE_URL set, `next dev`
// forwards /api/v1 to it, for example a `kubectl port-forward` of the
// api-server. The API then sees a loopback caller, so dev auth works
// without apiServer.devAuth.allowRemote. Headers (Authorization, cookies)
// pass through unchanged.
//
// The dev server then bridges to a dev-admin API: anyone who can reach it
// is a platform admin. Bind it to loopback (`npm run dev -- -H 127.0.0.1`).
//
// Never in a production build: `next build` runs with NODE_ENV=production
// and gets no rewrite. Only http and https upstreams are used.
export type Rewrite = { source: string; destination: string };

export function devApiRewrites(env: Record<string, string | undefined>): Rewrite[] {
  const upstream = trimTrailingSlashes((env.SKQUAD_API_BASE_URL ?? "").trim());
  if (env.NODE_ENV !== "development" || !upstream) {
    return [];
  }
  let scheme: string;
  try {
    scheme = new URL(upstream).protocol;
  } catch {
    throw new Error(`SKQUAD_API_BASE_URL is not a URL: ${upstream}`);
  }
  if (scheme !== "http:" && scheme !== "https:") {
    throw new Error(`SKQUAD_API_BASE_URL must be an http or https URL, got ${scheme}`);
  }
  return [{ source: "/api/v1/:path*", destination: `${upstream}/:path*` }];
}

// A loop, not a regex: /\/+$/ backtracks quadratically on many slashes.
function trimTrailingSlashes(s: string): string {
  let end = s.length;
  while (end > 0 && s[end - 1] === "/") {
    end--;
  }
  return s.slice(0, end);
}
