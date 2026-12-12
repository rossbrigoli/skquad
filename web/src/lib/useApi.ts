"use client";

import { useCallback, useEffect, useState } from "react";
import { apiGet, type ApiState } from "./api";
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
export type UseApiOptions = { readonly resetOnPathChange?: boolean };

type TaggedState<T> = ApiState<T> & { path: string; errorStatus: number };

function errorStatusOf(err: unknown): number {
  const status = err && typeof err === "object" ? (err as { status?: unknown }).status : undefined;
  return typeof status === "number" ? status : 0;
}

export function useApi<T>(
  path: string,
  pollMs = 0,
  options: UseApiOptions = {},
): ApiState<T> & { errorStatus: number; refresh: () => void } {
  const { token, mode, user } = useAuth();
  const [state, setState] = useState<TaggedState<T>>({ data: null, loading: true, error: "", path, errorStatus: 0 });
  const [tick, setTick] = useState(0);

  const load = useCallback(async () => {
    // Empty path = caller has nothing to fetch (e.g. menu data that only
    // exists in a certain route context). Skip without an error state.
    if (!path) {
      setState({ data: null, loading: false, error: "", path, errorStatus: 0 });
      return;
    }
    const authed = mode === "oidc" ? !!user : !!token;
    if (!authed) {
      setState({ data: null, loading: false, error: "not authenticated", path, errorStatus: 0 });
      return;
    }
    try {
      const data = await apiGet<T>(path, mode === "oidc" ? "" : token);
      setState({ data, loading: false, error: "", path, errorStatus: 0 });
    } catch (err) {
      setState({
        data: null,
        loading: false,
        error: err instanceof Error ? err.message : "request failed",
        path,
        errorStatus: errorStatusOf(err),
      });
    }
  }, [path, token, mode, user]);

  useEffect(() => {
    // Initial fetch is an effect by design; setState lands async.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    load();
    if (!pollMs) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") load();
    }, pollMs);
    return () => window.clearInterval(timer);
  }, [load, pollMs, tick]);

  const refresh = useCallback(() => setTick((t) => t + 1), []);

  if (options.resetOnPathChange && state.path !== path) {
    return { data: null, loading: true, error: "", errorStatus: 0, refresh };
  }
  return { data: state.data, loading: state.loading, error: state.error, errorStatus: state.errorStatus, refresh };
}
