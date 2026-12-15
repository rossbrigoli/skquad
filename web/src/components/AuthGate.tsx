"use client";

import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from "react";
import { useAuth } from "../lib/auth";
import { Loading } from "./Loading";
import styles from "./AuthGate.module.css";

// Gate every page on an authenticated principal.
//
// OIDC mode shows a chooser rather than auto-redirecting: the normal SSO path,
// plus a break-glass admin form when the control-plane advertises it is enabled.
// Token mode (dev) keeps the paste-a-token gate.
export function AuthGate({ children }: { readonly children: ReactNode }) {
  const { token, user, loading, error, mode, localAdmin, setToken } = useAuth();
  const [draft, setDraft] = useState("");
  const [showToken, setShowToken] = useState(false);

  const authed = mode === "oidc" ? !!user : !!token && !error;

  if (loading) {
    return (
      <div className="auth-gate">
        <Loading block>Checking session…</Loading>
      </div>
    );
  }

  if (authed) {
    return <>{children}</>;
  }

  if (mode === "oidc") {
    return <LoginChooser />;
  }

  // The marker keeps the existing token-mode UI and caches working. The
  // control plane still determines and verifies the actual user via /auth/me.
  const useLocal = localAdmin && !showToken;
  return (
    <div className="auth-gate">
      <div className={`card auth-card ${styles.panel}`}>
        <div className={styles.mark} aria-hidden="true" />
        <h1>{useLocal ? "Welcome to Skquad" : "Sign in to Skquad"}</h1>
        <p>
          {useLocal
            ? "This local development workspace gives you administrator access without a token."
            : "Enter your Skquad API token to open your workspace."}
        </p>
        {useLocal ? (
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => token === "local-dev" ? window.location.reload() : setToken("local-dev")}
          >
            Continue as local administrator
          </button>
        ) : (
          <form
            onSubmit={(event: FormEvent) => {
              event.preventDefault();
              setToken(draft.trim());
            }}
          >
            <input
              type="password"
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
              placeholder="skquad API token"
              aria-label="Skquad API token"
              autoFocus
            />
            <button type="submit" className="btn btn-primary" disabled={!draft.trim()}>
              Sign in
            </button>
          </form>
        )}
        {localAdmin ? (
          <button type="button" className="btn" onClick={() => setShowToken(!showToken)}>
            {showToken ? "Back to local sign-in" : "Use an API token"}
          </button>
        ) : null}
        {error ? <div className="notice error" role="alert">{error}</div> : null}
      </div>
    </div>
  );
}

function LoginChooser() {
  const [breakGlass, setBreakGlass] = useState(false);
  const [showForm, setShowForm] = useState(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [bgError, setBgError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    fetch("/auth/breakglass/status", { cache: "no-store" })
      .then((r) => (r.ok ? r.json() : { enabled: false }))
      .then((b: { enabled?: boolean }) => {
        if (!cancelled) setBreakGlass(b.enabled === true);
      })
      .catch(() => setBreakGlass(false));
    return () => {
      cancelled = true;
    };
  }, []);

  const submit = useCallback(
    async (event: FormEvent) => {
      event.preventDefault();
      setBusy(true);
      setBgError(null);
      try {
        const res = await fetch("/auth/breakglass", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username, password }),
        });
        const body = (await res.json().catch(() => ({}))) as { error?: string };
        if (!res.ok) {
          setBgError(body.error ?? "break-glass login failed");
          setBusy(false);
          return;
        }
        // The session cookie is set; reload so the app picks it up.
        window.location.reload();
      } catch {
        setBgError("Could not reach the server.");
        setBusy(false);
      }
    },
    [username, password],
  );

  return (
    <div className="auth-gate">
      <div className="card auth-card">
        <h1 style={{ margin: "0 0 var(--space-2)", fontSize: "var(--text-xl)" }}>Sign in to Skquad</h1>
        <p style={{ color: "var(--ink-muted)", marginTop: 0 }}>
          Choose how you want to authenticate.
        </p>

        <button
          type="button"
          className="btn btn-primary"
          style={{ width: "100%", justifyContent: "center", marginTop: "var(--space-3)" }}
          onClick={() => {
            // Full-page navigation is intentional: /auth/login is a route
            // handler that starts the OAuth redirect — router.push cannot
            // drive a server route handler.
            // eslint-disable-next-line @next/next/no-location-assign-relative-destination
            window.location.href = "/auth/login";
          }}
        >
          Continue with GitHub (SSO)
        </button>

        {breakGlass ? (
          <div style={{ marginTop: "var(--space-4)", borderTop: "1px solid var(--line)", paddingTop: "var(--space-3)" }}>
            {!showForm ? (
              <button
                type="button"
                className="btn"
                style={{ width: "100%", justifyContent: "center" }}
                onClick={() => setShowForm(true)}
              >
                Break-glass admin
              </button>
            ) : (
              <form onSubmit={submit} style={{ display: "grid", gap: "var(--space-2)" }}>
                <div className="notice" style={{ marginBottom: 0 }}>
                  Break-glass bypasses SSO and grants <strong>platform_admin</strong>. It is only
                  reachable from the LAN or Tailscale — never through the public hostname.
                </div>
                <label className="field" style={{ display: "grid", gap: "var(--space-1)" }}>
                  <span>Username</span>
                  <input
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    autoComplete="username"
                    autoFocus
                  />
                </label>
                <label className="field" style={{ display: "grid", gap: "var(--space-1)" }}>
                  <span>Password</span>
                  <input
                    type="password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    autoComplete="current-password"
                  />
                </label>
                <div style={{ display: "flex", gap: "var(--space-2)" }}>
                  <button type="submit" className="btn btn-primary" disabled={busy || !username || !password}>
                    {busy ? <Loading>Signing in…</Loading> : "Sign in as break-glass"}
                  </button>
                  <button
                    type="button"
                    className="btn"
                    onClick={() => {
                      setShowForm(false);
                      setBgError(null);
                    }}
                  >
                    Cancel
                  </button>
                </div>
                {bgError ? <div className="notice error" style={{ marginTop: 0 }}>{bgError}</div> : null}
              </form>
            )}
          </div>
        ) : null}
      </div>
    </div>
  );
}
