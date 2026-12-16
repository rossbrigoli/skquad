# TG-6 Browser Service — Pinned Protocol (v1)

Implements docs/tool-gateway.md §5.3 + §6.4 and ADR-0014. This document is the
single source of truth for the wire contract between the tool-gateway `browser`
driver and the `browser-service`. Components: `browser-service/` (TypeScript),
`browser-proxy/` (Go egress proxy), `tool-gateway/internal/drivers/browser/`.

Two modes, chosen by the chart flag `browserService.perAgent.enabled`:

- **Shared mode** (flag off, the default): one browser-service Deployment
  serves every agent. §1–§7 describe it; turning per-agent mode on or off
  does not change them.
- **Per-agent mode** (flag on, S-375): one browser pod per agent that holds
  a browser grant. §9 lists what differs. Design:
  [browser-per-agent.md](browser-per-agent.md).

## 1. Identity & auth

- Browser service listens on `:8090` (HTTP, cleartext in-cluster).
- **Control plane ↔ service and gateway ↔ service control calls** carry
  `Authorization: Bearer <SKQUAD_BROWSER_INTERNAL_TOKEN>` (same generation
  pattern as `SKQUAD_GATEWAY_INTERNAL_TOKEN`, TG-5). Missing/wrong → 401.
- MCP tool calls are authenticated by the **session token** (see §3), not the
  internal token. The service accepts MCP calls only with a valid session token.
- In per-agent mode the control token is a per-pod token derived from a key,
  not the shared internal token (§9.2).

## 2. Session lifecycle (non-MCP, internal-token auth)

### POST /v1/sessions
Request:
```json
{
  "agent_id": "…", "task_id": "…", "resource_id": "…",
  "policy": {
    "deny_hosts": ["*.internal", "metadata.google.internal"],
    "max_pages": 50,
    "max_screenshot_bytes": 2097152,
    "idle_timeout_s": 600,
    "max_session_minutes": 30
  }
}
```
Response `201`:
```json
{ "session_id": "bs_<32hex>", "token": "<48hex>", "expires_at": "<RFC3339>" }
```
- Session bound immutably to (agent_id, task_id, resource_id).
- `expires_at = now + max_session_minutes` (hard cap) and idle timeout applies
  independently (default 600 s).
- No capacity (pool exhausted + queue timeout 30 s) → `503 {"error":"browser_busy"}`.
- **Per-agent mode** (S-375, `BROWSER_AGENT_ID` set; see `docs/browser-per-agent.md`):
  - a create for any other `agent_id` → `403 {"error":"agent_mismatch"}`;
  - creates run one at a time;
  - when a live session has the same `task_id`, `resource_id` and policy
    (`deny_hosts` order ignored), the create returns that session again,
    still with `201`, plus `"reused": true`. This covers a gateway restart or a
    second gateway replica;
  - otherwise the live session is closed first, so the pod holds at most
    one, and a changed policy or resource always gets a new session.

### GET /v1/sessions
List active sessions (id, agent_id, task_id, resource_id, pages_used,
idle_seconds, expires_at). Internal token only.

### DELETE /v1/sessions/{id}
Force-close (orphan sweeper / admin). `204` always (idempotent).

### POST /v1/sweeper/pass
Runs orphan sweep immediately (also runs every 60 s internally): reaps sessions
whose token has had no activity past idle timeout, past hard cap, or whose
instance crashed. `200 {"reaped": N}`.

## 3. MCP surface (streamable HTTP, POST /mcp)

Standard JSON-RPC 2.0, synchronous JSON responses (SSE not required).
Every tool argument object MUST include `"session": "<token>"` (injected by the
gateway driver; agents never see or supply it).

- `initialize` → `{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"skquad-browser-service","version":"…"}}`
- `tools/list` → the six tools below with JSON Schema `inputSchema`.
- `tools/call` → MCP `CallToolResult`: `{"content":[{"type":"text","text":"…"}],"isError":bool}`.

Errors (JSON-RPC level, not tool results):
- `-32000 navigation_failed:<net::code>` — infrastructure failure during navigation (proxy down, DNS dead, broken network service). The gateway maps this unknown code to a plain tool error, so infra failures never masquerade as policy denials (S-383).
- `-32001 session_invalid` — missing/unknown/expired/wrong-agent token.
- `-32002 ceiling_exceeded` — navigation/policy violation (host denied, max_pages, size cap).
- `-32003 browser_busy` — no instance available.

### Tools (exact names)
| Tool | Args (besides `session`) | Result text |
|---|---|---|
| `browser.navigate` | `url` (http/https only) | JSON `{url, title, page_index}` |
| `browser.click` | `selector` (CSS) | JSON `{clicked: selector}` |
| `browser.type` | `selector`, `text`, `submit?` | JSON `{typed: selector}` |
| `browser.screenshot` | `full_page?` | JSON `{screenshot_b64, bytes, mime:"image/png"}` (capped) |
| `browser.extract` | — | JSON `{text}` — visible body text, ≤ 200 KB, wrapped as untrusted by gateway |
| `browser.close_session` | — | JSON `{closed: session_id}` |

## 4. In-service enforcement (browser-service)

- **Navigation ceiling:** enforced via `context.route('**/*', …)` on EVERY
  request (top-level, subresources, fetch/XHR, WebSocket): deny if host
  matches `deny_hosts` (netguard-style suffix/glob), deny any non-http(s)
  scheme, deny private/loopback/link-local/CGNAT hosts (resolve + check;
  fail closed). Top-level navigations count toward `max_pages`; exceeding →
  deny.
- **Screenshot cap:** larger than `max_screenshot_bytes` → clip to viewport
  (non-full-page); still larger → error `ceiling_exceeded`.
- **Session isolation:** one Chromium instance + one BrowserContext per
  session; destroyed on close/idle/reap. No profile persistence.
- **Process isolation:** the pool hands out instances EXCLUSIVELY and each
  instance serves ONE session: when the session ends it is closed, never
  reused (S-375 step 2). Two sessions, concurrent or consecutive, never
  share a Chromium process. Pool size configurable (`POOL_SIZE`, default
  4; each instance ≈ 150–300 MB). `BROWSER_POOL_WARM` (default 0) fresh
  instances can be launched ahead so a new session doesn't wait for a
  launch; keep it 0 while Chromium runs without its sandbox, because a
  warm instance runs next to the session before it. Same-uid isolation
  between instances (execute-only Chromium, orphan reaping) is described
  in security-threat-model.md §5.

## 5. Egress proxy (http-proxy, Go; source `browser-proxy/`)

- Forward proxy on `:8888` (HTTP CONNECT + absolute-URI GET). Chromium is
  launched with `--proxy-server=<BROWSER_PROXY>`.
- Where it runs (S-376, ADR-0027): one shared Deployment and ClusterIP
  Service in `skquad-browser` (HPA 2–6). Every browser pod's
  `BROWSER_PROXY` is the Service URL. The per-pod sidecar of earlier
  releases is gone (S-433).
- Uses `shared/netguard` Guard: dial-time IP pinning, blocks loopback/RFC1918/
  CGNAT/link-local/metadata/IPv6 ULA. Only ports 80/443 allowed.
- No auth. NetworkPolicy lets only browser pods reach the proxy port.
- Logs one line per connection:
  `ts client target ip port allowed reason` (no payloads or secrets);
  `client` is the browser pod's IP.
- Origin-form `GET /healthz` and `/readyz` are health probes; any other
  origin-form request is refused. Graceful SIGTERM drain: README.

## 6. Gateway `browser` driver

- Registered resource kind: `mcp` whose `url` targets the browser service MCP
  endpoint; driver selected by grant `driver: "browser"` (see CP slice).
- On first tool call for an agent without an active session: driver calls
  `POST /v1/sessions` with binding + grant-derived policy, caches
  (agent→session) in its session registry (in-memory, TTL-checked).
- `max_sessions_per_agent` (default 1, enforced at driver; >1 rejected at
  create with `session_limit`).
- Driver injects `session` token into tool args before forwarding; strips it
  from anything agent-supplied (agent value ignored/overwritten).
- `browser.close_session` → forward, then unbind. Driver also unbinds on
  expiry (checks `expires_at` before use; stale → create new).
- All actions audited via the standard gateway audit path.

## 7. NetworkPolicy topology (chart)

- ns `skquad-browser`, default-deny all ingress+egress.
- No ingress to browser pods except from the tool-gateway (control + MCP).
- Shared proxy (S-376, ADR-0027): browser pods carry
  `skquad.io/browser-egress=proxy` and may reach DNS (the CoreDNS pods,
  `k8s-app=kube-dns` in kube-system, on 53; S-434) and the http-proxy
  pods (in their own namespace, `skquad-egress`; ADR-0029 D7) on the proxy
  port, nothing else. The proxy pods accept only browser pods (and, with
  agent egress on, agent pods) and may reach the same DNS pods and public 80/443 minus every
  private and cluster range. A browser pod without the label matches no egress
  allow policy, so it has no egress at all (S-433 removed the legacy
  public 80/443 rule for sidecar pods).
- Gateway egress += `skquad-browser` pods on 8090.

## 8. v1 non-goals

- Authenticated browsing / cookie vault (TG-7).
- Pod-per-session gVisor isolation (future).
- Screenshot object-storage refs: v1 returns base64 preview through the
  gateway; object-storage offload is a follow-up (card note).

## 9. Per-agent mode (S-375)

This section applies only with `browserService.perAgent.enabled: true`
(which also needs `browserService.enabled`). The chart turns that one value
into `SKQUAD_BROWSER_PER_AGENT=true` on the CP, the operator and the
gateway. With the flag off §1–§7 hold as written; the operator only
removes per-agent objects left from a time the flag was on.

The control calls, MCP surface, tools and JSON-RPC codes of §2 and §3 do
not change. What changes is where the gateway sends them, which token it
presents, and how a pod that is not ready is reported.

The operator creates the pod, its Service and its token Secret only while
the agent holds a browser grant. It scales the pod to zero once the agent
has been idle for its idle timeout or `perAgent.idleCapMinutes` (default
15), whichever is shorter (design §3.2). The gateway therefore often calls
a pod that is not there yet (§9.4).

### 9.1 Upstream

- The gateway routes each agent to its own pod:
  `http://<prefix><agentId>.<namespace>.svc.cluster.local.:<port>`. With the
  defaults that is
  `http://browser-<agentId>.skquad-browser.svc.cluster.local.:8090`.

  | Gateway env | Chart value | Default |
  |---|---|---|
  | `SKQUAD_BROWSER_NAMESPACE` | `browserService.namespace` | `skquad-browser` |
  | `SKQUAD_BROWSER_NAME_PREFIX` | `browserService.perAgent.namePrefix` | `browser-` |
  | `SKQUAD_BROWSER_PORT` | `browserService.port` | `8090` |

- The trailing dot makes the name fully qualified. The resolver never tries
  search domains, so an NXDOMAIN window cannot send the token to another
  host.
- The agent id is already authenticated. The driver also requires a
  lowercase UUID before it builds a hostname; anything else is
  `403 {"error":"denied","message":"agent_identity_invalid"}`.
- The grant's `url` (or `base_url`) is ignored. The driver never falls back
  to the shared Service.
- Control calls go to `<base>/v1/sessions`, MCP calls to `<base>/mcp`. This
  fixes the `/mcp` base bug (design §3.4) in per-agent mode only; shared
  mode still uses the grant URL as the control base.
- `max_sessions_per_agent` is clamped to 1: one pod holds one session.
- Each session records the base URL and control token that created it.
  Stale-close and forwarding always go back to that pod.
- The pod client has a 3 s connect timeout, separate from the 30 s call
  timeout. It ignores any environment proxy and does not follow redirects.

### 9.2 Per-pod token

- `token = hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId))`,
  lowercase hex.
- K is a pre-created Secret in the release namespace, named by
  `browserService.perAgent.tokenKeySecret.name` (required with the flag on;
  the render fails without it). Its key is `tokenKeySecret.key` (default
  `key`). The gateway and the operator read it as
  `SKQUAD_BROWSER_TOKEN_KEY`, byte for byte, not trimmed, so both derive the
  same token. Only those two get K, never browser pods or the CP.
- The operator writes the token into Secret `<prefix><agentId>` in the
  browser namespace, key `token`, with server-side apply. The pod reads it
  as `BROWSER_INTERNAL_TOKEN` through a `secretKeyRef`: the same variable the
  shared pod reads its internal token from.
- The gateway computes the token per call and presents it as
  `Authorization: Bearer <token>` on `POST /v1/sessions` and
  `DELETE /v1/sessions/{id}`, in place of `SKQUAD_BROWSER_INTERNAL_TOKEN`.
  MCP calls still carry the session token (§3).
- A token works only for its own pod: pod B rejects pod A's token.
- **Rotation.** `tokenKeySecret.previousKey` (default `previous`) in the same
  Secret reaches the gateway as `SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS`. Session
  create tries the current key first; a 401 retries once with the previous
  key. A previous key shorter than 32 bytes, or equal to the current one, is
  ignored. Bump `tokenKeySecret.version` after rotating K, so the gateway
  and operator restart and the operator rolls every browser pod.
- **Precondition.** Do not turn per-agent mode on before S-381 lands (the CP
  resolves only a resource's own managed `auth_ref`, PR #434; threat model
  T15). Until then a platform admin could point a resource's `auth_ref` at
  K's Secret, and K derives the token for every agent's browser.

### 9.3 Fail closed: `browser_unconfigured`

At start the gateway checks the per-agent config:

- the namespace is a DNS label;
- the prefix plus a 36-character agent id forms a DNS label (63 characters
  at most);
- the port is 1–65535;
- K is at least 32 bytes. HMAC accepts any key, and `HMAC("", …)` is
  computable by anyone who knows an agent id.

If any check fails, the gateway logs a warning (never the key) and answers
every browser call with
`403 {"error":"denied","message":"browser_unconfigured"}`. It never falls
back to the shared Service. Other drivers keep working. Both K references
are `optional: true`, so a missing Secret gives an empty K and the same
denial instead of a crash loop.

The operator applies the same 32-byte minimum. Without a usable K it
creates no browser pods, removes existing ones, and reports `error` with
reason `config` on the agent.

### 9.4 `503 browser_starting`

When the gateway cannot reach the agent's pod at all, it answers:

```
HTTP/1.1 503 Service Unavailable
Retry-After: 5
Content-Type: application/json

{"error":"browser_starting","message":"the agent's browser is not ready; retry shortly"}
```

- "Cannot reach" means a DNS failure (no Service yet) or a dial failure
  (connect timeout, connection refused, no ready endpoint). It applies to
  session create and to forwarded MCP calls. A forwarded call that fails
  this way also unbinds the session.
- A failure after the connection is made is not `browser_starting`; it
  stays `502 mcp_failed`. A cancelled request is not `browser_starting`
  either.
- The message does not promise the browser is coming: a pod blocked by the
  quota or the per-squad cap looks the same from the gateway. The Browser
  chip on the agent page shows the reason.
- The audit event records an error with detail `browser_starting`.
- **Pod restart.** A `-32001 session_invalid` on any tool other than
  `browser.close_session` means the pod lost its sessions. The driver
  unbinds, creates a new session and retries once.

### 9.5 Agent runtime retry

`BrowserTool` in agent-runtime retries a `503` whose body has
`"error":"browser_starting"`:

- It waits for `Retry-After` seconds, clamped to 1–10. A missing,
  non-integer or HTTP-date value gives 5.
- The budget is 20 s in total from the first request, not a fixed number of
  attempts. With the gateway's `Retry-After: 5` that is at most five
  requests.
- Past the budget the tool returns an error: the agent's browser is not
  ready yet, it may still be starting or a capacity limit may be holding
  it, try again in a minute, and the Browser chip shows its state.
- Any other status, including a `503` with another `error`, is not
  retried.

### 9.6 CP: pinned browser tool snapshot

In per-agent mode there is no shared service to enumerate.

- When the CP runs with `SKQUAD_BROWSER_PER_AGENT=true`, MCP registration
  and the MCP drift scanner do not enumerate a browser-driver resource
  (`endpoint_config.driver: "browser"`) through the gateway. They use a
  pinned snapshot of the six tools in §3
  (`control-plane/internal/httpapi/browser_pinned_tools.go`).
- Such a resource then needs no `endpoint_config.url`.
- The pinned set mirrors `TOOLS` in `browser-service/src/server.ts`: names,
  descriptions and input schemas. Its hash uses the gateway's canonical
  tool-set hash, so it equals a live enumeration's hash and switching modes
  raises no false drift. A test pins the hash. Change both together.
- Non-browser MCP resources still enumerate live. With the flag off,
  browser resources enumerate the shared service as before.

### 9.7 Network policy

With the flag on, the chart does not render the shared browser Deployment
and Service. The two allow policies in the browser namespace select on
`app.kubernetes.io/component: browser-service` alone, so every per-agent
pod gets the rules of §7: ingress on the service port only from tool-gateway
pods. Pod A cannot reach pod B on the network, and the per-pod token is a
second barrier.
