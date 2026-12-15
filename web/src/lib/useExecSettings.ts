"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { execSettingsStatus, readExecSettings, type ExecSettingsView } from "./execSettings";

// ADR-0028 (S-457): the agent page's exec settings state, read once and
// on reload(). errorStatus 404 means a control plane without the
// endpoint (older image): the section hides. accept() takes a view a
// write answered with.

export type ExecSettingsState = {
  readonly view: ExecSettingsView | null;
  readonly error: string;
  readonly errorStatus: number;
  readonly reload: () => Promise<void>;
  readonly accept: (v: ExecSettingsView) => void;
};

export function useExecSettings(agentId: string, token: string): ExecSettingsState {
  const [view, setView] = useState<ExecSettingsView | null>(null);
  const [error, setError] = useState("");
  const [errorStatus, setErrorStatus] = useState(0);
  const seq = useRef(0);

  const accept = useCallback((v: ExecSettingsView) => {
    seq.current++;
    setView(v);
    setError("");
    setErrorStatus(0);
  }, []);

  const reload = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const v = await readExecSettings(agentId, token);
      if (mine !== seq.current) return;
      setView(v);
      setError("");
      setErrorStatus(0);
    } catch (err) {
      if (mine !== seq.current) return;
      setView(null);
      setError(err instanceof Error && err.message ? err.message : "request failed");
      setErrorStatus(execSettingsStatus(err));
    }
  }, [agentId, token]);

  useEffect(() => {
    // reload() settles its own errors (the catch is only for the floating
    // promise, SonarQube S3735); setState lands async.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    reload().catch(() => undefined);
  }, [reload]);

  return { view, error, errorStatus, reload, accept };
}
