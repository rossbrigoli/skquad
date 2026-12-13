# ADR-0022: Per-Agent Browser Pods

- **Status:** Accepted (2026-12-12; Ross decided the direction, the reviewer
  approved the design)
- **Date:** 2026-12-12
- **Deciders:** Ross, the reviewer, Claude Code
- **Implements:** card S-375
- **Supersedes:** the shared, pooled browser-service of ADR-0014, once
  `browserService.perAgent.enabled` is on. ADR-0014's quarantine model
  stays: browsing runs outside the agent pod, in `skquad-browser`, behind
  the tool gateway and the egress proxy.
- **Design:** [`docs/browser-per-agent.md`](../browser-per-agent.md)

## Context

ADR-0014 runs one shared browser-service for all agents. Since S-375 step 2
(#427), each session gets a fresh Chromium, but every Chromium in the pod
shares the same uid, PID namespace, `/tmp` and network namespace. Chromium
runs without its sandbox, so a page that exploits a renderer gets native
code next to other agents' browsers. Agent identity binds each session to
one agent, but only at the API layer.

Step 2 tried to close this inside the pod. The first adversarial pass
found processes that outlive their session; the fix was a same-uid process
reaper under tini. The second and third passes broke the reaper. The third
pass found, with reproductions:

- processes that `PTRACE_SEIZE` each other survive freeze-then-kill: a ring
  survived 10 of 10 reap rounds;
- a fork-then-exit "pid hopper" is never seen alive by a `/proc` scan and
  survived 20 reap rounds, with no ptrace needed;
- a closed session's processes run for up to about 5 s after `DELETE`
  returns, next to the next session's browser;
- any renderer can SIGSTOP Node.

Signals between browsers, shared `/tmp` files and the Chromium singleton
socket also stay reachable. The conclusion in the WORKLOG: a same-uid
reaper in a shared PID namespace cannot be made reliable against code built
to evade it. #427 ships as interim hardening of the shared service, and the
reaper is documented as best effort.

## Decision

Give **each agent that holds an active browser grant its own browser pod**,
created by the operator. Pods do not share PID namespaces, filesystems,
network namespaces or memory limits, and each pod has its own token. A
renderer exploit then reaches only its own agent's browser.

Everything sits behind **`browserService.perAgent.enabled` (default
`false`)**, which also needs `browserService.enabled`. With the flag on, the
chart does not render the shared browser-service Deployment and Service.

1. **The CP decides who has a browser.**
   - An agent has a browser when it holds an `agent_permissions` row on an
     `active` resource of type `mcp` whose `endpoint_config.driver` is
     `browser`, the same rule the gateway applies.
   - The CP writes its env `SKQUAD_BROWSER_PER_AGENT` to the platform
     setting `browser_per_agent_applied` at startup. The outbox worker reads
     that setting, not its own env, so replicas agree during a rollout.
   - The worker derives `spec.browser` on the Agent CR at write time, from
     the live agent row. `spec.browser.epoch` is the last chat reset.
   - Grant approval and revocation, resource deprecate and delete, and
     CR-relevant resource updates re-sync the affected Agent CRs.
   - In per-agent mode, browser-driver resources register and drift-check
     against a pinned six-tool snapshot, since there is no shared service
     to enumerate.

2. **The operator owns the pod.** Whether an agent has a browser comes
   from `spec.browser`, which only the CP writes. The operator's own flag
   only loads the config it needs to create pods; `spec.browser` without a
   valid config removes any browser pod and reports `error: config`. For
   each Agent CR with `spec.browser` it applies, in `skquad-browser`:
   - Secret `browser-<agentId>` with the pod's token, by server-side apply,
     so the operator never reads Secrets;
   - Service `browser-<agentId>`, forced to ClusterIP;
   - Deployment `browser-<agentId>`: one replica, `strategy: Recreate`, the
     shared Deployment's hardening, and `BROWSER_AGENT_ID` set to the
     agent id. browser-service then refuses sessions for any other agent
     (`403 agent_mismatch`) and holds at most one session (design §3.6,
     #429).

   It deletes them when `spec.browser` goes away, when the agent is deleted,
   or when the mode is off. An orphan sweeper, at start and every 15
   minutes, removes sets whose agent no longer exists or whose name uses an
   old prefix. It writes `status.browser` with a fixed reason code
   (`quota`, `image`, `crashloop`, `config` or `unknown`).

3. **Pod lifetime is bounded by the operator, not by the reaper.** The
   browser scales to zero when the agent stays idle past the shorter of
   its own idle timeout and `idleCapMinutes` (default 15). The pod is
   replaced on chat reset (the epoch changes a pod-template annotation),
   and once it is older than `maxLifetimeHours` (default 4) while the agent
   is idle, or older than twice that regardless. Each new pod brings a new
   PID namespace and new emptyDirs.

4. **Per-pod token derived from K.**
   `token = hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId))`.
   - K is a pre-created Secret in the release namespace, named by
     `browserService.perAgent.tokenKeySecret.name` (key
     `tokenKeySecret.key`). Only the gateway and the operator get it, as an
     env `secretKeyRef`; it is never given to browser pods or the CP.
   - The gateway computes the token per call: no Kubernetes API access and
     no CP round trip.
   - Both binaries refuse a K shorter than 32 bytes. The chart render fails
     without the Secret name. A missing Secret disables per-agent create
     (operator) and browser calls (gateway, `browser_unconfigured`) instead
     of crash-looping.
   - Rotation: the old K goes under `tokenKeySecret.previousKey` in the
     same Secret, and the gateway retries a 401 once with it. Both binaries
     read K once at start, so bumping `tokenKeySecret.version` restarts
     them; the operator then rolls every browser pod through a fingerprint
     of K on each pod template.

5. **The gateway routes by agent.** The browser driver sends each agent to
   `http://<namePrefix><agentId>.<namespace>.svc.cluster.local.:<port>`. The
   trailing dot stops search-path expansion. It accepts only a lowercase
   UUID agent id, ignores the grant's `url`, and never falls back to the
   shared Service. `max_sessions_per_agent` is clamped to 1. A pod that is
   not reachable within the 3 s connect timeout gives
   `503 browser_starting` with `Retry-After: 5`.

6. **The runtime waits.** `BrowserTool` retries `browser_starting` after
   its `Retry-After`, clamped to 1–10 s, for up to 20 s in total, then says
   the agent's browser is not ready yet.

7. **The web shows the state.** `Agent.browser` (`online`, `starting`,
   `asleep`, `error`, `none`) appears on the agent API only in per-agent
   mode. The agent page and the agents list show a Browser chip; `none` and
   an absent field render nothing.

8. **Bounds in the chart** (`browserService.perAgent`): `maxPods: 10` and
   `memoryQuota: 12Gi` in a ResourceQuota, `maxPerSquad: 3` checked by the
   operator, 1Gi memory per browser container (requests equal limits), and
   PriorityClass `skquad-browser-low` with value -1 and
   `preemptionPolicy: Never`.

## Consequences

**Positive**

- One agent's compromised renderer no longer shares a uid space, PID
  namespace, `/tmp` or network namespace with other agents' browsers. The
  browser namespace's NetworkPolicy and the per-pod token are two
  independent barriers between pods.
- Cleanup between one agent's own sessions no longer depends on the reaper:
  the operator bounds the pod's lifetime.
- Each browser has its own memory limit, so one agent's heavy page cannot
  starve another agent's browser.

**Negative / costs**

- **Cost.** Every agent with an active browser runs a pod. It is bounded by
  `maxPods`, `memoryQuota`, `maxPerSquad` and the idle cap. A squad or the
  namespace past its cap gets `error: quota` and no browser.
- **Cold start.** The first call after a grant or wake can find no ready
  pod. The gateway answers `503 browser_starting`, and the runtime retries
  for up to 20 s. A quota-blocked pod looks the same, so the message does
  not promise the browser is coming.
- **K custody.** K is a token for every agent's browser. The gateway and the
  operator read it through a Secret env reference. The CP's Role can `get`
  Secrets in the release namespace, and the operator already has
  cluster-wide `secrets get`.
- **S-381 is a precondition.** Before S-381 a platform admin could point a
  resource's `auth_ref` at any release-namespace Secret, including K, and
  the plain mcp driver sent it to the resource's URL. S-381 (#434, threat
  model T15) closes that: the CP resolves only a resource's own managed
  `auth_ref`. Per-agent mode must not be enabled on a CP image without it.
- **Recreate on image bumps.** A browser image bump changes the operator's
  env (`SKQUAD_BROWSER_SERVICE_IMAGE`, `SKQUAD_BROWSER_PROXY_IMAGE`), so
  every browser Deployment is recreated and in-flight sessions drop.
  Recreate avoids a surge pod splitting sessions behind one Service, and a
  rollout deadlock at the pod quota. Bump browser images outside heavy
  browsing hours.
- **PriorityClass -1.** Agent and CP pods carry no PriorityClass and run at
  0. When the cluster is full, a pending agent or CP pod can preempt a
  browser pod; the browser shows Starting until there is room. A browser pod
  never preempts anything. Kubernetes does not allow changing a
  PriorityClass value in place: delete the class first.
- **More moving parts.** A new CRD field pair (`spec.browser`,
  `status.browser`), an operator Role in `skquad-browser`, and a CI template
  check (`scripts/check_browser_per_agent_template.sh`). The chart can sync
  before the images that support the flag, so the flag stays off until
  they are pinned.
- **Residual risks.**
  - No kernel boundary: pods share the node kernel, and without Chromium's
    sandbox a renderer exploit has the full RuntimeDefault syscall surface.
    Every browser and agent pod runs as host uid 1000.
  - A compromised renderer can persist into the same agent's later sessions
    until the pod is replaced (idle cap, chat reset or maximum lifetime).
  - The pod still has direct egress on ports 80 and 443, so native code can
    bypass the proxy.

## Alternatives considered

- **Keep hardening the shared service:** rejected. Three adversarial passes
  showed that a same-uid reaper in a shared PID namespace can be outrun by
  ptrace rings and pid hoppers, and that signals, `/tmp` and the singleton
  socket stay shared. Each fix found the next evasion. #427 stays as interim
  hardening, and its single-tenant code is what runs in each per-agent pod.
- **Per-flavour pods (agents of a flavour share one pod):** fewer pods, but
  every agent of a flavour, across squads, would still share a uid space,
  PID namespace and `/tmp`. That is the same cross-agent exposure and the
  same unreliable reaper, only in smaller groups.
- **CP-minted random token per agent, served through
  `/internal/v1/credentials`** (design §4): keeps K out of the operator, but
  costs a CP round trip on every session create and puts every agent's token
  in the release namespace, where the `auth_ref` path can reach it. The
  derived token needs no storage and no round trip, and works with any
  number of gateway replicas.
- **Chromium's own sandbox:** contains a renderer inside its own pod, but it
  needs a Localhost seccomp profile on every node and a readable Chromium
  binary. That is a node-level change for Ross to decide. It is the next
  step after this ADR, not a replacement for it. Once it lands, the flag is
  to default to on.

## References

- Design, decisions and review record:
  [`docs/browser-per-agent.md`](../browser-per-agent.md) (§9 decisions,
  §10 review findings).
- WORKLOG: S-375 step 2 and its third adversarial pass; the per-agent pivot
  and implementation entries (2026-12-12).
- [`docs/security-threat-model.md`](../security-threat-model.md) T12
  (browser quarantine, per-agent mode) and §5 (browser residuals).
- ADR-0014 (browser as a service), ADR-0013 (tool gateway), ADR-0015
  (three-party grants), ADR-0021 (internal CP API).
