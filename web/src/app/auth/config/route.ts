import { NextResponse } from "next/server";
import { isPlatformAdmin } from "../../../lib/aimodels";
import { oidcEnabled } from "../../../lib/oidcServer";

const loopback = new Set(["127.0.0.1", "localhost", "[::1]"]);

// The development API handles local requests without a bearer. Confirm that
// behavior against the same upstream as the Next dev rewrite before offering
// the shortcut. Never use cookies or credentials from the incoming request.
async function localAdminAvailable(request: Request) {
  if (process.env.NODE_ENV !== "development" || process.env.SKQUAD_LOCAL_DEV !== "true") return false;
  if (process.env.NEXT_PUBLIC_SKQUAD_API_BASE_URL && process.env.NEXT_PUBLIC_SKQUAD_API_BASE_URL !== "/api/v1") return false;
  try {
    const host = request.headers.get("host");
    if (!host || !loopback.has(new URL("http://" + host).hostname)) return false;
    const base = new URL(process.env.SKQUAD_API_BASE_URL ?? "");
    if (!loopback.has(base.hostname) || base.username || base.password || base.search || base.hash) return false;
    if (base.protocol !== "http:" && base.protocol !== "https:") return false;
    const response = await fetch(base.href.replace(/\/+$/, "") + "/auth/me", {
      cache: "no-store",
      credentials: "omit",
      redirect: "error",
      signal: AbortSignal.timeout(3000),
    });
    if (!response.ok) return false;
    const user = await response.json();
    return Boolean(user?.id) && isPlatformAdmin(user.role);
  } catch {
    return false;
  }
}

// Public: tells the client which auth mode this deployment runs.
export async function GET(request: Request) {
  if (oidcEnabled()) return NextResponse.json({ mode: "oidc" });
  if (await localAdminAvailable(request)) return NextResponse.json({ mode: "token", localAdmin: true });
  return NextResponse.json({ mode: "token" });
}
