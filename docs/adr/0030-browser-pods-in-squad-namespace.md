# ADR-0030: Per-Agent Browser Pods Run in the Squad's Namespace

- **Status:** Accepted (Ross, 2026-12-15)
- **Date:** 2026-12-15
- **Deciders:** Ross, the reviewer, Claude Code
- **Card:** S-468 (board card; the S-468 in #582 is another, untracked use
  of the number)
- **Changes:** [ADR-0014](0014-browser-as-a-service.md) (quarantine
  namespace) and [ADR-0022](0022-per-agent-browser-pods.md) (per-agent
  pods in `skquad-browser`), for per-agent mode only.
- **Goes with:** [ADR-0029](0029-agent-egress-proxy.md) (one shared
  `http-proxy`).
- **Code references** are to main at fa2e7607.

## Context

ADR-0014 (2026-10-06) built browsing as one shared, pooled platform
service. A service shared by every squad belongs to no squad, so it ran in
a namespace of its own, `skquad-browser`, as a quarantine zone: default-deny
networking, the proxy as the only way out, no route to anything internal.

ADR-0022 (S-375) moved to one browser pod per agent, which the operator
creates from the Agent resource, and kept the pods in `skquad-browser`. So
today a squad's browser pods live outside the squad:

- one namespace quota covers every squad's browsers, and the threat model
  records the result: a few busy squads fill it, and every other squad's
  browsers fail with `error: quota` (security-threat-model.md §5);
- deleting a squad does not delete its browsers through the namespace;
  the operator cleans them up by label;
- the browser proxy cannot tell squads apart by namespace.

Ross decided on 2026-12-15 that browser pods belong to the squad and run in
its namespace, next to its agent pods.

The objection that isolation then rests on pod labels does not hold up:
every pod in a squad namespace is created by the operator, from labels in
the operator's own code. Getting the labels right is the operator's job,
and tests pin them.

## Decision

### D1. Per-agent browser pods run in the agent's squad namespace

In per-agent mode the operator creates the Secret, Service and Deployment
`browser-<agentId>` in the agent's squad namespace instead of
`skquad-browser`. Everything else about the pod stays as ADR-0022 set it:
one replica, the same hardening, its own token, `BROWSER_AGENT_ID`,
`automountServiceAccountToken: false`, the low PriorityClass.

The shared, pooled browser-service (per-agent mode off) serves every squad,
so it stays in `skquad-browser`. Whether to retire shared mode is a
separate question; the k3s test cluster runs per-agent mode.

### D2. Pod roles come from labels only the operator sets

The operator already labels both kinds of pod, and nothing else creates
pods in squad namespaces:

| Role | Label | Set by |
|---|---|---|
| agent | `app.kubernetes.io/name: skquad-agent` | `agentLabels` (agent_controller.go) |
| browser | `app.kubernetes.io/component: browser-service` | `browserPodLabels` (browser.go) |

Browser pods never carry `skquad.io/agent-id` (they carry
`skquad.io/browser-agent-id`), so nothing mistakes one for the other.
Operator tests pin both label sets and assert that no pod template carries
both roles. A pod with neither label matches no allow rule, so the
namespace default-deny applies to it.

**Invariant:** the label-based quarantine is safe only while nothing but
the operator creates pods in squad namespaces. A future feature that
schedules pods there must set a role label and pass the same pinned
tests.

### D3. Squad network policies are scoped by role

Today every squad policy except default-deny selects all pods
(`podSelector: {}`). They become:

| Policy | Selects | Allows |
|---|---|---|
| `default-deny` | all pods | nothing (unchanged) |
| `allow-dns-egress` | all pods | DNS (unchanged) |
| `allow-skquad-platform-egress` | **agent pods** | API server, LLM gateway, tool gateway |
| `allow-granted-egress` | **agent pods** | the squad's private CIDR grants (ADR-0029 D6) |
| `allow-http-proxy-egress` (new) | agent pods of squads with allowed hosts, and browser pods | the shared `http-proxy` Service (ADR-0029) |
| `allow-browser-ingress` (new) | **browser pods** | from the tool gateway on the browser port only |

Two policies outside the squad namespace change with it, or the design
fails at the connection:

- the tool gateway's egress (`tool-gateway-networkpolicy.yaml`) reaches
  browser pods in squad namespaces (namespace selector on
  `skquad.io/squad-id`, pod selector `component: browser-service`), not
  only the browser namespace by name;
- the proxy's ingress admits them (ADR-0029 D2).

So a browser pod can reach DNS and the proxy, and only the tool gateway can
reach it. It cannot reach the agent pods next to it, the API server, the
LLM gateway or the tool gateway, and agent pods cannot reach it directly.
This is the same quarantine ADR-0014 asked for, drawn by pod role instead
of by namespace.

### D4. The squad's quota covers its browsers

Browser pods count against the squad's ResourceQuota. The operator's
per-squad cap (`maxPerSquad`) and the low PriorityClass stay: a pending
agent pod can preempt the squad's browser, and a browser never preempts
anything. The `skquad-browser` namespace quota keeps covering shared mode
only. The squad quota defaults gain room for the squad's browsers
(`maxPerSquad` × the browser memory limit, and `maxPerSquad` more pods in
the pod count, `defaultSquadPodQuota`: a browser is a pod), so turning a
browser on does not starve the squad's own agents.

### D5. Pod Security in squad namespaces

`skquad-browser` enforces Pod Security `restricted`; squad namespaces carry
no Pod Security labels today, so moving the browser there would lose that
check. The operator labels squad namespaces `restricted` (enforce, audit,
warn). Agent and browser pods are built to meet it already
(`automountServiceAccountToken: false`, `runAsNonRoot`, no privilege
escalation, all capabilities dropped, `RuntimeDefault` seccomp); PR 1 sets `audit` and `warn` first, and the drill confirms no
pod is flagged before `enforce` is set.

### D6. Secrets

The browser token Secret moves into the squad namespace. No pod there can
read it: agent and browser pods mount no ServiceAccount token. The squad
namespace also holds the API server's RoleBindings (agent Secret writer,
workspace exec; security-threat-model.md §2). The control plane is trusted
with the squad's Secrets already; what must not change is where workspace
exec lands: the API server picks the pod to exec into by the agent's
labels, so it never targets a browser pod. Operator tests assert the
missing token mounts, and an API server test asserts that workspace exec
never selects a browser pod.

### D7. Migration

- The operator setting `browserService.perAgent.namespace` takes `squad`
  (new) or `browser` (today's behaviour, the default until PR 3).
- When it switches to `squad`, the operator creates each browser in the
  squad namespace and deletes the old one in `skquad-browser`; an agent's
  browser session is lost once, which is acceptable (sessions are
  ephemeral, ADR-0014).
- The role-scoped policies (D3) ship before the switch. They are correct
  for today's pods too: agent pods already carry their role label, and no
  browser pod is in a squad namespace yet.
- Chart and image skew: the new policies are written by the operator
  image, not the chart, so they arrive with the operator that relies on
  them.

## Consequences

- One quota per squad, browser included; the cross-squad quota residual in
  the threat model goes away for per-agent mode.
- Isolation of a browser pod is by role-scoped policies inside the squad
  namespace. A wrong label or selector in the operator is now the failure
  to guard against: operator tests pin labels and selectors, and the drill
  (PR 4) checks on the k3s test cluster that a browser pod reaches only DNS
  and the proxy, that it cannot reach agent pods or the platform, and that
  agent pods cannot reach it.
- The gateway's browser driver resolves the agent's squad namespace per
  call, since the namespace is no longer one configured value
  (`SKQUAD_BROWSER_NAMESPACE` stays for shared mode only). The gateway
  does not read the Kubernetes API, so it gets the namespace from the
  control plane (its existing client), caches it, fails closed when the
  mapping is unknown (never falling back to the shared Service), and
  checks it against the DNS-label pattern before building the
  trailing-dot host name, so a stale answer cannot send the pod's token to
  another host. The pod token is an HMAC over the agent id, independent of
  the namespace, so no key changes.
- The control plane's agent policy snapshot carries the agent's squad
  namespace (`squad_namespace`), which is the client and cache the gateway
  already uses, so the per-call lookup adds no request.
- The operator gets Services and pod reads in a squad namespace through a
  RoleBinding it creates there to the chart's
  `skquad-operator-squad-browser` ClusterRole, on which it holds only
  `get` and `bind` by name. Its own ClusterRole stays without those
  rights. The binding exists while browsers live in squad namespaces, and
  in browser mode only while a browser is still left in that namespace.
- Review (reviewer, 2026-12-15): approved with the invariant (D2), the
  pod count in the quota (D4), the two outside policies (D3) and the
  gateway's per-call namespace lookup (above), all folded in. Agent-full
  and browser pods were checked against Pod Security `restricted`.
  Ross accepted the ADR on 2026-12-15.
- Rough split: PR 1 operator role-scoped policies + Pod Security
  audit/warn labels (no pod moves); PR 2 the shared `http-proxy`
  identifying browser callers by namespace and role (ADR-0029); PR 3 the
  operator creates browsers in the squad namespace behind the setting,
  the gateway follows, migration; PR 4 drill, then `enforce` and the
  setting's default flips to `squad`.
