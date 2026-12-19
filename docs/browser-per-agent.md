# One Browser Pod per Agent

- **Status:** Accepted. Ross decided the direction on 2026-12-12. The reviewer approved the design and the §8 decisions the same day, with the additions in §8 and §9. One adversarial review (security, correctness and operations) is folded in; §9 lists its findings.
- **Supersedes:** the shared, pooled browser-service of ADR-0014. ADR-0014's quarantine model stays: browsing runs outside the agent pod, in `skquad-browser`, behind the tool gateway and the egress proxy.

## 1. Why

Today one browser-service pod serves every agent. Each session gets its own Chromium, but every Chromium shares the same uid, PID namespace, `/tmp` and network namespace. Chromium runs without its sandbox, so a page that exploits a renderer gets native code next to other agents' browsers. Three adversarial reviews of in-pod hardening showed that in-pod hardening cannot close that:

- a same-uid reaper can be outrun (processes tracing each other, fork-then-exit pid hoppers);
- any renderer can signal other browsers, or freeze Node;
- shared `/tmp` and the Chromium singleton socket stay reachable.

Agent identity already binds each session to one agent, but only at the API layer. Per-agent pods add a Kubernetes boundary: **each agent with a browser grant gets its own browser pod**. Pods do not share PID namespaces, filesystems, network namespaces or memory limits, and each pod gets its own token. A renderer exploit then reaches only its own agent's browser.

What this does **not** give:

- **A kernel boundary.** Pods are namespaces on a shared kernel. Without Chromium's sandbox, a renderer exploit has the full RuntimeDefault syscall surface. A kernel privilege escalation from there reaches the node and everything scheduled on it. Every browser and agent pod also runs as host uid 1000.
- **Clean state between one agent's own sessions.** A compromised renderer can outlive its session inside the agent's pod. §3.6 bounds the pod's lifetime, so this does not depend on the reaper.
- **Per-session host filtering against native code.** The pod's only egress is DNS and the shared http-proxy ([ADR-0027](adr/0027-shared-browser-proxy.md)), so native code cannot reach the internet around the proxy. It can still reach hosts the proxy allows but the session's `deny_hosts` (enforced in browser-service, not the proxy) would refuse.

Chromium's sandbox (a Localhost seccomp profile on every node, and a readable Chromium binary) is the next step after this one, not "later". It contains a renderer inside its own pod. Optional hardening that the chart exposes without requiring it: `runtimeClassName` (gVisor or Kata), `hostUsers: false` where the k3s version supports it, and dedicated browser nodes (§5).

## 2. What the user sees

- Granting a browser resource to an agent gives it a browser. The agent pod itself does not change or restart.
- The agent page shows a **Browser** indicator with one of these states:
  - `online`: the pod is ready and runs the current spec;
  - `starting`: the pod is being created, is not ready yet, or is rolling to a new spec;
  - `asleep`: the agent is idle and its browser is scaled to zero;
  - `error`: the pod cannot start. The reason is a fixed code: `quota`, `image`, `crashloop`, `config` or `unknown`. Raw Kubernetes messages stay in operator logs and Events, because they can reveal platform-wide quota use or registry details to squad members.
  - no indicator: per-agent mode is off, or the cluster could not be read.
  - `none` (no chip): the agent has no browser grant.
- Revoking the grant removes the browser pod.

## 3. Lifecycle

```
grant saved ──► upsert_agent outbox event ──► CP outbox worker derives spec.browser
                                                         │
                                                         ▼
           operator reconciles Agent CR ──► browser-<agentId> Deployment + Service + token Secret
                                            (namespace skquad-browser, or the agent's squad namespace, §3.7)
                                                         │
     gateway browser driver ──► http://browser-<agentId>.<namespace>.svc.cluster.local.:8090
                                                         │
     operator writes status.browser ──► CP reads the Agent CRs ──► agent API ──► web indicator
```

### 3.1 Control plane

- **Has a browser:** the agent has at least one `agent_permissions` row whose resource exists, is `active`, is type `mcp`, and has `endpoint_config.driver == "browser"`. These are the rules the gateway already applies (`buildPolicySnapshot`). Standing grants and squad access grants do not count.
- **Where the mode is decided:**
  - At startup the CP writes `SKQUAD_BROWSER_PER_AGENT` to `platform_settings.browser_per_agent_applied`.
  - The outbox worker reads that setting, not its own env, each time it writes an Agent CR. During a CP rollout that flips the flag, replicas with the old env then still write the same answer as new ones, and an agent's browser does not appear and disappear as events alternate between replicas.
- **`spec.browser: {}`** is derived at CR-write time, like `workspaceSecrets`. It is emitted only when the mode is on and the agent has a browser. The CR is written with server-side apply, so a revoked grant drops the field without a separate delete.
- **Live row.** The worker writes the agent's current row, not the snapshot stored with the event. A fan-out that read an agent just before a newer status change committed would otherwise replace that change with stale state: `desiredActive=false` in the middle of a turn. This also fixes the same race in the idle-timeout fan-out.
- **Re-sync gaps fixed.** These also affect `workspaceSecrets` today. Each now enqueues `upsert_agent` for the affected agents:
  - grant-request approval (`GrantAgentPermission`), only when a row was inserted;
  - `RevokeAgentPermission`, only when a row was deleted;
  - resource deprecate and delete;
  - resource update, only when `status`, `auth_ref`, `manifest` or `endpoint_config` changed. The hourly MCP drift scan rewrites every mcp row; it must not re-apply every grantee's CR each hour.
- **Mode re-sync.** `browser_per_agent_synced` records the mode of the last all-agents re-sync. Startup re-syncs every Agent CR, then records the mode, when the recorded mode differs, and also at every start while the mode is on. A CP image older than this change, run during a rollback, rewrites CRs without `spec.browser` and never updates these settings. With the flag off, a restart enqueues nothing once the off mode is recorded. A crash between the two steps repeats the re-sync, which is idempotent. The sync runs in the background and retries with backoff until it succeeds, because the outbox worker follows the stored mode.
- **Browser registration:** a browser-driver resource has a fixed tool set (six tools). In per-agent mode there is no shared service to enumerate, so registration and the MCP drift scanner use the pinned snapshot instead. With the flag off nothing changes. The pinned set equals `TOOLS` in browser-service, and its hash uses the gateway's canonical algorithm, so it equals a live enumeration's hash: switching modes raises no false drift. A test pins the hash. Non-browser MCP resources still enumerate live.

### 3.2 Operator

New `AgentReconciler.Browser` config, filled from env in `main.go`: namespace, images, ports, resources, name prefix, per-squad cap, idle cap, maximum lifetime, and the K version id.

**The operator follows `spec.browser`, not its own flag.** The CP decides the mode (§3.1) and writes `spec.browser` only when it is on. If the operator also read its own env, an operator rollout that flips the flag could delete an agent's browser on the old leader seconds before the new leader recreates it, dropping a live session (design review).

- *Create and scale up* need `spec.browser` and the browser config in the operator's env. The chart renders that config only with the flag on. `spec.browser` without config reports `error: config`.
- *Delete, scale to zero and the orphan sweeper* run whenever the browser namespace exists (`browserService.enabled`). Turning the flag off then removes every per-agent object, instead of leaving pods running and holding quota.

**Cache safety.** This repeats the lesson of the 2026-09-24 hang. Service and Pod reads must not start a cluster-wide informer that the namespaced Role can never sync, because that would block the single Agent reconcile worker for every agent.

- Service and Pod go into `DisableFor` (direct reads). A `main_test.go` guard keeps them there.
- The token Secret is written with server-side apply, so the operator never reads Secrets, as today (ADR-0009).

When `spec.browser` is set and the squad is under its cap, the operator applies, in `skquad-browser`, in this order:

1. **Secret `browser-<agentId>`** with the pod's token (§4).
2. **Service `browser-<agentId>`** (44 characters; the prefix keeps a UUID that starts with a digit DNS-valid).
   - The operator forces `type: ClusterIP` and no `externalName` or `externalIPs`.
   - The selector is exact: `managed-by`, `browser-mode=per-agent`, `component` and `browser-agent-id`.
3. **Deployment `browser-<agentId>`**, one replica:
   - `strategy: Recreate`, like the agent Deployments. With the default RollingUpdate, a surge pod would run behind the same Service (sessions split between two pods), and at the pod quota every rollout, including Chromium security bumps, would deadlock;
   - `revisionHistoryLimit: 1`, `progressDeadlineSeconds: 120`;
   - copies the shared Deployment's hardening exactly: PSA restricted, uid 1000, RuntimeDefault seccomp, `automountServiceAccountToken: false`, read-only root, drop ALL, `/tmp` and `/dev/shm` emptyDirs, HTTP `/healthz` probes. A unit test asserts every one of these fields;
   - one container, `browser-service` (the drills key on the name);
   - env: `POOL_SIZE=1`, `BROWSER_POOL_WARM=0`, `BROWSER_AGENT_ID=<agentId>`, `BROWSER_PROXY=<shared proxy URL>`, and the token through `secretKeyRef`;
   - **shared proxy (ADR-0027).** The operator env carries `SKQUAD_BROWSER_SHARED_PROXY_URL` (`http://<DNS name>:<port>`; IP literals, loopback names, credentials, paths and queries are refused, and the value is canonicalised because Chromium drops a proxy rule with a trailing `/`). `BROWSER_PROXY` is that URL, and the pod template (never the selector) carries `skquad.io/browser-egress=proxy`. The chart's NetworkPolicy then allows that pod egress to the shared http-proxy only. A missing or invalid URL fails closed like any other bad config: per-agent create is disabled and every existing per-agent browser is removed (`error: config`) until it is fixed. There is no sidecar to fall back to; the sidecar env of older charts (`SKQUAD_BROWSER_PROXY_IMAGE`, `_PORT`, `_RESOURCES`) is ignored. A Deployment an older operator built with the sidecar is updated in place: the selector is unchanged, and the pod is recreated once. `Online` does not cover the proxy: if the shared proxy is down, browsers stay Online and page loads fail with `navigation_failed`;
   - pod-template annotations carry the K version id and the browser epoch (§3.6), so a change to either rolls the pod.

**Ordering in reconcile.** The browser step runs before the squad-dependent steps (`squadNamespaceForAgent`, `reconcileWorkspace`, the agent Deployment), so a stuck PVC or a broken squad cannot block a revoke's cleanup.

**Scaling.** `browserReplicas()` is 1 while the agent is desired active. After that it stays 1 until `min(agent idle timeout, browser idle cap)`, default 15 minutes, then drops to 0.

- The browser keeps its own idle timestamp in `status.browser.idleSince`.
- A workspace-browse lease neither wakes the browser nor keeps it awake.
- An owner-set idle timeout of days therefore does not hold a browser pod for days.

**Per-squad cap.** Before creating a Deployment, the operator counts the squad's browser Deployments by the `skquad.io/squad-id` label. Over the cap (default 3), it reports `error: quota` and creates nothing. One user then cannot take every slot of the namespace-wide quota. Browser pods leave the squad namespace, so the squad's own ResourceQuota no longer bounds them.

**Cleanup.**

- `spec.browser` removed (grant revoked), or the flag off: delete the Secret, the Service, then the Deployment. A leftover Deployment then always marks a leftover set.
- Agent deleted: the existing finalizer (`cleanupAgent`) deletes them, before the squad-namespace lookup.
- An orphan sweeper, modelled on `workspace_gc.go`, lists browser Deployments and Services by `browser-mode=per-agent`. It deletes those whose agent no longer exists and derives the Secret names from them (the operator cannot list Secrets).
- There are no owner references: they cannot cross namespaces.

**Status.** `status.browser` holds `{phase, reason, ready, idleSince, observedAt}` plus a `BrowserReady` condition.

- `observedAt` is refreshed every 60 s while a browser exists, through a `RequeueAfter`. When nothing else changed, that is the only status write, at most one a minute per browser. The CP treats a status older than 3 minutes as `starting` with reason `unknown`, so a stopped operator never leaves a confident `online` (design review).

- `Online` needs `readyReplicas == 1`, `updatedReplicas == 1` and `observedGeneration` current. A pod still on an old spec is not reported online.
- Reasons come from the Deployment (`ReplicaFailure` from the quota gives `quota`; `ProgressDeadlineExceeded` gives `crashloop` or `image`). While the browser is starting, the operator also lists the agent's browser pods uncached by `browser-agent-id` and maps container waiting reasons:
  - `ImagePullBackOff` or `ErrImagePull` gives `image`;
  - `CrashLoopBackOff` gives `crashloop`;
  - `CreateContainerConfigError` gives `config`.
- While the browser is starting, the reconcile requeues every 15 s, because pods have no watch.
- The browser Deployment carries `skquad.io/agent-id`, so the existing Deployment watch requeues the agent when the pod becomes ready or fails.
- Browser readiness does not affect the agent's own `Ready`.

**Events:** create, delete and quota rejections are recorded as Kubernetes Events on the Agent.

### 3.3 Labels

| Object | Labels |
|---|---|
| Per-agent pod | `app.kubernetes.io/component: browser-service`, `skquad.io/browser-mode: per-agent`, `skquad.io/browser-agent-id: <id>`, `app.kubernetes.io/managed-by: skquad-operator` |
| Per-agent Deployment | the same, plus `skquad.io/agent-id: <id>` (for the requeue mapping) and `skquad.io/squad-id: <id>` (for the per-squad cap) |

- Keeping `component: browser-service` means the gateway's egress rule and the fence-canary template check stay as they are.
- The shared Service already cannot select a per-agent pod: it selects `selectorLabels` (name and instance), which operator objects never carry. The shared chart objects therefore get no new label, and the flag-off render stays unchanged.
- Operator objects never carry `app.kubernetes.io/instance`, so ArgoCD does not treat them as chart objects to prune.
- Pods carry `skquad.io/browser-agent-id`, not `skquad.io/agent-id`, so `secret_probe.sh` and the CP's pod lookups never mistake them for agent pods.

### 3.4 Gateway

- With the flag on, the browser driver routes each agent to `http://<prefix><agentId>.<namespace>.svc.cluster.local.:<port>`. The namespace is `skquad-browser`, or in squad mode the agent's squad namespace from its policy snapshot (§3.7).
  - The trailing dot stops search-path expansion, so an NXDOMAIN window never sends the token to a host search domain.
  - The agent id is already authenticated (the credential is checked against the CP snapshot). The driver also checks that it is a lowercase UUID before building a hostname.
  - The grant's `url` is ignored, and the driver never falls back to the shared Service.
  - In per-agent mode, `max_sessions_per_agent` is clamped to 1.
- Each session records the base URL and token that created it, so stale-close and forwarding always go to the pod that issued the session.
- **The `/mcp` base bug.** The control client uses the grant URL as its base, including a `/mcp` suffix. With migration 0060's seeded URL, session create posts to `/mcp/v1/sessions` and gets 404. The k3s test cluster's row was edited and is not affected.
  - The fix separates the control base from the MCP endpoint, **in per-agent mode only**.
  - Fixing it with the flag off would switch on the shared, unsandboxed browser on every fresh install, which is the exposure this design removes. Fresh installs get a working browser when they turn per-agent mode on.
- **Cold start.**
  - The per-agent dial has a 2–3 s connect timeout, separate from the 30 s call timeout.
  - A dial failure, NXDOMAIN or no ready endpoint becomes `503 browser_starting` with `Retry-After`, on create and on forwarded calls, not `502 mcp_failed`.
  - The message says the browser is not ready. It does not promise that the browser is coming, because a quota-blocked pod looks the same.
- **Pod restart:** `-32001 session_invalid` on any tool other than `close_session` unbinds and recreates the session once.
- **K rotation:** the gateway accepts a current and a previous key, and creates sessions with the current one. A pod still holding a token from the previous key answers 401 to the first try, and the gateway retries once with the previous key.

### 3.5 Agent runtime

`BrowserTool._call` makes a single 30 s `urlopen` with no retry. It needs to retry on `503 browser_starting`, honouring `Retry-After`, up to about 20 s in total, and otherwise show a readable message.

### 3.6 browser-service in per-agent mode, and pod lifetime

These changes apply only when `BROWSER_AGENT_ID` is set:

- **Pinning:** a session create whose `agent_id` is not `BROWSER_AGENT_ID` gets 403. This catches routing bugs.
- **Idempotent create:** a create returns the live session only when `agent_id`, `task_id`, `resource_id` and a canonical hash of `policy` all match. Any other create closes the live session first, since the pod holds at most one.
  - This covers a gateway restart, which loses the gateway's in-memory registry, and several gateway replicas.
  - A tightened ceiling or a second browser resource still gets a new session with the new policy, never the old session.
- The browser-service hardening stays: a fresh Chromium per session, tini, execute-only Chromium, the in-pod caller guard, bounded close and create, and downloads off. The reaper is best-effort cleanup between one agent's own sessions.

**Pod lifetime.** A same-uid reaper can be outrun, so the pod's lifetime is bounded by the operator, not by the reaper. The operator replaces the pod (Recreate, a new PID namespace and new emptyDirs):

- when the agent goes idle past the browser idle cap (§3.2);
- on **chat reset**: the CP writes the reset time into `spec.browser.epoch`, and the operator copies it to a pod-template annotation;
- after a **maximum lifetime** (default 4 hours), checked when the browser has no live session. Past twice the limit, the operator replaces the pod anyway.

The residual risk, a compromised renderer persisting into the same agent's later sessions within those bounds, goes in the ADR and the threat model. The Chromium sandbox step removes most of it.

*Rejected:* browser-service exiting after each session. Kubelet restarts the container with exponential back-off (up to 5 minutes, reset only after 10 minutes of uptime), so an agent that browses often would wait minutes for its browser.

### 3.7 Browsers in squad namespaces (ADR-0030)

`browserService.perAgent.namespace` decides where per-agent browser pods run:

- `browser` (the default): in `skquad-browser`, as described above.
- `squad`: in each agent's squad namespace, next to its agent pods. The squad's quota then covers its browsers, deleting a squad deletes them with the namespace, and the http-proxy sees which squad a browser belongs to.

The chart passes the setting to the operator and the gateway (`SKQUAD_BROWSER_PER_AGENT_NAMESPACE`), so they cannot disagree. Any other value fails the render.

**Operator.**

- The browser objects (Secret, Service, Deployment) are the same in both modes; only the namespace differs. The squad namespace comes from the Squad resource (`spec.namespace`, else `squad-<squadId>`).
- On every pass the operator also removes the agent's browser set from the other namespace, if one is there. Switching the setting either way therefore moves each browser once, and its open session is lost. The orphan sweeper treats a live agent's set in the wrong namespace as an orphan too, and never looks outside the browser namespace and the squad namespaces. Removal never deletes an object that has the browser's name but not the per-agent labels.
- The per-squad cap counts the squad's browsers in the namespace the mode uses.
- In squad mode the browser resources must set CPU and memory requests and limits: the squad quota limits all four, so the API server would reject the pod otherwise. Without them per-agent create is disabled with `error: config`.

**What the squad reconciler adds to a squad namespace in squad mode:**

| Object | Purpose |
|---|---|
| NetworkPolicy `allow-browser-ingress` | Browser pods (`app.kubernetes.io/component: browser-service`) accept connections only from tool-gateway pods in the release namespace, on the named port `http`. |
| NetworkPolicy `allow-browser-proxy-egress` | Browser pods reach the shared http-proxy pods (namespace and labels from `SKQUAD_BROWSER_PROXY_NAMESPACE` and `_POD_LABELS`, port from the shared proxy URL). DNS comes from `allow-dns-egress`; nothing else is allowed. |
| RoleBinding `skquad-operator-squad-browser` | Binds the operator to the chart's ClusterRole of the same name in this namespace: Services (get, list, create, update, patch, delete) and Pods (get, list). |
| Quota room | `maxPerSquad` more pods, and `maxPerSquad` × the browser requests and limits on CPU and memory. With `maxPerSquad: 0` no room is added. |

The squad's other policies select agent pods only (`allow-skquad-platform-egress`, `allow-granted-egress`, `allow-http-proxy-egress`), so a browser pod reaches DNS and the proxy and nothing else, and only the tool gateway reaches it. Agent pods cannot reach it either.

**Operator rights.** The operator's ClusterRole holds no Services rights and no pod reads. In squad mode it needs both in squad namespaces. Rather than granting them cluster-wide, the chart installs `skquad-operator-squad-browser`, the operator holds only `get` and `bind` on it by name, and the squad reconciler binds it per squad namespace. The binding stays while the mode is `squad`, and in browser mode only while a per-agent browser Deployment is still left in the namespace, so a switch back can clean up. Service and Pod reads stay uncached (`DisableFor`), so no cluster-wide informer starts.

**Gateway.** The control plane's agent policy snapshot carries `squad_namespace`. In squad mode the browser driver builds the pod's host name from it. A missing value, or one that is not a DNS label, denies the call with `browser_namespace_unknown`; the driver never falls back to the shared Service or another namespace. The snapshot is cached like the rest of the policy (TTL and ETag), so routing adds no control-plane call. The pod token is an HMAC over the agent id, so it does not change with the namespace.

**Chart.** In squad mode the tool gateway's egress policy and the http-proxy's ingress policy each gain a rule for browser pods in namespaces labelled `skquad.io/squad-id`, on the browser port and the proxy port. Neither rule renders in browser mode.

**Workspace exec.** The control plane finds an agent's pod for workspace browsing, exec and restart by `skquad.io/agent-id`. Browser pods carry `skquad.io/browser-agent-id` instead, so they are never selected, wherever they run.

## 4. Per-pod token

**Proposed: a derived token.** `token = hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId))`.

- `K` is a chart Secret in the release namespace. It is mounted into the gateway and the operator.
- The operator writes the derived token into Secret `browser-<agentId>` in `skquad-browser` with server-side apply; the pod gets it through `secretKeyRef`.
- The gateway computes the same value per call: no Kubernetes API access, no CP round trip, and it works with any number of replicas.
- One pod's token works only for that pod. A compromised renderer that reads its own pod's token reaches only its own agent's sessions, which it already shares.

**Failing closed on a missing or weak K:**

- **Chart.** With the flag on, K is required. A CI render check fails without it, like the existing internal-token check. Never generate K with `randAlpha`: it changes on every ArgoCD render.
- **Binaries.** Both binaries refuse a K shorter than 32 bytes. HMAC accepts an empty key, and `HMAC("", …)` is computable by anyone who knows an agent id. Per-agent mode then fails closed with `browser_unconfigured`.
- **Missing Secret.** The env reference is `optional: true`, so a missing K Secret disables browser mode instead of crash-looping the operator and the gateway.

**Rotation:**

- The operator puts a fingerprint of K in a pod-template annotation, never the token itself, so a new K rolls every browser pod.
- The operator and gateway read K once at start. `tokenKeySecret.version` sits on both pod templates; bumping it after a rotation restarts them.
- The gateway holds the previous key (`tokenKeySecret.previousKey` in the same Secret) until the roll finishes (§3.4).

**Who can read K.** More than the gateway and the operator:

- the CP's Role has `secrets get` in the release namespace;
- a platform admin must not be able to point a resource's `auth_ref` at a release-namespace Secret, or the plain mcp driver would send it to the resource's URL (threat model T15). The CP therefore resolves only a resource's own managed `auth_ref` and refuses any other ref (`auth_ref_unmanaged`);
- the operator adds no new reach: it already has cluster-wide `secrets get` (It no longer holds `pods/exec`).

**Alternative:** the CP mints a random token per agent and serves it to the gateway through the existing per-agent credential path (`/internal/v1/credentials`). This keeps K out of the operator, but costs a CP round trip per session create and puts the tokens in the release namespace, where `auth_ref` can resolve them. *Decision for the reviewer.*

## 5. Chart

All new behaviour sits behind **`browserService.perAgent.enabled` (default false)**. That one value drives the CP, operator and gateway env (`SKQUAD_BROWSER_PER_AGENT`), so the three cannot disagree.

The flag-off render equals the render of the base commit, with `crds/` excluded, except for two cleanup pieces rendered whenever `browserService.enabled`: the operator's `SKQUAD_BROWSER_NAMESPACE` env and its namespaced Role (below). The default render (`browserService.enabled: false`) is byte-identical. A CI step checks the shape.

With the flag on:

- The shared browser-service Deployment and Service are not rendered.
- `values.yaml` gains a `browserService.perAgent` block with:
  - `namePrefix: browser-`;
  - `resources`: memory requests equal to limits (1Gi), CPU requests 100m and limits 1;
  - the quota tracks `limits.memory`, and the API server rejects a container without a memory limit in such a namespace (the per-pod `proxyResources` went with the sidecar);
  - `maxPods: 10`, `memoryQuota: 12Gi` (at least `maxPods` × the browser memory limit), `maxPerSquad: 3`, `idleCapMinutes: 15`, `maxLifetimeHours: 4`;
  - `priorityClass`: a new class (`skquad-browser-low`, `preemptionPolicy: Never`), rendered by the chart. Its value is **-1**: agent and CP pods carry no PriorityClass and run at priority 0, so a positive value would outrank them. At -1, when the cluster is full, a pending agent or CP pod can preempt a browser pod; the agent's browser shows Starting until there is room. Kubernetes does not allow changing a PriorityClass value in place: delete the class before changing it (§8 decision 6);
  - optional `nodeSelector`, `tolerations` and `runtimeClassName`;
  - the K Secret name and key (`tokenKeySecret`). The render fails without the name. The operator reads it through an optional `secretKeyRef`, so a missing Secret disables create instead of crash-looping. The operator and gateway read K once at start, and the chart cannot see inside a pre-created Secret, so `tokenKeySecret.version` goes on their pod templates: bump it after rotating K. The restarted operator then rolls every browser pod through the K fingerprint on the pod template.
- A `ResourceQuota` in `skquad-browser` caps pod count and `limits.memory`. Pods beyond either limit show `error: quota`. It is `skquad-browser-per-agent-pods`, scoped to the per-agent PriorityClass (ADR-0027), so it counts browser pods only (the shared http-proxy replicas run in their own namespace since ADR-0029 D7). The render fails if `priorityClass.name` is empty.
- **Network policies.** Today the gateway-ingress and egress allow policies select `selectorLabels` plus the component label. Per-agent pods do not carry `selectorLabels`, so with the flag on the two allow policies select on `app.kubernetes.io/component: browser-service` alone; the namespace holds nothing else. Per-agent pods then get the same rules as the shared pod:
  - ingress on the service port only from tool-gateway pods;
  - egress only to DNS (the CoreDNS pods on 53) and to the shared http-proxy in `skquad-egress` (below).

  Pod A therefore cannot reach pod B at the network layer, and the per-pod token is a second, independent barrier.

  **Shared proxy (ADR-0027).** Every browser pod's template carries `skquad.io/browser-egress=proxy` (the operator sets it, §3.2), and the egress policy selects on it: DNS and the http-proxy pods (in their own namespace, `browserService.proxy.namespace`, default `skquad-egress`; named browser-proxy and in `skquad-browser` before ADR-0029 D7) on the proxy port, nothing else. The http-proxy pods (component `http-proxy`) accept only browser pods (and, with agent egress on, agent pods) and have the public 80/443-minus-private egress themselves. A pod without the label has no egress at all. Runbook: "Shared browser proxy".
- **Eviction.** Under memory pressure kubelet ranks pods by whether their usage exceeds their memory request, then by priority, then by how far usage exceeds the request. Browser memory requests equal limits (1Gi), so a browser pod never exceeds its request. Agent pods that burst past their requests are therefore evicted before browser pods, and the PriorityClass only orders pods within the same group. This trades eviction order for no memory overcommit, and the quota counts real reservations. Pods stay Burstable because the CPU request is below the limit; that affects CPU only. Revisit if node pressure shows up in drills.
- The operator's namespaced Role in `skquad-browser` covers Services (get, list, create, update, patch, delete) and Pods (get, list). The ClusterRole already covers Deployments and Secrets. It is rendered whenever `browserService.enabled`, so cleanup still works with the flag off. The `skquad-operator-squad-browser` ClusterRole for squad mode (§3.7) is rendered under the same condition.
- The CRD gains `spec.browser` and `status.browser`. ArgoCD applies CRDs on the k3s test cluster; other installs need a manual apply, noted in the runbook.
- A new CI template check, `scripts/check_browser_per_agent_template.sh`, asserts that:
  - the flag-off render is unchanged;
  - with the flag on, the operator, CP and gateway env are present and K is required;
  - the namespace policies match per-agent pods;
  - the quota is present;
  - `browserService.namespace` is not in `k8sMcp.readNamespaces`. Otherwise any agent with a k8s-mcp grant could list every agent's browser pods, logs and Events. The chart enforces this at render time with `fail`, and the script checks that the render fails.

**Version skew.** The chart syncs from main before images are pinned. The flag stays off until the CP, operator, gateway, runtime and browser-service images that support it are pinned. Turning it on with old images fails closed: the shared service is gone and no per-agent pods exist yet.

**Image bumps** change the operator env, so every browser Deployment is recreated and in-flight sessions drop. With Recreate this does not deadlock at the quota. It is acceptable for an ephemeral browser and is documented in the runbook.

**Turning the flag off** (runbook): the operator removes every per-agent object. It reads the name prefix with the flag off too, and the sweeper removes sets left under an old prefix. If the operator is down, run `kubectl delete deploy,svc,secret -n skquad-browser -l skquad.io/browser-mode=per-agent,app.kubernetes.io/managed-by=skquad-operator`. The shared Deployment returns in the same sync as the quota is removed. Its proxy has no memory limit, so until the quota is gone its pod is refused, and the ReplicaSet retries.

## 6. API and UI

- **`Agent.browser`** is added to `GET /squads/{id}/agents` and `GET /agents/{id}` only when per-agent mode is on:
  ```json
  "browser": { "state": "online|starting|asleep|error|none", "reason": "quota|image|crashloop|config|unknown" }
  ```
- The CP reads the squad's Agent CRs in **one** LIST by the `skquad.io/squad-id` label.
  - The LIST uses `resourceVersion=0` (the API server's watch cache) and a 2 s timeout. On timeout or error the field is omitted and the agents response still returns.
  - The CP persists nothing.
- **State rules,** with `spec.browser` read first:
  - no `spec.browser` gives `none`, whatever stale `status.browser` remains;
  - `spec.browser` without status gives `starting`;
  - an unknown phase gives `starting`, and an unknown reason gives `unknown`;
  - an agent with no CR gives `none`.
- **Web:**
  - a **Browser** metric chip in the agent title row, next to Workspace;
  - a small browser chip on the agents list row;
  - states use the existing chip colours: online → `chip-done`, starting → `chip-pending`, asleep → `chip-idle`, error → `chip-error`; `none` renders nothing;
  - with the field absent (old CP, flag off) nothing renders;
  - jsdom tests in the existing agent page suite.

- **Freshness:** a status without `observedAt`, or older than 3 minutes, gives `starting` with reason `unknown`.

### 6.1 `Agent.runtime`

The same LIST also reports whether the agent's own pod is up. Unlike `Agent.browser`, it does not depend on per-agent mode: the CP builds the reader whenever it has cluster access.

- **Where:** `GET /squads/{id}/agents`, `GET /agents/{id}`, and each agent in `GET /dashboard`. The dashboard reads every Agent CR in one LIST with no squad label, not one per squad.
  ```json
  "runtime": { "state": "online|starting|offline|error", "reason": "workspace|credential|orphaned|unknown" }
  ```
- **State rules,** from the operator's `status.replicas`, `ready`, `phase` and `reason`:
  - phase `Orphaned` gives `error` with reason `orphaned`;
  - reason `ScaledToZero`, or ready with no replicas, gives `offline`;
  - ready with replicas gives `online`;
  - no status yet, `PodNotReady` or `ReadinessCheckFailed` gives `starting`;
  - a `Workspace*` reason gives `error`/`workspace`; a `Credential*` or `VirtualKey*` reason gives `error`/`credential`;
  - anything else gives `starting` with reason `unknown`. Raw readiness messages are never passed on.
- An agent with no CR, a failed read, or no cluster access omits the field.
- **Web:**
  - the status chip reads **Waking up…** while the pod starts, or while the agent has work but is still scaled to zero;
  - beside it, a presence label: **Online**, **Offline**, or **Not running** with the reason in the tooltip. Starting shows no presence label;
  - on the agent page header, the agent tiles (Agents screen and squad page), and the squad's agent list;
  - the Workspace tab shows a spinner while the agent wakes or the first listing loads.

## 7. Security drills

- `lib.sh` and `bypass_suite.sh` loop over every browser pod instead of picking the first one. No Running pod is an INFO result, and the drill opens a session from a second pod, as the design review noted.
- New checks:
  - pod A cannot open a TCP connection to pod B on :8090 (network policy);
  - pod B rejects pod A's token, tested from the gateway's position (auth);
  - pod B rejects a session for another agent;
  - chat reset replaces the agent's browser pod;
  - the per-squad cap blocks a fourth browser in one squad.
- `secret_probe.sh` reports each pod's token reference. That is an accepted exception, scoped to the pod's own agent; a mounted token file can remove it later.
- Turning the flag on for a cluster is the SRE's job:
  - count the agents that migration 0060 seeded with a browser grant;
  - pre-pull the image (about 3 GB) on the nodes;
  - check memory headroom against `maxPods` × 1Gi;
  - set the gitops value;
  - run the drill.

## 8. Decisions (design review, 2026-12-12)

1. **Token: HMAC-derived from K**, held by the gateway and the operator only, never mounted into browser pods or the CP. The CP-minted alternative would put every agent's token where the `auth_ref` path can reach it. **Condition:** the card restricting CP-resolvable `auth_ref` names to the managed prefixes lands before per-agent mode is turned on. Until then a platform admin could point `auth_ref` at K itself, which is a token for every agent's browser.
2. **Recreate on image bumps: accepted.** Only active agents have pods. Runbook: bump browser images outside heavy browsing hours.
3. **Chat reset replaces the browser pod: agreed.**
4. **Defaults agreed:** `maxPods: 10`, `maxPerSquad: 3`, 1Gi per pod, browser idle cap 15 minutes, maximum lifetime 4 hours. Pods stay Burstable (§5).
5. **The `/mcp` fix applies in per-agent mode only: agreed.** The install docs say plainly that the browser requires per-agent mode. Once the sandbox step lands, the flag defaults to on.
6. **Low PriorityClass: no objection.** Its value is below the agent and CP pods, and at least 0.
   - *Resolved (Ross, 2026-12-12):* agent and CP pods have no PriorityClass, so they run at 0, and "below them" and "at least 0" could not both hold. The value is **-1** with `preemptionPolicy: Never`: a pending agent or CP pod can preempt a browser pod when the cluster is full, and a browser pod never preempts anything. Memory-pressure eviction is unaffected (§5 Eviction).

## 9. Review record

One adversarial review (security, correctness and operations) on 2026-12-12. Confirmed findings, and where each is handled:

| Finding | Where |
|---|---|
| A compromised renderer persists across the agent's sessions; no upper lifetime | §1, §3.6 |
| Default RollingUpdate surges behind the Service and deadlocks at the quota | §3.2 Recreate, status from `updatedReplicas` |
| Namespace-wide quota is a cross-squad DoS | §3.2 per-squad cap and idle cap, §5 PriorityClass |
| Memory overcommit | §5 requests equal to limits, `limits.memory` quota |
| §1 overstated the boundary | §1 |
| Idempotent create matched only the task | §3.6 |
| Empty, missing or generated K | §4 |
| Cached Service and Pod reads would hang the worker | §3.2 cache safety |
| K custody incomplete | §4 |
| Raw reasons leak across squads | §2, §6 (CP done) |
| Service spec and hardening drift | §3.2 |
| Flag off left objects and running pods behind | §3.2 two gates, §5 Role and runbook |
| DNS search-path expansion | §3.4 trailing dot |
| k8s-mcp visibility | §5 CI check |
| `/mcp` fix would turn on the shared browser | §3.4, Q5 |
| Mode taken from each replica's env | §3.1 (done) |
| Stale fan-out snapshot scales a busy agent down | §3.1 live row (done) |
| Hourly drift scan re-applies every grantee | §3.1 (done) |
| No runtime retry; 30 s dial | §3.4, §3.5 |
| Image-pull reason not derivable from the Deployment | §3.2 status |
| Agents LIST on the hot path without a timeout | §6 (done) |
| Token Secret mechanics | §3.2, §4 |
| `browser-mode: shared` label redundant | §3.3 |
| Unrelated failures block revoke cleanup | §3.2 ordering |
| Lease keeps the browser awake | §3.2 scaling |

The design review on 2026-12-12 added:

| Finding | Where |
|---|---|
| The drill's "pod A cannot reach pod B" had no stated enforcement; the allow policies did not select per-agent pods | §5 network policies, §7 |
| The operator's own flag could flap objects during an operator rollout | §3.2: the operator follows `spec.browser` |
| `status.browser` stays `online` when the operator is down | §3.2 `observedAt`, §6 (CP done) |
