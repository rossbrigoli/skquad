# ADR-0029: One Shared `http-proxy` for Agent and Browser Egress

- **Status:** Accepted (Ross, 2026-12-15)
- **Date:** 2026-12-15
- **Deciders:** Ross, the reviewer, Claude Code
- **Card:** S-467
- **Extends:** [ADR-0027](0027-shared-browser-proxy.md) (shared browser
  proxy, which this renames and widens), [ADR-0013](0013-tool-gateway.md)
  (tool gateway), `docs/deployment-operator.md` §9 (squad network
  policies).
- **Goes with:** [ADR-0030](0030-browser-pods-in-squad-namespace.md)
  (per-agent browser pods in the squad namespace).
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
3. Reuse the existing browser-proxy rather than add a new component: one
   shared proxy, renamed `http-proxy`, for browsers and agents alike.
4. Browser pods belong to the squad and run in its namespace (ADR-0030).

## Decision

### D1. The governed paths for agent traffic

| Traffic | Path | What the platform sees |
|---|---|---|
| HTTP APIs, web fetch/search, MCP, git driver | tool gateway | every request; credentials injected server-side; per-call approval |
| SSH to hosts | terminal-service, via the gateway | every command; credentials stay in the service |
| Build tools over HTTP(S): package registries, `git` over HTTPS | `http-proxy` (D2) | caller, host, port, bytes per connection |
| Browser page loads | `http-proxy` (D2) | caller, host, port, bytes per connection |
| Anything else to the internet | **refused** | — |

A new need takes the most governed path that fits. A new protocol with
credentials (a database, a message broker) gets its own service, like
terminal-service, on its own card.

### D2. One shared `http-proxy`, with rules per caller

browser-proxy becomes `http-proxy`: the same code, one shared Deployment
and Service, moved from `skquad-browser` to a namespace of its own,
`skquad-egress`. It decides per connection from who is calling (D4):

| Caller | Rule |
|---|---|
| browser pod (`app.kubernetes.io/component: browser-service`), in a squad namespace (ADR-0030) or the shared browser in `skquad-browser` | any public host, as today (the gateway already decided which page opens) |
| agent pod (`app.kubernetes.io/name: skquad-agent`) in a squad namespace | only the hosts on its squad's list (D3) |
| anything else, or a caller it cannot identify | **refused** |

- It keeps everything browser-proxy does today: forward-proxy HTTP
  (`CONNECT` + absolute-URI GET), the `shared/netguard` floor (public
  addresses only, DNS-rebinding defence, dial-time IP pinning), ports 80
  and 443 only, graceful shutdown, one audit line per decision, the HPA.
- Refusal is the default: a caller is served only when the proxy has
  positively identified it as a browser or an agent. There is no "open"
  fallback for an unknown caller.
- Network policies: the proxy's ingress policy in `skquad-egress`
  admits browser pods (from squad namespaces and `skquad-browser`) and
  agent pods from squad namespaces (namespace selector on
  `skquad.io/squad-id`, pod selector on the role label); its egress stays
  public 80/443 only.
- One Deployment, not two (Ross, 2026-12-15). The caller rules, not
  separate processes, keep agents off the browser's "any public host"
  rule, so the rule table is pinned by tests, and the drill checks it from
  both kinds of pod. A busy browser and the agents share capacity; the HPA
  covers it.

**Why our own code, not an off-the-shelf proxy.** Every candidate still
needs the platform part written for it: caller → squad → allowed hosts.

- Squid has good access rules and logs, but keys them on client IPs in a
  config file; pod IPs change all the time, so the config would be
  regenerated and reloaded constantly, and it would not share our netguard.
- Smokescreen (Stripe) is the closest fit (a Go egress proxy with SSRF
  protection and per-client host lists), but it is a library whose
  caller-to-role mapping you write yourself, which is the same code.
- Envoy is heavy to configure for this; tinyproxy has no per-caller rules.

Our proxy is about 600 lines with tests and shares netguard with
`web_fetch` and the tool gateway. A third-party proxy would add an image to
mirror and track for security fixes, and a second address guard.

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

The proxy maps the client IP to a pod with read-only informers on Pods,
each filtered by one role label (`app.kubernetes.io/name=skquad-agent`,
`app.kubernetes.io/component=browser-service`), so it never lists other
pods, and the pod's namespace to its squad with an informer on Squads.
Read-only RBAC: `get/list/watch` on pods and squads. The pod's role label decides the rule (D2); the operator creates
every pod in a squad namespace and sets these labels, and its tests pin
them (ADR-0030 D2).

- An IP that maps to no known pod, or to more than one, is refused.
- The audit line carries squad, agent, host, port, resolved IP, bytes in
  each direction, allowed or denied, and the reason.
- Not chosen: the agent's credential in the proxy URL
  (`https://agent:token@proxy`). Tools print proxy URLs in logs and error
  messages, and the credential would sit in every child process's
  environment.
- **Assumption: pods cannot spoof their source IP.** The network plugin
  must drop packets whose source address is not the sending pod's own.
  Calico and Cilium do; **Flannel, which the k3s test cluster runs, does
  not promise it** (a kernel `rp_filter` setting may block spoofing by
  accident, which is not a guarantee). So the drill decides: it sends a
  spoofed-source connection to the proxy from a pod, on the actual
  plugin, and expects it to fail. Agent egress is not switched on for any
  squad until it passes. If it fails: per-node nftables rules that drop
  spoofed pod sources, or a network plugin change.
  Two things make a spoof hard even without the plugin's help: agent and
  browser pods drop every capability, so they cannot open the raw sockets
  a forged source address needs, and the proxy serves only completed TCP
  connections, whose handshake reply goes to the real owner of the
  address, not to the forger.
- An informer, not a call to the control plane's internal API: the
  proxy keeps working while the control plane restarts, and the squad's
  host list already lives on the Squad resource.
- Pod IP reuse: an IP freed by a deleted pod can be reassigned. The
  informer drops the old pod on deletion, and a new pod is only matched
  once it is Running, so a stale mapping lasts seconds at most and still
  points to a pod the operator created.

### D5. Operator wiring

For a squad with a non-empty `egress.hosts`:

- agent pods get `HTTPS_PROXY`, `HTTP_PROXY` (and lower-case twins) set to
  the `http-proxy` Service, and `NO_PROXY` made of DNS suffixes and names
  only (`.svc`, `.cluster.local`, `localhost`, the platform Service
  names), so the runtime's own calls to the API server, LLM gateway and
  tool gateway never go through the proxy. No CIDRs: tools disagree on
  whether `NO_PROXY` accepts them, and the runtime calls the platform by
  name;
- the squad's `allow-http-proxy-egress` policy selects them (ADR-0030 D3).

A squad with no hosts gets neither, so nothing changes for it.

### D6. Direct CIDR grants stop covering the internet

Rule 2 applies to the existing `egress.allow[]` CIDR grants:

- the control plane refuses a new or changed CIDR grant unless the
  **whole** range lies inside RFC 1918, CGNAT `100.64.0.0/10` or IPv6 ULA
  (a containment check: `0.0.0.0/0` contains private addresses too, and is
  refused); private ranges stay, for services on the owner's own network;
- an existing public grant is still rendered for one release, the Squad
  gets a `PublicEgressGrant` warning condition, and the API and UI show
  it. The condition's message names the release that stops rendering
  public grants, so the owner knows the deadline.

### D7. The rename to `http-proxy`

The service, image, chart component and docs become `http-proxy`. The
image name is set in the image build workflow, which the reviewer changes;
the order respects chart/image skew (the chart syncs from main before the
image is built, `docs/ci-cd.md`):

1. the build publishes the image under both names for a release;
2. the chart switches to `http-proxy` and the new namespace, with
   everything that names the proxy: the operator's `SharedProxyURL`
   default and chart value (every browser pod's `BROWSER_PROXY`), the
   chart helper `skquad.browserProxyImage`, the image repository value,
   the proxy Service DNS name and the `browser-networkpolicy.yaml`
   selectors;
3. the old name stops being published.

## Consequences

- **Install scripts run code.** npm `postinstall` and Python builds run
  arbitrary code in the agent pod, as `exec` already does. The pod is the
  boundary: default-deny egress, no credentials, the sandbox runtime class
  (S-419), and `exec` tiers (ADR-0028).
- **Exfiltration through allowed hosts** is possible at low volume (data
  encoded in package names lands in registry logs). The audit line shows
  every connection. Uploads to registries need an account token, which
  agents do not hold.
- **A token the agent obtains reaches what the host allows.** Agents
  hold no credentials, but one pasted into a chat or left in a file can
  be used directly against a host on the list (`git push` to
  `github.com`, calls to `api.github.com`, `npm publish` to
  `registry.npmjs.org`), outside the git and REST resources' repo
  allow-lists, push approval and per-call audit. The list stays free-form
  and owner-set, with the warning for content hosts (Ross, 2026-12-17:
  the list is not only for package managers).
- **No content inspection.** The proxy sees hosts, not URLs or payloads,
  for HTTPS. Package-aware caching proxies (Verdaccio, a PyPI proxy,
  Athens) would see package names and versions and could block known-bad
  ones; they are a later option, not part of this ADR.
- **Chart and image skew.** Agent rules ship in the proxy image before the
  operator points any agent at it; browsers keep working throughout,
  because a browser caller gets today's rule.
- **Rough split.** PR 1 proxy caller rules and informers (browsers keep
  today's behaviour); PR 2 the rename and the move to `skquad-egress`
  (with the reviewer, D7); PR 3 control plane API and operator wiring,
  including D6; PR 4 web (squad settings, presets, warnings); PR 5 drill on
  the k3s test cluster: an agent pod reaches an allowed registry through
  the proxy and cannot reach another host directly or through it; a
  browser pod reaches a public site; an unknown pod is refused. ADR-0030's
  PRs interleave with these.

## Review (reviewer, 2026-12-15)

Approved with five amendments, folded in above: no default open mode
(D2; the first draft's `PROXY_MODE` became "refused unless identified"
when Ross chose one shared proxy); the source-IP anti-spoofing assumption and its drill check
(D4); the containment check for D6; the warning condition names the
removal release (D6); `NO_PROXY` by DNS suffix and name only (D5).
Answers to the open questions: the informer over the control plane API
(D4); the D6 timing as proposed; a dedicated `skquad-egress` namespace
(D2).

Ross, 2026-12-15, after the review: one shared proxy instead of two
Deployments, renamed `http-proxy`; browser pods move into the squad
namespace (ADR-0030).

## Review (reviewer, 2026-12-15, second pass)

Both ADRs approved with amendments, folded in: the anti-spoofing
assumption is unproven on Flannel and the drill decides it before agent
egress is switched on (D4); the pod informers are filtered by role label
(D4); the rename covers the operator setting, chart helper, values and
selectors (D7); the proxy's ingress policy admits agent pods (D2). The
shared HPA capacity between browsers and agents is an accepted residual.
Ross accepted both ADRs on 2026-12-15.

## Implementation notes

**PR 1 (proxy, S-467, #585).** Caller rules by pod role and the squad's
host list, behind `browserService.proxy.callerRules.enabled` (off by
default).

**PR 3a (control plane, S-467).** `GET/PUT /api/v1/squads/{id}/egress`
holds both lists (D3, D6): the squad owner writes with `If-Match`, the
owner or a platform admin reads, and the write is audited as
`squad_egress.set` in its transaction. Hosts are normalised as the proxy
matches them (lower case, no trailing dot) and refused when they are a
bare `*`, an IP literal, carry a scheme, port or path, or are internal
names; a wildcard needs two labels after `*.`. Content hosts are accepted
with a warning that names the token residual. A new or changed CIDR grant
must lie wholly inside a private range; a stored public grant is kept with
a warning, which names no release yet (the operator's condition, PR 3b,
does). `PATCH /squads/{id}` keeps the stored `egress` whatever its body
says, so a board save from a stale page cannot undo a change, and a new
squad's `operating_model.egress` gets the same checks.

**PR 3b (operator, S-467).** Behind the chart's `agentEgress.enabled` (off
by default), the operator gives each agent of a squad with hosts the
proxy settings (`HTTPS_PROXY`/`HTTP_PROXY`, lower and upper case, and a
names-only `NO_PROXY` of the cluster suffixes and the platform service
hosts) and writes `allow-http-proxy-egress` in the squad namespace (agent
pods to the proxy pods on the proxy port); the proxy's ingress then
admits agent pods from squad namespaces. A squad with a public direct
grant carries the `PublicEgressGrant` condition, naming the release set
in `agentEgress.publicGrantRemovalRelease` when there is one. An invalid
operator setting leaves agent egress off and is logged. The chart
refuses `agentEgress.enabled` unless browser caller rules are on and
`agentEgress.spoofDrillPassed` is `true` with `spoofDrillPassedOn`, the
record that the D4 drill passed on that cluster: Flannel failed it on the
k3s test cluster (2026-12-17; same-node spoofs arrive with the forged
source, cross-node ones are rewritten to the node address and refused),
so it needs node rules that drop forged pod sources first.

**D7 step 2 (chart and operator, S-467).** The proxy is `<release>-http-proxy`
(component label `http-proxy`) in its own namespace,
`browserService.proxy.namespace` (default `skquad-egress`): default-deny,
Pod Security restricted, the proxy only. Its policies admit browser pods
from the browser namespace and, with agent egress on, agent pods from squad
namespaces; the browser pods' egress names the proxy namespace. The chart
helpers (`skquad.httpProxyName`, `skquad.httpProxyImage`,
`skquad.httpProxyURL`, `skquad.httpProxyNamespace`), the caller-rules
ServiceAccount and ClusterRole, every browser pod's `BROWSER_PROXY`, the
operator's `SKQUAD_BROWSER_SHARED_PROXY_URL` and the agent egress settings
follow. The render fails when the namespace is the release or browser
namespace, or readable through k8s-mcp (the proxy's log names every
caller's hosts). The image repository value stays `skquad-browser-proxy`
until a tag published under both names is pinned; the values keys stay under
`browserService` and the source directory keeps `browser-proxy/`, so
existing overrides and the build workflows apply unchanged.

The image repository default became `skquad-http-proxy` once the k3s test
cluster pinned a release published under both names (0.2.684; the first
was 0.2.668). D7 step 3, retiring the old name, follows.
