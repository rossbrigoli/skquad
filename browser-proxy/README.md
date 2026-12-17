# browser-proxy (deployed as http-proxy)

The shared egress forward proxy. It is the only network path out of a browser
pod. With caller rules on, it also decides which hosts each agent pod may
reach. The chart deploys it as `<release>-http-proxy` in its own namespace,
and the image is `skquad-http-proxy` (also published as
`skquad-browser-proxy` until that name is retired); this source folder keeps
its old name.

- Protocol: [`docs/tg6-browser-protocol.md`](../docs/tg6-browser-protocol.md)
- Decisions: [ADR-0027](../docs/adr/0027-shared-browser-proxy.md) (one shared proxy) and [ADR-0029](../docs/adr/0029-agent-egress-proxy.md) (agent egress through it)

## What it does

- **Forward proxy.** It speaks forward-proxy HTTP: `CONNECT` tunnels and
  absolute-URI plain `GET`. Chromium is started with
  `--proxy-server=http://<proxy host>:8888`; browser-service reads the address
  from `BROWSER_PROXY`.
- **SSRF floor.** Every dial goes through
  [`shared/netguard`](../shared/README.md), which pins the dialled IP.
  - It denies loopback, RFC 1918, CGNAT, link-local, cloud metadata and IPv6
    ULA addresses.
  - If a DNS answer contains any blocked address, the whole name is denied.
    This defeats DNS rebinding.
- **Ports.** Only 80 and 443 are allowed.
- **No upstream reuse.** Plain-HTTP upstream keep-alives are off, so no
  upstream connection is shared between agents.
- **Deployment.** It runs as one Deployment behind a ClusterIP Service in
  its own namespace, `browserService.proxy.namespace` (default
  `skquad-egress`): default-deny, Pod Security restricted, and holding only
  the proxy. An HPA scales it from 2 to 6 replicas. There is no proxy auth;
  NetworkPolicy lets only browser pods (and, with agent egress on, agent
  pods) reach the proxy port. The chart refuses to render when that
  namespace is the release or browser namespace, or one k8s-mcp can read,
  because the proxy's log names every caller's hosts.

## Caller rules

Caller rules are off by default. Turn them on with `CALLER_RULES=on`, or
`browserService.proxy.callerRules.enabled` in the chart.

**How callers are identified.** The proxy watches pods by role label and the
`skquad.io/v1` Squad resources. It maps each connection's source IP to its
pod. Only Running pods count.

**What each role may reach:**

| Caller | May reach |
| --- | --- |
| Browser pod (`app.kubernetes.io/component=browser-service`) | Any public host. |
| Agent pod (`app.kubernetes.io/name=skquad-agent`) | Only the hosts in its squad's `spec.operatingModel.egress.hosts`, such as `registry.npmjs.org`. A `*.pythonhosted.org` entry covers names under that domain. IP literals never match. |

**Refusals.** The proxy answers 403 before any DNS lookup or dial in these
cases:

- the source IP is unknown;
- the pod has both roles, or neither;
- two pods hold the same IP;
- two squads claim the same namespace.

**Precedence.** netguard still applies after a caller rule allows a request.

**Start-up.** The proxy waits up to 30 s for its caches to fill and exits if
they do not. Start-up fails closed: a proxy that restarts while the
Kubernetes API is unreachable stays down until the API is back, and browser
traffic stops with it.

**Requirements.** Caller rules need an in-cluster ServiceAccount. The chart
gives the proxy its own ServiceAccount with read-only access to pods and
squads, and egress to the API server
(`browserService.proxy.callerRules.apiServerCIDRs`).

**With caller rules off,** the proxy makes no API calls and treats every
client as a browser.

**Agent egress.** Agent pods reach the proxy only with the chart's
`agentEgress.enabled`, which needs caller rules on. The proxy's ingress policy
then admits agent pods from squad namespaces. The operator gives the agents of
squads with a host list `HTTPS_PROXY` and `HTTP_PROXY` pointing at the proxy,
and lets those pods reach it. See
[`docs/deployment-operator.md`](../docs/deployment-operator.md) for the
operator side.

## Audit

The proxy writes one stdout line per decision. The line never contains
payloads, headers or credentials:

```
ts=... client=<pod IP> target=... ip=<upstream> port=... allowed=t|f reason=...
```

- **When a tunnel ends,** a second line follows with `reason=closed`,
  `bytes_up` (client to upstream) and `bytes_down` (upstream to client).
- **A plain request** logs a `reason=forwarded` line with the same two counts
  (request and response body bytes).
- **With caller rules on,** each line also carries
  `role= squad= agent= ns= pod=` (`-` when unknown). A refusal's reason is
  one of `unknown_caller`, `ambiguous_caller`, `no_squad` or
  `host_not_allowed`.

## Health, limits and shutdown

- **Probes.** `GET /healthz` (liveness) and `GET /readyz` (readiness) answer
  only origin-form requests and write no audit line. An absolute-form
  `GET http://host/healthz` is an ordinary proxy request.
- **Server limits.**
  - 10 s to read request headers.
  - 120 s idle keep-alive.
  - 64 KiB of headers.
- **Tunnels.** Idleness is measured per tunnel, so a one-way stream stays
  open while bytes flow in either direction. Examples are a long download,
  SSE or a slow upload.
  - A tunnel closes after 120 s with no bytes in either direction, or when a
    write stalls for 120 s.
  - A clean EOF from one side half-closes the other.
- **Shutdown on SIGTERM:**
  1. `/readyz` returns 503 at once. Tunnels and requests are still served for
     5 s while the Service stops routing to the pod.
  2. The listener then closes, and new tunnels get 503.
  3. Open requests and tunnels get 25 s to finish. Anything still open after
     that is closed.
- **Chart settings.**
  - The chart probes `/readyz` and `/healthz` over httpGet.
  - It adds a `preStop` sleep before SIGTERM:
    `browserService.proxy.preStopSleepSeconds`, default 3 s, Kubernetes 1.30
    or later.
  - It refuses to render unless `terminationGracePeriodSeconds` is greater
    than that sleep plus 30 s.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `PORT` | `8888` | Listen port. |
| `CALLER_RULES` | empty (off) | `on` or `off`; any other value is an error. |

## Run and test

```sh
cd browser-proxy
go run ./cmd/browser-proxy
go vet ./... && go test ./... -count=1
```
