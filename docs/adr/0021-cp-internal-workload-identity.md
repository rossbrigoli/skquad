# ADR-0021: Internal Control-Plane API Uses Workload Identity, Not Network Topology

- **Status:** Accepted (architecture review: Sherlock, 2026-12-12)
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
     is deleted together with them in release N+1. No route ever accepts both
     the shared token and an SA token.
   - **Release N:** the new listeners and gateway identity are added. The new
     `:8081` listener accepts only projected SA tokens (TokenReview). The
     legacy routes stay up behind the guard **and the internal token**. A
     counter tracks legacy hits.
   - **Release N+1:** once the counter has stayed at 0, the legacy routes and
     the guard are removed and the ingress NetworkPolicy goes live.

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

## References

- Design and evidence: card S-359; the full design note was reviewed by
  Sherlock on 2026-12-12.
- [`docs/security-threat-model.md`](../security-threat-model.md) T14.
- [`docs/tool-gateway.md`](../tool-gateway.md) §5 (internal policy API).
- ADR-0013 (tool gateway), ADR-0015 (three-party grants), ADR-0019
  (CD-tool-agnostic, no chart-generated secrets).
