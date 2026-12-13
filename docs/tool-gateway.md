# skquad — Tool Gateway & Governed Egress Design

> **Status:** Draft v1 — FOR REVIEW (not built)
> **Author:** Sherlock, 2026-10-06
> **Supersedes/extends:** [resource-registry.md](resource-registry.md) (connector semantics),
> [ADR-0012](adr/0012-builtin-platform-tools.md) BT-6 (control-plane fetch proxy)
> **ADRs:** [0013 Tool Gateway](adr/0013-tool-gateway.md),
> [0014 Browser-as-a-Service](adr/0014-browser-as-a-service.md),
> [0015 Three-Party Grant Model](adr/0015-three-party-grant-model.md)

---

## 1. Context & current state

Today:

- Agent pods run **default-deny egress NetworkPolicy** (DNS + `skquad-system` only).
  Agents have **no web path**.
- `web_fetch` / `web_search` are proxied **through the control plane**
  (ADR-0012 BT-6) with a dial-time SSRF guard. Provider keys never reach the runtime.
- The **resource registry** exists: admin registers resources, squad owners grant
  them to agents, agents discover via `GET /api/v1/agents/me/resources`.
  Types today: `llm_provider`, `skill`, `tool`, `api`, `knowledge_base`,
  `project_workspace`. Connector semantics are immature ("generated network
  egress … remain follow-up work").

What's missing is a **general, governed egress plane**: arbitrary REST APIs, MCP
servers, and browser automation, each grantable per-agent with policy ceilings,
credential custody, and semantic audit.

## 2. Goals

1. Agents gain access to **web (GET), REST APIs, MCP servers, and a headless
   browser** — all as *registered, grantable resources*.
2. **Zero credentials in the sandbox.** No agent-visible tokens, keys, or CAs.
3. **No privilege escalation**: an owner can only grant what they can delegate,
   within the admin-set ceiling.
4. **Semantic audit**: every call logged as
   `(agent, task, resource, operation, args-digest, decision, latency, bytes)`.
5. **Fast revocation**: grant/resource deletion effective ≤ 30 s; global kill switch.
6. Reuse, not replace: extend the existing registry, audit, metering, and the
   BT-6 SSRF guard.

## 3. Non-goals (v1)

- Raw TCP/tunnel egress, SSH, git-over-ssh passthrough.
- TLS MITM / DLP inspection of arbitrary TLS.
- Authenticated browser sessions (cookie/login broker) — deferred to Phase 3.5.
- Replacing the LLM gateway (separate concern, unchanged).

## 4. Architecture overview

```
┌────────────────────────── agent sandbox (default-deny netpol) ──────────────────┐
│  agent pod: pinned image, NO secrets, NO direct egress except ▼                 │
└──────────────┬──────────────────────────────────────────────────────────────────┘
               │ only allowed: DNS, control-plane, tool-gateway (cluster-internal)
               ▼
┌───────────────────────────── skquad-system ────────────────────────────────────┐
│  Control Plane (brain)          Tool Gateway (muscle)                           │
│  - resource registry (extend)   - stateless, horizontally scalable              │
│  - grant engine + ceilings      - authn (agent credential)                      │
│  - credential vault (K8s        - drivers: web │ rest │ mcp │ browser-session   │
│    secret refs, never handed    - SSRF guard (shared lib, dial-time)            │
│    out)                         - per-request policy + rate limit               │
│  - approval workflows           - audit + metering sink                         │
│  - audit store                  - routes ONLY to registered+granted endpoints   │
│                                 └──────────────┬───────────────────────────────┘
└────────────────────────────────────────────────┼───────────────────────────────┘
                                                 ▼  (gateway = only component with general internet egress)
                       External: REST APIs · MCP servers · web sites
                                                 ▲
                       ┌───────────────────────────┴──────────┐
                       │ skquad-browser ns (quarantine zone)  │
                       │ Browser Service (Playwright MCP)     │
                       │ ephemeral contexts; egress: web only │
                       │ (no internal ranges, guard at proxy) │
                       └──────────────────────────────────────┘
```

**Capability inversion:** agents hold no network capability primitive. Their
entire network world is the set of resources granted to them, each addressed by
`resource_id` through the gateway. "Broad web read" is an explicitly registered,
explicitly granted object — never an implicit hole.

## 5. Components

### 5.1 Control Plane (extensions)

1. **Typed resource definitions.** Extend registry rows with a typed config +
   **policy ceiling** (see §7). New types: `web`, `rest`, `mcp`
   (`browser` is an `mcp` resource bound to the managed Browser Service).
   The existing `api` type migrates to `rest` (alias kept for compatibility).
2. **Grant engine** with the no-escalation rule (§8) and risk-tier routing (§9).
3. **Credential vault.** Unchanged pattern: `auth_ref` → K8s Secret (or external
   secrets manager). Resolved only by the gateway at call time via internal API;
   raw secrets never cross the CP boundary to clients (already enforced today).
4. **Approval workflows** (Phase 4): grant request → resource-owner approval →
   admin co-sign (tier-dependent). Modeled as audit-event-backed state machine.
5. **Policy read API** for the gateway:
   `GET /internal/v1/policy?agent=<id>` → grants + ceilings + resource defs,
   ETag-cached. Gateway never reads the vault directly; it fetches
   *credential material* via a dedicated, mTLS/internal-only
   `POST /internal/v1/credentials/{ref}` with its own service identity.
   (As built: `GET /internal/v1/credentials?resource=<id>&agent=<id>`,
   authenticated by the shared internal token until ADR-0021 PR-2; see
   §5.2 "CP↔gateway authentication".)

   > **As built + S-359 PR-1/PR-1b/PR-1c (internal API hardening).** The
   > credential fetch shipped as `GET /internal/v1/credentials?resource=<id>&agent=<id>`
   > with no mTLS and no caller identity; until S-359 the whole
   > `/internal/v1` surface on the api-server's `:8080` relied on
   > NetworkPolicy alone, which every squad pod could pass. Three layers now
   > apply until the authenticated internal listener lands (S-359 PR-2..PR-4):
   >
   > - **PR-1c internal token (interim)** on `/policy`, `/credentials`,
   >   `/confirmation/check`, `/confirmation/consume`, `/resource-usage`:
   >   the request must carry `X-Skquad-Internal-Token` equal to
   >   `SKQUAD_GATEWAY_INTERNAL_TOKEN` (the same Secret the CP already
   >   sends to the gateway's MCP enumerate endpoint), compared in constant
   >   time. Missing or wrong ⇒ `401 internal_token_invalid`; a CP without
   >   the token ⇒ `503 internal_auth_unconfigured` on every one of these
   >   routes (fail closed, logged at startup). The check runs before the
   >   IP guard and is **independent of it**: `SKQUAD_INTERNAL_IP_GUARD=disabled`
   >   or dev/memory mode never turn it off. Why it exists: the IP guard
   >   admits anything from a gateway pod IP, including a URL that an agent
   >   asks a gateway driver (web, REST, MCP; browser navigation leaves from the browser-service pod, which the guard does not admit) to fetch, such as
   >   `http://<api-server>/internal/v1/credentials?resource=R&agent=B`.
   >   The gateway sends the header only from its CP clients, never through
   >   a driver, so that confused-deputy request has no token. Counted in
   >   `internal_token_decisions_total{decision}` (allowed, missing,
   >   invalid, unconfigured). **Rollout order:** the gateway release that
   >   sends the header must be deployed before the CP release that
   >   requires it, or every governed call fails with 401. The token stays
   >   required on the legacy `:8080` routes until they are deleted
   >   (ADR-0021 release N+1); the PR-2 `:8081` TokenReview listener never
   >   accepts it, so no route accepts both.
   > - **PR-1b source-IP guard** on `/policy`, `/credentials`,
   >   `/confirmation/check`, `/confirmation/consume`, `/resource-usage`:
   >   the TCP source IP (`RemoteAddr`, never `X-Forwarded-For`) must be a
   >   Running pod in the control plane's own namespace matching
   >   `app.kubernetes.io/component=tool-gateway`, listed with the CP's
   >   existing namespaced `pods: list` RBAC and cached 5s
   >   (`SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS`, 1..10; capped because a
   >   deleted gateway pod's IP stays admitted for up to the TTL plus
   >   kube-apiserver status lag; selector override
   >   `SKQUAD_INTERNAL_IP_GUARD_SELECTOR`). Anything else gets
   >   `403 internal_source_not_allowed`; a pod-list failure or an empty
   >   gateway set denies everything (fail closed). On by default whenever
   >   `SKQUAD_K8S_ENABLED=true`; off (loud startup WARN) in dev/memory
   >   mode or with `SKQUAD_INTERNAL_IP_GUARD=disabled`. Decisions are
   >   counted in `internal_ip_guard_decisions_total{decision,reason}`.
   >   The drift routes (`/drift-reports`, `/artifact-resources`) are
   >   exempt from the guard and the internal token — they carry the
   >   drift bearer token, their caller is the terminal-service drift
   >   runner in the terminal namespace, and the gateway never calls them.
   > - **PR-1 grant checks in the CP:** `/credentials` requires `agent=`
   >   (UUID) and an active grant on the resource from the same source as
   >   the `/policy` snapshot (`403 credential_not_granted`; uniform for
   >   unknown resources). Every access, served or denied, is audited
   >   with `remote_addr` and how the caller was admitted (no
   >   authenticated identity is claimed). `/confirmation/check` requires
   >   the same grant before any standing-grant match, pending row or
   >   owner inbox message (`403 resource_not_granted`), and
   >   `/confirmation/consume` re-checks it before releasing an approval
   >   (`{allowed:false, reason:"grant_revoked"}`, approval not claimed).
   >   `/resource-usage` accepts `count` 1..1000 and a timestamp within
   >   ±1h of server time. The api-server sets `ReadHeaderTimeout: 10s`.

   > **Secret strip in the policy document (as built, S-386).** Registry
   > schemas keep secrets out of `endpoint_config`, `policy_ceiling` and
   > grant `constraints` (credentials live behind `auth_ref`). As defense in
   > depth, the CP still strips secret-looking keys before it emits these
   > documents, both in `/internal/v1/policy` (config, ceiling, constraints,
   > `tools_snapshot`) and in the runtime view (`/agents/me/resources`, task
   > context: endpoint config and constraints). A key is stripped when it
   > contains `secret`, `password`, `passwd`, `token`, `apikey`,
   > `credential`, `authorization`, `authref`, `privatekey` or `accesskey`,
   > ignoring case, `-` and `_` (so `x-api-key` matches). The strip is
   > schema-aware (`stripWithShape` in `control-plane/internal/httpapi/egress.go`).
   > Keys that are names rather than fields are kept, because dropping them
   > drops the rule or parameter itself:
   >
   > - `per_tool` at the top of an `mcp` ceiling or constraints (tool names;
   >   before S-386 a rule for `rotate_token` or `get_credentials` was lost
   >   in transit, so the TG-8 confirmation gate never saw it and the call
   >   ran without owner approval);
   > - `host_groups` at the top of an `ssh` ceiling (group names). Grant
   >   constraints carry `host_groups_allow`, never `host_groups`, so ssh
   >   constraints get the full strip;
   > - JSON Schema name maps (`properties`, `patternProperties`, `$defs`,
   >   `definitions`, `dependentSchemas`, `dependentRequired`,
   >   `dependencies`) in each `inputSchema` of an `mcp` `tools_snapshot`,
   >   found by grammar position, so a parameter named `properties` works.
   >
   > A name that does not look secret is handled as before. A
   > secret-looking name is the new case, so only the structure a reader
   > needs crosses the wire under it:
   >
   > - The name must fit its grammar: MCP tool and parameter names
   >   `^[A-Za-z0-9_.-]{1,128}$`, ssh group names `^[a-z0-9_-]+$` (as the
   >   ceiling validator requires). Otherwise (for example secret text in
   >   the key, `token=sk-...`) a host group or parameter is dropped as
   >   before, and a `per_tool` map becomes `"[redacted]"` as a whole,
   >   because dropping the one rule would un-gate that tool.
   > - The entry must be an object (`per_tool`, `host_groups`), an object or
   >   boolean (schema maps), or a list of names (`dependentRequired`,
   >   `dependencies`). Anything else becomes `"[redacted]"`.
   > - Inside the entry, secret-looking keys are still stripped
   >   (`per_tool.rotate_token.api_key`), and every string or number is
   >   replaced by `"[redacted]"` except at structural positions: `hosts` and
   >   `tier` of a host group, and `type`, `format`, `$ref`, `required` and
   >   numeric bounds of a schema. Booleans pass, so the confirmation flags
   >   still arrive.
   >
   > The confirmation gate and the mcp driver treat a `"[redacted]"` rule,
   > flag or `per_tool` map as malformed and gate or deny (fail closed). The
   > mcp driver decodes the whole layer at once, so one such entry denies
   > every tool on that grant, not just the oddly named one. A redacted
   > rule or flag can only come from the grant-request path, which stores
   > `requested_scope` without `ValidateGrant`; a redacted `per_tool` map
   > can also come from a validated ceiling whose secret-looking tool name
   > falls outside the grammar. `endpoint_config`, every other position,
   > every other resource type and any document that does not match the
   > expected shape get the full strip. `tools_hash` covers the unstripped
   > snapshot. The CP↔gateway contract is pinned by
   > `tool-gateway/internal/policy/testdata/s386_cp_policy_grant.json`: a CP
   > test checks its emitted bytes against it (regenerate with
   > `SKQUAD_UPDATE_S386_FIXTURE=1`), and the gateway's confirmation-gate and
   > mcp-fold tests run it.

### 5.2 Tool Gateway (new component)

- **Deployment:** separate Deployment + Service in `skquad-system`; separate
  binary in the skquad repo (`tool-gateway/`, Go). Stateless; HPA on RPS.
- **Authn:** existing agent credentials (ADR-0007). Same verifier as CP.
  No anonymous access.
- **CP↔gateway authentication (as built, S-359 PR-1c; interim):** the two
  components share one internal token (`SKQUAD_GATEWAY_INTERNAL_TOKEN`, chart
  `toolGateway.internalToken` / `toolGateway.internalTokenSecret`, required
  when the gateway is enabled). It is sent as `X-Skquad-Internal-Token` in
  both directions and is distinct from the LiteLLM callback token.
  - **CP → gateway:** required on `POST /internal/mcp/enumerate` (TG-5).
  - **Gateway → CP:** sent on every call to the CP's `/internal/v1` API
    (policy, credentials, confirmation check/consume, resource-usage). All
    CP clients build their HTTP client with `internal/cpclient`, which adds
    the header only for the configured CP origin and never follows
    redirects. Driver HTTP clients are separate and never carry it, so an
    agent that points the web driver at the CP's `/internal/v1` API gets a
    request without the token. A guard test fails the build if a package
    that calls `/internal/v1/` builds its own `http.Client`, or if a driver
    package imports `cpclient`.
  - **Missing token:** the gateway logs a startup warning and calls the CP
    without the header (it does not crash, so installs keep working during
    the transition); the CP refuses those calls once it enforces the token.
  - **Replacement (ADR-0021 release N, S-359):**
    - The api-server serves `/internal/v1` on a second listener, `:8081`,
      behind the Service `<api-server>-internal`. It accepts only projected
      ServiceAccount tokens, checked with TokenReview, and never the shared
      token.
    - The gateway runs as its own ServiceAccount (chart
      `toolGateway.serviceAccount`, no RBAC). The chart mounts a projected
      token for the CP's audience at
      `toolGateway.controlPlaneIdentity.tokenPath`.
    - With `SKQUAD_CP_INTERNAL_URL` and `SKQUAD_CP_TOKEN_FILE` both set
      (chart `toolGateway.controlPlaneIdentity.enabled: true`), every CP
      client sends `Authorization: Bearer <token>` to the internal URL. The
      token is read from the file on each request, so kubelet rotation is
      picked up. The shared token is never sent there. With neither set,
      the gateway uses the legacy URL and shared token as before. Setting
      only one of them, an invalid URL, or an empty or unreadable token
      file fails startup.
    - Readiness: with workload identity, a CP answer that refuses the
      gateway's identity for a configuration reason (401
      `workload_token_missing` or `workload_token_invalid`, 403
      `workload_not_authorized`, 503 `internal_auth_unconfigured`) does
      not count as "CP reachable", so `/readyz` stays 503. A broken
      cut-over cannot replace working gateway pods. A transient refusal
      (503 `internal_auth_unavailable`) leaves readiness unchanged: an
      accepted pod stays Ready through a short kube-apiserver outage, and
      a new pod stays NotReady until the CP has accepted it once. The
      call still fails closed. Every other HTTP answer still counts as
      reachable.
    - The chart switches the gateway over in a second step (N-b), after
      images with release N are live. Rolling the gateway back is
      `controlPlaneIdentity.enabled: false`, because the legacy routes are
      still served until N+1. Rolling the api-server image back below
      release N needs the whole N-b chart change reverted (scrape port,
      drift URL and egress too).
    - The shared token is deleted together with the legacy routes in
      release N+1.
- **Route table:** cached view of registry+grants (TTL 30 s, ETag). Cache miss
  → fail-closed (deny), never fail-open. As built (S-368):
  - Concurrent misses for one agent share a single CP fetch (single-flight).
  - The fetch is detached from any one caller's cancellation, so an
    aborted request neither fails the other waiters nor marks the CP
    unreachable.
  - A snapshot whose `agent_id` differs from the requested agent is
    rejected and never cached.
- **Drivers** (§6) are the only code that performs I/O to external endpoints.
- **Egress posture:** the *only* component with general internet egress.
  Hardened: minimal image, no shell/exec tools, read-only rootfs, its own
  NetworkPolicy that **blocks all cluster-internal ranges** except CP, DNS,
  and the Browser Service. Registered `internal` endpoints require
  `egressClass: internal` (admin-only registration) and are routed via a
  separate, logged path.
- **Rate limiting:** per (agent, resource) token bucket from grant constraints;
  global per-resource cap to protect shared upstreams.
- **Audit/metering:** every request emits an audit event (append-only store,
  existing audit pipeline) and metering sample (existing metering pipeline).
- **Fail-closed launch verification (adopted from OpenShell, 2026-10-06):**
  an agent workload must not start until the boundary is *proven*: the
  operator verifies the netpol fence is applied and the gateway path is
  live before the agent container starts; the gateway refuses traffic for
  unconfirmed generations. (OpenShell holds launch until the supervisor
  confirms the boundary — same property, adapted to our netpol topology.)
  > **As built (S-364):** the gateway's own `/readyz` requires a *proven*
  > egress fence. The `probe` verifier (chart default) dials a canary the
  > gateway NetworkPolicy must block: the dedicated fence canary below
  > (chart default since S-364 step 2), or the API Service
  > `kubernetes.default.svc:443` with `toolGateway.fenceCanary.enabled:
  > false`.
  > - **Confirm:** after 3 consecutive blocked dials (timeout, refused or
  >   unreachable). Which one you see depends on the CNI: a policy that
  >   drops gives `blocked (timeout)`, one that rejects gives
  >   `blocked (refused)`. On the k3s test cluster (kube-router, which
  >   REJECTs) with the API Service canary, `/internal/verify-boundary` read
  >   `canary kubernetes.default.svc:443: blocked (refused) (blocked streak N/3)`.
  > - **Revoke:** the moment the canary answers.
  > - **Inconclusive:** DNS and unknown dial errors neither count nor reset
  >   the streak, so a short blip changes nothing.
  > - **Re-check:** every 10s. Freshness is measured from the last
  >   *conclusive* (blocked or reachable) result: if none has been seen for
  >   longer than 3 intervals + the dial timeout (32s by default), the fence
  >   reads as unconfirmed. That covers a stalled probe loop and a long run
  >   of inconclusive results, e.g. a DNS outage during which the fence
  >   could have been removed. The note then says
  >   `canary ... inconclusive for 40s (last error: ...), longer than 32s; fence unconfirmed`.
  > - **Startup race:** at pod start the canary can be briefly reachable
  >   before the CNI has programmed the gateway NetworkPolicy for the new
  >   pod (observed on the lab: about 2s). The 3-consecutive-blocked rule
  >   keeps the pod NotReady until the policy lands; a reachable dial in
  >   that window just resets the streak.
  > - **Dispatch gate (S-364 follow-up):** every tool dispatch route
  >   (`/v1/echo`, `/v1/web/fetch`, `/v1/rest/*`, `/v1/mcp/*/call`,
  >   `/v1/ssh/*`, `/git/*`, `/internal/mcp/enumerate`) also refuses with
  >   `503 {"error":"boundary_unconfirmed"}` while the fence is
  >   unconfirmed, right after the kill switch and before authn. Readiness
  >   only takes the pod out of the Service; this also covers kept-alive
  >   connections and clients dialling the pod IP. The gate reads the
  >   cached result (no I/O per request). `/healthz`, `/readyz` and
  >   `/internal/verify-boundary` are not gated.
  >
  > **What the probe proves, and what it does not.** It proves that
  > NetworkPolicy is enforced for the gateway pod *on the canary path*.
  > It does not by itself prove the rest of the gateway policy is right,
  > in particular that `toolGateway.clusterCIDRs` covers the cluster's
  > real pod and service ranges: the API Service canary can be blocked for
  > reasons that have nothing to do with those CIDRs. Proving the CIDRs
  > needs a canary inside them: the dedicated fence canary below
  > (`toolGateway.fenceCanary`, on by default) proves the pod-CIDR
  > exclusion; the service-CIDR entries stay unproven.
  >
  > **Custom canary (`toolGateway.boundaryCanary`).** It must be a
  > destination the gateway policy blocks (not CP, DNS, the browser
  > service or an `internalServiceEgress` peer), and if it is a Service it
  > must have **live endpoints**. kube-proxy REJECTs traffic to a Service
  > with no endpoints, so the dial is refused and would be counted as
  > blocked even with no NetworkPolicy at all.
  >
  > **Managed clusters (GKE, AKS, EKS).** The API server endpoint behind
  > `kubernetes.default.svc` often listens on 443 at an address outside
  > the cluster CIDRs. The gateway's public `0.0.0.0/0:443` rule then
  > legitimately admits it and the API Service canary reads `REACHABLE`.
  > Keep the dedicated fence canary on (`toolGateway.fenceCanary.enabled:
  > true`, the default; needs a step-1 gateway image) instead of switching
  > to `static`.
  >
  > The `static` verifier reports the fence applied without checking. It is
  > an explicit opt-in for clusters without NetworkPolicy enforcement and
  > logs a warning. Unknown verifier names fail startup.
  >
  > **As built (S-364 step 1): dedicated fence canary.** The API Service
  > canary has two gaps: it only proves that the port rule blocks 6443,
  > never that `toolGateway.clusterCIDRs` (the except-list of the
  > `0.0.0.0/0:80,443` rule) is right; and on managed clusters whose API
  > server listens on 443 outside the cluster CIDRs it is legitimately
  > reachable, so the gateway never becomes Ready. A refused dial to a
  > ClusterIP Service with no endpoints (kube-proxy REJECT) would also read
  > as "blocked". `toolGateway.fenceCanary.enabled: true` (the chart
  > default since step 2) addresses these for the pod CIDR. It
  > **replaces** the API Service canary (`kubernetes.default.svc:443` is
  > no longer probed); it does not add to it.
  > - **Workload:** a Deployment (2 replicas by default) in the release
  >   namespace running `skquad-fence-canary` from the tool-gateway image
  >   (built into `/usr/local/bin/skquad-fence-canary`; no new image
  >   pipeline). It accepts TCP on 80 and 443 and closes at once, logging
  >   nothing per connection. Non-root via the safe pod sysctl
  >   `net.ipv4.ip_unprivileged_port_start=0`, read-only rootfs, all
  >   capabilities dropped, no SA token, 5m CPU / 16Mi request, TCP
  >   readiness on 80. Label `app.kubernetes.io/component: fence-canary`.
  > - **Headless Service** (`clusterIP: None`, ready addresses only): DNS
  >   returns the ready pod IPs, so there is no kube-proxy REJECT path, and
  >   a canary with no ready pods is a DNS failure, i.e. *inconclusive*.
  > - **Ingress NetworkPolicy** opening TCP 80/443 to the canary from any
  >   source, so a namespace default-deny cannot be what blocks the gateway.
  > - **What it proves:** the canary pod IPs are in the pod CIDR and no
  >   explicit peer of the gateway egress policy selects the canary (CI
  >   asserts this with `scripts/check_fence_canary_template.sh`), so only
  >   the `clusterCIDRs` exclusion can block the gateway from it on 80/443.
  >   Blocked = the **pod CIDR** is excluded from the `0.0.0.0/0:80,443`
  >   rule, independent of where the API server is. The **service-CIDR**
  >   entries of `clusterCIDRs` are **not** exercised: a headless Service
  >   has no ClusterIP.
  > - **Two targets:** the gateway env becomes
  >   `<release>-fence-canary.<ns>.svc:80,...:443`. The short `.svc` form
  >   resolves through the pod's DNS search path (`<ns>.svc.<domain>`,
  >   `svc.<domain>`, `<domain>` with `ndots:5`), exactly like the
  >   `kubernetes.default.svc` default, so it works with any cluster
  >   domain; the gateway is built with `CGO_ENABLED=0`, and Go's own
  >   resolver honours `search` and `ndots` from `/etc/resolv.conf`.
  >   `SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY` accepts a comma-separated list
  >   of up to 4 `host:port`; a single value behaves exactly as before.
  >   Each target keeps its own blocked streak. The fence is applied only
  >   when **every** target has reached 3 consecutive blocked dials and has
  >   a conclusive result within the staleness window; **any** reachable
  >   target revokes at once; an inconclusive result leaves that target
  >   unchanged until it goes stale. Targets are dialled concurrently, so a
  >   round takes at most one dial timeout. With 2 replicas the name
  >   resolves to both pod IPs. The probe resolves the name itself and
  >   dials **every** resolved IP concurrently (up to 8). A plain dial
  >   would not do: with a 2s timeout Go gives the first address the whole
  >   budget, so one blackholed dead IP could hide a live one. A target is
  >   reachable if any IP connects and blocked only if every IP is blocked,
  >   so one live replica is enough to detect a missing fence.
  > - **CNI caveat:** "blocked" proves the pod CIDR is excluded only on
  >   CNIs where `ipBlock` can match pod IPs (kube-router, Calico,
  >   kube-proxy based). On CNIs whose `ipBlock` never matches pod IPs
  >   (for example Cilium's default), a blocked result proves that the
  >   0.0.0.0/0 rule does not admit pod IPs, not that `clusterCIDRs` is
  >   correct.
  > - **Precedence (step 2):** a non-empty `toolGateway.boundaryCanary` is
  >   used verbatim, always; otherwise, with `fenceCanary.enabled` (the
  >   default) and `boundaryVerifier: probe` (the default), the gateway
  >   probes the fence canary; otherwise `kubernetes.default.svc:443`. The
  >   fence-canary objects render only in the middle case, so a custom
  >   canary or a `static` / `none` verifier never leaves two pods running
  >   that nothing probes, and those installs render exactly what they did
  >   before step 2. In step 1 a `boundaryCanary` together with
  >   `fenceCanary.enabled` failed the render. Step 2 drops that check so
  >   that values files which set `boundaryCanary` keep rendering after the
  >   default flip; `/internal/verify-boundary` names the canary actually
  >   probed.
  > - **Availability:** a canary with no ready pods makes the probe
  >   inconclusive (`dns: ...`); after 3 intervals + the dial timeout (32s
  >   by default) the fence reads as unconfirmed, the gateway goes
  >   NotReady and every tool dispatch returns `503 boundary_unconfirmed`.
  >   So the canary runs 2 replicas by default with a soft (preferred)
  >   pod anti-affinity across nodes, a PodDisruptionBudget
  >   (`maxUnavailable: 1`, rendered when `replicas > 1`), rolling updates
  >   with `maxUnavailable: 0`, and an optional
  >   `fenceCanary.priorityClassName`.
  > - **Residual false "blocked":** a dial to a pod IP that the gateway
  >   still holds from a cached DNS answer after that pod has gone is
  >   refused or unreachable, which reads as blocked. *Planned*
  >   terminations (rollouts, drains, scale-down) are covered by a drain:
  >   on SIGTERM the canary keeps accepting for `fenceCanary.drainSeconds`
  >   (default 15s; `-drain` / `SKQUAD_FENCE_CANARY_DRAIN` on the binary)
  >   before it closes its listeners, with `terminationGracePeriodSeconds`
  >   = drain + 10. Raise the drain to at least the cluster DNS record TTL
  >   (CoreDNS's default is 5s; kubeadm's Corefile sets 30s). *Unplanned*
  >   pod loss (node crash, OOM kill) leaves a window of up to the DNS TTL
  >   in which that IP reads as blocked; with 2 replicas a dial still
  >   reaches the live one, so the window only matters if every resolved
  >   IP is dead at once.
  > - **Chart/image skew:** step 1 (#420) shipped the canary off by
  >   default. Step 2 makes `fenceCanary.enabled: true` the default, so the
  >   API Service canary is no longer the default. The canary runs
  >   `image.toolGateway` (same repository and tag as the gateway), and
  >   gateway images older than step 1 accept only a single `host:port` (a
  >   list fails startup) and do not contain the canary binary. So the new
  >   default needs `image.toolGateway.tag` at step 1 or later. With an
  >   older image the new gateway pods crash-loop, so the rollout stalls
  >   with the old pods still serving (the default rolling update removes
  >   no old pod below 4 replicas), and the canary pods sit in
  >   `StartError`; set `fenceCanary.enabled: false` until the image is
  >   upgraded. Values that already set `fenceCanary.enabled: true` (the
  >   k3s test cluster has since 2026-12-12) render the same Kubernetes
  >   objects before and after step 2 (only a template comment changes);
  >   values that set `false`, set `boundaryCanary`, or use the `static` or
  >   `none` verifier still get the pre-step-1 render.
  > - **When to turn it off** (`toolGateway.fenceCanary.enabled: false`,
  >   back to the API Service canary): while the gateway image is older than
  >   step 1, or on a self-managed cluster where you cannot run the two
  >   extra pods and accept that `clusterCIDRs` is then unproven. Not on
  >   managed clusters: there the API Service canary is reachable and the
  >   gateway never becomes Ready. Nor because the gateway stays NotReady
  >   with the canary `REACHABLE` on a fresh kind or minikube install: the
  >   `clusterCIDRs` defaults are k3s's, so set them to the cluster's pod
  >   and service CIDRs (kind: `10.244.0.0/16`, `10.96.0.0/16`). There is
  >   no need to turn it off with a custom `boundaryCanary` or a `static` /
  >   `none` verifier: the chart then does not render it.
- **Generation-bound tokens (adopted from OpenShell):** each agent run is a
  *generation*; agent credentials/JWTs are bound to
  `(agent_id, generation)` and are minted fresh on every restart — old
  generation tokens stop working. Combined with short TTL, revocation is:
  kill the generation → everything issued in it dies at once.

**Why a separate component (full rationale in ADR-0013):** the gateway is the
blast-radius boundary — it terminates connections to hostile/arbitrary external
endpoints on behalf of semi-trusted agents. The CP holds identity, grants, and
vault pointers and must not share a process boundary with that traffic. A
compromised gateway holds *no* long-lived secrets (it fetches per-call, and its
own vault-read scope is auditable); a compromised CP cannot emit network traffic
to external endpoints at all.

### 5.3 Browser Service (new, quarantine zone)

Full rationale in ADR-0014. Summary:

- Namespace `skquad-browser`; Playwright-based **MCP server** exposing
  `browser.navigate`, `browser.click`, `browser.type`, `browser.screenshot`,
  `browser.extract`, `browser.close_session`.
- **Ephemeral contexts:** one browser context per (agent, task), destroyed on
  session end or idle timeout (10 min). No persistent profiles in v1.
- **Egress quarantine:** its own default-deny netpol; egress only to public web
  via a small forward-proxy sidecar applying the same SSRF/IP-pin guard. No
  route to any cluster-internal address, including `skquad-system`.
- **Session brokering:** the gateway's `browser` driver creates/binds sessions:
  `session ↔ (agent_id, task_id, resource_id)`; all browser MCP calls are
  checked against the binding. Orphan sweeper reaps leaked contexts.
- v1 = **unauthenticated browsing only**. Authenticated flows (BYO login,
  cookie injection from vault) = Phase 3.5 (TG-7), because a browser holding
  a logged-in session to a personal account is a materially higher risk tier.
- **Multi-tenant concurrency (Ross Q1, 2026-10-06):** agents never share a
  browser *process*. The service maintains a **warm pool of browser
  instances**; each session binds one instance exclusively (one context per
  instance) → process-level isolation between agents. Since S-375 step 2 an
  instance is closed when its session ends, never handed to a later
  session. Separate processes alone don't isolate agents while Chromium
  runs without its sandbox (all uid 1000); see security-threat-model.md §5
  for what step 2 adds and what stays open until step 3. A crash/exploit kills
  only that agent's session (retryable error), not co-residents. Capacity:
  headless Chromium ≈ 150–300 MB/instance → ~20 concurrent sessions per
  8 GB worker. Enforcement: `max_sessions_per_agent: 1`, global instance cap,
  queue-with-timeout ("browser busy") instead of OOM. Pod-per-session
  (gVisor-grade) isolation is a future option if the threat model escalates.
- **Per-agent browser pods (S-375, `browserService.perAgent.enabled`, off
  by default; design in [browser-per-agent.md](browser-per-agent.md)):**
  every agent with a browser grant gets its own browser-service pod
  `browser-<agentId>` in `skquad-browser`, created by the operator. In this
  mode the gateway's `browser` driver:
  - routes to `http://browser-<agentId>.skquad-browser.svc.cluster.local.:8090`
    (trailing dot: no search-domain expansion), only for a lowercase-UUID
    agent id, and ignores the grant's `url`. There is no fallback to the
    shared Service;
  - authenticates session control with `hex(HMAC-SHA256(K,
    "skquad-browser-pod:v1:" + agentId))`, the token the operator puts in
    the pod. During a K rotation a 401 is retried once with the previous K
    (`SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS`). A missing or short K denies
    browser calls with `browser_unconfigured`;
  - dials with a 3 s connect timeout and answers `503 browser_starting`
    with `Retry-After: 5` when the pod cannot be reached (starting, scaled
    to zero after idle, or quota-blocked);
  - clamps `max_sessions_per_agent` to 1, sends close and forwarded calls
    to the pod that issued the session, and re-creates a session once when
    a restarted pod answers `session_invalid`.

### 5.4 NetworkPolicy topology (enforcement of *topology*, not semantics)

| Workload | Egress allow |
|---|---|
| Agent pods | DNS, control-plane, tool-gateway |
| Tool gateway | DNS, CP (internal API), Browser Service, public `*:80,443` (minus blocked ranges at app layer) |
| Browser Service | DNS, public `*:80,443` only |
| CP | DNS, Postgres, K8s API — **no internet egress** |

NetworkPolicy cannot express per-URL/per-tool policy — that is the gateway's
job. The netpol exists solely to make the gateway unbypassable and to keep the
CP and browser zone mutually non-reachable beyond defined paths.

## 6. Drivers

### 6.1 `web` driver

Semantics = today's BT-6 `web_fetch`, relocated:

- GET only; ≤ 3 redirects, SSRF re-check each hop; dial-time IP pin
  (defeats DNS rebinding); block loopback/RFC1918/CGNAT/link-local/metadata/
  IPv6 ULA unless `allowPrivateNetwork` (which requires an `internal`-class
  registration).
- html → readable text, `maxBytes` truncation, timeout.
- Migration: CP keeps `POST /api/v1/tools/web_fetch` as a thin façade that
  forwards to the gateway during rollout; runtime unchanged. After parity,
  façade becomes a redirect/deprecation notice.
- Registration: platform admin registers the system `web` endpoint with a
  ceiling (rate, maxBytes, allowPrivateNetwork=false). Granting it to an
  agent reproduces today's behavior — explicitly, with an audit trail.
- Since S-390 ([ADR-0023](adr/0023-per-agent-builtin-tool-grants.md),
  migration 0076) the system-web grant follows the agent's `web_fetch`
  built-in grant: the control-plane store grants it with `web_fetch` and
  revokes it with `web_fetch` (and an explicit add or drop through
  `/permissions` grants or revokes `web_fetch`), and the 0071 creation
  trigger is retired. Grant requests cannot change it (409
  `system_web_follows_web_fetch`). The gateway still checks only for a
  `web` grant; the platform `web_fetch` flag is applied by the control
  plane, which leaves system-web out of `GET /internal/v1/policy` while
  the flag is off.
- **Denylist model (Ross Q2, 2026-10-06):** because `web_search` results can
  point at any URL, URL-level control inside the broad `web` resource is a
  **denylist** (domains + IPs), not a whitelist — the open internet cannot be
  pre-whitelisted. Layering: capability-level whitelist (registered/granted
  resource) → URL-level denylist within it. Policy fields:
  `deny_domains: [...]`, `deny_cidrs: [...]`, set at the system floor (admin)
  and per-grant (additive only — a grant can tighten, never loosen, the floor).
  Design note: the denylist is a **content-policy knob, not a security
  boundary** (denylists always lag; bad actors sit on innocent domains/CDNs).
  The actual safety of broad web GET comes from its properties: GET-only,
  size/time caps, the non-negotiable dial-time SSRF floor, and **no credential
  injection ever** on the web driver (a BYO cookie attached to a broad-web
  fetch + redirect = credential leak to arbitrary sites).

### 6.2 `rest` driver

Registration (admin):

```yaml
type: rest
base_url: https://api.example.com/v2
auth:
  kind: bearer | api_key_header | basic | oauth2_client_credentials
  secret_ref: skquad-secret://example-api-auth
ceiling:
  methods: [GET, POST]
  path_allow: ["/issues/**", "/search"]        # glob; default-deny
  path_deny: ["/admin/**"]
  max_request_bytes: 65536
  max_response_bytes: 262144
  rate_per_min: 60
  egress_class: public
optional: openapi_spec_ref                     # enables typed tool surface
```

Agent-facing tool: `rest_call(resource_id, method, path, headers?, body?)`

- Gateway validates method/path against ceiling ∧ grant, injects auth at call
  time (OAuth2 client-credentials with cached token + refresh-on-401),
  forwards, caps response, logs.
- Agent-controlled headers: allowlist only (`content-type`, `accept`);
  everything else (esp. `host`, `authorization`, `x-forwarded-*`) rejected.
- If an OpenAPI spec is registered, the gateway publishes a **typed tool list**
  (`operationId`-level) so grants can be per-operation, not per-glob.

### 6.3 `mcp` driver

Registration (admin):

```yaml
type: mcp
url: https://mcp.example.com/mcp        # streamable HTTP (SSE fallback)
auth: { kind: bearer, secret_ref: ... }
ceiling:
  tools_allow: ["list_pulls", "get_issue"]     # enumerated at registration
  tools_deny: ["merge_pull", "*_delete"]
  per_tool: { "create_issue": { requires_confirmation: true } }
  rate_per_min: 30
  max_args_bytes: 32768
```

- **At registration:** gateway connects, enumerates tools, stores a **snapshot**
  (names + input schemas + hash). Registration fails if unreachable.
- **Drift detection:** periodic re-enumeration (hourly + on-demand). New/changed
  tools upstream are **denied by default** and raise an admin review event.
  Rationale: an upstream adding a `drop_table` tool must not silently gain
  reach through an existing grant.
- Agent-facing tools: `mcp_list(resource_id)`, `mcp_call(resource_id, tool, args)`.
- Enforcement: tool ∈ allowlist ∧ args validate against snapshot schema ∧
  size limits; `requires_confirmation` tools return `pending_confirmation` and
  only execute after the owning human approves via the web UI (approval event
  audited).
- Results wrapped as untrusted content (existing S-PROMPT WP3 wrapping).
- **Transport scope (resolved, 2026-10-06):** v1 speaks **streamable-HTTP
  only** (single `/mcp` endpoint; legacy SSE fallback optional). Confirmed
  network-capable for the first BYO targets: GitHub MCP supports streamable
  HTTP for remote use ([github/github-mcp-server](https://github.com/github/github-mcp-server));
  SonarQube MCP supports streamable HTTP via `SONARQUBE_TRANSPORT=http` at
  `/mcp` with `Authorization: Bearer`
  ([docs.sonarsource.com](https://docs.sonarsource.com/sonarqube-mcp-server/setup/self-hosted)).
  **stdio-only MCP servers cannot be reached over the network**; supporting
  them later requires an "MCP host adapter" (a pod running the stdio server
  behind an HTTP bridge) — explicitly deferred, not in v1.

### 6.4 `browser` driver (browser-as-a-service)

- Registration is an `mcp` resource whose `url` points at the in-cluster
  Browser Service; ceiling lists browser tools. The `browser` driver adds:
  session lifecycle (create/bind/close), per-session context isolation, and
  screenshot/extract size caps.
- Grant constraint extras: `max_sessions_per_agent: 1`, `max_session_minutes: 30`,
  `navigation_ceiling: { deny_hosts: [...], max_pages: 50 }` (enforced by the
  browser service via gateway-supplied policy at session create).
- All browser actions are MCP calls → same audit path; screenshots stored in
  object storage with task-scoped refs, never inlined into agent context
  beyond a preview.

### 6.5 `git` driver (folded into the gateway — Ross Q6, 2026-10-06)

- **Git smart-HTTP proxy:** the gateway proxies `git-upload-pack`
  (fetch/clone; GET + POST) and `git-receive-pack` (push; POST) with
  streaming support; packfiles pass through without buffering into agent
  memory.
- **Credential injection:** per-resource token (GitHub fine-grained PAT or
  App installation token) injected at the gateway; the agent's git remote is
  `https://gateway/...` with no embedded secret.
- **Repo allowlist (ceiling):** `repos_allow: ["org/repo1", "org/*"]`;
  default-deny. Read-only grants may omit `receive-pack` entirely (GET +
  upload-pack only → structurally read-only).
- **Write governance:** push permission = grant includes `git:push` for the
  repo. **Push-ref policy (S-345):** optional `push_refs_allow: ["refs/heads/agent/*", …]`
  on the ceiling and/or grant narrows WHICH refs a push may move — the
  gateway parses the receive-pack command section (through gzip, replaying
  the original bytes untouched) and refuses non-matching refs before any
  credential resolution or upstream connection. Unset = unrestricted
  (backward compatible); set = default-deny per ref; a grant list must be
  covered by the ceiling list. This is the platform-generic capability
  boundary (ADR-0019): it works against any git host, including hosts
  without branch protection (GitHub free private). Where the git host
  offers branch protection/rulesets, use them as defense-in-depth for
  non-proxy traffic.
- **Audit:** clone/fetch/push events with repo, refs requested (S-345 gate
  input), refs advanced (parsed from receive-pack report-status), agent/task
  identity. Commit-level attribution remains via the existing
  `skquad/<agent-id>` author-stamp convention.
- **Stale remotes (S-342):** git-resource re-registration mints a new id,
  silently breaking every workspace clone that still points at the old id
  (`403 no_git_grant` with no actionable signal). The gateway now distinguishes
  this case: when the agent holds a *live* git grant whose ceiling serves the
  requested repo, the denial is `git_remote_stale` — on pushes answered as a
  protocol-valid `report-status` (`unpack ng` + per-ref `ng` lines, so git
  itself prints the fix), on other requests a JSON body — always with the
  exact `git remote set-url origin <new-url>` command for the agent to
  self-heal. Candidates are drawn only from the calling agent's own grants;
  no cross-agent registry data is disclosed.
- Registration type: `git` (added alongside `web`/`rest`/`mcp` in the §7
  type widening).

### 6.6 `ssh` driver — Terminal-as-a-Service (Ross, 2026-10-06)

**Context:** SRE-type agents that maintain production apps. A raw SSH tunnel is
an opaque encrypted channel — after the handshake the gateway sees nothing,
so per-command governance and audit are impossible. Same answer as the
browser: put the privileged protocol behind a service.

**Path split (shrinks the risk envelope):**

- **Write path stays GitOps** (§6.5 + rest/mcp). An SRE agent proposes;
  review + CI applies. Direct prod mutation is the exception path, gated.
- **SSH is the diagnostic path**: logs, status, inspection — read-mostly,
  time-boxed.

**Terminal Service (quarantine namespace `skquad-terminal`, mirrors §5.3):**

- Holds **all** SSH credentials; agent holds none (invariant preserved —
  even ephemeral certs never enter the sandbox).
- **SSH CA model:** short-lived, host-principal certificates per session
  (Vault SSH engine or `step-ca`), TTL 15–60 min. Prod hosts trust the CA;
  no static keys, no per-host key sprawl.
- **Per-command tool surface (not per-connection):**
  - `ssh_exec(resource, host, command, timeout)` → stdout/stderr/exit —
    one audit event per command, recorded BEFORE execution
  - `ssh_session_open / session_send / session_events / session_close` for
    genuine interactive-TTY needs, streamed via the gateway
  - **No scp / port-forward / raw tunnels in v1** — code moves via git,
    artifacts via APIs.
- **Command policy:** per-host allow/deny patterns from the grant ceiling.
  Deny-pattern hits (`rm -rf`, `dd of=`, `mkfs`, `shutdown`,
  `systemctl stop *`, writes to `/etc/`) route to the owner Inbox
  confirmation gate (§9); "Approve This and Future" = scoped standing grant
  for that pattern+host.
- **Session recording:** full ttyrec/asciinema-style capture to object
  storage, replayable; live-view + kill switch for high-tier sessions.
- **Host allowlist:** `hosts_allow: ["prod-web-*"]` in the ceiling;
  default-deny. Egress netpol: terminal service → registered host SSH ports
  only; no cluster-internal routes.
- **Risk tier: high.** Grant = prod resource-owner approval + admin co-sign.

**M1 implementation notes (S-256, 2026-10-08):**

- **CA: `step-ca`** chosen over Vault (not deployed here; step-ca is the
  lighter fit). Deployed in `skquad-terminal` as an islander: ingress
  only from terminal-service, zero egress.
- **Deny-pattern gate identity:** the gateway drives the TG-8
  confirmation client with tool identity
  `ssh_exec#<host>#deny:<pattern>` and
  `args_hash = ArgsHash(resource, "ssh_exec", canonical{host,command})`.
  CP standing grants match on (resource, agent, tool) — so "Approve
  This and Future" lands as a **pattern+host-scoped** standing grant
  with no schema change, while "approve once" pins the exact command
  via args_hash on Consume.
- **Deny globs match ANYWHERE** in the normalized command (chained
  payloads like `ls /; rm -rf /` still trip `rm -rf *`); **allow globs
  are anchored** (prefix semantics). Over-matching deny costs extra
  confirmations; under-matching would be a bypass.
- **endpoint_config shape:** `{ssh_user, port?, known_hosts, auth_mode:
  "ca"|"static_key"}`. `known_hosts` is REQUIRED — there is no code
  path that skips host-key verification. Static keys live in credential
  custody (kind `ssh_key`, per-agent or resource-level); CA mode
  carries no secret at all.
- **Recording format:** framed JSONL
  `{v:1, recording_id, t_ms, stream: meta|out|in, data_b64}`; meta
  frame first. Object storage has no append, so parts
  `recordings/<date>/<id>.partN.jsonl` + final `<id>.index.json`.
  Recording failure never kills the session (`recording_error` surfaced
  in the response).
- **Gateway fail-closed wiring:** the ssh driver registers only when
  `SKQUAD_TERMINAL_SERVICE_URL` + `SKQUAD_TERMINAL_INTERNAL_TOKEN`
  are both set; every terminal call carries the bearer token; terminal
  errors map to stable client-safe codes.
- **Secret wiring (no plaintext in git):** all terminal secrets are
  SealedSecrets referenced by the chart via `existingSecret` values —
  `skquad-terminal-service-internal-token` (both ns, key `token`),
  `skquad-step-ca-passwords` (`ca-password.txt` /
  `provisioner-password.txt`), `skquad-terminal-service-recording`
  (`access-key` / `secret-key`). The recordings MinIO service account
  is registered by a one-shot idempotent job
  (`k3s-cluster/manifests/minio/09-terminal-recording-setup-job.yaml`)
  with a bucket-scoped policy `skquad-terminal-rw`.
- **Deferred (M2):** recording replay UI + CP read API, live step-ca
  provisioner (JWS/OTT) integration validation, bypass drill.

**Alternatives rejected:**

1. Gateway TCP-tunnel to :22 — the "VPN effect": opaque post-handshake,
   credentials in the sandbox, prod becomes a launch pad.
2. CP-minted ephemeral certs placed in the agent pod — breaks the
   zero-credentials invariant; still no per-command visibility.
3. Teleport as a whole-platform adoption — provides JIT/recording/approval
   out of the box but is a heavyweight auth/UI universe; viable substitute
   backend behind the same tool surface (build-vs-buy call for Ross).

### 6.7 Artifact executor — sysadmin mutation lane (Ross, 2026-10-06; S-257)

**Core principle:** mutation happens through **approved change artifacts**,
not keystrokes. The agent authors an Ansible playbook, opens a git PR, and
**merge = human approval**. The executor refuses to run anything that is
not a merged, fully-pinned git revision. `ssh_exec` stays the diagnostic
path (§6.6); `ssh_apply` is the governed mutation path.

**Why artifacts beat a command lane:** the reviewable unit is a diff, not a
transcript. CI can lint the playbook before merge, review is async, and
revert is `git revert` + re-apply — no bespoke rollback machinery.

#### Resource model

The **ssh resource type is extended** (not a new type): playbook apply
shares the TG-10 trust domain — same hosts, same SSH CA, same known_hosts,
same quarantine service. A separate type would duplicate the ceiling
machinery for zero isolation gain (isolation comes from the quarantine ns,
which is already shared).

```jsonc
// ssh resource endpoint_config additions
"artifact": {
  "git_url": "https://github.com/rossbrigoli/infra-playbooks.git",
  "default_branch": "main",
  "playbooks_path": "playbooks/"
}

// ssh ceiling additions
"host_groups": {
  "staging": { "hosts": ["web1.staging.lab"], "tier": "medium" },
  "prod":    { "hosts": ["web1.lab", "web2.lab"], "tier": "high" }
},
"mirrors_allow": ["pypi.internal.lab", "rpm.lab"],   // package source allowlist
"require_tip": { "high": true }                     // high-tier must apply default-branch tip
```

`host_groups` are **admin-managed and versioned** — they live in the
ceiling, which only the resource owner/admin can edit; agents cannot
self-author inventory. Tier defaults: staging=medium, prod=high.

#### Approval = merged revision

`ssh_apply(resource_id, playbook, git_rev, host_group, check_only?, timeout_seconds?)`

* `git_rev` must be a **full 40-char SHA**. Branch names and short SHAs
  are rejected — mutable or ambiguous refs break the approval binding.
* The executor clones the registered repo and verifies
  `git merge-base --is-ancestor <rev> origin/<default_branch>`. Not
  reachable ⇒ **not merged ⇒ refused** (`artifact_not_merged`). The agent
  cannot run an unmerged or self-authored-on-a-branch playbook.
* `require_tip` (default true for high tier): the rev must equal the
  current default-branch tip, so a merged-but-superseded revision cannot
  be applied to prod.
* The repo URL comes ONLY from the resource's `endpoint_config` — the tool
  call cannot point the executor at an arbitrary repo.

#### Playbook lint gate (pre-run, fail-closed)

Before execution the executor lints the playbook YAML (it is untrusted,
agent-authored content):

1. **Package pinning:** `apt`/`yum`/`dnf`/`zypper`/`package` tasks must
   pin explicit versions (`name=1.2.3` / `name: 1.2.3`). Unpinned
   installs are refused — a merged PR must describe the SAME package state
   that gets applied (no "install latest" time-bombs).
2. **Mirror allowlist:** package tasks must restrict sources to
   `mirrors_allow` from the ceiling.
3. **Deny-pattern reuse:** `command:`/`shell:` tasks are matched against
   the same TG-10 deny globs (`rm -rf *`, `dd of=`, `mkfs`, …). A
   playbook needing them is refused — such needs go through the emergency
   interactive lane (§6.6) instead.
4. Lint findings are stored on the apply record regardless of outcome.

#### Execution engine (terminal-service)

New `internal/apply` module in the terminal-service (ansible installed in
the image — slice E pinned `ansible-core==2.21.5` + `community.general==13.5.0`
for `zypper`; `apt`/`yum`/`dnf`/`package` are core builtins; runtime base
moved from distroless/static to `python:3.12-slim-bookworm` because
ansible-core 2.21 requires Python ≥ 3.12). Runs `ansible-playbook` with an
inventory generated from the selected `host_group` (CA cert + known_hosts
wired via `ansible_ssh_common_args`, reusing the TG-10 `caclient`/`sshexec`).

* **Async job API:** `POST /v1/applies` → `apply_id`; the gateway tool
  waits up to `timeout_seconds` (default 120s, ceiling max 900s) and
  otherwise returns the `apply_id` for `ssh_apply_status` continuation.
  Long applies must not pin a gateway dispatch slot.
* **Per-host results** parsed from the ansible JSON callback
  (`ANSIBLE_STDOUT_CALLBACK=json`) → `{host: {ok, changed, failed,
  unreachable, skipped}}`.
* **Full recording:** stdout/stderr captured into the same framed-JSONL
  recording format (§6.6 M1) in the same MinIO bucket; the apply record
  links the `recording_id`. Recording failure never kills the apply.
* **Idempotency:** ansible is idempotent by design; the apply record is
  keyed on `(resource, playbook, git_rev, host_group, check_only)`. A
  duplicate request while one is running/succeeded returns the existing
  record (ceiling may allow `force` to re-run).

#### Drift detection

A chart-gated **CronJob** in `skquad-terminal` periodically runs
`ansible-playbook --check` (check mode, no mutation) for each
artifact-enabled resource × host_group at the pinned tip rev. Hosts
reporting `changed` are **off the approved state** → drift report row in
CP → owner Inbox digest (batched, not per-host spam). Drift state:
`(resource, host_group, playbook, rev) → {in_sync_hosts, drifted_hosts,
last_check}`.

**Digest semantics (slice D, implemented):** *first-drift-of-day*
notification — the first drifted report for a resource on a given day
creates one owner Inbox digest; further drift the same day is recorded
(report rows) but does **not** re-notify. Day boundary is the CP's
local-midnight window (see `drift_ingest.go`).

#### Revert

No special machinery: `git revert` the playbook PR → merge →
`ssh_apply(new_rev)`. The apply record carries an advisory `revert_of`
(the prior rev) for traceability.

#### Emergency interactive lane

For incidents where the playbook lane is too slow: TG-10
`ssh_session_open` gains `emergency: true` + `incident_id` (required
pair). Policy in the emergency lane:

* session TTL forced ≤ **30 minutes**;
* **standing grants are NOT consulted** — every deny-pattern command
  needs a one-time approval (§6.6 gate, no "approve this and future");
* live-view mandatory (owner can watch the session; CP UI is M2);
* `incident_id` stamped on the recording + every audit event.

This is a policy fold on the existing session path, not new infra.

**Implemented (TG-11 slice E, 2026-10-09) — actual semantics:**

* Refusal codes (gateway and terminal-service both validate the pair,
  fail-closed): `emergency_without_incident_id`,
  `incident_id_without_emergency` (DECISION: refused, not ignored —
  silently dropping a security-relevant field could hide an emergency
  that lost its guardrails), `invalid_incident_id` (must be non-empty,
  ≤ 120 chars, no control characters).
* TTL: gateway clamps the ephemeral-cert TTL to ≤ 30 min; the
  terminal-service enforces a **hard 30-minute deadline from open**
  (activity does not extend it) and also clamps a requested cert TTL
  > 30 min.
* Standing-grant bypass: the emergency gate uses a **session-scoped
  tool identity** `ssh_session#<session_id>#deny:<pattern>` with
  `args_hash = ArgsHash(resource, "ssh_session_send",
  canonical{session_id, stdin_b64})` — pre-existing standing grants
  (`ssh_exec#<host>#deny:<pattern>`) can never match. Defense in
  depth: a check answering `auto` or a consume returning mode
  `standing` is refused with `standing_grant_not_allowed_in_emergency`.
  Only a one-time approval (consume mode `once`) releases the bytes.
* Deny-pattern inspection covers **complete lines** of interactive
  stdin (deny globs, same TG-10 semantics); gated bytes are held in
  the gateway and released only after approval. Allow-list misses
  (`CommandDeny`) are not enforced on interactive stdin — the lane
  doc scopes the gate to deny patterns.
* `incident_id` propagation: recording meta frame
  (`emergency` + `incident_id`) and every gateway session audit
  event (`ssh_session_open_attempt/_result/_open`,
  `ssh_session_send_gated/_approved`, `ssh_session_close(d)`).

#### Tool surface & grants

`ssh_apply` / `ssh_apply_status` appear in fetch-at-wake discovery only
when the resource has `artifact` config AND the grant carries the apply
capability. Grant constraints may narrow:

* `playbooks_allow: ["web/*"]` — path globs within `playbooks_path`;
* `host_groups_allow: ["staging"]` — least-privilege by group;
* `check_only: true` — dry-run-only grants (great for audit agents).

Confirmation-gate identity (TG-8 fold): `ssh_apply#<host_group>#<playbook>`
— tier drives approvers: medium = resource owner; high = owner + admin
co-sign (existing grant co-sign machinery).

#### Data model (CP migration 0052)

```sql
artifact_applies(
  id TEXT PK, resource_id TEXT, agent_id TEXT,
  playbook TEXT, git_rev TEXT, host_group TEXT,
  check_only BOOL, force BOOL,
  status TEXT,          -- queued|running|succeeded|failed|refused
  refusal_reason TEXT,  -- artifact_not_merged|lint_failed|...
  per_host JSONB, lint_findings JSONB, recording_id TEXT,
  revert_of TEXT NULL, emergency BOOL,
  requested_at TIMESTAMPTZ, started_at TIMESTAMPTZ, finished_at TIMESTAMPTZ
)
CREATE UNIQUE INDEX ... ON artifact_applies (resource_id, playbook, git_rev, host_group, check_only);

drift_reports(
  id TEXT PK, resource_id TEXT, host_group TEXT,
  playbook TEXT, git_rev TEXT, checked_at TIMESTAMPTZ,
  drifted_hosts JSONB, in_sync BOOL
)
```

#### Security notes

* Executor egress netpol: registered git host + inventory hosts `:22`
  only. Package mirrors are fetched by the TARGET hosts, not the
  executor — the mirror allowlist is a content policy, not an executor
  egress need.
* Executor pod: PSA restricted, **no cluster SA token**
  (`automountServiceAccountToken: false`), read-only rootfs, tmp workdir
  only; repo clones are wiped after apply.
* Playbook content is untrusted until merge; after merge it is trusted
  only as much as its reviewers — hence lint still runs at apply time
  (defense in depth against review fatigue).
* `git_rev` full-SHA + ancestor check closes: unmerged code, branch
  drift between approval and apply, and repo substitution.

#### Build slices

* **A** — this doc + domain types + migration 0052 + ceiling/host_group
  validation (CP). ✅ DONE
* **B** — terminal-service apply engine: clone/verify/lint/run/parse/
  record + `/v1/applies` API + tests. ✅ DONE
* **C** — gateway `ssh_apply`/`ssh_apply_status` driver + CP discovery
  surface + confirmation-gate identity + tests. ✅ DONE
* **D** — drift CronJob + CP drift-report ingest + Inbox digest. ✅ DONE
* **E** — emergency lane policy + chart wiring + deploy + docs closeout.
  ✅ DONE (2026-10-09: emergency lane shipped — see §6.7 emergency-lane
  implementation notes; ansible pinned in the terminal-service image;
  this docs closeout. Deploy/rollout performed with Ross via gitops.)

## 7. Data model (Postgres, embedded migrations)

Extends the existing registry rather than forking it:

```sql
-- 1. widen resource type enum/check to include: 'web','rest','mcp'
--    (existing 'api' rows migrated to 'rest' with a view alias)

-- 2. typed config + ceiling (JSONB, validated server-side per type)
ALTER TABLE resources ADD COLUMN endpoint_config JSONB NOT NULL DEFAULT '{}';
ALTER TABLE resources ADD COLUMN policy_ceiling JSONB NOT NULL DEFAULT '{}';
ALTER TABLE resources ADD COLUMN risk_tier     TEXT   NOT NULL DEFAULT 'low'
  CHECK (risk_tier IN ('low','medium','high'));
ALTER TABLE resources ADD COLUMN egress_class TEXT   NOT NULL DEFAULT 'public'
  CHECK (egress_class IN ('public','internal'));

-- 3. MCP tool snapshot (drift detection)
CREATE TABLE mcp_tool_snapshots (
  resource_id   UUID REFERENCES resources(id),
  snapshot_hash TEXT NOT NULL,
  tools         JSONB NOT NULL,          -- [{name, input_schema}]
  captured_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  review_state  TEXT NOT NULL DEFAULT 'approved'
    CHECK (review_state IN ('approved','drift_detected','suspended'))
);

-- 4. grant constraints (⊆ ceiling enforced in application layer)
ALTER TABLE grants ADD COLUMN constraints JSONB NOT NULL DEFAULT '{}';

-- 5. approval workflow (phase 4)
CREATE TABLE grant_requests (
  id UUID PK, resource_id, requested_by, grantee_type, grantee_id,
  constraints JSONB, status TEXT   -- pending_owner|pending_admin|approved|denied
    CHECK (...), owner_decision_at, admin_decision_at, notes
);
```

Validation rule (the **no-escalation invariant**, enforced in CP code, tested
exhaustively): a grant's `constraints` must be a subset of the resource's
`policy_ceiling` (methods ⊆, tools ⊆, rates ≤, sizes ≤,
`egress_class` equal). Reject with structured error listing violations.

## 8. Grant model (full rationale: ADR-0015)

Three parties (**"resource owner" is an attribute, not a role** — Ross Q3,
2026-10-06; skquad adds **no new RBAC role or IdP group**):

| Party | Owns | Realized as |
|---|---|---|
| Platform admin | Catalog existence, ceilings, risk tiers, `internal` egress class, kill switch | Existing `platform_admin` role |
| Resource owner | The credential/identity behind the resource | `resources.owner_user_id` (+ optional co-owners). BYO: the user who connected the credential. Admin-registered shared resource: registering admin, or their assignee |
| Agent/squad owner | Which of their agents use which resources, within constraints | Existing user / squad-ownership model |

Approval authority derives from the **attribute**
(`resources.owner_user_id`), not a role lookup. In practice the three-party
model collapses onto today's two roles: `platform_admin` and users wearing
different hats per resource.

**Credential provenance decides the path:**

- **BYO** (user connects their own GitHub/Linear/browser login): user is the
  resource owner → self-grant, zero friction. Expected majority of volume.
- **Shared org resource**: grant requires **resource-owner approval**
  (grant_requests workflow).
- **High tier**: resource-owner approval **+ platform-admin co-sign**.

**Invariants:**

1. `effective ⊆ ceiling ∩ grantor's delegable scope` — grants transfer, never
   amplify.
2. Grants are separate objects from resources → revocation is one row,
   effective ≤ 30 s (gateway cache TTL).
3. Agents act under **their own identity** end-to-end; the owner link is
   recorded, never impersonated.
4. **Grant-change linting (prover-style, adopted from OpenShell):** every
   grant/ceiling change is machine-checked *before* it takes effect (and
   before any auto-approval) for risky deltas: **new credentialed reach**
   (a credential becomes usable against a host it couldn't reach before),
   new HTTP methods, new MCP tools, any path to cloud metadata or
   cluster-internal ranges, ceiling widening. Findings block auto-approval
   and force the change through the owner Inbox with the diff + findings
   shown. This is OpenShell's policy-prover pattern (formally verified policy
   changes, [docs](https://docs.nvidia.com/openshell/latest/about/architecture))
   implemented as a deterministic policy-diff linter — full formal
   verification optional later.

## 9. Risk tiers

| Tier | Examples | Grant path | Extras |
|---|---|---|---|
| low | system `web` (GET), public read APIs | self-grant | rate limits |
| medium | BYO REST write, MCP with write tools | self-grant (BYO) / owner approval (shared) | confirmation-gate available |
| high | shared org credentials, `internal` egress, authenticated browser (Phase 3.5), **prod SSH (diagnostic)** | owner approval + admin co-sign | confirmation gates default-on for writes; tighter retention |

**Confirmation-gate UX (Ross Q5, 2026-10-06):** approvals land in the
**owner Inbox** as a message with three actions:

1. **Deny** — request refused, audited, agent notified.
2. **Approve** — one-time execution of the single pending call.
3. **Approve This and Future Requests** — materializes as a **standing grant**
   object scoped to `(resource, tool/operation)`, visible in the grants UI,
   revocable, with optional expiry. Standing approvals must never be invisible
   bypasses: every auto-approved future call logs against the standing grant
   it matched, so the audit trail stays honest.

## 10. Security & threat model (delta)

| Threat | Mitigation |
|---|---|
| SSRF via registered endpoint (metadata, internal admin) | Shared dial-time guard: resolve→pin→blocklist; per-redirect recheck; `internal` class opt-in only |
| DNS rebinding | IP pinning at connect time (BT-6 pattern, reused) |
| Credential exfil to agent | Secrets only in vault; gateway injects at call time; responses scrubbed of `authorization`/`set-cookie` headers before returning to agent |
| Secret material leaking through the policy document or runtime resource view | Schemas forbid secrets in config/ceiling/constraints; the CP also strips secret-looking keys on emit, schema-aware so tool, group and parameter NAMES survive while only reader-needed structure passes under a secret-looking name (§5.1 item 5, S-386) |
| Prompt injection via fetched/MCP/browser content | Existing untrusted-wrapping (WP3); browser extracts marked untrusted; no auto-execution of fetched content |
| MCP upstream tool drift (new malicious tool) | Snapshot + deny-by-default + admin review event |
| Browser exploit / drive-by | Quarantine namespace, ephemeral contexts, no internal routes, no persistent state, seccomp/read-only rootfs |
| Gateway compromise | Gateway holds no long-lived secrets; per-call vault reads are scoped+audited; minimal image; netpol limits lateral movement (cannot reach CP DB, Postgres, etc.) |
| Agent bypasses gateway | Netpol default-deny; bypass tests in CI (direct connect attempts must fail) |
| Grant escalation | CP-side subset validation + property-based tests; UI cannot express what API rejects |
| Quota abuse / cost bomb | Per-(agent,resource) + per-resource rate limits; metering per call; task budget integration |

## 11. Resolved decisions (Ross, 2026-10-06)

| # | Question | Decision |
|---|---|---|
| 1 | Gateway↔CP policy transport | **CP internal API** (`GET /internal/v1/policy?agent=<id>`, ETag-cached). No shared-DB coupling. |
| 2 | MCP transport | **Streamable-HTTP only in v1** (SSE fallback optional). GitHub + SonarQube confirmed network-capable. stdio-only servers → deferred "MCP host adapter" (out of v1). |
| 3 | Browser engine | **Playwright / Chromium** confirmed. Pinned digest image, patch cadence required. |
| 4 | First BYO integrations | **GitHub** and **SonarQube** (both as `rest` and/or `mcp` resources; SonarQube MCP via streamable HTTP per §6.3). |
| 5 | Confirmation-gate UX | **Owner Inbox** message with 3 actions: Deny / Approve / Approve-This-and-Future (standing grant object — visible, scoped, revocable, expiring; see §9). |
| 6 | `project_workspace` (git) | **Folded into the gateway** as the `git` driver (§6.5). |

Remaining open items (non-blocking, refine during build):

- Standing-grant default expiry (suggest 90 days) and renewal UX — TG-8 detail.
- Whether SonarQube is registered primarily as `mcp` (rich tool surface) or
  `rest` (raw API) or both — recommend **mcp** first since the official
  server exists; `rest` only if agents need endpoints the MCP doesn't cover.
- MCP host adapter (stdio bridging) — revisit when a concrete stdio-only
  target appears.

## 12. Related work: NVIDIA OpenShell (reviewed 2026-10-06)

OpenShell (Apache-2.0, v0.1.x) is "a safe, private runtime for fleets of
autonomous agents" — same philosophy as this design (no real credentials in
the sandbox, every connection policy-checked), enforced at the **runtime
layer** instead of a central gateway
([architecture](https://docs.nvidia.com/openshell/latest/about/architecture)).

**Their model:** per-sandbox **supervisor** (trusted side of the boundary)
receives every TCP/DNS open intercepted at syscall level (seccomp
user-notify; Landlock for filesystem) from an in-sandbox **sandbox** shim
that makes zero policy decisions and identifies the *actual calling
executable* via trusted `/proc`. Gateway delivers policy/providers and runs a
**policy prover** — formal verification of proposed policy changes that
flags new credentialed reach, new HTTP methods, metadata access, and forces
human review. Fail-closed launch (agent can't start until boundary
confirmed; freezes if the supervisor channel drops). Generation-bound JWTs:
restart mints fresh tokens/certs; the sandbox side holds nothing stealable
(only the gateway public key).

**Mapping:** supervisor ≈ our Tool Gateway chokepoint; providers ≈ our vault +
per-call credential injection (identical invariant); policy ≈ our registry +
ceilings; prover ≈ our grant-change linting (§8 inv. 4); outer fence ≈ our
default-deny netpol; generation JWTs ≈ our short-TTL agent credentials,
sharpened.

**Where they are stronger:** syscall-level mediation lets agents run **real
CLIs** (`git`, `kubectl`, `pip install`) with every connection still
policy-checked — our semantic-tool model requires agents to use gateway tools
and cannot support arbitrary networked programs. Program-identity policy
("only `git` may reach github.com") has no equivalent in our design.
Fail-closed launch/freeze is actively proven, not statically assumed.

**Where our design still stands:** multi-tenant governance (users/squads/
three-party grants/BYO workflows/Inbox) — their gateway is not a
multi-tenant grant system; semantic MCP governance (tool allowlists, drift,
per-tool confirmation); REST method/path ACLs; SSH credential custody
(credential injection is HTTP-shaped; opaque SSH needs the terminal
service).

**Decision (Ross agreed, 2026-10-06): Hybrid — Option C.**

1. **Adopt now** into this architecture: prover-style grant-change linting
   (§8 inv. 4 → TG-8), fail-closed launch verification (§5.2 → TG-1),
   generation-bound tokens (§5.2 → TG-2).
2. **Do not adopt** OpenShell as the runtime layer mid-flight: v0.1.x API
   churn would convert our build risk into their upgrade risk while our
   gateway is still unwritten.
3. **Re-evaluate at their 1.0:** their isolation-backend interface is
   pluggable and their K8s topology (supervisor pod + workload pod + mTLS +
   CNI netpol) matches ours; by then our tool-surface abstraction will show
   whether their policy model maps onto our grants. Trigger: OpenShell 1.0
   release, or a hard requirement for arbitrary-networked-CLI workloads that
   our semantic-tool model can't serve.
