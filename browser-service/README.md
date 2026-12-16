# browser-service (TG-6)

TypeScript Playwright MCP server implementing the pinned TG-6 browser protocol
([`docs/tg6-browser-protocol.md`](../docs/tg6-browser-protocol.md)). Provides
session-scoped headless browsing with in-service navigation-ceiling enforcement
for the Skquad tool-gateway `browser` driver.

## What it does

- **Sessions** (`POST/GET/DELETE /v1/sessions`, internal-token auth): each
  session is immutably bound to `(agent_id, task_id, resource_id)`, owns one
  Chromium instance + one BrowserContext (no profile persistence), and carries
  its policy (`deny_hosts`, `max_pages`, `max_screenshot_bytes`,
  `idle_timeout_s`, `max_session_minutes`).
- **Pool** (`POOL_SIZE`, default 4): each Chromium instance serves exactly one
  session and is closed when it ends (S-375 step 2), so two sessions,
  concurrent or consecutive, never share a Chromium process. A crashed
  instance frees its slot the same way. `BROWSER_POOL_WARM` (default 0)
  fresh instances can be launched ahead, from startup on, so a session
  doesn't wait for a launch (~1 s). Keep it 0 until Chromium's sandbox is on
  (S-375 step 3): a warm instance runs next to the session before it.
  Exhausted pool + 30 s queue timeout → `503 {"error":"browser_busy"}`.
- **Process tree**: tini is PID 1. It collects exited processes and forwards
  SIGTERM to Node, which closes every Chromium and exits (hard exit after
  10 s). tini, node and the Chromium binaries are all execute-only, so none
  of these processes is dumpable: a same-uid process can't read their
  memory or env, or ptrace them. Chromium runs without its crashpad
  handler, so every legitimate process is Node or a descendant of it (or a
  `kubectl exec`). Without crashpad, Chromium's out-of-process network
  service fails every request, so the network service runs inside the
  browser process (`--enable-features=...,NetworkServiceInProcess2`;
  Chromium has no sandbox, so no boundary is lost).
  `test/chromium-e2e.test.ts` loads a page through a proxy with a real
  Chromium in CI. Before every launch, after every instance closes, and
  once a minute, Node freezes and kills every other process under tini
  (`src/reaper.ts`) and logs `orphan_processes_killed`. A browser that does
  not close within 5 s has its whole process tree killed. Contexts refuse
  downloads.
- **MCP surface** (`POST /mcp`, JSON-RPC 2.0): `initialize`, `tools/list`,
  `tools/call` for `browser.navigate`, `browser.click`, `browser.type`,
  `browser.screenshot`, `browser.extract`, `browser.close_session`. Every
  tool call requires `arguments.session` (gateway-injected token); validated
  before any browser work. Error codes: `-32001 session_invalid`,
  `-32002 ceiling_exceeded`, `-32003 browser_busy`.
- **Enforcement core**: `context.route('**/*')` checks EVERY request
  (top-level, subresources, fetch/XHR/WebSocket): deny-listed hosts
  (netguard-style suffix/glob), http(s)-only schemes, and
  private/loopback/link-local/CGNAT/ULA addresses (DNS-resolved, fail-closed).
  Top-level navigations count toward `max_pages`. Screenshots over
  `max_screenshot_bytes` are clipped to viewport; still over → `ceiling_exceeded`.
- **In-pod callers refused** (S-375): every route except `GET /healthz`
  answers `403 {"error":"local_caller_denied"}` to a caller inside the pod
  (loopback or one of the pod's own addresses), so code running in a
  compromised Chromium can't drive the API even with a token.
- **Chromium isolation** (S-375): Chromium is launched with an allowlisted
  env (no `BROWSER_INTERNAL_TOKEN`) and its own HOME/TMPDIR under
  `BROWSER_INSTANCE_ROOT`, wiped on close and on crash. Session policy is
  capped at the control plane's bounds (`idle_timeout_s` ≤ 86400,
  `max_session_minutes` ≤ 240). The image makes `node` execute-only (so
  the Node process is non-dumpable) and starts it with
  `node --disable-sigusr1 --no-global-search-paths`, so same-uid processes
  can't open its inspector or plant modules on its search path. Don't
  `kubectl exec` a shell into this container: the exec process starts with
  the token in its env and is readable by Chromium. Use the `BSVC_EXEC`
  wrapper in `scripts/security-drills/lib.sh` or `kubectl debug --target`.
- **Sweeper**: every 60 s (and on `POST /v1/sweeper/pass`) reaps idle,
  hard-capped, or crashed-instance sessions.

## Run

```bash
npm install
npm run build
BROWSER_INTERNAL_TOKEN=*** node dist/src/server.js
```

Callers on the same host count as in-pod, so they get 403 on everything but
`/healthz` (S-375). For manual testing, call from another container or host.

## Environment variables

| Var | Default | Purpose |
|---|---|---|
| `BROWSER_INTERNAL_TOKEN` | — (required) | Bearer token for the control API (`/v1/*`). Service refuses to start without it. |
| `PORT` | `8090` | HTTP listen port. |
| `POOL_SIZE` | `4` | Most Chromium instances at once, warm ones included (each ≈ 150–300 MB). |
| `BROWSER_POOL_WARM` | `0` | Fresh instances kept launched ahead of use. Keep `0` until S-375 step 3 (sandbox). A value that is not a non-negative integer is a startup error. |
| `BROWSER_AGENT_ID` | unset | S-375 per-agent mode: the one agent (lowercase UUID) this pod serves. Creates for other agents get `403 agent_mismatch`; creates for this agent are serialized and return the live session when task, resource and policy match (see `docs/tg6-browser-protocol.md`). Set by the operator on per-agent browser pods. |
| `BROWSER_EXECUTABLE` | `chromium` | Chromium executable path for `playwright-core`. Browsers are NOT downloaded at build time. |
| `BROWSER_INSTANCE_ROOT` | OS tmp dir | Parent of each Chromium instance's private `inst-*` HOME/TMPDIR. |
| `BROWSER_ACQUIRE_TIMEOUT_MS` | `30000` | Queue timeout before `browser_busy`. |
| `BROWSER_PROXY` | `http://127.0.0.1:8888` | Egress forward proxy Chromium uses. The chart and the operator always set it to the shared `http-proxy` Service URL (S-376, ADR-0029 D7); the loopback default is for local runs (nothing listens there in the cluster, so a pod without it fails closed). `none` disables it: dev only, never in the quarantine deployment. |

## Per-agent mode

With `browserService.enabled` and `browserService.perAgent.enabled` both on,
the chart drops the shared Deployment and Service, and the operator runs one
browser-service pod per agent that holds a browser grant (S-375). Design:
[`docs/browser-per-agent.md`](../docs/browser-per-agent.md).

- **Single tenant.** Deployment, Service and Secret are all named
  `<namePrefix><agentId>` (`browserService.perAgent.namePrefix`, default
  `browser-`) in `browserService.namespace`. One replica,
  `strategy: Recreate`. The operator sets `POOL_SIZE=1` and
  `BROWSER_POOL_WARM=0`, so the pod runs one Chromium at a time; a second
  session create queues behind it and gets `503 browser_busy` if no slot
  frees within `BROWSER_ACQUIRE_TIMEOUT_MS`.
- **Token.** `BROWSER_INTERNAL_TOKEN` comes from the pod's own Secret
  through `secretKeyRef` (key `token`). The operator writes that Secret: it
  holds `hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId))`, so the
  token works for this pod only. K itself never reaches the pod.
- **Other env from the operator:** `PORT`, `HOME=/tmp`, `NODE_ENV=production`,
  `BROWSER_PROXY` (the shared http-proxy Service URL, S-376),
  `BROWSER_EXECUTABLE` when set, and `BROWSER_AGENT_ID`.
- **Pinned to its agent (`BROWSER_AGENT_ID`, design §3.6).** The value must
  be a lowercase UUID, or the service refuses to start. A session create for
  any other agent gets `403 agent_mismatch`. Creates run one at a time. A
  live session with the same task, resource and policy is returned as it is
  (`201` with `reused: true`), so a gateway restart does not leave the pod's
  only browser held by an orphan. Any other live session is closed first, so
  the pod holds at most one session, and a changed policy always gets a new
  one. Without `BROWSER_AGENT_ID` (shared mode) none of this applies.
- **Lifetime is the operator's job**, not the reaper's. The pod scales to
  zero once the agent has been idle for its idle timeout or
  `browserService.perAgent.idleCapMinutes` (default 15), whichever is
  shorter. The operator replaces the pod (new PID namespace, new emptyDirs)
  after `perAgent.maxLifetimeHours` (default 4) once the agent is idle, or
  at twice that regardless, and on chat reset and K rotation. Inside the pod, the
  session sweeper still applies `idle_timeout_s` and `max_session_minutes`.
- **The gateway is the only caller.** In per-agent mode the namespace's
  ingress NetworkPolicy selects on `app.kubernetes.io/component:
  browser-service` alone, and the egress one adds the
  `skquad.io/browser-egress=proxy` label the operator sets, so every
  per-agent pod gets the shared pod's rules: ingress only from tool-gateway
  pods on the service port, egress only to DNS and the shared proxy. Pods
  cannot reach each other. The in-pod caller guard still applies.
- **Same image.** The pod uses `browserService.image`, with the same
  hardening and container name (`browser-service`, the only container) as
  the shared Deployment. An image bump recreates every browser pod and
  drops in-flight sessions.

## Test

```bash
npm test   # builds, then node --test on compiled output (FakeBrowserInstance — no real Chromium needed)
```

## Layout

- `src/browser.ts` — `BrowserInstance` abstraction: `PlaywrightBrowserInstance`
  (playwright-core, headless) + `FakeBrowserInstance` (test double that fires
  route handlers on navigation).
- `src/pool.ts` — single-use instance pool (retire on session end, optional warm-ahead), queue + `BrowserBusyError`.
- `src/reaper.ts` — kills processes left behind under tini, and a stuck instance's process tree.
- `src/sessions.ts` — session store, token generation, sweeper, route wiring.
- `src/enforce.ts` — navigation ceiling: deny-hosts, scheme, private-IP
  (fail-closed), max-pages.
- `src/server.ts` — `node:http` control API + MCP JSON-RPC dispatch.

Runtime dependency: `playwright-core` only.
