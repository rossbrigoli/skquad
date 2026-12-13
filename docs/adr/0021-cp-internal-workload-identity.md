# ADR-0021: Internal Control-Plane API Uses Workload Identity, Not Network Topology

- **Status:** Accepted (architecture review: Sherlock, 2026-12-12).
  Implemented: release N (N-a, N-b) and release N+1 (S-359). The N+1 gate
  was changed from a 7-day soak to a live check (Ross, 2026-12-13; see
  [Implementation notes: release N+1](#implementation-notes-release-n1-s-359)).
- **Date:** 2026-12-12
- **Deciders:** Ross, Sherlock, Claude Code
- **Implements:** card S-359 (finding 0.1 of the 2026-12-12 repository review)
- **Reverses:** the TG-1 / TG-8 slice C1 decision that `/internal/v1` needs no
  app-layer authentication because "cluster NetworkPolicy enforces
  reachability" (WORKLOG, TG-8 C1 and TG-9 drill entries).

## Context

The control plane (CP) serves two classes of HTTP routes:

- **Public:** `/api/v1/*` for humans (OIDC) and agents (agent bearer
  credential). Agents call `/api/v1/agents/me/*`.
- **Internal:** `/internal/v1/*` for the tool gateway (`/policy`,
  `/credentials`, `/confirmation/check`, `/confirmation/consume`,
  `/resource-usage`) and the terminal drift runner (`/drift-reports`,
  `/artifact-resources`). Prometheus scrapes `/metrics`.

TG-1 chose network topology as the trust boundary for the internal routes:
no app-layer auth, with reachability "enforced by NetworkPolicy". In practice
the CP has **one listener** (`:8080`, named port `http`) for all of these, and
the operator's per-squad platform-egress policy lets every agent pod reach the
api-server on `http`, because agents legitimately need `/api/v1/agents/me/*`.
NetworkPolicy cannot filter by URL path, so agent pods can reach every
internal route.

Agents have an in-pod `exec` tool, so a compromised or prompt-injected agent
can:

- **`GET /internal/v1/credentials?resource=<id>&agent=<victim>`:** read raw BYO
  secrets (PATs, API keys, OAuth client secrets, SSH private keys), including
  another agent's per-agent secret. The handler has no grant check, and its
  audit row is hard-coded to actor `tool-gateway`, so past reads cannot be
  attributed.
- **`GET /internal/v1/policy?agent=<any>`:** map every agent's grants,
  resource ids and credential hash.
- **`POST /internal/v1/confirmation/check`:** create confirmation requests and
  owner inbox messages for any agent/resource/tool, enabling spam and
  approval phishing.
- **`POST /internal/v1/resource-usage`:** write metering with an unbounded
  `count` against any squad, which is both billing fraud and a DoS.
- **`GET /metrics`:** read budget and runtime series.

This breaks two platform invariants: **agent pods carry no secrets** and **the
tool gateway is the single authorization point**. The public ingress only
routes `/api`, so none of this is internet-exposed.

## Decision

1. **Separate listeners.**

   | Name | Port | Serves | Reachable from |
   |---|---|---|---|
   | `http` | `:8080` | `/healthz`, `/api/v1/*` | public, agents |
   | `internal` | `:8081` | `/healthz`, `/internal/v1/*`, `/internal/v1/whoami` | internal callers |
   | `metrics` | `:9091` | `/metrics` | monitoring |

   A new ClusterIP Service `<api>-internal` fronts `:8081`. All servers set
   `ReadHeaderTimeout`.

2. **Workload identity for internal callers.**
   - Internal callers present a **projected ServiceAccount token** whose
     audience is unique to the install (default `<api>.<ns>.svc/internal`).
     kube-apiserver rejects that audience, so the gateway still never calls the
     Kubernetes API (TG-1).
   - The CP validates tokens with **TokenReview**:
     - the cache key is the sha256 of the token, never the token itself;
     - positive results are cached for at most 60s, and never past the token's
       `exp`;
     - negative results are cached for 5s;
     - concurrent misses share one request (singleflight);
     - the CP **fails closed (503)** when TokenReview is unavailable.
   - **Authorization:**
     - An exact SA username maps to a role (`gateway`, `drift`), with no
       wildcards.
     - Every internal route declares the role it requires, and a router-walk
       test fails if a route lacks a guard.
   - The tool gateway gets its own ServiceAccount (today it runs as
     `default`), with no RBAC. The CP gets its **first ClusterRole:
     `tokenreviews: create`**.
   - No shared secret exists in the gateway direction, so nothing is generated
     by the chart. That fits offline (ArgoCD) rendering and ADR-0019.
   - The drift runner keeps its existing static bearer token for now, moved to
     `:8081`.

3. **Defense in depth in the CP:** the CP stops trusting the gateway for
   authorization.
   - `/credentials` requires `agent=` and checks that the agent holds an active
     grant on the resource. The grant source is the same as for the policy
     snapshot. A missing grant returns 403 `credential_not_granted`.
   - `/confirmation/check` requires the same grant and has no side effects on
     denial.
   - `/resource-usage` caps `count` (1–1000) and timestamp skew (±1h).
   - Credential reads are audited **including denials**, with the real caller
     and `remote_addr`.

4. **First ingress NetworkPolicy on the api-server.**
   - `http`: from anywhere, so nothing that works today breaks.
   - `internal`: only from tool-gateway pods and drift pods.
   - `metrics`: only from an **explicit allowlist of namespaces** (default
     `monitoring`).

   The operator's platform-egress policy for squads stays pinned to `http`.

5. **Close the live hole first, then cut over.**
   - **PR-1 (deploys alone):** the CP checks from point 3.
   - **PR-1b (deploys alone):** a source-IP guard on the legacy `:8080`
     internal routes.
     - It admits only source IPs of Running tool-gateway pods in the release
       namespace, using the CP's existing namespaced `pods: list`.
     - The pod IP set is cached for 5–10s, and the guard denies when the pod
       list fails.
     - The drift routes are exempt, because they are already token-protected.
     - Source IPs can't be spoofed here: agent pods drop all capabilities and
       mount no SA token.
   - **PR-1c (gateway side deploys first, then the CP side):** the source-IP
     guard alone admits the gateway's own web driver, which an agent can
     point at the CP's `/internal/v1` API. So the gateway's CP clients send
     the existing shared gateway<->CP internal token
     (`X-Skquad-Internal-Token`) on every `/internal/v1` call, driver traffic
     never carries it, and the CP then requires it, independent of the
     guard's off switch. Both components already
     hold the token (TG-5), so this adds no custody edge. The token stays
     required on the legacy `:8080` routes for as long as they exist, and it
     is deleted together with them in release N+1 (in the gateway → CP
     direction; the CP still presents it to the gateway's MCP enumerate
     endpoint, TG-5). No route ever accepts both the shared token and an SA
     token.
   - **Release N:** the new listeners and gateway identity are added. The new
     `:8081` listener accepts only projected SA tokens (TokenReview). The
     legacy routes stay up behind the guard **and the internal token**. A
     counter tracks legacy hits.
   - **Release N+1:** once the counter has stayed at 0, the legacy routes and
     the guard are removed and the ingress NetworkPolicy goes live.
     (Amended 2026-12-13: no soak period; N+1 merges after a live check of
     N-b, see the release N+1 notes.)

## Consequences

**Positive**

- The internal API is safe **with or without** NetworkPolicy enforcement. The
  network layer becomes a second control instead of the only one.
- The no-secrets-in-agent-pods and single-authorization-point invariants
  become enforceable and testable from an agent pod.
- Credential access becomes attributable, and denials are visible in audit.
- Tokens are issued and rotated by the kubelet, so there are no static
  gateway secrets to rotate.

**Negative / costs**

- **New coupling:** the internal path now depends on kube-apiserver
  availability. If it is down for longer than the cache TTL, governed calls
  fail closed. `/credentials` already reads Secrets through kube-apiserver, so
  the additional coupling is small.
- **The CP gains cluster-scoped RBAC** (`tokenreviews: create`, the standard
  auth-delegator scope), which makes it a token-validity oracle.
- **Gateway identity is a namespace-level trust boundary.** Anyone who can
  create pods or `serviceaccounts/token` in the release namespace can obtain
  it, and that includes the operator's own compromise surface. Pod-IP binding
  of tokens is deferred.
- **The chart moves ports:** `/metrics` moves to 9091 (Prometheus follows the
  pod annotation), and the internal Service is new. Images and chart must be
  upgraded together from release N.
- **Credentials exposed before this ADR shipped cannot be attributed.**
  Rotating high-value BYO credentials is an operator decision, outside this
  ADR.

## Alternatives considered

- **Static shared bearer token:** simpler code. But the chart would have to
  generate secrets, which `lookup` can't do in offline ArgoCD renders, so a
  SealedSecret would have to be managed in the GitOps repo and rotated by
  hand. It also leaves `/metrics` readable wherever NetworkPolicy is not
  enforced.
- **mTLS between the gateway and the CP:** strong, but needs a CA,
  certificate issuance and rotation that the project does not run today.
  TokenReview gets equivalent caller authentication from primitives Kubernetes
  already provides.
- **TokenReview plus SubjectAccessReview for metrics, plus pod-IP binding:**
  scored lower on operational simplicity. The metrics data is low-sensitivity,
  and pod binding depends on Kubernetes-version-specific `user.extra` fields
  that SNAT can break.
- **NetworkPolicy only (fix the platform-egress rule):** impossible without
  path awareness, because agents need the same port for `/api/v1/agents/me/*`.
  It would also stay fail-open wherever the CNI does not enforce policy.

## Implementation notes: release N (S-359)

Release N ships as two chart steps, because the k3s test cluster syncs the
chart from `main` at once and receives new images later (minutes to hours).
Every chart change must keep working with the previous images.

**N-a (one PR, behaviour-neutral, deploys first).** Code plus additive chart
objects only:

- **Control plane: three listeners** (`cmd/api/serve.go`). They start
  together, every server sets `ReadHeaderTimeout`, and a signal or any
  listener failure shuts all of them down gracefully. The shutdowns run
  in parallel, so every listener stops accepting at the same moment and
  each gets the full 20s drain window.
  - `:8080` (`SKQUAD_ADDR`) is unchanged. It still serves `/metrics` and
    the legacy `/internal/v1` routes behind the PR-1c token and the PR-1b
    guard for the skew window.
  - `:8081` (`SKQUAD_INTERNAL_ADDR`) serves `/healthz`, `/internal/v1/*`
    and `/internal/v1/whoami`. The handlers are the same functions as on
    `:8080`, so the PR-1 grant checks apply identically.
  - `:9091` (`SKQUAD_METRICS_ADDR`) serves `/metrics`.
- **`:8081` authentication** (`internal/httpapi/workload_auth.go`):
  - Gateway routes accept only `Authorization: Bearer <projected SA
    token>`, checked with a TokenReview for `SKQUAD_INTERNAL_AUDIENCE`.
    `status.audiences` must contain that audience.
  - Before any TokenReview, a cheap pre-check reads the unverified JWT
    payload: it must have three parts, an `exp` not more than 60s in the
    past, and an `aud` that contains the audience. Anything else gets 401
    without a TokenReview. A projected token always passes, and the
    pre-check can only reject, never authenticate.
  - The cache is keyed by `sha256(token)`. Positive results are cached
    for at most 60s and never past the token's `exp` (read from the same
    unverified payload, only to shorten the cache). At most 4096
    positive entries.
  - Negative results are cached for 5s in a separate cache of at most
    1024 entries that evicts its oldest entry when full. A flood of junk
    tokens therefore cannot keep the gateway's token out of the positive
    cache.
  - Concurrent misses for the same token share one TokenReview
    (singleflight keyed by the token's hash, so a flight never hands its
    result to another token) on a detached context.
  - TokenReviews for cache misses are rate limited: 10 burst and 1/s per
    source IP, and 40 burst and 20/s in total. Over the limit the caller
    gets 503 `internal_auth_unavailable` without a TokenReview
    (`internal_tokenreviews_total{result="throttled"}`), and cached
    results are still served. Until the N+1 ingress NetworkPolicy, any
    pod can reach `:8081`; the per-source bucket keeps one noisy pod from
    using up the gateway pods' budget, and the global one caps the load
    on kube-apiserver.
  - A TokenReview error answers 503 `internal_auth_unavailable` and is
    not cached. With no audience or no Kubernetes the routes answer 503
    `internal_auth_unconfigured`. An invalid token gets 401.
  - Authorization uses an exact username → role map
    (`SKQUAD_INTERNAL_WORKLOAD_ROLES`, roles `gateway` and `drift`).
    Wildcards, groups and duplicates fail startup. An authenticated but
    unmapped or wrong-role ServiceAccount gets 403
    `workload_not_authorized`.
  - Every route declares its role in `internalRouter()`.
    `TestS359NInternalRouterEveryRouteIsGuarded` walks the router and
    fails on an undeclared route, and on any route that answers without
    credentials, with only the shared token, or to the wrong role.
  - `:8081` never reads `X-Skquad-Internal-Token`.
  - The drift routes on `:8081` keep their static bearer, as decided
    above.
- **Audit:** rows written for `:8081` callers name the authenticated
  ServiceAccount (`gateway (serviceaccount system:serviceaccount:…,
  tokenreview)`).
- **Legacy-hit counter:** `internal_legacy_requests_total{route,outcome}`
  counts every request to the legacy `:8080` `/internal/v1` routes,
  including the drift routes and rejected requests.
  - `route` is one of the seven route patterns, or `other` when nothing
    matched.
  - `outcome` is one of `served`, `unauthenticated`, `forbidden`,
    `client_error` or `server_error`.
  - Every series is pre-initialized at 0.
- **Gateway:** new optional `SKQUAD_CP_INTERNAL_URL` +
  `SKQUAD_CP_TOKEN_FILE` (`internal/cpclient`).
  - With both set, every CP client sends the token file's content as a
    bearer, re-read on every request, to the internal URL, and never
    sends the shared token there.
  - With neither set, the legacy URL and shared token are used as
    before.
  - One without the other, an invalid URL, or an unreadable or empty
    token file fails startup.
  - Driver clients still never use `cpclient`.
- **Chart (additive):**
  - A gateway ServiceAccount (`automountServiceAccountToken: false`, no
    RBAC). The gateway Deployment's `serviceAccountName` changes from
    `default` to it in N-a, so the gateway pods roll once. Nothing else
    used the gateway's `default` token: it was never mounted and carries
    no RBAC.
  - A projected `cp-token` volume (audience = the CP's, 600s) mounted
    read-only but not used yet.
  - Service `<api>-internal` (8081 → `internal`).
  - ClusterRole and ClusterRoleBinding `<ns>:<api>-tokenreview`
    (`tokenreviews: create`) for the api-server's existing ServiceAccount.
    `:` cannot appear in a namespace name, so two installs never share
    the name.
  - Render guards: `toolGateway.serviceAccount.name` may not be `default`
    or the api-server's, operator's or k8s-mcp's ServiceAccount (other
    pods would get the gateway role), `extraWorkloadRoles` may not map a
    `default` ServiceAccount, and `apiServer.internalApi.audience` may
    not be a well-known kube-apiserver audience. The CP refuses the last
    two at startup as well.
  - Container ports `internal`/`metrics`, and the CP env (listener
    addresses, audience, role map with the gateway's SA).
  - Gateway egress to the api-server's `internal` port.
  - Scrape stays on 8080, the gateway stays on the legacy path
    (`toolGateway.controlPlaneIdentity.enabled: false`), and drift stays
    on the legacy URL.
  - Images 0.1.495 ignore the new env, and nothing calls 8081 or 9091
    yet.
  - Mounting the projected token from N-a on proves the kubelet issues it
    before anything depends on it. If it did not, the gateway rollout
    would stall with the old pods still serving.
- **CI:** `scripts/check_internal_listener_template.sh` asserts the
  objects above and that the default render is exactly N-a or exactly
  N-b, never a mix.

**N-b (chart only, after the N-a images are live).**

- `prometheus.io/port` moves to `"9091"`.
- `toolGateway.controlPlaneIdentity.enabled` becomes `true`, so the
  gateway uses `http://<api>-internal.<ns>.svc.cluster.local:8081` with
  its projected token.
- The drift CronJob defaults to the internal Service on 8081, and its
  egress policy moves to 8081.
- The legacy routes stay until N+1.
- Gateway readiness: with workload identity, a CP answer that refuses the
  gateway's identity for a configuration reason (401 `workload_token_*`,
  403 `workload_not_authorized`, 503 `internal_auth_unconfigured`) does
  not count as "CP reachable". A misconfigured cut-over (TokenReview RBAC
  missing, audience mismatch, SA not mapped, CP without TokenReview)
  therefore keeps the new gateway pods NotReady, and the rollout stalls
  with the old pods serving. A transient refusal (503
  `internal_auth_unavailable`: TokenReview failed, timed out or was rate
  limited) leaves readiness as it was. A pod the CP has already accepted
  stays in the Service, so a short kube-apiserver outage does not empty
  it, and a new pod that was never accepted stays NotReady. The calls
  themselves still fail closed.
- Rollback before N+1: set `toolGateway.controlPlaneIdentity.enabled:
  false` (the legacy path is still fully served). N+1 removed both the
  switch and the legacy path. That rolls back only the gateway. Rolling the **api-server image** back below release N
  needs the whole N-b chart change reverted: older images serve neither
  `:8081` (gateway and drift would fail) nor `:9091` (the scrape target
  would go down and the budget series would stop).

**N+1 gate (as amended).** The original gate was a 7-day soak:
`sum(increase(internal_legacy_requests_total[7d]))` had to stay 0 before
N+1. Ross decided on 2026-12-13 to drop the soak: the platform has a single
user, so a week of zero legacy traffic proves nothing a quick look does
not. The gate is now: **N+1 merges after N-b is live and a quick live
check shows the gateway's calls succeed on `:8081` and
`internal_legacy_requests_total` has not increased.** Chart/image skew
still applies (see the N+1 notes).

Suggested rule for k3s-cluster `prometheus-rules-skquad` (owned by the
cluster side). The two legacy-route alerts proposed for the soak are
obsolete: N+1 removed `internal_legacy_requests_total`.

```yaml
- alert: SkquadInternalTokenReviewUnavailable
  # The CP cannot run TokenReviews (apiserver errors, missing RBAC, or the
  # TokenReview rate limit); governed tool calls fail closed (503).
  expr: sum(rate(internal_workload_auth_decisions_total{decision=~"unavailable|unconfigured"}[5m])) > 0
  for: 5m
  labels: {severity: critical}
```

## Implementation notes: release N+1 (S-359)

N+1 removes everything that existed only for the cut-over.

- **Control plane.**
  - The public listener (`:8080`) serves `/healthz` and `/api/v1/*` only.
    Every former `/internal/v1` route (gateway and drift) and `/metrics`
    answer the router's 404 there. `/internal/v1/*` lives only on
    `:8081`, `/metrics` only on `:9091`.
    `TestS359N1PublicRouterServesNoInternalRoutes` walks the public router
    and fails on any `/internal` or `/metrics` route.
  - Removed: the PR-1b source-IP guard (`SKQUAD_INTERNAL_IP_GUARD*`,
    the pod-IP lister) and the PR-1c inbound `X-Skquad-Internal-Token`
    check. The CP accepts the shared token on no route. Old env vars are
    ignored, so an N+1 image starts with an N-b chart.
  - Removed metrics: `internal_legacy_requests_total`,
    `internal_token_decisions_total`, `internal_ip_guard_decisions_total`.
  - Kept: the CP still sends the shared token to the gateway's
    `POST /internal/mcp/enumerate` (TG-5), and `SKQUAD_GATEWAY_INTERNAL_TOKEN`
    stays for that.
  - The api-server keeps its `pods: list`/`delete` RBAC: the S-162
    Restart Agent path uses it, not only the removed guard.
- **Tool gateway.**
  - The legacy mode is gone (`SKQUAD_CP_BASE_URL` is ignored).
    `SKQUAD_CP_INTERNAL_URL` and `SKQUAD_CP_TOKEN_FILE` are required;
    without them the gateway refuses to start and says which one is
    missing.
  - The CP transport strips `X-Skquad-Internal-Token` from every request
    to the CP, so the shared token cannot reach the CP even through a
    future caller that sets it.
  - The gateway still requires the shared token on its MCP enumerate
    endpoint (CP → gateway).
- **Chart.**
  - `toolGateway.controlPlaneIdentity.enabled` and
    `toolGateway.controlPlaneUrl` are removed. The gateway always gets
    `SKQUAD_CP_INTERNAL_URL` and `SKQUAD_CP_TOKEN_FILE`. A leftover
    `controlPlaneIdentity.enabled: false` or `controlPlaneUrl` in an
    override file is ignored (Helm keeps unknown keys; no template reads
    them).
  - The gateway egress policy reaches the api-server on `internal` only.
  - **First ingress NetworkPolicy for the api-server**
    (`templates/api-server-networkpolicy.yaml`,
    `apiServer.networkPolicy.enabled`, default `true`): `http` from
    anywhere (UI, ingress, agents, kubelet probes); `internal` only from
    the tool-gateway pods and, when `terminalService.enabled` and
    `terminalService.drift.enabled`, the drift-check pods, plus
    `apiServer.networkPolicy.extraInternalFrom`; `metrics` only from
    `apiServer.metrics.allowedNamespaces` (default `["monitoring"]`).
  - `scripts/check_internal_listener_template.sh` now asserts the one N+1
    shape (no phase detection): policy ports and peers, no
    `controlPlaneIdentity.enabled`, identity env always rendered, no
    legacy URL.
- **Chart/image skew.** The N+1 chart is safe with N-a/N-b images: those
  api-server images still serve the legacy routes and `/metrics` on
  `:8080`, which stays open to everyone; their gateway runs in identity
  mode because the chart sets both env vars, and never uses the base URL
  it no longer gets; the scrape and the drift runner were already on
  `:9091` and `:8081` since N-b. An N+1 image with an N-b chart also
  starts (removed env vars are ignored, the N-b chart already sets the
  gateway identity env). The N+1 chart is **not** safe with images older
  than release N (no `:8081`), which the cluster no longer runs.
- **Drills.** `bypass_suite.sh` (S-360) and `revocation_drill.sh` expect
  the router's 404 for every former internal route on `:8080`, no
  connection to `:8081` from an agent pod (or 401 per route if it
  answers), 401 on `:8081` without a workload token, with a forged shared
  token and with the real shared token, and 401 (or 503
  `drift_ingest_unconfigured`) on the drift routes without the drift
  bearer. The agent pod's own egress policy already stops `:8081`, so the
  ingress policy is checked separately from a non-peer position with no
  egress policy (the in-cluster drill runner, or a throwaway pod in the
  release namespace in an admin run): `:8080` must answer there and
  `:8081` and each api-server pod's `:9091` must not (FAIL otherwise).
  See [operator-runbook.md](../operator-runbook.md#security-drill-control-plane-internal-api).
- **Rollback** means reverting the N+1 change, chart and images together:
  the legacy gateway mode no longer exists in the N+1 gateway image.
- **Residual risks:** see threat model T14 (TokenReview availability; a
  cluster admin, or anyone who can create pods or `serviceaccounts/token`
  in the release namespace, can obtain the gateway identity).

## References

- Design and evidence: card S-359; the full design note was reviewed by
  Sherlock on 2026-12-12.
- [`docs/security-threat-model.md`](../security-threat-model.md) T14.
- [`docs/tool-gateway.md`](../tool-gateway.md) §5 (internal policy API).
- ADR-0013 (tool gateway), ADR-0015 (three-party grants), ADR-0019
  (CD-tool-agnostic, no chart-generated secrets).
