"use client";

// S-331: option sources for the grant creation forms. The grant-request
// and standing-grant forms need to name any registry resource and any
// agent; there was no single source for either (resources are listed
// per registry type, agents per squad), so these helpers fan out the
// small number of calls once per form mount and merge.
//
// Auth mirrors useApi exactly (OIDC mode sends no bearer; token mode
// does) so the pickers work under both login modes.

import { useEffect, useState } from "react";
import { apiGet, type Agent, type RegistryResource, type Squad } from "./api";
import { useAuth } from "./auth";
import { RESOURCE_CATEGORIES } from "./resourceCategories";

export type GrantResourceOption = {
  readonly id: string;
  readonly name: string;
  readonly category: string;
  readonly riskTier?: string;
  // MCP resources carry an enumerated tool snapshot; the standing-grant
  // form offers its tool names as suggestions (free text stays allowed —
  // gating happens server-side on the actual call).
  readonly tools: readonly string[];
};

export type GrantAgentOption = {
  readonly id: string;
  readonly name: string;
  readonly squadName: string;
};

function toolNames(resource: RegistryResource): string[] {
  const snapshot = (resource as { tools_snapshot?: unknown }).tools_snapshot;
  if (!Array.isArray(snapshot)) return [];
  return snapshot
    .map((t) => (t && typeof t === "object" ? (t as { name?: unknown }).name : undefined))
    .filter((n): n is string => typeof n === "string" && n !== "");
}

export async function fetchGrantResourceOptions(token: string): Promise<GrantResourceOption[]> {
  const lists = await Promise.all(
    RESOURCE_CATEGORIES.map(async (c) => {
      try {
        const items = (await apiGet<RegistryResource[]>(`/registry/${c.key}`, token)) ?? [];
        return items.map((r) => ({
          id: r.id,
          name: r.name,
          category: c.label,
          riskTier: r.risk_tier,
          tools: toolNames(r),
        }));
      } catch {
        // One unreachable category must not blank the whole picker.
        return [];
      }
    }),
  );
  return lists.flat();
}

export async function fetchGrantAgentOptions(token: string): Promise<GrantAgentOption[]> {
  const squads = (await apiGet<Squad[]>("/squads", token)) ?? [];
  const per = await Promise.all(
    squads.map(async (s) => {
      try {
        const agents = (await apiGet<Agent[]>(`/squads/${s.id}/agents`, token)) ?? [];
        return agents.map((a) => ({ id: a.id, name: a.name, squadName: s.name }));
      } catch {
        return [];
      }
    }),
  );
  return per.flat();
}

export type GrantPickers = {
  readonly resources: readonly GrantResourceOption[];
  readonly agents: readonly GrantAgentOption[];
  readonly loading: boolean;
  readonly error: string;
};

// useGrantPickers loads both option sets once per mount. Forms are
// occasional by design (pre-authorization is a deliberate act), so a
// per-mount fetch beats a polling hook.
export function useGrantPickers(): GrantPickers {
  const { token, mode } = useAuth();
  const [resources, setResources] = useState<GrantResourceOption[]>([]);
  const [agents, setAgents] = useState<GrantAgentOption[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const apiToken = mode === "oidc" ? "" : token;

  useEffect(() => {
    if (!apiToken && mode !== "oidc") return;
    let cancelled = false;
    Promise.all([fetchGrantResourceOptions(apiToken), fetchGrantAgentOptions(apiToken)])
      .then(([res, ag]) => {
        if (cancelled) return;
        setResources(res);
        setAgents(ag);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : "failed to load grant options");
        setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- one load per mount by design
  }, []);

  return { resources, agents, loading, error };
}
