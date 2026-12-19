# skquad Helm Chart

Packages and deploys the skquad control plane + operator on vanilla Kubernetes
(no OLM). Squad/agent resources are created via the API (not by hand).

- Design: [`docs/deployment-operator.md`](../../docs/deployment-operator.md) §6
- Operations runbook:
  [`docs/operator-runbook.md`](../../docs/operator-runbook.md)

## Install

Two values have no default, and the render fails without them:

- the shared CP->gateway internal token, whenever `toolGateway.enabled`
  (the default): set `toolGateway.internalTokenSecret.name` to a pre-created
  Secret (recommended) or `toolGateway.internalToken` inline. The control
  plane presents it to the gateway's MCP enumerate endpoint; it is never used
  towards the control plane;
- `apiServer.authMode`: `oidc` or `token`, or `dev` for a development install only.
  See [Authentication mode](#authentication-mode).

See [`docs/installation.md`](../../docs/installation.md). A local development
install with no login:

```
cat > skquad-local-values.yaml <<EOF
toolGateway:
  internalToken: "$(openssl rand -hex 32)"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true  # no login: every caller is a platform admin
EOF
helm install skquad charts/skquad -n skquad-system --create-namespace --set namespace.create=false -f skquad-local-values.yaml
# The API serves loopback callers only: forward it, and run the web app
# locally (it passes /api/v1 to SKQUAD_API_BASE_URL under next dev). The
# dev server then reaches a dev-admin API: -H 127.0.0.1 keeps it local.
kubectl -n skquad-system port-forward service/skquad-api-server 8080:80 &
cd web && npm ci && SKQUAD_API_BASE_URL=http://127.0.0.1:8080/api/v1 npm run dev -- -H 127.0.0.1
```

`helm install` and `helm upgrade` print the auth mode (and the dev-mode
warning) from `templates/NOTES.txt`.

## Authentication mode

`apiServer.authMode` decides how the API server authenticates people. It has
no default: the render fails unless it is `oidc`, `token` or `dev`, and the
chart always renders it as `SKQUAD_AUTH_MODE`.

| Value | Behaviour |
| --- | --- |
| `oidc` | Validates bearer JWTs from `apiServer.oidc.issuer` for `apiServer.oidc.audience`; `apiServer.oidc.adminGroups` bootstraps `platform_admin`. Use it for every install that is not a throwaway local one. |
| `token` | Sign-in with a Kubernetes ServiceAccount token, no identity provider. See [Token mode](#token-mode). |
| `dev` | No login. Every caller becomes the fixed dev principal, a `platform_admin`. The render also needs `apiServer.devAuth.acknowledgeInsecure: true`, or it fails with a message saying so. |

Dev mode has two more limits, enforced by the API server:

- **Loopback only by default.** It serves the dev principal only to callers
  whose TCP peer is `127.0.0.1` or `::1`; forwarding headers are ignored. In a
  cluster that means `kubectl port-forward` to the api-server. Anything that
  arrives through a Service or ingress, the web app included, gets
  `401 dev_auth_loopback_only`. A web app run locally with `next dev` and
  `SKQUAD_API_BASE_URL` pointing at the forwarded port works, because it
  calls the API through the port-forward. Set
  `apiServer.devAuth.allowRemote: true` (rendered as
  `SKQUAD_DEV_AUTH_ALLOW_REMOTE=true`) to serve remote callers too; the API
  server then logs a WARN at startup. Keep it for deliberate in-cluster
  development on a cluster that nothing untrusted can reach. The render
  fails when it is combined with the chart's own `ingress.enabled` or
  `ingressRoute.enabled`, since the ingress would make anyone who
  reaches it a platform admin.
- **Agent credentials are refused.** A request that presents agent
  credentials gets `401 agent_credentials_not_accepted` on every human route,
  whatever `allowRemote` says. Agent credentials are the `X-Skquad-Agent-ID`
  header, or a bearer that is an agent's credential (with or without that
  header). Agents keep using their own routes (`/api/v1/agents/me/*`,
  `/api/v1/tools/*`) with their own credential.

> [!WARNING]
> The agent-credential rule only catches requests that present agent
> credentials. With `allowRemote: true`, any pod that can reach the API,
> **agent pods included**, can send a request with no credentials and gets
> platform admin. The api-server's ingress NetworkPolicy
> ([ADR-0021](../../docs/adr/0021-cp-internal-workload-identity.md)) leaves port 8080 open to every pod, so it does not help here. Agents
> have an `exec` tool, so treat every agent on a dev install with
> `allowRemote` as a platform admin. Do not run untrusted agents or prompts there.

The break-glass login (`breakGlass.*`) is checked first in every mode.

Values:

- `apiServer.authMode` (default `""`, required): `oidc`, `token` or `dev`
  (`SKQUAD_AUTH_MODE`). Case-sensitive.
- `apiServer.devAuth.acknowledgeInsecure` (default `false`): must be `true`
  when `authMode` is `dev`.
- `apiServer.devAuth.allowRemote` (default `false`): with `authMode: dev`,
  renders `SKQUAD_DEV_AUTH_ALLOW_REMOTE=true`; the render fails if
  `ingress.enabled` or `ingressRoute.enabled` is also on. Ignored with `oidc`.

- `apiServer.tokenAuth.audience` (default `skquad-console`): the audience a
  sign-in token must carry, with `authMode: token`.
- `apiServer.tokenAuth.additionalAdmins` (default `[]`): more
  `system:serviceaccount:<namespace>:<name>` users to admit as platform admin.

### Token mode

`apiServer.authMode: token` signs people in with a Kubernetes ServiceAccount
token ([ADR-0032](../../docs/adr/0032-token-auth-mode.md)). The chart creates
`<fullname>-admin`, a ServiceAccount with no RBAC, and the API admits it as
platform admin after a TokenReview. It needs no ingress: the web forwards
`/api/v1` to the API.

```
kubectl -n skquad-system create token skquad-admin --audience=skquad-console --duration=8h
kubectl -n skquad-system port-forward service/skquad-web 3000:80
```

Open `http://localhost:3000` and paste the token. Anyone who may create
`serviceaccounts/token` in the release namespace can sign in as admin. Token
mode needs api-server and web images that support it; older api-server images
refuse to start with it.

> [!IMPORTANT]
> **Upgrade note (breaking, chart 0.2.0).** Older charts defaulted to
> `apiServer.authMode: dev`. An install that never set `authMode` now fails to
> render on upgrade with `apiServer.authMode is required`. Set it explicitly:
> `oidc` for real deployments, or `dev` with
> `apiServer.devAuth.acknowledgeInsecure: true` to keep a development install
> (reach it with `kubectl port-forward`; `allowRemote: true` serves other
> pods too, but not together with the chart's ingress). Installs that already
> set `authMode: oidc` need no change. An api-server image that predates the
> loopback limit ignores `SKQUAD_DEV_AUTH_ALLOW_REMOTE` and serves every
> caller in dev mode.

### Tool gateway fence canary

The tool gateway reports Ready, and serves tool calls, only after it has
proven that its egress NetworkPolicy blocks a canary. By default
(`toolGateway.fenceCanary.enabled: true`) the chart runs a dedicated fence
canary for this: a two-replica Deployment of `skquad-fence-canary` from the
tool-gateway image (`image.toolGateway`, same tag as the gateway), a
headless Service, a PodDisruptionBudget and an ingress NetworkPolicy. The
gateway then probes `<release>-fence-canary.<namespace>.svc` on 80 and 443.
On CNIs where an `ipBlock` matches pod IPs (kube-router, Calico) a blocked
result proves that `toolGateway.clusterCIDRs` excludes the pod CIDR; on
Cilium's default it proves only that the `0.0.0.0/0` rule does not admit
pod IPs. Nothing canary-related renders with `toolGateway.enabled: false`.

- The gateway image must include the fence canary. Older images fail
  startup on the two-target canary list and have no canary binary.
- The `clusterCIDRs` defaults are k3s's. On kind (`10.244.0.0/16`,
  `10.96.0.0/16`), minikube or any other cluster, set them to the cluster's
  pod and service CIDRs, or the canary reads `REACHABLE` and the gateway
  stays NotReady.
- A non-empty `toolGateway.boundaryCanary` always wins over the fence
  canary, and then the canary objects are not rendered. Neither are they
  with `toolGateway.boundaryVerifier` `static` or `none`, which never dial
  a canary.
- Set `toolGateway.fenceCanary.enabled: false` to go back to the API Service
  canary (`kubernetes.default.svc:443`) only while the gateway image has
  no fence canary, or if you cannot run the two extra pods and accept that
  `clusterCIDRs` is then unproven. Do not turn it off on managed clusters
  (EKS, GKE, AKS): there the API Service is reachable on 443 and the gateway
  never becomes Ready.

See [`docs/tool-gateway.md`](../../docs/tool-gateway.md).

## Internal API ([ADR-0021](../../docs/adr/0021-cp-internal-workload-identity.md))

The api-server serves `/internal/v1/*` only on its
internal listener and `/metrics` only on its metrics listener; the public
port 8080 answers 404 for both.

- `apiServer.internalApi.port` (default `8081`): the api-server's internal
  listener, behind the ClusterIP Service `<api-server>-internal`. Gateway
  routes accept only projected ServiceAccount tokens, checked with
  TokenReview; the drift routes keep the drift ingest bearer. The chart
  gives the api-server's ServiceAccount the cluster-scoped
  `tokenreviews: create` (ClusterRole `<namespace>:<api-server>-tokenreview`).
- `apiServer.internalApi.audience` (default
  `<api-server>.<namespace>.svc/internal`): the token audience. It must be
  unique to the install. A well-known kube-apiserver audience
  (`https://kubernetes.default.svc[.cluster.local]`, `k3s`, `rke2`) fails
  the render, because the gateway's token would then also work against the
  Kubernetes API. Do not use a custom `--api-audiences` value either.
- `apiServer.internalApi.extraWorkloadRoles`: extra exact ServiceAccount
  username → role entries (`gateway`, `drift`). The gateway's own
  ServiceAccount is always added. A namespace's `default` ServiceAccount
  fails the render.
- `apiServer.metrics.port` (default `9091`): `/metrics`, the only place it
  is served. The pod's `prometheus.io/port` annotation points at it.
- `apiServer.metrics.allowedNamespaces` (default `["monitoring"]`):
  namespaces whose pods may reach the metrics port. Add the namespace your
  Prometheus runs in; `[]` opens it to no pod.
- `apiServer.networkPolicy.enabled` (default `true`): the api-server
  ingress NetworkPolicy. `http` (8080) from anywhere; `internal` (8081)
  only from the tool-gateway pods and, when `terminalService.enabled` and
  `terminalService.drift.enabled`, the drift-check pods; `metrics` (9091)
  only from `allowedNamespaces`. Every other ingress to the api-server pods
  is dropped. `apiServer.networkPolicy.extraInternalFrom` adds
  NetworkPolicyPeer entries for callers added via `extraWorkloadRoles`.
- `terminalService.drift.ingestToken` / `ingestTokenSecret`: the
  drift ingest bearer. With `terminalService.enabled` and
  `terminalService.drift.enabled` the render fails unless one of them is
  set. The drift-check CronJob and the api-server
  (`SKQUAD_DRIFT_INGEST_TOKEN`) read the same Secret name and key. An
  inline token is rendered into `<release>-terminal-service-drift-token`
  in the terminal namespace and the release namespace; a pre-created
  Secret (`ingestTokenSecret.name`) must exist in both. An
  `apiServer.extraEnv` entry for `SKQUAD_DRIFT_INGEST_TOKEN` takes
  precedence and the chart then adds none.
- `toolGateway.serviceAccount.name`: the gateway's own ServiceAccount (no
  RBAC, no automounted API token). `default` or the api-server's,
  operator's or k8s-mcp's ServiceAccount fails the render: every pod
  running as it would get the gateway role.
- `toolGateway.controlPlaneIdentity`: the projected token is mounted at
  `tokenPath` (rotated by the kubelet, `tokenExpirationSeconds`), and the
  gateway always calls the internal listener (`internalUrl`, default the
  `<api-server>-internal` Service) with it. The gateway refuses to start
  without it.
- `toolGateway.controlPlaneIdentity.enabled` and `toolGateway.controlPlaneUrl`
  no longer exist. A leftover value in an override file is ignored. The
  chart needs an api-server image that serves the internal listener on 8081.

## Images

The chart defaults to GHCR images published by the repository workflows:

- `ghcr.io/skquad-ai/skquad-api-server`
- `ghcr.io/skquad-ai/skquad-operator`
- `ghcr.io/skquad-ai/skquad-llm-gateway`
- `ghcr.io/skquad-ai/skquad-tool-gateway` (also runs the fence canary)
- `ghcr.io/skquad-ai/skquad-agent-runtime`
- `ghcr.io/skquad-ai/skquad-web`
- `ghcr.io/skquad-ai/skquad-embedder`
- optional: `skquad-browser-service`, the http-proxy (published as both
  `skquad-browser-proxy`, the chart default for now, and
  `skquad-http-proxy`), `skquad-terminal-service` (with `smallstep/step-ca`),
  `skquad-k8s-mcp`

An empty `tag` means the chart `appVersion`. A released chart
(`oci://ghcr.io/skquad-ai/charts/skquad`) carries the exact release there;
a git checkout follows the `major.minor` series.

Override `image.*.repository` and `image.*.tag` for local builds, private
registries, or a specific `sha-<short-sha>` image.

CRDs for `squads.skquad.io` and `agents.skquad.io` are installed from
`charts/skquad/crds` before the rest of the chart.

The current chart installs:

- CRDs for `Squad` and `Agent`
- Operator namespace, ServiceAccount, ClusterRole, ClusterRoleBinding, and
  Deployment. The ClusterRole includes CR finalizer update permissions and
  delete permissions for managed Namespaces, Deployments, ServiceAccounts,
  ResourceQuotas, NetworkPolicies, and per-squad RBAC so operator finalizers can
  clean up cross-namespace resources.
- API server ServiceAccount, namespaced CR-writer RBAC, Deployment, and Service.
  Generated agent credential and virtual-key Secret write/delete access is
  granted by operator-created RoleBindings in each reconciled squad namespace,
  not by a chart-level cluster-wide Secret writer role.
- LLM gateway master-key Secret, ConfigMap, Deployment, and Service
- Web Deployment and Service
- Postgres Secret, Service, and StatefulSet for local/dev installs
- Optional Kubernetes Ingress or Traefik IngressRoute routing `/api` to the API
  server and `/` to the web app
- Runtime URL defaults so generated Agent CRs point pods back at the chart's API
  server and LLM gateway services
- Agent runtime defaults for idle timeout, task/inbox fallback poll intervals,
  work-wait timeout, and inbox batch size.
- Tool gateway Deployment, Service, ServiceAccount, HPA, egress and ingress
  NetworkPolicies, internal-token Secret (when the token is set inline), and
  the fence canary Deployment/Service/PDB/NetworkPolicy
- API server internal Service (8081), ingress NetworkPolicy and TokenReview
  ClusterRole/ClusterRoleBinding (ADR-0021)
- Embedder Deployment and the memory embed-backfill Job
- Optional: break-glass login, browser service (quarantine namespace, shared or
  per-agent), terminal service with step-ca, k8s-mcp, and the CP no-internet
  egress policy

For production installs, set `postgres.existingSecret` and
`apiServer.databaseUrlSecret.name` so database credentials and the API database
URL come from a pre-created Secret instead of chart values.

Override `apiServer.runtimeControlPlaneUrl` or
`apiServer.runtimeLlmGatewayUrl` when agent pods must call non-chart service
endpoints.

The chart starts the gateway as a LiteLLM proxy using
`llmGateway.config`. By default that config enables virtual-key auth through
`LITELLM_MASTER_KEY`, uses the chart/Postgres database with a separate
`litellm` schema, and has an empty `model_list` so the default render is valid
without real provider credentials.
Set `llmGateway.masterKeySecret.name` to use a pre-created Secret instead of
the development `llmGateway.masterKey` value. Set `llmGateway.databaseUrl` or
`llmGateway.databaseUrlSecret` to use an external LiteLLM database. Put provider
definitions in `llmGateway.config` and inject provider API keys with
`llmGateway.extraEnv` or `llmGateway.extraEnvFrom`; do not place real API keys
in the config map.
The gateway image includes LiteLLM proxy dependencies, generated Prisma client
artifacts, and a fetched Prisma query-engine binary for persistent virtual-key
storage.
The chart also wires the same master-key Secret into the API server and gateway
as `SKQUAD_GATEWAY_CALLBACK_TOKEN`. The gateway's Skquad LiteLLM callback uses
that token to post successful usage and failure audit events back to the API
server's internal `/api/v1/gateway/metering` endpoint.

`llmGateway.probes.startup` gives LiteLLM time to prepare database-backed proxy
state before liveness checks can restart the container. Tune it upward if a
large migration or cold image pull makes startup exceed the default window.
`llmGateway.migrationDir` sets `LITELLM_MIGRATION_DIR` to a writable path so
LiteLLM can create baseline migration state if the target schema is not empty.

Runtime fallback polling defaults are configured through `agent.idleTimeout`,
`agent.taskPollIntervalSeconds`, `agent.inboxPollIntervalSeconds`, and
`agent.inboxBatchSize`. Idle runtimes long-poll the control plane for task or
inbox wake-ups before using these fallback intervals. Runtime execution limits
are configured through `agent.taskTimeoutSeconds`, `agent.maxLLMSteps`, and
`agent.taskSummaryMaxChars`. The chart passes those values to the operator, and
the operator injects the corresponding `SKQUAD_*` env vars into generated agent
pods.
`agent.chatMaxToolSteps` (default `"8"`) is the platform default chat
tool budget: model steps in one chat reply. An agent's own "Chat tool budget"
setting overrides it.

### Built-in platform tools ([ADR-0012](../../docs/adr/0012-builtin-platform-tools.md))

- `agent.builtinToolsEnabled` (default `"true"`): default for the agent-pod
  kill switch `SKQUAD_BUILTIN_TOOLS_ENABLED`, passed to the operator as
  `SKQUAD_AGENT_BUILTIN_TOOLS_ENABLED` and injected into every agent pod.
  Set `"false"` to disable every built-in tool fleet-wide (files, memory,
  scheduling, sessions, board, messaging, web, shell, browser) regardless of
  control-plane config (runtime treats `false`/`0`/`no` as disabled).
  `"false"` also removes `spawn_subagent`
  ([ADR-0023](../../docs/adr/0023-per-agent-builtin-tool-grants.md)): the runtime
  then skips the `/agents/me/tools` fetch, so it has no per-agent Subagents
  grant to read and fails closed. `SKQUAD_SUBAGENT_ENABLED` remains a separate
  deployment kill switch for subagents alone.
- `apiServer.search.secretName` (default `skquad-search-keys`),
  `apiServer.search.braveApiKey`, `apiServer.search.perplexityApiKey`
  (default `""`): web search provider keys for the control-plane search
  proxy (`SKQUAD_SEARCH_BRAVE_API_KEY` /
  `SKQUAD_SEARCH_PERPLEXITY_API_KEY` on the api-server only — never agent
  pods). Inline values render a chart-managed Secret (dev only); for GitOps,
  leave them empty and manage a SealedSecret named `search.secretName` with
  keys `brave-api-key` and/or `perplexity-api-key`. The default provider
  (duckduckgo) needs no key, so both refs are `optional: true`.

### In-pod tool-call audit (ADR-0024)

Agent runtimes report every tool call of a task to the api-server
(`POST /api/v1/agents/me/tasks/{id}/tool-events`). The api-server keeps the
events per task execution and, two minutes after an execution ends, flags it
`complete`, `gap` or `not_reported`; a gap also writes one
`task.tool_events_gap` audit row. Events are claims by the agent pod, never
verified.

- `apiServer.toolEvents.enabled` (default `true`): `SKQUAD_TOOL_EVENTS_ENABLED`.
  `false` is the kill switch: the ingest route answers
  `404 tool_events_disabled`, runtimes stop sending, and ended executions
  read `not_reported`.
- `apiServer.toolEvents.execFailClosed` (default `true`):
  `SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED`. With `true`, `exec` and `process`
  run only after the api-server has stored their start event, so they are
  refused while it is unreachable; other tools keep running. With `false`
  they run even when recording fails. The mode is pinned per task execution.

Both render as quoted booleans, so `false` stays `false`. Anything but an
unquoted `true`/`false` (for example `"off"` or `--set-string ...=false`)
fails the render: the api-server would read it as the default, `true`,
and leave the kill switch on. `scripts/check_tool_events_template.sh`
checks both in CI. An api-server image older than ADR-0024 ignores them.

### Chat streaming (ADR-0031)

`chatStreaming.enabled` (default `false`): `SKQUAD_CHAT_STREAMING` on the
api-server, and through the operator on agent pods. With `true` agents
stream chat replies as the model writes them: the api-server serves
`GET /api/v1/agents/{id}/chat/stream`, a Server-Sent Events stream for the
agent's chat page (squad owner and platform admins only), and takes the
agents' events on `POST /api/v1/agents/me/chat/stream`. With `false` both
answer 404, agents make plain calls and the page keeps polling. The operator
adds the env var to agent pods only when it is `true`, so turning it on (or
off again) restarts the agents once; leaving it off changes no agent pod.

`chatStreaming.disabledModels` (default `[]`): model names whose provider
failed the streaming parity or usage check (ADR-0031 D2/D7,
`scripts/chat_stream_parity.py`). Chat turns on these models keep
non-streamed calls. Each entry must be a non-empty name without commas.

Each api-server replica holds at most 256 streams, and 4 per agent per
user; past either limit the endpoint answers 503 and the page keeps polling.
A stream closes after 15 minutes plus up to 3 minutes of jitter, and the
browser reconnects. The value must be an unquoted boolean; anything else
fails the render. `scripts/check_chat_streaming_template.sh` checks it in
CI. An api-server image older than ADR-0031 ignores it.

### Sandboxed agent runtime

Agent pods are hardened (non-root, all capabilities dropped,
`RuntimeDefault` seccomp, no ServiceAccount token) but share the node
kernel. To put a second boundary around them, install gVisor or Kata on the
nodes with a RuntimeClass (see
[`docs/installation.md`](../../docs/installation.md#sandboxed-agent-runtime-optional)),
then name it here:

| Value | Default | Effect |
| --- | --- | --- |
| `agent.runtimeClassName` | `""` | RuntimeClass for every agent pod, netpol-guard init container included. Rendered as `SKQUAD_AGENT_RUNTIME_CLASS` on the operator only when set. |
| `browserService.perAgent.runtimeClassName` | `""` | RuntimeClass for per-agent browser pods, rendered as `SKQUAD_BROWSER_RUNTIME_CLASS` with per-agent mode on. Independent of the agent setting. |

- Empty (the default) adds nothing to the manifests, and agent pods keep
  the node's default runtime.
- The name must be a DNS-1123 subdomain (lowercase letters, digits, `-` and
  `.`); anything else fails the render. The operator checks it again at
  start: an invalid agent value stops the operator with a clear error, and
  an invalid browser value disables per-agent browser create, like any
  other bad browser setting.
- The RuntimeClass must exist before you set the value. If it does not, the
  API server rejects every new agent pod and the agent's ReplicaSet shows a
  `FailedCreate` event. Running agents stop at once (the agent Deployment
  uses Recreate) and do not come back. Idle agents (scaled to zero) keep
  showing Ready with reason `ScaledToZero` until they are woken, and only
  then fail to start, so a Ready agent list does not prove the class works.
- Setting, changing or clearing the value restarts every running agent pod
  (the pod template changes), and clearing it puts agents back on the
  default runtime.
- The chart reaches the cluster before new images. An operator image
  without RuntimeClass support ignores `SKQUAD_AGENT_RUNTIME_CLASS`, so agent pods keep the
  default runtime until the new operator runs. After the operator rolls,
  `kubectl -n <squad-ns> get deploy -l skquad.io/agent-id -o jsonpath='{..runtimeClassName}'`
  confirms the template only. To confirm pods actually start, wake one agent
  (give it a task) and check that
  `kubectl -n <squad-ns> get pods -l skquad.io/agent-id` reaches `Running`
  and that `kubectl -n <squad-ns> get events --field-selector reason=FailedCreate`
  is empty.
- Known limits under gVisor and Kata are listed in
  [`docs/deployment-operator.md`](../../docs/deployment-operator.md#91-sandboxed-runtimeclass).

`web.apiBaseUrl` configures `NEXT_PUBLIC_SKQUAD_API_BASE_URL` for browser API
calls. The default `/api/v1` matches the chart ingress routing where `/api`
goes to the API server and `/` goes to the web app.

`web.session.secretName` and `web.session.keysKey` (default `session-keys`)
name the key that seals the web session cookie (`SKQUAD_SESSION_KEYS`).
With `secretName` empty and `web.oidc.enabled`, the key is read from
`web.oidc.secretName`. The ref is optional, but without the key nobody can
sign in: add it before rolling out a web image that seals session cookies. Format, deploy order
and rotation are in
[`docs/operator-runbook.md`](../../docs/operator-runbook.md#web-session-key).

