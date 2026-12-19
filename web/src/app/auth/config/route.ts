import { NextResponse } from "next/server";
import { oidcEnabled } from "../../../lib/oidcServer";

// Public: tells the client which auth mode this deployment runs, and, where
// the deployment sets it, how to get a token to paste.
export async function GET() {
  if (oidcEnabled()) return NextResponse.json({ mode: "oidc" });
  const tokenHint = process.env.SKQUAD_TOKEN_HINT;
  return NextResponse.json({ mode: "token", ...(tokenHint ? { tokenHint } : {}) });
}
