// S-394: `next dev` on a laptop has no /api/v1 route in dev or token auth
// mode (the browser calls the API on its own origin; in the cluster the
// chart's ingress routes /api). With SKQUAD_API_BASE_URL set, `next dev`
// forwards /api/v1 to it, for example a `kubectl port-forward` of the
// api-server. The API then sees a loopback caller, so dev auth works
// without apiServer.devAuth.allowRemote. Never in a production build:
// `next build` runs with NODE_ENV=production and gets no rewrite.
export type Rewrite = { source: string; destination: string };

export function devApiRewrites(env: Record<string, string | undefined>): Rewrite[] {
  const upstream = (env.SKQUAD_API_BASE_URL ?? "").trim().replace(/\/+$/, "");
  if (env.NODE_ENV !== "development" || !upstream) {
    return [];
  }
  return [{ source: "/api/v1/:path*", destination: `${upstream}/:path*` }];
}
