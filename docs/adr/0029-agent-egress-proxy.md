# ADR-0029: Agent Egress Through an Allow-Listed Proxy

- **Status:** Proposed (draft for review)
- **Date:** 2026-12-15
- **Deciders:** Ross, the reviewer, Claude Code
- **Card:** S-467
- **Extends:** [ADR-0027](0027-shared-browser-proxy.md) (shared browser
  proxy), [ADR-0013](0013-tool-gateway.md) (tool gateway),
  `docs/deployment-operator.md` §9 (squad network policies).
- **Code references** are to main at b28bda23.

## Context

Agent pods are default-deny. The operator gives each squad namespace DNS,
egress back to the platform (API server, LLM gateway, tool gateway), and
`allow-granted-egress`, rendered from the squad's
`spec.operatingModel.egress.allow[]` (CIDR + ports, all ports when empty).

So an agent cannot run `npm install`, `pip install`, `go mod download` or
`git clone https://...`: the registries are unreachable. A CIDR grant does
not help in practice. Registries sit behind CDNs with large, changing
address ranges, so a CIDR grant for them opens a large part of the
internet to raw TCP on any port.

Ross set three rules on 2026-12-15:

1. Traffic the control plane starts on its own (admin model list/test
   calls, OIDC discovery for user login) may go to the internet directly.
   Traffic an agent can steer (its destination or its content) goes through
   a governed path.
2. Agents do not talk TCP directly to services on the internet.
3. Reuse the existing browser-proxy rather than add a new component.

## Decision

### D1. The governed paths for agent traffic

| Traffic | Path | What the platform sees |
|---|---|---|
| HTTP APIs, web fetch/search, MCP, git driver | tool gateway | every request; credentials injected server-side; per-call approval |
| SSH to hosts | terminal-service, via the gateway | every command; credentials stay in the service |
| Build tools over HTTP(S): package registries, `git` over HTTPS | agent egress proxy (D2) | caller, host, port, bytes per connection |
| Anything else to the internet | **refused** | — |

A new need takes the most governed path that fits. A new protocol with
credentials (a database, a message broker) gets its own service, like
terminal-service, on its own card.

### D2. A second deployment of browser-proxy, in allow-list mode

The same binary and image as the browser proxy, run as a **separate**
Deployment and Service (`<release>-agent-egress-proxy`) in the release
namespace, with `PROXY_MODE=allowlist`.

- It keeps everything browser-proxy does today: forward-proxy HTTP
  (`CONNECT` + absolute-URI GET), the `shared/netguard` floor (public
  addresses only, DNS-rebinding defence, dial-time IP pinning), ports 80
  and 443 only, graceful shutdown, one audit line per decision.
- It adds a host allow-list per squad (D3) and caller identity (D4).
- Two Deployments, not one: browsers may reach any public host (the
  gateway already decided which page opens), agents only their squad's
  hosts. Separate Deployments keep a hostile page's browser pod off the
  agents' proxy, and a configuration slip cannot give agents the browser's
  open mode.
- The browser deployment does not change.

### D3. The allow-list is per squad, owner-set, with presets

- Stored as `spec.operatingModel.egress.hosts[]` on the Squad: exact host
  names or `*.suffix` wildcards (never a bare `*`). Empty means no egress
  through the proxy (the default).
- The squad owner sets it through the control plane (squad settings API),
  audited in the same transaction (S-86/S-456). The control plane writes it
  to the Squad resource, as it does for the rest of `operatingModel`.
- Presets in the UI and API: npm (`registry.npmjs.org`), PyPI (`pypi.org`,
  `files.pythonhosted.org`), Go (`proxy.golang.org`, `sum.golang.org`),
  crates.io (`index.crates.io`, `static.crates.io`, `crates.io`).
- Hosts that serve or accept arbitrary content (`github.com`,
  `raw.githubusercontent.com`, `objects.githubusercontent.com`, pastebins,
  object stores) are allowed only as an explicit owner entry, with a
  warning in the API answer and the UI, the same pattern as the
  interpreter warning in ADR-0028.
- The proxy matches the `CONNECT` host or the absolute-URI host against
  the list, then applies netguard to the resolved addresses. A host on the
  list that resolves to a private address is still refused.

### D4. Caller identity from the pod, not from a credential

The proxy maps the client IP to a pod with a read-only informer on Pods
(agent pods only, by label) and to its squad with an informer on Squads.
Read-only RBAC: `get/list/watch` on pods and squads.

- An IP that maps to no agent pod, or to more than one, is refused.
- The audit line carries squad, agent, host, port, resolved IP, bytes in
  each direction, allowed or denied, and the reason.
- Not chosen: the agent's credential in the proxy URL
  (`https://agent:token@proxy`). Tools print proxy URLs in logs and error
  messages, and the credential would sit in every child process's
  environment.
- Pod IP reuse: an IP freed by a deleted pod can be reassigned. The
  informer drops the old pod on deletion, and a new pod is only matched
  once it is Running, so a stale mapping lasts seconds at most and still
  points to an agent pod.

### D5. Operator wiring

For a squad with a non-empty `egress.hosts`:

- agent pods get `HTTPS_PROXY`, `HTTP_PROXY` (and lower-case twins) set to
  the agent proxy Service, and `NO_PROXY` covering `.svc`,
  `.cluster.local`, the platform Services, and the pod and service CIDRs
  for tools that read CIDRs, so the runtime's own calls to the API server,
  LLM gateway and tool gateway never go through the proxy;
- `allow-skquad-platform-egress` gains the agent proxy Service port.

A squad with no hosts gets neither, so nothing changes for it.

### D6. Direct CIDR grants stop covering the internet

Rule 2 applies to the existing `egress.allow[]` CIDR grants:

- the control plane refuses a new or changed CIDR grant that covers a
  public address (anything outside RFC 1918, CGNAT `100.64.0.0/10` and
  IPv6 ULA); private ranges stay, for services on the owner's own network;
- an existing public grant is still rendered for one release, the Squad
  gets a `PublicEgressGrant` warning condition, and the API and UI show
  it; the release after removes rendering of public grants.

### D7. Naming

The image stays `browser-proxy` for now. Renaming it to `egress-proxy`
touches the image build workflow and the chart in a fixed order (chart
before image, `docs/ci-cd.md`), so the reviewer does it as a separate
change once agent mode ships.

## Consequences

- **Install scripts run code.** npm `postinstall` and Python builds run
  arbitrary code in the agent pod, as `exec` already does. The pod is the
  boundary: default-deny egress, no credentials, the sandbox runtime class
  (S-419), and `exec` tiers (ADR-0028).
- **Exfiltration through allowed hosts** is possible at low volume (data
  encoded in package names lands in registry logs). The audit line shows
  every connection. Uploads to registries need an account token, which
  agents do not hold.
- **No content inspection.** The proxy sees hosts, not URLs or payloads,
  for HTTPS. Package-aware caching proxies (Verdaccio, a PyPI proxy,
  Athens) would see package names and versions and could block known-bad
  ones; they are a later option, not part of this ADR.
- **Chart and image skew.** The chart renders the agent proxy behind a
  values flag (`agentEgressProxy.enabled`, default `false`) until an image
  with allow-list mode is published; the operator wires agent pods only
  when the proxy Service exists.
- **Rough split.** PR 1 proxy allow-list mode and informers; PR 2 chart
  (Deployment, Service, RBAC, network policies; flag off); PR 3 control
  plane API and operator wiring, including D6; PR 4 web (squad settings,
  presets, warnings); PR 5 drill on the k3s test cluster (an agent pod
  reaches an allowed registry through the proxy, and cannot reach another
  host directly or through the proxy).

## Open questions for review

1. D4: is a pod/squad informer in the proxy acceptable, or should the
   proxy ask the control plane's internal API (like the tool gateway does)
   for the caller's squad and list, cached and fail-closed?
2. D6: refuse new public CIDR grants now and stop rendering existing ones
   one release later, or stop rendering them at once?
3. D2: release namespace, or a namespace of its own like `skquad-browser`?
