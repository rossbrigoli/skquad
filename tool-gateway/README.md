# tool-gateway

The governed egress plane for agent tool calls. Agent pods have no direct
network path to the outside world: every call to an external web page, REST
API, MCP server, git host, SSH target or browser goes through this gateway.

For each call the gateway:

1. authenticates the agent (`X-Skquad-Agent-ID` plus `Authorization: Bearer
   <agent credential>`, verified the same way as the control plane does);
2. resolves the agent's grant and the resource's ceiling from the control
   plane, and fails closed if it cannot;
3. applies the confirmation gate for actions that need an owner's approval
   (`X-Skquad-Confirmation-Id` on the retry);
4. injects the resource's credentials server-side, so the agent never sees
   them;
5. dispatches to a driver, then audits the call and reports usage to the
   control plane.

The full design is in [`docs/tool-gateway.md`](../docs/tool-gateway.md) and
[ADR-0013](../docs/adr/0013-tool-gateway.md). Grants, risk tiers and
approvals are specified in
[`docs/tg8-grant-approvals-spec.md`](../docs/tg8-grant-approvals-spec.md).

## Routes

| Route | Caller | Purpose |
| --- | --- | --- |
| `GET /healthz` | kubelet | Liveness. |
| `GET /readyz` | kubelet | Readiness: needs the control plane reachable and the egress fence confirmed (see [Boundary check](#boundary-check)). |
| `POST /v1/web/fetch` | agent | `web` driver: fetch a public page through the shared SSRF guard. |
| `POST /v1/rest/{resourceID}` | agent | `rest` driver: a call to a registered REST resource. |
| `POST /v1/mcp/{resourceID}/call` | agent | `mcp` driver (or `browser` driver, when the resource config says `driver: "browser"`). |
| `POST /v1/ssh/{resourceID}` | agent | `ssh` driver, through terminal-service. |
| `GET`, `POST /git/{resourceID}/{org}/{repo}.git/...` | agent's git client | `git` driver: smart-HTTP proxy for clone, fetch and push. |
| `POST /v1/echo` | agent | Pipeline self-test. |
| `POST /internal/mcp/enumerate` | control plane | Lists an MCP server's tools at registration time. Needs the internal token. |
| `GET /internal/verify-boundary` | operators | Reports the boundary check result. |

## Drivers

| Driver | Package | Reaches |
| --- | --- | --- |
| `web` | `internal/drivers/web` | Public HTTP(S) pages, with `shared/netguard` dial pinning and `shared/htmltext` extraction. |
| `rest` | `internal/drivers/rest` | Registered REST APIs, with path and method ceilings. |
| `mcp` | `internal/drivers/mcp` | Streamable-HTTP MCP servers, with the `shared/mcppolicy` tool policy. |
| `git` | `internal/drivers/git` | Git hosts over smart HTTP; pushes can need approval (ADR-0025). |
| `ssh` | `internal/drivers/ssh` | SSH targets, through [terminal-service](../terminal-service/README.md). Registered only when both terminal-service settings are set. |
| `browser` | `internal/drivers/browser` | [browser-service](../browser-service/README.md), or the agent's own browser pod ([`docs/browser-per-agent.md`](../docs/browser-per-agent.md)). |

## Boundary check

The gateway must not be able to reach in-cluster addresses. At start-up, and
every few seconds after, it dials a canary that its NetworkPolicy should
block. It reports ready only after several blocked dials in a row, and goes
unready again the moment the canary answers.

The chart deploys a dedicated canary, built from this module:
`cmd/fence-canary` listens on TCP `:80` and `:443`, accepts each connection
and closes it at once. Set `SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER=static`
only on clusters without NetworkPolicy enforcement.

## Configuration

Every setting is an environment variable. Parsing is strict: a value that is
set but cannot be parsed fails start-up with every problem listed.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SKQUAD_TOOL_GATEWAY_ADDR` | `:8080` | Listen address. |
| `SKQUAD_CP_INTERNAL_URL` | required | Control plane internal listener, e.g. `http://skquad-api-server-internal.<ns>.svc.cluster.local:8081`. |
| `SKQUAD_CP_TOKEN_FILE` | required | Projected ServiceAccount token presented to the control plane (ADR-0021). Re-read on every call. |
| `SKQUAD_TOOL_GATEWAY_ENABLED` | `true` | Kill switch: `false` answers every non-health request with `503 gateway_disabled`. |
| `SKQUAD_TOOL_GATEWAY_POLICY_TTL` | `30s` | Policy cache lifetime. |
| `SKQUAD_TOOL_GATEWAY_POLICY_TIMEOUT` | `5s` | Timeout of one policy lookup. |
| `SKQUAD_TOOL_GATEWAY_PROBE_GAP` | `10s` | Interval of the control-plane reachability probe. |
| `SKQUAD_TOOL_GATEWAY_PROBE_AGENT` | `probe` | Agent id used by that probe. |
| `SKQUAD_TOOL_GATEWAY_BOUNDARY_VERIFIER` | `probe` | `probe`, `static` or `none` (never ready). |
| `SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY` | `kubernetes.default.svc:443` | One or more `host:port` targets that must all be blocked. |
| `SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_INTERVAL` | `10s` | Boundary probe interval. |
| `SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_TIMEOUT` | `2s` | Timeout of one probe dial. |
| `SKQUAD_TOOL_GATEWAY_BOUNDARY_PROBE_REQUIRED` | `3` | Blocked dials in a row needed for ready. |
| `SKQUAD_TOOL_GATEWAY_AUDIT_SINK` | `stdout` | Audit sink: one JSON line per request. |
| `SKQUAD_GATEWAY_INTERNAL_TOKEN` | empty | Token the control plane presents on `/internal/*`. Empty disables those routes. |
| `SKQUAD_BROWSER_INTERNAL_TOKEN` | empty | Token the gateway presents to browser-service. Empty disables the browser driver. |
| `SKQUAD_BROWSER_PER_AGENT` | `false` | Route browser calls to each agent's own browser pod. |
| `SKQUAD_BROWSER_NAMESPACE`, `SKQUAD_BROWSER_NAME_PREFIX`, `SKQUAD_BROWSER_PORT` | `skquad-browser`, `browser-`, `8090` | Where per-agent browser pods are found. |
| `SKQUAD_BROWSER_TOKEN_KEY`, `SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS` | empty | Keys that derive per-agent browser tokens; must match the operator's. |
| `SKQUAD_TERMINAL_SERVICE_URL`, `SKQUAD_TERMINAL_INTERNAL_TOKEN` | empty | terminal-service address and token. Both are needed for the `ssh` driver. |

The fence canary reads `SKQUAD_FENCE_CANARY_LISTEN` (listen addresses) and
`SKQUAD_FENCE_CANARY_DRAIN` (how long it keeps accepting after SIGTERM,
default `15s`).

The Helm chart sets all of these from the `toolGateway` values; see
[`charts/skquad`](../charts/skquad/README.md).

## Layout

```text
cmd/gateway/         the gateway binary (skquad-tool-gateway)
cmd/fence-canary/    the boundary canary (skquad-fence-canary)
internal/httpapi/    routes, request pipeline, confirmation gate
internal/auth/       agent credential check
internal/policy/     grant and ceiling cache, fail-closed
internal/credentials/  server-side credential lookup
internal/confirmation/ approval checks against the control plane
internal/cpclient/   HTTP client for the control plane internal API
internal/boundary/   egress fence verification
internal/audit/      structured audit events
internal/usage/      usage reports to the control plane
internal/drivers/    web, rest, mcp, git, ssh, browser
```

The module depends on [`shared`](../shared/README.md) through a `replace`
directive.

## Build and test

```bash
go vet ./...
go test ./...
docker build -f tool-gateway/Dockerfile .   # from the repo root
```

The image holds both binaries; its entrypoint is `skquad-tool-gateway`.
