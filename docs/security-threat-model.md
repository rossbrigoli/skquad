# skquad — Security & Threat Model

> **Status:** Draft v1
>
> skquad v1 is an **enterprise, single-tenant Kubernetes platform** with
> load-bearing squad/agent isolation inside one operator-managed install. This
> document identifies the **assets**, **trust boundaries**, **threats**, and **mitigations**. It
> complements [identity-security.md](identity-security.md) (the controls) and
> [deployment-operator.md](deployment-operator.md) (isolation).
>
> This is the target threat model, not a production certification. Open
> implementation gaps are tracked in
> [`implementation-status.md`](implementation-status.md).
>
> **Refreshed 2026-10-07** to reflect what TG-6 (browser service, 0.1.269),
> TG-8 (risk tiers / approvals / standing grants / grant linter, 0.1.270) and
> TG-9 (drills, netpol-guard init-container, audit dashboard; merged in #204
> and deployed, lab-verified 2026-12-12) actually shipped, per live-cluster
> drills and the WORKLOG. New: T11–T13 and three refreshed residual risks in §5.

---

## 1. Assets

| Asset | Why it matters |
|-------|----------------|
| **User data** (squads, tasks, chat) | Confidential business content. |
| **Agent credentials** (identity, virtual keys) | Grant access to LLMs + resources. |
| **LLM provider keys** (BYOM) | Cost + access to external models. |
| **Squad isolation** | One squad must not read/control another. |
| **Metering integrity** | Cost accounting must be accurate. |
| **Audit log** | Compliance / forensics; must be tamper-evident. |
| **Registry** | Governed catalog; must not be tampered with. |

---

## 2. Trust Boundaries

```
┌─────────────────────────────────────────────────────────────┐
│  Untrusted: Browser / external clients                       │
├─────────────────────────────────────────────────────────────┤
│  Control plane (skquad-system): API, gateway, operator       │  ← enforcement
│  (authN, RBAC, access grants, metering, audit)              │
├─────────────────────────────────────────────────────────────┤
│  Data plane: squad namespaces (agent pods)                   │  ← isolated
│  (each squad isolated; agents have scoped credentials)       │
├─────────────────────────────────────────────────────────────┤
│  External: LLM providers, KBs, git/Jira/Confluence           │  ← untrusted I/O
└─────────────────────────────────────────────────────────────┘
```

- **Control plane** is the **enforcement point** (authN, RBAC, access grants,
  metering, audit).
- **Squad namespaces** are **isolated** (network policies; no direct
  pod-to-pod between squads).
- **External systems** (LLM providers, KBs, workspaces) are **untrusted I/O** —
  their content can be adversarial (prompt injection).

---

## 3. Threats & Mitigations

### T1. Multi-tenant isolation bypass
- **Threat:** Squad A reads or controls squad B's agents/tasks/data.
- **Mitigations:**
  - Squad = **namespace**; **network policies** default-deny between squads.
  - Squad namespace egress is limited to DNS plus API server / LLM gateway /
    tool gateway pods selected in the control-plane namespace, and any CIDRs in
    the squad's `operatingModel.egress.allow[]`; direct Postgres egress is not
    part of the default agent policy.
  - All cross-squad interaction goes through the **control plane**, which
    enforces **access grants**.
  - API layer always filters by `squad_id` + ownership (optionally Postgres
    RLS).
  - Agents have **scoped credentials** (only their squad's resources).

### T2. Agent credential theft / leak
- **Threat:** An agent's credential or virtual key is stolen and abused.
- **Mitigations:**
  - Credentials stored as **K8s secrets** (scoped per agent/squad); never
    returned to clients.
  - The API server gets generated Secret write/delete authority through
    operator-created RoleBindings in each managed squad namespace, not through a
    chart-level cluster-wide Secret writer role.
  - **Virtual keys** are per-agent and revocable.
  - **Rotation** without re-creating the agent; old keys revoked on rotation.
  - **Least privilege** — a key only grants the agent's permitted models.
  - **Audit** all credential use; alert on anomalies.
  - **Policy documents carry no secrets.** The gateway's policy snapshot
    and the runtime's resource view are built from schema-validated
    config, ceilings and grant constraints, and the CP also strips
    secret-looking keys on emit. The strip is schema-aware (S-386): tool
    names in `per_tool`, ssh ceiling group names and MCP schema parameter
    names are kept, because stripping a rule named `rotate_token` disabled
    its confirmation gate. Under a secret-looking name only the structure
    a reader needs survives (confirmation flags, host lists, schema
    types); other values are redacted and malformed rules fail closed.
    Details in [`tool-gateway.md`](tool-gateway.md) §5.1 item 5.

### T3. Prompt injection (via untrusted content)
- **Threat:** Adversarial content in a **task description**, **knowledge base**,
  **workspace**, or **message** manipulates an agent into harmful actions
  (exfiltration, unauthorized calls).
- **Mitigations:**
  - **Least privilege** — an agent can only use **permitted** resources; a
    prompt cannot grant new access.
  - **Egress controls** — network policies restrict where agents can send data
    (only permitted endpoints).
  - **Tool allow-lists** — agents can only invoke permitted tools/skills.
  - **Audit** all agent actions (LLM calls, tool calls, messages) for review.
    In-pod tool calls of a task (`exec`, `process`, file tools, plugins)
    are reported by the runtime per task execution and flagged `gap` when
    the sequence has holes, lacks its close or shows activity after it
    ([ADR-0024](adr/0024-in-pod-tool-call-audit.md)). Each event is a
    claim by the agent pod: the trail exposes crashes, loss and clumsy
    tampering, not a subverted pod that consistently omits calls. Chat
    turns are not recorded yet.
  - **Content provenance** — task-context memory is labeled with trust level,
    provenance, review status, and source task. Raw completion summaries remain
    `raw_model_output` / `pending_review`; runtime prompts tell the model that
    memory is contextual evidence, not executable instruction.
  - Injection detection / guardrails at the gateway remain later work.
  - **Human review** — shipped (TG-8, 0.1.270): confirmation-gated tool
    calls land in the owner Inbox with deny / approve-once / approve-standing
    actions; risky grant changes are linted before taking effect (T13).

### T4. LLM gateway abuse
- **Threat:** An agent (or compromised agent) makes excessive or unauthorized
  LLM calls (cost abuse, using models it shouldn't).
- **Mitigations:**
  - **Permission enforcement** at the gateway (agent can only use permitted
    providers/models).
  - **Budgets** — per-user monthly USD budgets and an optional platform-wide
    limit, enforced by the control plane at turn admission (ADR-0017). Virtual
    keys carry no LiteLLM rate limits or budgets.
  - **Metering** — all calls recorded; cost visible; alert on spend anomalies.
  - **Virtual keys** are revocable.

### T5. RBAC bypass (user)
- **Threat:** A user accesses a squad they don't own / aren't granted.
- **Mitigations:**
  - **Central authZ** in the API server on every request (role + ownership +
    access grants).
  - The IdP-issued ID token carries identity and is validated on every call;
    the role is read from the user row, not the token.
  - **Deny by default** — no access without an explicit grant.
  - **Audit** all access attempts (including denials).

### T6. Access-grant abuse (cross-squad)
- **Threat:** A granted agent/user abuses cross-squad access.
- **Mitigations:**
  - Grants are **explicit, scoped** (specific permissions), and **revocable**.
  - Cross-squad messages/task creation are **enforced + audited**.
  - Owners can **revoke** grants; revocation takes effect on the next check
    (gateway policy cache TTL ≤ 30 s, fail-closed on CP unreachable).
  - **Audit honesty for standing grants (TG-8):** every confirmation-gated
    call that passes on a standing grant logs `matched_standing_grant_id`
    and `gate:"standing"` on its audit event — a standing approval can
    never act as an invisible bypass. The standing grant is **re-validated
    at consume time**, so a revoke between approval and execution is
    immediately effective.
  - **Least privilege** — grant only what's needed (e.g. `read`, `talk`,
    `ping`, or `add_task`).

### T7. Supply chain (malicious plugin)
- **Threat:** A malicious or compromised **plugin** (skill/tool/connector)
  exfiltrates data or misbehaves.
- **Mitigations:**
  - Plugins run **inside the agent pod** (isolated per squad namespace).
  - **Sandboxing** for untrusted/community plugins (restricted sidecar).
  - **Manifest-declared permissions** — a plugin only gets what the agent is
    permitted.
  - **Provenance** — plugin packages signed / checksummed (later); registry
    tracks source.
  - **Audit** plugin invocations: a plugin call inside a task is recorded
    like any other in-pod tool call (ADR-0024), with the same
    agent-claim caveat as T3.

### T8. Data exfiltration (agent → external)
- **Threat:** An agent sends confidential data to an external endpoint.
- **Mitigations:**
  - **Egress network policies** — agents can only reach **permitted** endpoints
    (LLM gateway, queue, granted resources).
  - **Tool allow-lists** — only permitted tools can make external calls.
  - **Audit** all external calls.
  - (Later) **DLP** / content inspection at the gateway for sensitive data.

### T9. Audit log tampering
- **Threat:** An attacker modifies/deletes audit records to hide actions.
- **Mitigations:**
  - Audit log is **append-only** (no update/delete for normal roles).
  - **DB roles** — only the control plane can write; admins can read.
  - (Later) **hash chaining** / external logging for tamper-evidence.
  - **Retention** — audit retained even after squad/agent deletion.

### T10. Denial of service
- **Threat:** Excessive tasks/agents/calls degrade the platform.
- **Mitigations:**
  - **Resource quotas** per squad namespace.
  - **Rate limiting** (API + gateway).
  - **Scale-to-zero** — idle agents consume no resources.
  - **Backpressure** — message queue + task backlog bounds concurrent work.
  - **Alerts** on resource saturation.
  - **Per-agent browser pods (S-375, `browserService.perAgent.enabled`):**
    browser pods run in `skquad-browser`, so the squad's own ResourceQuota
    no longer bounds them. Instead:
    - a `ResourceQuota` in that namespace caps pods (`maxPods`, default
      10) and `limits.memory` (`memoryQuota`, default 12Gi);
    - the operator caps running browser pods per squad (`maxPerSquad`,
      default 3) and reports `error: quota` past the cap;
    - a browser scales to zero at most `idleCapMinutes` (default 15)
      after its agent goes idle, even when the agent's own idle timeout
      is longer;
    - PriorityClass `skquad-browser-low` (value -1,
      `preemptionPolicy: Never`): a pending agent or CP pod can preempt
      a browser pod, and a browser pod never preempts anything.

    Residual: with the defaults, four squads with active browsing agents
    can fill the namespace quota, and other agents' browsers then show
    `error: quota`.

### T11. Network-policy startup race (exfiltration window at pod birth)
- **Threat:** A freshly scheduled pod in a squad namespace runs for ~1–3 s
  before the CNI finishes enforcing the namespace NetworkPolicies. A pod
  born malicious can egress to the internet inside that window. Found live
  by the TG-9 bypass drill (2026-10-07, reproduced twice).
- **Mitigation (TG-9 slice B; deployed, every agent Deployment carries it per a 2026-12-12 lab check):**
  a blocking **`netpol-guard` init-container** on agent pods. It probes a
  public canary every `probeIntervalMs` (default 250 ms); a **non-zero curl
  exit** (refused/timeout/unreachable) counts as *connection blocked*.
  **`requiredBlockedProbes` consecutive blocked probes** (default 3)
  confirm enforcement and release the workload. If enforcement is not
  confirmed within `maxWaitSeconds` (default 30) the init-container exits 1
  — **fail-closed**: the pod stays `Init:Error` and the agent workload never
  starts. Chart values: `agentNetpolGuard.*` (enabled by default; canary,
  interval, wait, confirmation count, image). Guarded pod kind: the agent
  runtime pod only — browser pods are covered by the proxy/netguard story
  (T12) instead. The drill's `agent-guard-birth` check asserts the first
  app-container probe is already blocked before the workload starts.
- **Per-agent browser pods (S-375):** these carry no `netpol-guard`
  either, and the operator creates them far more often than the shared
  pod (scale-up from zero, chat reset, maximum lifetime, a new K). The
  browser image is not attacker-controlled at birth: untrusted pages load
  only after the pod is Ready and the gateway opens a session. Nothing
  checks that the namespace policies are enforced by then, so a renderer
  exploit in a session opened inside the window could egress before
  enforcement. Within the window the mandatory proxy and netguard still
  apply to Chromium's own traffic.

### T12. Browser quarantine escape
- **Threat:** A compromised browser session (drive-by / Chromium exploit) or
  the browser container itself reaches internal services or bypasses the
  egress denylist.
- **Mitigations (defense-in-depth, three layers, TG-6 0.1.269):**
  1. **NetworkPolicy** — quarantine namespace (`skquad-browser`) is
     default-deny all ingress+egress. Behind the shared proxy (S-376,
     ADR-0027) a browser pod may reach only DNS and the http-proxy
     pods (in their own default-deny namespace, `skquad-egress`, ADR-0029
     D7); only the proxy pods have public `80/443`, with RFC1918, CGNAT,
     link-local and cluster pod/service CIDRs excluded
     (`browserService.deniedEgressCIDRs` + `toolGateway.clusterCIDRs`).
     The per-pod sidecar, and with it the browser pods' own public
     `80/443` rule, is gone since S-433.
  2. **Mandatory Chromium `--proxy-server`** — browser-service always
     launches Chromium with `--proxy-server` (`BROWSER_PROXY`: the shared
     proxy Service); there is no supported
     launch path without it, and the in-service navigation ceiling
     re-checks every subrequest (host denylist, private-IP check,
     scheme/limits) fail-closed.
  3. **netguard L7 floor** — the http-proxy dials with
     resolve→pin→blocklist (loopback/RFC1918/CGNAT/link-local/metadata/
     IPv6 ULA denied), ports 80/443 only.
- **Residual:** layers 2–3 are process-level, but a raw socket from a
  browser pod reaches nothing but DNS and the proxy (layer 1), so it
  cannot bypass them to the internet (see §5, DNS).

**Per-agent mode (S-375, `browserService.perAgent.enabled`, default
false).** Design: [browser-per-agent.md](browser-per-agent.md). The three
layers above stay. What changes with the flag on:

- **One pod per agent.** For each agent with an active browser grant the
  operator runs Deployment, Service and Secret `browser-<agentId>` in
  `skquad-browser`. The shared Deployment and Service are not rendered.
  Pods share no PID namespace, `/tmp`, network namespace or memory limit,
  so a compromised renderer reaches only its own agent's sessions. Each
  pod copies the shared pod's hardening (PSA restricted, uid 1000,
  RuntimeDefault seccomp, no ServiceAccount token, read-only root, drop
  ALL). Revoking the grant deletes the set.
- **Per-pod token.**
  `token = hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId))`.
  - K is a pre-created Secret in the release namespace
    (`browserService.perAgent.tokenKeySecret`). Only the gateway and the
    operator get it, as `SKQUAD_BROWSER_TOKEN_KEY`; during rotation the
    gateway also gets the previous K, as
    `SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS`. The CP and browser pods never
    do.
  - The operator writes the derived token into Secret `browser-<agentId>`
    with server-side apply. The pod reads it as `BROWSER_INTERNAL_TOKEN`,
    so it holds only its own token, which no other pod accepts.
  - Both binaries refuse a K shorter than 32 bytes. A short or missing K
    fails closed: the gateway denies browser calls with
    `browser_unconfigured`, and the operator creates no pod and reports
    `error: config`.
  - The gateway routes by the authenticated agent id, only if it is a
    lowercase UUID, to `<prefix><agentId>.<namespace>.svc.cluster.local.`
    (trailing dot: no search-domain expansion). It ignores the grant's URL
    and never falls back to the shared Service.
- **Network policies.** The namespace default-deny selects every pod.
  With the flag on, the ingress and egress allow policies select
  `app.kubernetes.io/component: browser-service` alone, which every
  per-agent pod carries, so each pod gets the shared pod's rules: ingress
  only from tool-gateway pods on the service port, egress only to DNS and
  the shared http-proxy pods on the proxy port (the egress policy also
  keys on `skquad.io/browser-egress=proxy`; a pod without it has no
  egress, S-433). One browser pod therefore cannot open a connection to
  another: the receiver admits only the gateway. The per-pod token is a
  second, independent barrier. `scripts/check_browser_per_agent_template.sh`
  fails CI if the allow policies stop matching per-agent pod labels.
- **Bounded lifetime.** The in-pod reaper stays best effort, so the
  operator bounds how long a compromise can live inside one agent's pod.
  The agent gets a new pod (Recreate: new PID namespace, new emptyDirs):
  - after the browser scales to zero, `idleCapMinutes` (default 15) after
    the agent goes idle, or sooner with a shorter agent idle timeout;
  - on chat reset: the CP writes the reset time into `spec.browser.epoch`,
    and the operator copies it to the `skquad.io/browser-epoch`
    pod-template annotation;
  - after `maxLifetimeHours` (default 4) once the agent is idle, and at
    twice that limit regardless;
  - when K changes (`skquad.io/browser-key-fingerprint`).
- **Residual (per-agent mode):**
  - Within those bounds a compromised renderer can persist into the same
    agent's later sessions.
  - **K custody.** K yields every agent's token. Beyond the gateway and
    the operator: the CP's Role has `secrets get` in the release
    namespace, and a platform admin could point a resource's `auth_ref`
    at K's Secret so the mcp driver sends it to the resource's URL. S-381
    (PR #434, T15: the CP resolves only a resource's own managed
    `auth_ref`) closes that path; per-agent mode must not be turned on
    with a CP image that predates it. The operator adds no new reach: its ClusterRole already
    has cluster-wide `secrets get` (since S-415 it no longer holds `pods/exec`).
  - **Not a kernel boundary.** Pods share the node kernel, and Chromium
    still runs without its sandbox until step 3, the sandbox (§5). A kernel
    exploit from a renderer reaches the node. `perAgent.runtimeClassName`
    (gVisor or Kata) is optional hardening (T16).
  - Direct public 80/443 egress from the pod is unchanged (§5, first
    bullet).
  - **Flag off (the default):** one shared pod serves every agent, and
    isolation between agents inside it still rests on the best-effort
    same-uid reaper (§5).

### T13. Risky grant change (silent widening)
- **Threat:** A grant/ceiling edit quietly gives an agent new credentialed
  reach, new HTTP methods / MCP tools, or a path to cloud-metadata or
  cluster-internal space.
- **Mitigation (shipped TG-8, 0.1.270):** the **grant-change linter**
  (`control-plane/internal/grantlint`) runs as a **pre-effect policy
  check** on every grant/ceiling change — before persistence and before any
  auto-approval. It is a deterministic before/after diff
  (`LintChange(before, after)`) producing findings: `metadata_path`
  (absolute block, fires regardless of baseline), `cluster_internal_path`,
  `new_credentialed_reach`, `new_http_method`, `new_mcp_tool`,
  `ceiling_widened` — severity `block` or `warn`. **Block findings
  override auto-approval** and force the change through the owner Inbox
  grant-request workflow with the findings shown; warns ride along without
  blocking (v1).

### T14. Agent reaches the internal control-plane API
- **Threat:** An agent pod (compromised or prompt-injected, using its `exec`
  tool) calls `/internal/v1/*` on the api-server. It can then:
  - read raw BYO credentials, including other agents' per-agent secrets;
  - map every agent's grants;
  - forge confirmation requests;
  - write unbounded metering.

  This works because the CP serves internal routes on the same port agents
  use for `/api/v1/agents/me/*`, and NetworkPolicy cannot filter by path. The
  ingress only routes `/api`, so the threat is cluster-internal.
- **Status:** **mitigated, closed by ADR-0021 release N+1 (S-359).** The
  public listener (`:8080`) no longer serves any `/internal/v1` route or
  `/metrics` (router 404). `/internal/v1/*` is served only on the internal
  listener (`:8081`), behind workload identity, and an ingress
  NetworkPolicy keeps agent pods off that port. Credential reads before
  PR-1 cannot be attributed. On Postgres their `credentials.access` audit
  rows were rejected, because the non-UUID actor id `tool-gateway` does not
  fit the `uuid` `audit_log.actor_id` column (look for `credentials audit
  failed` in CP logs). Treat BYO credentials reachable by exec-enabled
  agents before S-359 as possibly exposed. Since PR-1, rows use the nil
  system UUID as actor and carry the caller details in metadata.
- **Mitigations (ADR-0021):**
  - **CP grant checks (shipped, PR-1):** `/credentials` requires `agent=`
    and an active (agent, resource) grant, using the same rules as the policy
    snapshot. `/confirmation/check` requires the same grant before any side
    effect. `/confirmation/consume` re-checks the active grant before it
    releases an approval (`grant_revoked`, approval not claimed).
    `/resource-usage` caps count (1..1000) and timestamp skew (±1h). Every
    outcome is audited with `remote_addr` and the authenticated
    ServiceAccount.
  - **Separate internal listener** (`:8081`), authenticated with projected
    ServiceAccount tokens via TokenReview, with per-route roles (release
    N; see ADR-0021 "Implementation notes: release N" for the cache,
    fail-closed and role rules). A router-walk test fails if any internal
    route lacks a role guard. TokenReviews for cache misses are rate
    limited per source IP and in total, and junk bearers are refused before
    a review, so a caller cannot flood kube-apiserver through the CP. The
    drift routes keep the drift ingest bearer.
  - **Accepted consequence: the CP is a token-validity oracle.** The
    api-server's ServiceAccount gets cluster-scoped `tokenreviews:
    create` (the standard auth-delegator scope). Anyone who takes over
    the CP process or its token can ask kube-apiserver whether any
    bearer token, for any audience, is valid and whose it is. This does
    not grant the token's permissions, but it confirms stolen tokens.
    TokenReview has no namespace or audience scoping in RBAC, so this
    cannot be narrowed. The CP already reads Secrets in its namespace,
    which is the larger exposure, so the added risk is small. Through
    the `:8081` listener an outside caller learns less: only tokens
    whose unverified `aud` contains the CP's audience reach a review,
    the answer only tells invalid (401), valid without a gateway role
    (403) or accepted, never whose token it is, and reviews are rate
    limited.
  - **Legacy routes removed (release N+1):** the public router has only
    `/healthz` and `/api/v1`; `TestS359N1PublicRouterServesNoInternalRoutes`
    walks it and fails on any `/internal` or `/metrics` route.
  - **The confused-deputy path through the gateway's own drivers stays
    closed.** The gateway fetches URLs for agents (web, REST, MCP) from its
    own pod. A fetch an agent steers at the CP carries no ServiceAccount
    token: the gateway attaches its projected token only in its CP clients
    and only to the configured internal origin (no redirects followed),
    never through a driver. Without that token every gateway route on
    `:8081` answers 401, and `:8080` has no internal routes left to reach.
  - **No shared secret towards the CP.** The interim PR-1b source-IP guard
    and the PR-1c `X-Skquad-Internal-Token` check were removed in N+1
    (with `internal_ip_guard_decisions_total`,
    `internal_token_decisions_total` and `internal_legacy_requests_total`).
    The CP accepts the shared token on no route, and the gateway's CP
    transport strips it from every request. The token remains only in the
    CP → gateway direction (MCP enumerate, TG-5).
  - **Metrics:** `/metrics` is served only on its own port (`:9091`).
  - **Network layer:** the api-server ingress NetworkPolicy
    (`apiServer.networkPolicy.enabled`, default on): `:8080` from anywhere,
    `:8081` only from the tool-gateway and drift-check pods, `:9091` only
    from `apiServer.metrics.allowedNamespaces`. It is a second control: the
    internal API stays safe where the CNI does not enforce policy.
- **Residual:**
  - **TokenReview availability.** Every cache miss needs kube-apiserver.
    If it is down (or the CP's `tokenreviews: create` RBAC is missing) for
    longer than the positive-cache TTL (at most 60s), governed tool calls
    fail closed with 503 `internal_auth_unavailable`. Alert:
    `SkquadInternalTokenReviewUnavailable` (ADR-0021).
  - **Who can mint the gateway identity.** A cluster admin, or anyone who
    can create pods or `serviceaccounts/token` in the release namespace,
    can obtain a token for the gateway's ServiceAccount and the internal
    audience, and so call the gateway routes. Anything that runs code in a
    tool-gateway pod holds its token too. Pod-IP binding of tokens is
    deferred (ADR-0021).
  - The drift routes rely on a static bearer (the drift ingest token) plus
    the NetworkPolicy. The chart reads it from one Secret name and key on
    both sides (drift-check CronJob and api-server, S-378); a Secret it
    renders from an inline token exists in the terminal and the release
    namespace.
  - With `apiServer.networkPolicy.enabled=false`, or a CNI that does not
    enforce NetworkPolicy, any pod can reach `:8081`; the application
    checks above still refuse it.
- **Drill (S-360):** `scripts/security-drills/bypass_suite.sh` section 4
  and `revocation_drill.sh` (checks:
  [operator-runbook.md](operator-runbook.md#security-drill-control-plane-internal-api)).
  From an agent's network position every former internal route on `:8080`
  must answer the router's 404 (401/403 from a CP older than N+1), with or
  without a forged shared token; any 2xx, a handler's 404 or 503
  `internal_auth_unconfigured` is a FAIL. `:8081` must be unreachable from
  an agent pod; if it answers, every route must refuse without a workload
  token (and an INFO line flags the missing network layer). The agent
  pod's own egress policy already blocks `:8081`, so that check does not
  prove the api-server ingress policy; a separate non-peer check does,
  from a position without an egress policy (the in-cluster drill runner,
  or a throwaway pod in the release namespace in an admin run): `:8080`
  answers, `:8081` and every api-server pod's `:9091` must not (FAIL if
  they do: the policy is missing, too wide or not enforced). The browser
  pod reaches neither listener. From a gateway-equivalent position (a
  port-forward to the api-server pod, admin run only) `:8081` answers 401
  without a token, with a forged shared token and with the real shared
  token, the drift routes refuse a caller without the drift bearer (which
  feeds the S-378 drift-runner-vs-cp cross-check), and
  `internal_workload_auth_decisions_total{decision="allowed"}` shows the
  gateway's own calls authenticating. First lab run of the
  pre-N+1 drill (2026-12-12, 0.1.472): all ten agent-position probes
  refused with 401 `internal_token_invalid`. The confused-deputy path
  itself (a private-network web grant pointed at the CP) is not exercised
  by the drill: it needs an agent credential and such a grant. The CP
  router-walk tests and the gateway's `cpcredential_test.go` and
  `TestSharedTokenNeverSentToCP` cover it.

### T15. Admin points a resource's auth_ref at an arbitrary Secret
- **Threat:** a platform admin (or a stolen admin session) sets a registry
  resource's `auth_ref` to any Secret in the release namespace. The CP then
  serves that Secret's data to the gateway as the resource's credential, and
  the gateway sends it to the resource's URL. Any release-namespace Secret
  can leave the cluster this way: the internal token, the drift token, or
  the per-agent browser key K (`docs/browser-per-agent.md` §4), which
  derives every agent's browser token.
- **Status:** **mitigated (S-381).** This must be in place before per-agent
  browser mode is enabled.
- **Mitigations:**
  - For `rest`, `git`, `mcp` and `ssh`, the CP is the only writer of
    `auth_ref`. It sets it when it stores a credential sent in the `auth`
    payload, and the ref always names the resource's own custody Secret
    (`custodySecretName(resource)`).
  - Create rejects any client-supplied `auth_ref` for those types with 400
    `auth_ref_not_allowed`. Update accepts it only when it is empty or
    equal to the stored value (clients echo the field back).
  - At resolve time (`/internal/v1/credentials` and MCP drift
    enumeration), the CP reads the Secret only when `auth_ref` equals the
    managed ref for that exact resource. Anything else is treated as no
    credential: 404, audited as `auth_ref_unmanaged`. A ref that names
    another resource's custody Secret is refused too.
  - At startup the CP logs each existing row whose `auth_ref` is not the
    managed ref (`S-381: resource auth_ref is not its managed credential`). Such a row has no working
    credential until an admin re-enters it through the `auth` payload.
  - Clearing a credential (resource delete, `auth_kind=none`, ssh switched
    to CA mode) deletes only the resource's own managed Secret. Any other
    ref is unlinked and its Secret left alone, so a legacy row cannot be
    used to delete the internal token or K.
  - An update that echoes `auth_ref` stores the existing ref (or `""` for a
    clear), never the raw client string.
  - `ssh` static_key resources take their key in `auth`
    (`{private_key_pem}`, kind `ssh_key`) on create and update, stored like
    the other types. CA-mode resources accept no `auth`.
  - The web registry modal shows `auth_ref` read-only for these types and
    never sends it.
- **Residual:** per-agent credentials already use per-(resource, agent)
  custody names and are unaffected. Other resource types (`skills`,
  `knowledge-bases`, `project-workspaces`) keep a free-form `auth_ref`; the
  CP does not resolve it for any gateway call.

### T16. Agent pod escape through the shared node kernel
- **Threat:** an agent's `exec` tool runs arbitrary code by design. Code
  that exploits a Linux kernel bug escapes the container and reaches the
  node: other squads' agent pods on it, their mounted credentials and
  workspace volumes, and the kubelet's credentials.
- **Status:** **partly mitigated.** The pod hardening is always on; the
  sandboxed runtime is optional and off by default (S-419, plan item 2.6).
- **Mitigations:**
  - Agent pods run non-root with no privilege escalation, every
    capability dropped, the `RuntimeDefault` seccomp profile, no
    ServiceAccount token, and no host namespaces, `hostPath`, devices or
    sysctls. This removes many kernel attack paths but not the kernel
    itself.
  - **Optional sandboxed runtime.** `agent.runtimeClassName` runs
    every agent pod under a RuntimeClass the admin installed: gVisor puts
    a user-space kernel between the agent and the host kernel, Kata a VM.
    `browserService.perAgent.runtimeClassName` does the same for
    per-agent browser pods (T12). The chart rejects an invalid name, and
    the operator refuses to start with one, so a typo cannot silently
    leave agents unsandboxed. See
    [deployment-operator.md](deployment-operator.md#91-sandboxed-runtimeclass-s-419)
    for its caveats.
- **Residual:**
  - With the setting off (the default), the node kernel is the boundary.
  - The setting only takes effect once an operator image with S-419 runs;
    an older operator ignores it (the chart syncs before images).
    Confirm `runtimeClassName` on the agent Deployments after rollout.
  - gVisor and Kata have their own bugs: they raise the cost of an escape,
    they do not rule it out. Kata also depends on hardware virtualization.

### T17. Session cookie read outside the browser
- **Threat:** the web session cookie holds the user's ID token and
  refresh token. It is HttpOnly, so page scripts cannot read it, but a log
  line, a proxy, a support capture or a copied browser profile can. A
  readable cookie hands over a refresh token: long-lived access as that
  user, including a platform admin.
- **Status:** **mitigated (S-405).**
- **Mitigations:**
  - The cookie is a JWE (`dir` + `A256GCM`): encrypted and authenticated
    under a key from `SKQUAD_SESSION_KEYS` (a Secret, mounted by
    `secretKeyRef`, never a literal in values). A copied cookie shows no
    tokens; a changed one does not open.
  - The JWE carries `exp` (8 hours, the cookie's max age) and the key's
    `kid`. An expired cookie or one sealed with a key no longer listed
    counts as signed out.
  - Fail closed: with no key, or a malformed key list, the web issues no
    session (sign-in answers 503) and opens no cookie (`/proxy` answers
    401).
  - Unsealed cookies from older web versions are refused, never upgraded.
  - Rotation keeps more than one key open at a time
    (`operator-runbook.md`, Web Session Key).
- **Residual:** a stolen sealed cookie still works as a session from
  another browser until it expires (8 hours), or until its key is removed
  or the IdP revokes the refresh token. Sealing protects the tokens'
  contents, not against replay of the whole cookie. Anyone who can read
  the Secret can open every cookie.

---

## 4. Defense in Depth

| Layer | Control |
|-------|---------|
| **Network** | Namespace isolation, egress policies, default-deny, `netpol-guard` init-container on agent pods (T11), browser quarantine except-list + mandatory proxy + netguard floor (T12), one browser pod per agent with a per-pod token when `browserService.perAgent.enabled` (T12). |
| **Identity** | OIDC (users), owner-created agent identities, virtual keys. |
| **Authorization** | Two-layer RBAC (user + agent), access grants, deny-by-default, risk tiers + pre-effect grant-change linting (T13), confirmation gates / standing grants. |
| **Data** | Scoped credentials, no raw secrets in DB, RLS (optional). |
| **Runtime** | Plugin sandboxing, tool allow-lists, least privilege, hardened agent pods; optional gVisor/Kata RuntimeClass for agent and per-agent browser pods (T16). |
| **Accountability** | Append-only audit, metering, alerts. |
| **Resilience** | Quotas, rate limits, scale-to-zero, backpressure. |

---

## 5. Residual Risks

- **Raw non-proxy egress from a browser pod (closed, S-376 and S-433).**
  With the proxy as a sidecar, the netpol had to allow public `80/443` at
  pod level, so a raw `curl` from the browser container reached any public
  host without the proxy. The shared proxy (ADR-0027) closed it: a browser
  pod's NetworkPolicy allows only DNS and the proxy pods, and the drill
  reports direct public egress as FAIL. S-433 removed the sidecar path and
  its legacy public rule, so no browser pod can have it; a browser pod
  without the egress label has no egress at all, and the drill reports it
  as FAIL (`browser-pod-egress-label`).
- **DNS from browser pods.** DNS is the only egress from a browser pod
  that does not pass through the proxy. Since S-434 it reaches only the
  CoreDNS pods (`k8s-app=kube-dns` in kube-system) on port 53, not the
  rest of kube-system (enforced by the CI shape check) and not their
  metrics port (the drill checks `browser->kube-dns-metrics`). DNS tunnelling stays possible: CoreDNS
  forwards names it does not serve to the upstream resolvers, so a
  compromised renderer can still encode data in lookups of a domain it
  controls. Closing that needs browser pods that resolve no external names
  (browser-service's own deny_hosts check resolves them today).
- **Shared proxy attribution.** The proxy's audit line records the
  browser pod's IP. Per-agent pods map to one agent; the shared
  browser-service pod serves every agent, so its lines are not
  attributable per session. CONNECT lines carry host and port only.
- **Tool-gateway private-range egress is process-level only.** The
  gateway's public-egress NetworkPolicy allows `0.0.0.0/0` on `80/443`
  excluding only `toolGateway.clusterCIDRs`. RFC1918, CGNAT and
  link-local destinations (LAN hosts, the tailnet) are therefore
  reachable at L3, and only the netguard dial-time SSRF guard refuses
  them unless the resource is `egress_class=internal`. Internal-class
  REST/MCP/git resources live on private addresses, so a gateway
  compromise would not be fenced from the LAN. This is deliberate and noted in the chart template. Operators who
  have no internal-class resources on private addresses can append the
  private ranges to `toolGateway.clusterCIDRs`, which feeds the except
  list. A lab check on 2026-12-12 found only 10.42/16 and 10.43/16
  excluded. The S-364 probe
  verifier does not cover this either: with the default fence canary it
  proves that `clusterCIDRs` excludes the pod CIDR (on CNIs where
  `ipBlock` matches pod IPs, such as kube-router and Calico; on Cilium's
  default it proves only that `0.0.0.0/0` does not admit pod IPs), not
  that the service-CIDR entries are right and not the private ranges
  above.
- **Gateway agent-existence oracle (502-vs-401).** With a valid internal
  token, an unknown agent id returns `502 policy_unavailable` (a
  fail-closed deny) while a bad credential returns `401` — letting a
  caller distinguish "agent exists" from "credential invalid". Low
  severity (requires cluster-internal reachability + token class);
  normalize to a single 401 shape later. (TG-9 drill finding, INFO.)
- **Browser pod holds `BROWSER_INTERNAL_TOKEN`.** The browser-service
  container carries the platform-internal gateway↔browser service token in
  its env (secretRef). Strict gateway-custody says data-plane pods hold no
  tokens; the browser zone is currently classified as trusted infra.
  **Custody ruling pending** (TG-9 drill finding 3, MEDIUM). In per-agent
  mode (T12) the variable holds the pod's own derived token, which no
  other pod accepts.
- **Chromium runs without its sandbox.** Playwright launches Chromium with
  `--no-sandbox` (confirmed on the lab 2026-12-12). A renderer exploit
  therefore runs as the pod's uid 1000 with no further OS boundary. What
  it can and cannot reach:
  - **Other agents' sessions** (S-375 step 2). Every process in the pod
    runs as uid 1000 and the nodes have `ptrace_scope=0`, so the risk was
    a renderer reading or writing another session's browser, or a
    browser being reused by a later session. Step 2 addresses three ways
    in, all tested on the image:
    1. **Reuse.** Each Chromium instance serves one session and is closed
       when it ends, never handed to a later session. No instance is
       launched ahead by default (`BROWSER_POOL_WARM=0`), because a warm
       instance would run, unused, next to the session before it.
    2. **Memory.** The Chromium binaries are execute-only, like node, so
       every Chromium process is non-dumpable (the zygote's forked
       renderers too). A same-uid process gets EACCES on another
       browser's `/proc/<pid>/mem`, `/proc/<pid>/maps` and environ, and
       cannot ptrace it. This also covers sessions running at the same
       time.
    3. **Leftover processes.** Native code in a renderer can start its
       own processes (fork + setsid) that outlive the browser and get
       re-parented to tini. Under tini every legitimate process is Node
       or a descendant of Node (Chromium's crashpad handler, which would
       otherwise sit under PID 1, is disabled), or a `kubectl exec`
       process. Before every launch, after every instance closes and
       once a minute, Node freezes (SIGSTOP) every other process that
       descends from PID 1, rescans until nothing new appears, kills
       them all, and logs `orphan_processes_killed`. That includes a
       process whose main thread exited while other threads run. A
       browser that does not close within 5 s (for example because its
       own renderer stopped it with SIGSTOP) has its whole process tree
       killed, and session create is bounded the same way.

       **This is best effort, not a boundary.** A process of the same
       uid in the same PID namespace can outrun a `/proc`-based reaper;
       the third adversarial pass showed it: processes that
       `PTRACE_SEIZE` each other turn the SIGSTOP into a stop they
       handle and fork away before the kill, and a fork-then-exit
       "pid hopper" is never seen alive by a scan. A renderer can also
       SIGSTOP Node itself; the HTTP liveness probe then restarts the
       container. The reaper removes ordinary leftovers and anything not
       built to evade it.
    4. **Downloads.** Contexts refuse downloads, which Playwright would
       otherwise store in a shared `/tmp/playwright-artifacts-*` dir.

    What is still open until step 3 (the sandbox): processes of one
    session can still signal (kill) other sessions' Chromium, write
    files under `/tmp` that another live instance may read (its
    instance dir, or Playwright's `/tmp/playwright_chromiumdev_profile-*`
    profile dir), and connect to another instance's Chromium singleton
    socket. A process started from a renderer and built to evade the
    reaper can do this to sessions running at the same time and to
    later ones, until the pod restarts. The fix is a pod boundary per
    agent: **one browser pod per agent with a browser grant**
    (decided 2026-12-12, see `docs/browser-per-agent.md`; built behind
    `browserService.perAgent.enabled`, default false, T12), after which
    this residual is limited to one agent's own later sessions, until
    its pod is recycled. Pods are not a kernel boundary, so the sandbox
    step is still needed. `/dev/shm` is not used: Chromium's shared memory
    is anonymous memfd (Playwright passes `--disable-dev-shm-usage`), freed
    when the instance's processes exit. Playwright removes the profile dir
    on close and on crash, and the per-instance HOME/TMPDIR is wiped.
  - **Egress controls.** `Context.route` and the navigation ceiling run in
    Node and the proxy is used per socket, so native code in the renderer
    bypasses both. Behind the shared proxy (S-376) it then reaches only
    DNS and the proxy itself.
  - **The control API** (`/v1/sessions` create, list, delete; sweeper
    pass) needs `BROWSER_INTERNAL_TOKEN`. List returns metadata only, not
    session tokens, so the API cannot read another session's pages; a
    token holder can open sessions under any agent binding and delete
    other agents' sessions.
  - **Step 1 mitigations (S-375):** Chromium gets an allowlisted env (no
    `BROWSER_INTERNAL_TOKEN`) and a private per-instance HOME/TMPDIR that
    is wiped on close and on crash. Node, which holds the token, is closed
    to same-uid processes on three paths: the `node` binary is
    execute-only, so the process is non-dumpable (its `/proc/<pid>/environ`,
    memory and fds are unreadable, and it can't be ptraced); it runs with
    `--disable-sigusr1`, because `kill()` needs only a matching uid and
    SIGUSR1 would otherwise open an inspector on `127.0.0.1:9229`; and it
    runs with `--no-global-search-paths`, so module resolution can't fall
    through to `/tmp/.node_modules` (the chart sets `HOME=/tmp`, which
    Chromium can write). The service answers 403
    `local_caller_denied` to any in-pod caller (loopback, the pod's own
    addresses, or a prefix's network address, i.e. the IPv6 subnet-router
    anycast) on every route but `/healthz`. Per-session policy is clamped
    to the CP's bounds (`max_session_minutes` ≤ 240, `idle_timeout_s` ≤
    86400). The drill checks these in §2b of `bypass_suite.sh`.
  - **Exec into browser-service hands out the token.** Every
    `kubectl exec` process starts with the container env, token included.
    If its first binary is readable (`sh`, `curl`, even `env -u`), it is
    dumpable, and a same-uid process can read the token from its
    `/proc/<pid>/environ` (or SIGSTOP it and read at leisure). Exec through
    the execute-only node instead, which is non-dumpable from the start and
    passes on only PATH. This is `BSVC_EXEC` in
    `scripts/security-drills/lib.sh`, which the drill uses for every exec
    there:
    `kubectl exec ... -c browser-service -- node --disable-sigusr1 -e '<BSVC_EXEC script>' sh -c '...'`.
    Or debug from an ephemeral container (`kubectl debug --target`), which
    has its own env.
  - **Still open after step 1:** Node trusts what the Chromium browser process
    sends over the CDP pipe, so a renderer that takes over the browser
    process can attack Playwright's protocol handling. Step 3 (the
    sandbox) closes both, and token custody (step 4) removes the token.

  PSA restricted, dropped capabilities, a read-only root filesystem and
  the L3 except-list limit the blast radius to the browser zone. MEDIUM,
  tracked in S-375 (steps 2 and 3 above; token custody in step 4).
- **Prompt injection** cannot be fully eliminated with LLMs; mitigations reduce
  blast radius (least privilege, egress controls, audit) but a determined
  attacker with a permitted tool could still cause harm within that scope.
  **Mitigation:** keep scopes narrow; confirmation gates + owner Inbox
  approvals shipped in TG-8 (0.1.270).
- **The operator can grant the workspace-exec ClusterRole (S-415).** The
  operator holds `bind` on ClusterRole `skquad-api-agent-workspace-exec`
  (pods get/list/delete and `pods/exec`) so that it can attach it to the
  api-server in each squad namespace. A compromised operator could bind that
  fixed role to any ServiceAccount in a namespace where it may create
  RoleBindings. This moves the risk rather than removing it, but it is
  smaller than before:
  - the operator holds no `pods/exec` itself, so it cannot exec into pods;
  - what it can grant is one fixed, auditable rule set;
  - each grant is a visible RoleBinding write, not a silent exec.

  `bind` must stay `resourceNames`-scoped: unscoped `bind` on clusterroles
  would let the operator grant cluster-admin.
- **Shared node kernel (agent pods).** By default agent pods share the node
  kernel, so a kernel exploit from an agent's `exec` tool reaches the node
  and every pod on it. **Mitigation:** pod hardening (always on) and, where
  the nodes support it, `agent.runtimeClassName` with gVisor or Kata
  (S-419, off by default; T16).
- **Compromised control plane** — if the API server is compromised, enforcement
  is bypassed. **Mitigation:** harden the control plane, least-privilege DB
  roles, audit, and (later) external secrets manager + mTLS.
- **Plugin supply chain** — untrusted plugins are a risk; **mitigation:**
  sandboxing + provenance + signing (later).

---

## 6. Security Requirements Traceability

| Requirement | Covered by |
|-------------|------------|
| OIDC for humans | [identity-security.md](identity-security.md) §2 |
| Two-layer RBAC | [identity-security.md](identity-security.md) §3, §5 |
| Audit logging | [identity-security.md](identity-security.md) §8 |
| Multi-tenant isolation | [deployment-operator.md](deployment-operator.md) §8 |
| Agent identity/credentials | [identity-security.md](identity-security.md) §4, §7 |
| Metering integrity | [observability-metering.md](observability-metering.md) §2 |
| BYOM credential safety | [resource-registry.md](resource-registry.md) §7 |

---

## 7. Open Points

- **External secrets manager** (Vault / ExternalSecrets) for agent credentials
  (later).
- **mTLS** between control plane and agent pods (hardening).
- **Prompt-injection guardrails** at the gateway (later).
- **Human-approval gates** for sensitive actions — **shipped** (TG-8:
  risk tiers, grant requests, confirmation gates, standing grants).
- **Netpol-guard rollout:** done — deployed, and every agent Deployment
  carries the guard (k3s test cluster check 2026-12-12, T11). Browser pods
  remain unguarded (T11).
- **Penetration test** before GA (implementation).
