"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import {
  BuiltinGrantsConflictError,
  readBuiltinGrants,
  writeBuiltinGrantChange,
  type BuiltinGrantChange,
  type BuiltinGrantsView,
} from "./builtinGrants";

// S-390: the agent page's built-in grant state, shared by the Built-in
// tools section (group / per-tool controls) and the tools view's "Not
// available" list (its Grant action). One state, one write path:
//
//   - view is the last version read (GET) or written (PUT response);
//     writes are set operations on it (lib/builtinGrants), sent with its
//     etag, re-applied once against a fresh read on 412.
//   - errorStatus 404 means a control plane without the endpoint (older
//     image): callers hide the feature.
//   - busy is true while a write is in flight; callers disable every
//     control, and apply() refuses a second write meanwhile.
//   - reloadKey: re-read when it changes (the agent's resource grants:
//     a system-web change through /permissions flips web_fetch, ADR-0023
//     D6).
//
// A read and a write never race to set the view:
//   - a read that started before a write is superseded by it (each
//     carries a sequence number; only the newest result is kept);
//   - a read asked for while a write is in flight (the reload on
//     reloadKey, a retry) is deferred and runs once the write settles.
//     Run at once, its GET could be served before the PUT commits and
//     would then replace the write's answer with the pre-write set.

export type BuiltinGrantsState = {
  readonly view: BuiltinGrantsView | null;
  readonly loading: boolean;
  readonly error: string;
  readonly errorStatus: number;
  readonly busy: boolean;
  readonly reload: () => void;
  // Applies the change; rejects (after updating state) when it fails, so
  // the caller can show the error next to the control that was used.
  readonly apply: (change: BuiltinGrantChange) => Promise<void>;
};

function statusOf(err: unknown): number {
  const status = err && typeof err === "object" ? (err as { status?: unknown }).status : undefined;
  return typeof status === "number" ? status : 0;
}

export function useBuiltinGrants(
  agentId: string,
  token: string,
  reloadKey: string,
  onChanged?: () => void,
): BuiltinGrantsState {
  const [view, setView] = useState<BuiltinGrantsView | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [errorStatus, setErrorStatus] = useState(0);
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const reloadAfterWrite = useRef(false);
  const seq = useRef(0);
  const viewRef = useRef<BuiltinGrantsView | null>(null);
  const onChangedRef = useRef(onChanged);
  useEffect(() => {
    onChangedRef.current = onChanged;
  }, [onChanged]);

  const accept = useCallback((v: BuiltinGrantsView) => {
    viewRef.current = v;
    setView(v);
    setError("");
    setErrorStatus(0);
    setLoading(false);
  }, []);

  const load = useCallback(async () => {
    if (busyRef.current) {
      reloadAfterWrite.current = true;
      return;
    }
    const mine = ++seq.current;
    try {
      const v = await readBuiltinGrants(agentId, token);
      if (mine === seq.current) accept(v);
    } catch (err) {
      if (mine !== seq.current) return;
      viewRef.current = null;
      setView(null);
      setError(err instanceof Error && err.message ? err.message : "request failed");
      setErrorStatus(statusOf(err));
      setLoading(false);
    }
  }, [agentId, token, accept]);

  useEffect(() => {
    // Fetch on mount and whenever the resource grants change; setState
    // lands async.
    // load() settles its own errors (it never rejects), so the calls below
    // need no catch.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    load();
  }, [load, reloadKey]);

  const reload = useCallback(() => {
    load();
  }, [load]);

  const apply = useCallback(
    async (change: BuiltinGrantChange) => {
      const base = viewRef.current;
      if (busyRef.current || !base) return;
      busyRef.current = true;
      setBusy(true);
      // A write supersedes any read in flight.
      const mine = ++seq.current;
      try {
        const next = await writeBuiltinGrantChange(agentId, token, base, change);
        if (mine === seq.current) accept(next);
        onChangedRef.current?.();
      } catch (err) {
        // The set changed twice under us, or the write failed for a
        // reason the stored view may not reflect: re-read (once the write
        // has settled) so the controls show what the agent holds now.
        if (err instanceof BuiltinGrantsConflictError || statusOf(err) === 412) reloadAfterWrite.current = true;
        throw err;
      } finally {
        busyRef.current = false;
        setBusy(false);
        if (reloadAfterWrite.current) {
          reloadAfterWrite.current = false;
          load();
        }
      }
    },
    [agentId, token, accept, load],
  );

  return { view, loading, error, errorStatus, busy, reload, apply };
}
