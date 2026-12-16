# browser-proxy (deployed as http-proxy)

The shared egress forward-proxy (docs/tg6-browser-protocol.md §5,
ADR-0029). The only network path out of a browser pod and, with agent
egress on, the agents' way to their squad's hosts. The chart deploys it as
`<release>-http-proxy` in its own namespace (`skquad-egress`) and the
image is published as both `skquad-browser-proxy` and `skquad-http-proxy`
(ADR-0029 D7); this source directory keeps its old name.

- Speaks forward-proxy HTTP: `CONNECT` tunnels + absolute-URI plain GET.
- Every dial goes through `shared/netguard`: dial-time SSRF floor with
  IP pinning (loopback/RFC1918/CGNAT/link-local/metadata/IPv6-ULA
  denied; a DNS answer set containing any blocked address denies the
  whole name — defeats rebinding).
- Port allowlist: 80, 443 only.
- No auth. It runs as one shared Deployment behind a ClusterIP Service in
  `skquad-egress` (S-376, ADR-0027, ADR-0029 D7; HPA 2–6), and
  NetworkPolicy lets only browser pods (and, with agent egress on, agent
  pods) reach the proxy port. Charts before S-376 ran it as a
  sidecar in each browser pod; S-433 removed that path.
- Caller rules (S-467, ADR-0029; `CALLER_RULES=on`, chart
  `browserService.proxy.callerRules.enabled`, off by default): the proxy
  watches pods by role label and the `skquad.io/v1` Squad resources, and
  maps each connection's source IP to its pod. A browser pod
  (`app.kubernetes.io/component=browser-service`) may reach any public
  host, as before. An agent pod (`app.kubernetes.io/name=skquad-agent`)
  may reach only the hosts on its squad's
  `spec.operatingModel.egress.hosts` (`registry.npmjs.org`, or
  `*.pythonhosted.org` for names under it; IP literals never match).
  Agent pods reach the proxy only with chart `agentEgress.enabled`
  (ADR-0029 D5), which needs caller rules on: the proxy's ingress policy
  then admits agent pods from squad namespaces, and the operator gives
  `HTTPS_PROXY` to the agents of squads with hosts.
  Anything else is refused with 403 before any DNS lookup or dial: an
  unknown IP, a pod with both roles or neither, an IP held by two pods, a
  namespace claimed by two squads. Only Running pods count. netguard still
  applies after an allow. The proxy waits up to 30 s for its caches at
  start and exits if they do not fill. Start-up fails closed: a proxy that
  restarts while the API server is unreachable stays down, and browser
  traffic with it, until the API server is back. Off, nothing changes: no API
  access, and every client is treated as a browser. Agent pods cannot
  reach the proxy until a later release admits them in its ingress policy.
- Audit: one stdout line per decision —
  `ts=... client=<pod IP> target=... ip=<upstream> port=... allowed=t|f reason=...`
  (no payloads, headers or credentials). A tunnel gets a second line
  when it ends, `reason=closed bytes_up=<client to upstream>
  bytes_down=<upstream to client>`; a plain request's `reason=forwarded`
  line carries the same two counts (request and response body bytes).
  With caller rules on, the line
  also carries `role= squad= agent= ns= pod=` (`-` when unknown), and a
  refusal has reason `unknown_caller`, `ambiguous_caller`, `no_squad` or
  `host_not_allowed`. `client` traces a connection back to a pod on the
  shared proxy.
- Plain-HTTP upstream keep-alives are off, so no upstream connection is
  reused across agents.

## Health and shutdown

- `GET /healthz` (liveness) and `GET /readyz` (readiness) answer only
  origin-form requests and write no audit line. An absolute-form
  `GET http://host/healthz` is a normal proxy request.
- On SIGTERM: `/readyz` returns 503 at once, but tunnels and requests
  are still served for 5 s while the Service stops routing here. Then the
  listener closes, new tunnels get 503, and open requests and tunnels get
  25 s to finish before the rest are closed. The chart probes `/readyz`
  and `/healthz` over httpGet and adds a short `preStop` sleep
  (`browserService.proxy.preStopSleepSeconds`, default 3 s, Kubernetes
  1.30+) before SIGTERM; it refuses to render unless the pod's
  `terminationGracePeriodSeconds` is above that sleep plus 30 s.
- Server limits: 10 s to read request headers, 120 s keep-alive idle,
  64 KiB of headers.
- Tunnels: idleness is measured per tunnel, so a one-way stream (a long
  download, SSE, a slow upload) stays open while bytes flow either way. A
  tunnel closes after 120 s with no bytes in either direction, or when a
  write stalls for 120 s. A clean EOF from one side half-closes the other.

## Run

```bash
go run ./cmd/browser-proxy            # listens :8888 (PORT to override)
```

`CALLER_RULES=on` needs an in-cluster ServiceAccount (it uses the
in-cluster config); any value other than `on`, `off` or empty is an error.

Chromium flag: `--proxy-server=http://<proxy host>:8888` (browser-service
reads it from `BROWSER_PROXY`).

## Test

```bash
go vet ./... && go test ./... -count=1
```
