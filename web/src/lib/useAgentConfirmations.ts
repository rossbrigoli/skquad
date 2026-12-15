"use client";

// ADR-0028 D5: the agent's approval requests for its chat. Polls
// GET /agents/{id}/confirmations with the last ETag (a 304 keeps what we
// have; the body's etag stands in when a proxy drops the header): every
// 3 s while one is waiting for an answer, the runtime's poll interval,
// else every 10 s like the chat itself. A control plane
// without the route (404) shows no cards.

import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "./api";
import { listAgentConfirmations } from "./grantsApi";
import type { AgentConfirmation } from "./grantsWorkflow";

export const CONFIRMATIONS_POLL_PENDING_MS = 3000;
export const CONFIRMATIONS_POLL_IDLE_MS = 10000;

export function useAgentConfirmations(
  agentId: string,
  token: string,
): { confirmations: AgentConfirmation[]; refresh: () => void } {
  const [confirmations, setConfirmations] = useState<AgentConfirmation[]>([]);
  const etag = useRef<string | null>(null);
  const unsupported = useRef(false);
  const [tick, setTick] = useState(0);

  const refresh = useCallback(() => setTick((n) => n + 1), []);

  // A different agent or caller starts over.
  useEffect(() => {
    etag.current = null;
    unsupported.current = false;
    setConfirmations([]);
  }, [agentId, token]);

  useEffect(() => {
    if (!agentId || unsupported.current) return;
    let cancelled = false;
    listAgentConfirmations(token, agentId, etag.current)
      .then((res) => {
        if (cancelled) return;
        // The body carries the etag too, for a proxy that drops the header.
        const bodyTag = res.data?.etag ? `"${res.data.etag}"` : null;
        etag.current = res.etag ?? bodyTag;
        if (res.data) setConfirmations(res.data.confirmations ?? []);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 404) {
          unsupported.current = true;
          setConfirmations([]);
        }
        // Other failures keep the last list; the next poll retries.
      });
    return () => {
      cancelled = true;
    };
  }, [agentId, token, tick]);

  const waiting = confirmations.some((c) => c.state === "pending");
  useEffect(() => {
    if (!agentId) return;
    const timer = setTimeout(refresh, waiting ? CONFIRMATIONS_POLL_PENDING_MS : CONFIRMATIONS_POLL_IDLE_MS);
    return () => clearTimeout(timer);
  }, [agentId, waiting, tick, refresh]);

  return { confirmations, refresh };
}
