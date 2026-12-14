# ADR-0027: One Shared Browser Egress Proxy

**Status:** Accepted (2026-12-14, S-376; decided by the platform owner, architecture reviewed by the platform reviewer before the chart change). D3 cleanup done (S-433): the flag, the label split, the legacy policy and the sidecar path are gone.

## Context

Every browser pod, shared or per-agent (ADR-0022), ran browser-proxy as a
sidecar. The proxy is the netguard L7 floor: dial-time IP pinning, private
ranges refused, ports 80 and 443 only, one audit line per connection.
Chromium is launched with `--proxy-server`, so normal page traffic goes
through it.

A sidecar shares the pod's network namespace. A NetworkPolicy selects pods,
not containers, so the browser pod had to be allowed public 80/443 for the
proxy's sake, and so did Chromium. A renderer exploit could open raw
sockets to any public host without the proxy: no audit line, no netguard
check. Private, cluster and metadata ranges stayed blocked at L3. In-pod
iptables by uid is not available under Pod Security `restricted`, and both
containers run as the same uid. This was an accepted v1 gap (threat model
§5), and the `browser->internet-direct` drill check reported it from
2026-10-07.

## Decision

### D1. One browser-proxy Deployment for every browser pod

`browserService.proxy.enabled` renders, in the browser namespace:

- **Deployment** `<release>-browser-proxy`, component `browser-proxy`. The
  component is never `browser-service`, so no browser policy, the gateway's
  egress policy, the operator's sweeper or the drills select it.
- **ClusterIP Service** on the proxy port.
- **HorizontalPodAutoscaler**: 2 to 6 replicas on CPU (70% of the request),
  scaling down one pod per five minutes, because removing a replica cuts
  the tunnels it holds.
- **PodDisruptionBudget** `maxUnavailable: 1`, and rolling updates with
  `maxUnavailable: 0`.

The proxy is the only workload in the namespace with public 80/443 egress.

### D2. Browser pods may reach only the proxy

A browser pod whose template carries `skquad.io/browser-egress=proxy` gets
egress to DNS and the proxy pods on the proxy port, and nothing else.
`BROWSER_PROXY` is the Service URL. The shared Deployment sets both in the
chart. For per-agent pods the operator sets both when it is given
`SKQUAD_BROWSER_SHARED_PROXY_URL`. The pods then have a single container.

The proxy accepts traffic only from browser pods (`component=browser-service`)
on the proxy port. It has no authentication; that NetworkPolicy is what
keeps every other workload from using it to reach the internet.

### D3. A label split bridges chart/image skew

The chart reaches the cluster before images do. Until the operator that
drops the sidecar is pinned, per-agent pods still carry the sidecar and
point Chromium at 127.0.0.1. Taking their public egress away would take
every per-agent browser offline.

So the legacy public 80/443 policy stays, but selects only browser pods
**without** the egress label (`DoesNotExist`). New pods carry the label and
lose direct egress; old pods keep working until the new operator recreates
them. An operator rollback degrades the same way: its pods come back
without the label, on the legacy rule. The label is on pod templates only:
Deployment selectors are immutable.

The split is temporary. A cleanup change, due no later than one release
after the new operator is pinned, removes the legacy policy, the operator's
sidecar path and the sidecar env.

**Done (S-433, 2026-12-14).** The S-376 operator was pinned on the k3s test
cluster at 0.2.559, and the bypass drill passed. The cleanup removed the
legacy policy and its `DoesNotExist` split, the operator's sidecar path and
the `SKQUAD_BROWSER_PROXY_IMAGE`, `_PORT` and `_RESOURCES` env,
`perAgent.proxyResources`, the shared Deployment's sidecar, and the
`browserService.proxy.enabled` flag (`false` now fails the render). A
browser pod without the egress label matches no egress allow policy, so it
has no egress at all, and the drill reports it as FAIL. An operator
rollback below the S-376 build no longer degrades to the legacy rule: that
operator finds no sidecar env and fails closed (per-agent create disabled).

### D4. The per-agent quota counts browser pods only

The per-agent ResourceQuota (`pods`, `limits.memory`) was namespace-wide,
so it would also have counted the proxy replicas. With the shared proxy it
is replaced by `skquad-browser-per-agent-pods`, scoped to the per-agent
PriorityClass (quota scopes cannot change in place, so the name changes
and the old quota is pruned). The proxy pods carry no PriorityClass and are
not counted. Their ceiling is deliberate: at most 6 replicas times the
proxy's limits (1 CPU, 256 MiB each).

### D5. The proxy image is built to be shared

- Server timeouts for headers (10 s) and keep-alive (120 s); none for
  hijacked tunnels, which have their own per-tunnel idle deadline.
- Origin-form `/healthz` and `/readyz`; every other origin-form request is
  refused and never proxied.
- Graceful SIGTERM: readiness fails at once, tunnels are still accepted
  for 5 s, then the listener closes and open tunnels get 25 s.
- `client=<ip>` in every audit line, and no upstream keep-alive reuse
  across clients.

The chart used tcpSocket probes until an image with the health endpoints
was pinned; S-435 switched them to httpGet `/readyz` and `/healthz` and added
a short `preStop.sleep`. Because older images lack the rest of D5, the S-376 proxy image is
pinned **before** the flag is turned on (runbook "Shared Browser Proxy"):
it also runs as a sidecar, so pinning it first is safe.

## Consequences

- A renderer exploit no longer reaches the internet without the proxy: a
  labelled browser pod has no route out except the proxy and DNS. The drill
  reports direct public egress from such a pod as FAIL.
- **Attribution.** The audit line's `client` is the browser pod's IP. In
  per-agent mode that identifies the agent. In shared mode every session
  comes from the one shared pod, so lines are not attributable per session.
  For CONNECT (HTTPS) the proxy sees only host and port, never the URL.
- **Shared component.** One agent's heavy browsing can load the proxy for
  others; the HPA and the scale-down policy cover normal load. There are no
  per-agent limits yet.
- **DNS.** DNS is now the only way out of a browser pod that does not
  pass through the proxy. S-434 narrowed it to the CoreDNS pods on port 53;
  tunnelling through CoreDNS's upstream forwarding remains (threat model
  §5).
- **Health.** A browser pod's own readiness no longer says anything about
  its proxy. If the proxy fleet is down, every page load fails with a
  navigation error while browsers report ready.
- One more Deployment to run: 2 replicas at idle.

## Alternatives considered

- **A proxy pod per agent**, created by the operator next to each browser.
  Attribution would be free, but it doubles the pod count and adds a policy
  pair per agent. The proxy is small, stateless and never sees page
  content, so sharing it costs little.
- **The proxy in its own namespace.** It would avoid the quota change but
  needs cross-namespace policies and duplicated wiring, for little gain.
- **Two chart changes** (add the proxy, tighten egress later) instead of
  the label split. That keeps the bypass open longer, and the label split
  degrades safely in both directions.

## Follow-ups

- ~~Cleanup after the new operator is pinned (D3).~~ Done in S-433.
- ~~httpGet probes on `/healthz` and `/readyz`, and a short `preStop.sleep`,
  once the hardened proxy image is pinned.~~ Done in S-435.
- Per-agent proxy credentials: per-session attribution in shared mode and
  per-agent limits.
- ~~DNS egress narrowed to the cluster DNS pods.~~ Done in S-434.
