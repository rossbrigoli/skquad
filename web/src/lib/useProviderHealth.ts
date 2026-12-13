"use client";

// S-401 — provider health for Settings → AI models. Health is the S-180
// connection probe (POST /registry/ai-providers/test with provider_id:
// the provider's model list with its stored key, no tokens spent), run
// once per active provider when the tab opens, and again on Recheck.

import { useCallback, useEffect, useRef, useState } from "react";
import { apiPost, type AIProvider } from "./api";
import { useAuth } from "./auth";
import type { ProviderHealth } from "./modelLandscape";
import { parseTestResult, TEST_TIMEOUT_MS } from "./providerTest";

export function healthFromProbe(body: unknown): ProviderHealth {
  const r = parseTestResult(body);
  if (r.ok) return { state: "ok", latencyMs: r.latency_ms };
  return {
    state: "bad",
    reason: r.reason,
    latencyMs: r.latency_ms,
    detail: r.detail,
  };
}

export function useProviderHealth(
  providers: AIProvider[] | undefined,
  enabled: boolean,
) {
  const { token, mode } = useAuth();
  const [health, setHealth] = useState<Record<string, ProviderHealth>>({});
  const started = useRef(new Set<string>());

  const probe = useCallback(
    (id: string) => {
      setHealth((h) => ({ ...h, [id]: { state: "checking" } }));
      apiPost<unknown>(
        "/registry/ai-providers/test",
        mode === "oidc" ? "" : token,
        { provider_id: id },
        { timeoutMs: TEST_TIMEOUT_MS },
      )
        .then((body) =>
          setHealth((h) => ({ ...h, [id]: healthFromProbe(body) })),
        )
        .catch((err: unknown) =>
          setHealth((h) => ({
            ...h,
            [id]: {
              state: "bad",
              reason: "provider_error",
              latencyMs: 0,
              detail: err instanceof Error ? err.message : "check failed",
            },
          })),
        );
    },
    [token, mode],
  );

  useEffect(() => {
    if (!enabled || !providers) return;
    for (const p of providers) {
      if (started.current.has(p.id)) continue;
      started.current.add(p.id);
      if (p.status !== "active") {
        setHealth((h) => ({ ...h, [p.id]: { state: "skipped" } }));
        continue;
      }
      probe(p.id);
    }
  }, [providers, enabled, probe]);

  return { health, recheck: probe };
}
