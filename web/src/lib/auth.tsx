"use client";

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { apiGet, setApiBaseOverride, type ApiUser } from "./api";

// Token (dev) mode: bearer token pasted/kept in localStorage.
// OIDC mode (UIv2-13): httpOnly session cookie + /proxy; the token never
// reaches the browser. Mode is decided by the server (/auth/config).
const TOKEN_KEY = "***";

export type AuthMode = "token" | "oidc";
type AuthConfig = { mode: AuthMode; localAdmin?: boolean };

type AuthValue = {
  token: string;
  user: ApiUser | null;
  loading: boolean;
  error: string;
  mode: AuthMode;
  localAdmin: boolean;
  // authed is mode-aware: OIDC sessions authenticate via httpOnly cookie, so
  // `token` is legitimately empty there. Gate fetches on `authed`, never on
  // `token` — that pattern silently disabled pages under OIDC (S-121 follow-up).
  authed: boolean;
  setToken: (token: string) => void;
  logout: () => void;
};

const AuthContext = createContext<AuthValue | null>(null);

// S3776: mode detection extracted so the bootstrap effect stays shallow.
async function detectAuthConfig(): Promise<AuthConfig> {
  try {
    const res = await fetch("/auth/config", { cache: "no-store" });
    if (res.ok) {
      const cfg = await res.json();
      if (cfg?.mode === "oidc") return { mode: "oidc" };
      return { mode: "token", localAdmin: cfg?.mode === "token" && cfg.localAdmin === true };
    }
  } catch {
    // Static/dev fallback: token mode.
  }
  return { mode: "token" };
}

// S-427: the signed-in user in OIDC mode, asked for alongside the mode.
// The proxy answers 401 without a usable session, and it refreshes an
// expired access token on the way, so a session that can be refreshed
// counts as signed in (the old /auth/session probe said no to it).
type OidcProbe = { user: ApiUser | null; error: string };

async function probeOidcUser(): Promise<OidcProbe> {
  try {
    const res = await fetch("/proxy/auth/me", {
      cache: "no-store",
      credentials: "same-origin",
      headers: { Accept: "application/json" },
    });
    if (res.ok) return { user: (await res.json()) as ApiUser, error: "" };
    // 401: not signed in. 501: not an OIDC deployment. Neither is an error.
    if (res.status === 401 || res.status === 501) return { user: null, error: "" };
    return { user: null, error: `session check failed (${res.status})` };
  } catch (err) {
    return { user: null, error: err instanceof Error ? err.message : "session check failed" };
  }
}

export function TokenProvider({ children }: { readonly children: ReactNode }) {
  const [token, setToken] = useState("");
  const [user, setUser] = useState<ApiUser | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [mode, setMode] = useState<AuthMode>("token");
  const [localAdmin, setLocalAdmin] = useState(false);
  // S-427: the mode is unknown until /auth/config answers. The token-mode
  // effect waits for it; it used to run at once with an empty token and end
  // loading, which flashed the token form and then the SSO chooser on every
  // reload before the session was even checked.
  const [modeKnown, setModeKnown] = useState(false);

  useEffect(() => {
    let cancelled = false;

    async function bootstrap() {
      // One round trip: the mode and the OIDC user are asked for together
      // (in token mode the user probe gets a 501 and is ignored).
      const [config, probe] = await Promise.all([detectAuthConfig(), probeOidcUser()]);
      if (cancelled) return;
      if (config.mode === "oidc") {
        setApiBaseOverride("/proxy");
        // Not signed in: no auto-redirect. The login screen presents a
        // chooser (SSO vs break-glass) instead of firing the user straight
        // at the IdP, which also keeps an unreachable Dex from producing a
        // redirect loop.
        setUser(probe.user);
        setError(probe.error);
        setMode("oidc");
        setModeKnown(true);
        setLoading(false);
        return;
      }
      setMode("token");
      setLocalAdmin(config.localAdmin === true);
      setModeKnown(true);
      // Token (dev) mode — read localStorage post-hydration to avoid SSR mismatch.
      setToken(window.localStorage.getItem(TOKEN_KEY) ?? "");
    }

    bootstrap().catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    if (!modeKnown || mode !== "token") return;
    let cancelled = false;
    const run = async () => {
      if (!token) {
        if (!cancelled) {
          setUser(null);
          setLoading(false);
        }
        return;
      }
      if (!cancelled) setLoading(true);
      try {
        const me = await apiGet<ApiUser>("/auth/me", token);
        if (!cancelled) {
          setUser(me);
          setError("");
        }
      } catch (err) {
        if (!cancelled) {
          setUser(null);
          setError(err instanceof Error ? err.message : "authentication failed");
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    };
    run().catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [token, mode, modeKnown]);

  const persistToken = useCallback((next: string) => {
    window.localStorage.setItem(TOKEN_KEY, next);
    setToken(next);
  }, []);

  const logout = useCallback(() => {
    if (mode === "oidc") {
      // Full-page navigation: ends the app session and hits the IdP logout.
      // eslint-disable-next-line @next/next/no-location-assign-relative-destination
      window.location.assign("/auth/logout");
      return;
    }
    window.localStorage.removeItem(TOKEN_KEY);
    setToken("");
    setUser(null);
  }, [mode]);

  const authed = mode === "oidc" ? !!user : !!token;

  // Memoize the context value so consumers do not re-render on every
  // provider render (S-126 / S6481).
  const value = useMemo<AuthValue>(
    () => ({ token, user, loading, error, mode, localAdmin, authed, setToken: persistToken, logout }),
    [token, user, loading, error, mode, localAdmin, authed, persistToken, logout],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside TokenProvider");
  return ctx;
}
