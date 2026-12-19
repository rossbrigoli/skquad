"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { apiGet, type ApiState } from "./api";
import { apiCacheKey, fetchShared, readApiCache } from "./apiCache";
import { useAuth } from "./auth";

// Minimal fetch-on-mount state hook for v2 pages. Polls only while the tab is
// visible to keep background load off the shared control-plane API.
//
// errorStatus is the HTTP status of the last failed fetch (0 when the error
// has none, e.g. a network failure), so callers can tell a 404 from a 500.
//
// By default a path change keeps the previous path's data (loading=false)
// until the new fetch lands. With { resetOnPathChange: true } the hook
// instead reports loading=true and data=null until data for the CURRENT
// path arrives, so a caller never reads one path's rows as another's.
//
// S-427:
//   - Answers are cached per signed-in identity and path (apiCache.ts). A
//     path read before shows its last answer at once, then refreshes; two
//     readers of one path share one request; refresh() always refetches.
//   - Before the session is known the hook reports loading, not an error.
//     It used to report "not authenticated", which pages showed as an
//     error banner for the moment between sign-in and the first answer.
export type UseApiOptions = {
  readonly resetOnPathChange?: boolean;
  // Persistent layouts can revalidate on navigation without clearing cached data.
  readonly revalidateKey?: string;
};

type TaggedState<T> = ApiState<T> & { path: string; errorStatus: number };

function errorStatusOf(err: unknown): number {
  const status = err && typeof err === "object" ? (err as { status?: unknown }).status : undefined;
  return typeof status === "number" ? status : 0;
}

function initialState<T>(path: string, key: string): TaggedState<T> {
  const cached = key ? readApiCache<T>(key) : undefined;
  if (cached !== undefined) {
    return { data: cached, loading: false, error: "", path, errorStatus: 0 };
  }
  return { data: null, loading: true, error: "", path, errorStatus: 0 };
}

export function useApi<T>(
  path: string,
  pollMs = 0,
  options: UseApiOptions = {},
): ApiState<T> & { errorStatus: number; refresh: () => void; refreshAsync: () => Promise<void> } {
  const { token, mode, user } = useAuth();
  const authed = mode === "oidc" ? !!user : !!token;
  const identity = mode === "oidc" ? user?.id ?? "" : token;
  const key = path && authed ? apiCacheKey(identity, path) : "";
  const [state, setState] = useState<TaggedState<T>>(() => initialState<T>(path, key));
  const [tick, setTick] = useState(0);
  // Only the newest load may set state: an older, slower answer is dropped.
  const latest = useRef(0);

  const load = useCallback(
    async (force: boolean) => {
      // Empty path = caller has nothing to fetch (e.g. menu data that only
      // exists in a certain route context). Skip without an error state.
      if (!path) {
        setState({ data: null, loading: false, error: "", path, errorStatus: 0 });
        return;
      }
      if (!authed) {
        // The session is still being checked (AuthGate shows the sign-in
        // screen if there is none): wait, quietly.
        setState({ data: null, loading: true, error: "", path, errorStatus: 0 });
        return;
      }
      const cached = readApiCache<T>(key);
      if (cached !== undefined) {
        setState((prev) =>
          prev.path === path && prev.data !== null
            ? prev
            : { data: cached, loading: false, error: "", path, errorStatus: 0 },
        );
      }
      const id = ++latest.current;
      try {
        const data = await fetchShared<T>(key, () => apiGet<T>(path, mode === "oidc" ? "" : token), force);
        if (id !== latest.current) return;
        setState({ data, loading: false, error: "", path, errorStatus: 0 });
      } catch (err) {
        if (id !== latest.current) return;
        setState({
          data: null,
          loading: false,
          error: err instanceof Error ? err.message : "request failed",
          path,
          errorStatus: errorStatusOf(err),
        });
      }
    },
    [path, key, authed, token, mode],
  );

  useEffect(() => {
    // Initial fetch is an effect by design; setState lands async. A load
    // after refresh() (tick > 0) is forced past any in-flight read.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    load(tick > 0);
    if (!pollMs) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") load(false);
    }, pollMs);
    return () => window.clearInterval(timer);
  }, [load, pollMs, tick, options.revalidateKey]);

  const refresh = useCallback(() => setTick((t) => t + 1), []);
  // For a user-initiated check that needs to show progress until the read
  // settles. Use the same cache, error handling and stale-response guard.
  const refreshAsync = useCallback(() => load(true), [load]);

  if (state.path !== path) {
    // The path changed and its first load has not landed: a cached answer
    // for the new path is right at once.
    const cached = key ? readApiCache<T>(key) : undefined;
    if (cached !== undefined) {
      return { data: cached, loading: false, error: "", errorStatus: 0, refresh, refreshAsync };
    }
    if (options.resetOnPathChange) {
      return { data: null, loading: true, error: "", errorStatus: 0, refresh, refreshAsync };
    }
  }
  return { data: state.data, loading: state.loading, error: state.error, errorStatus: state.errorStatus, refresh, refreshAsync };
}
