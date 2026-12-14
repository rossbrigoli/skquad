# browser-proxy

TG-6 egress forward-proxy (docs/tg6-browser-protocol.md §5).
The only network path out of a browser pod.

- Speaks forward-proxy HTTP: `CONNECT` tunnels + absolute-URI plain GET.
- Every dial goes through `shared/netguard`: dial-time SSRF floor with
  IP pinning (loopback/RFC1918/CGNAT/link-local/metadata/IPv6-ULA
  denied; a DNS answer set containing any blocked address denies the
  whole name — defeats rebinding).
- Port allowlist: 80, 443 only.
- No auth. It runs as one shared Deployment behind a ClusterIP Service in
  `skquad-browser` (S-376, ADR-0027; HPA 2–6), and NetworkPolicy lets only
  browser pods reach the proxy port. Charts before S-376 ran it as a
  sidecar in each browser pod; S-433 removed that path.
- Audit: one stdout line per decision —
  `ts=... client=<browser pod IP> target=... ip=<upstream> port=... allowed=t|f reason=...`
  (no payloads, headers or credentials). `client` traces a connection
  back to a browser pod on the shared proxy.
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

Chromium flag: `--proxy-server=http://<proxy host>:8888` (browser-service
reads it from `BROWSER_PROXY`).

## Test

```bash
go vet ./... && go test ./... -count=1
```
