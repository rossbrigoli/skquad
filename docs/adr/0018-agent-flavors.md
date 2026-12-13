# ADR-0018: Agent Flavors Are Named, Admin-Allowlisted Toolchain Profiles

- **Status:** Accepted
- **Date:** 2026-12-01
- **Deciders:** Ross, Sherlock
- **Implements:** S-294 (agent flavours: selectable container image per agent).

## Context

Agents previously always ran the single platform default image
(`image.agentRuntime` → `SKQUAD_AGENT_IMAGE` → Agent CR `spec.image`).
Users want toolchain variety (node/npm, richer Python stacks) without
being handed free-form image control — free-form image choice would
bypass the platform's supply-chain posture, and agent pods must keep
carrying no secrets and no direct egress.

The operator already accepts an arbitrary `spec.image` on the Agent CR,
but that surface is admin-only by convention (direct CR edits), with a
registry allowlist enforced by admin process, not code.

## Decision

1. **Flavor = capability, not authorization.** An `Agent` gains a
   `flavor` field: a short NAME (`base`, `node-dev`, `python-dev`,
   `full-dev`, …) for a toolchain profile — which binaries ship in the
   pod. It changes nothing about egress or grants: the tool-gateway
   remains the authorization layer, agent pods still carry no secrets
   and no direct egress.

2. **The flavor map is the allowlist.** The name→image mapping lives in
   control-plane config (`SKQUAD_AGENT_FLAVORS`, a JSON object sourced
   from the Helm `agentFlavors` values). The API accepts only flavor
   NAMES on create/update and rejects anything not in the map (plus the
   implicit `base`). Images in the map are expected to be pinned by
   digest; introducing images is an admin, chart-level act.

3. **`base` is reserved.** `base` always resolves to
   `SKQUAD_AGENT_IMAGE` (the chart's `image.agentRuntime`); a `base`
   entry in the flavor map is dropped at config load. Pre-S-294 agents
   (flavor `''`/`'base'`) are behaviorally unchanged.

4. **Precedence (highest first).**
   1. An explicit admin edit of the Agent CR's `spec.image`
      (free-form, admin-only, registry-allowlisted by convention) —
      wins until the next control-plane upsert rewrites it.
   2. The agent's flavor resolved through the configured map.
   3. The platform default agent image (unknown/unset flavors fall back).
   Free-form image selection is deliberately NOT exposed on any
   tenant-facing API; the flavor name is the only tenant knob.

5. **Rebuild on edit.** A flavor change updates `spec.image` via the
   normal outbox → CR path; the operator's `CreateOrUpdate` applies the
   new pod template and the Deployment (Recreate strategy, S-135) rolls
   the pod. No operator change was required.

## Consequences

- Flavor images must be built FROM the skquad agent-runtime (they must
  carry the runtime, not stock upstream node/python images). The chart
  ships `agentFlavors: {}`. One flavor image is published: `full`
  (base runtime + Node 22 LTS/npm + Go; S-326, `skquad-agent-full`, built
  by images.yml). An admin adds it to the map pinned by digest. GP-0 added an
  optional per-flavor pod resource class and `agentDefaultFlavor`. The
  node-dev/python-dev/full-dev names in this ADR are examples, not published
  images; any digest in the values file must be a real, admin-confirmed
  digest before production use.
- Follow-up (explicitly out of scope here): npm registry access for
  `node-dev` agents will be a grantable tool-gateway API resource
  (npmjs.org via the governed egress gateway), not pod egress. No
  egress paths were added in S-294.
