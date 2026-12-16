# skquad Operator

The Kubernetes operator (Go, controller-runtime). It turns the `Squad` and
`Agent` custom resources that the control plane writes into running
workloads:

- a namespace per squad, with its network policies and RBAC;
- a Deployment per agent that scales to zero when idle;
- a workspace volume per agent;
- per-agent browser pods;
- the embedder's GPU placement.

See also:

- Design: [`docs/deployment-operator.md`](../docs/deployment-operator.md)
- Scale to zero: [ADR-0003](../docs/adr/0003-scale-to-zero.md)
- Per-agent browsers: [ADR-0022](../docs/adr/0022-per-agent-browser-pods.md) and [`docs/browser-per-agent.md`](../docs/browser-per-agent.md)

## Custom resources

The group and version are `skquad.io/v1`. The CRDs ship in the Helm chart as
`squads.skquad.io` and `agents.skquad.io`.

| Resource | Key spec fields | Status |
| --- | --- | --- |
| `Squad` | `squadId`, `ownerRef`, `namespace`, `mission`, `operatingModel` (JSON; its `egress.allow` list grants extra destinations) | `namespace`, `ready`, `phase`, `conditions` |
| `Agent` | `agentId`, `squadId`, `image`, bound models (`aiModelId`, `fallbackAiModelId`), credential and virtual-key Secret names, `desiredActive`, `idleTimeout`, resource requests and limits, `storage`, `browser`, `workspaceSecrets` | `workloadNamespace`, `replicas`, `ready`, `phase`, `idleSince`, `conditions`, `browser` |

## What it reconciles

### Squads

For each `Squad`, the operator creates and labels the squad namespace,
including Pod Security labels. It then creates these base resources:

| Object | Purpose |
| --- | --- |
| ServiceAccount `skquad-agent` | The identity of the squad's agent pods. |
| NetworkPolicy, default deny | Denies all ingress and egress in the namespace. |
| NetworkPolicy, DNS egress | Allows DNS. |
| NetworkPolicy, platform egress | Lets agent pods reach the api-server, the LLM gateway and the tool gateway. Only agent pods get this; a browser pod in the namespace gets DNS and the proxy only. |
| NetworkPolicy `allow-granted-egress` | Renders `operatingModel.egress.allow` (CIDR, `except` and ports). An invalid grant fails closed, so no policy is widened. |
| Roles and RoleBindings | Let the api-server write Secrets in the namespace and exec into agent workspaces. |
| ResourceQuota | A starter quota for the squad. |
| NetworkPolicy `allow-http-proxy-egress` | Only with agent egress on, and only for squads with a host list (`operatingModel.egress.hosts`). Lets agent pods reach the shared proxy, which then allows each agent only its squad's hosts ([ADR-0029](../docs/adr/0029-agent-egress-proxy.md)). |

The Squad's `PublicEgressGrant` condition flags a CIDR grant that is not
wholly inside a private range (RFC 1918, CGNAT, IPv6 ULA). Such a grant is
still rendered, and the condition's message names the release that stops
rendering it.

When the `Squad` is deleted, the `skquad.io/squad-cleanup` finalizer deletes
these objects and then the namespace.

### Agents

For each `Agent`, the operator:

- Finds the squad namespace. It creates or updates the agent Deployment there,
  running under the squad's ServiceAccount.
- Scales the Deployment from `desiredActive`. An inactive agent scales to zero
  once `status.idleSince + spec.idleTimeout` has passed. An active workspace
  lease (`skquad.io/workspace-lease-until`) keeps the pod up.
- Mounts the credential and virtual-key Secrets that the CR names, plus the
  workspace Secrets of granted resources.
- Passes the runtime its settings as env vars:
  - the agent and squad IDs;
  - the bound models and thinking levels;
  - the control-plane, LLM gateway and tool gateway URLs;
  - task and inbox polling;
  - step and turn limits;
  - chat streaming.
- With agent egress on, gives the agents of squads with a host list
  `HTTPS_PROXY` and `HTTP_PROXY` (and the lower-case forms) pointing at the
  shared proxy. It also sets `NO_PROXY` to the cluster DNS suffixes and the
  platform's host names, so the runtime's own calls skip the proxy. Changing
  a squad's host list between empty and not empty restarts its agents once.
- Sizes the pod from the CR. The platform ConfigMap `skquad-agent-resources`
  overrides those values, and editing it rolls every agent.
- Creates the workspace PVC when `storage.enabled` is set:
  - The storage class passes through untouched.
  - `SKQUAD_MAX_AGENT_STORAGE` caps the size (default 10Gi).
- Adds the **netpol-guard** init container, which is on by default. It checks
  that egress is really blocked before the agent container starts. This
  closes the race between the pod starting and the network policy taking
  effect.
- Marks the agent ready only when both of these hold:
  - the Deployment has ready replicas;
  - the Secrets it needs exist and are mounted.

  An agent whose squad and namespace are gone reports phase `Orphaned` with
  reason `SquadNotFound`.
- Uses the `skquad.io/agent-cleanup` finalizer to delete the Deployment. It
  also deletes the workspace PVC, unless the PVC is annotated
  `skquad.io/retain-pvc: "true"`.

### Per-agent browsers

When the control plane sets `spec.browser` on an Agent, the operator runs a
browser for that agent in the browser namespace (`skquad-browser`). The
browser consists of three objects named `browser-<agentId>`:

- a token Secret;
- a Service;
- a Deployment with one replica while its agent is awake, scaled to zero
  with it.

Chromium in that pod sends its traffic through the shared `http-proxy`
([ADR-0027](../docs/adr/0027-shared-browser-proxy.md)). The operator removes it when the grant or the mode goes away.

### Background sweeps

These run in the leader only.

- **Orphaned workspace PVCs.** The sweep deletes marked PVCs in squad
  namespaces whose agent no longer exists.
  - It never deletes a PVC that a Deployment still references.
  - It reports retained PVCs but does not delete them.
  - It runs at startup, then every `SKQUAD_ORPHAN_PVC_SWEEP_INTERVAL_MINUTES`
    (default 15).
- **Orphaned browser objects.** The sweep removes per-agent browser sets
  whose agent no longer exists or whose name prefix has changed.
- **Embedder GPU placement.** The operator polls the nodes for GPU resources
  and binds the embedder Deployment to one.
  - The default list is `nvidia.com/gpu`, `amd.com/gpu` and
    `gpu.intel.com/i915`.
  - It picks the matching image (CUDA, Vulkan or CPU) and runtime class.
  - Mode `auto` uses a GPU when one exists, `gpu` forces a GPU and `cpu`
    forces CPU only.

## Configuration

The chart sets the flags and env vars below.

**Flags:**

| Flag | Default | Meaning |
| --- | --- | --- |
| `--metrics-bind-address` | `:8080` | Prometheus metrics. |
| `--health-probe-bind-address` | `:8081` | `/healthz` and `/readyz`. |
| `--leader-elect` | `false` | Leader election, using the lease `skquad-operator.skquad.io`. |

**Main env vars:**

| Variable | Default | Meaning |
| --- | --- | --- |
| `SKQUAD_NAMESPACE` | `skquad` | The platform namespace. |
| `SKQUAD_API_SERVER_SERVICE_ACCOUNT_NAME` | `skquad-api-server` | The ServiceAccount that gets the squad Roles. |
| `SKQUAD_AGENT_RESOURCES_CONFIGMAP` | `skquad-agent-resources` | The platform override for agent pod sizing. |
| `SKQUAD_AGENT_RUNTIME_CLASS` | unset | The RuntimeClass for agent pods, for example gVisor. |
| `SKQUAD_TOOL_GATEWAY_URL` | unset | Passed to agent pods. |
| `SKQUAD_MAX_AGENT_STORAGE` | `10Gi` | The cap on a workspace PVC. |
| `SKQUAD_NETPOL_GUARD_ENABLED` | `true` | Turns on the netpol-guard init container. Its image, canary URL and timing have their own `SKQUAD_NETPOL_GUARD_*` variables. |
| `SKQUAD_BROWSER_NAMESPACE`, `SKQUAD_BROWSER_PER_AGENT` | unset, `false` | Turn on per-agent browsers. The other `SKQUAD_BROWSER_*` variables set the image, the shared proxy URL, sizing and scheduling. |
| `SKQUAD_EMBEDDER_GPU_MODE` | `auto` | Embedder placement: `auto`, `gpu` or `cpu`. The other `SKQUAD_EMBEDDER_*` and `SKQUAD_GPU_*` variables name the Deployment, images, runtime class and GPU resources. |
| `SKQUAD_AGENT_EGRESS_PROXY_URL`, `_NAMESPACE`, `_POD_LABELS` | unset | Agent egress through the shared proxy: its URL, its namespace (`skquad-egress` by default) and its pod labels, for the agents' NetworkPolicy. The chart sets them with `agentEgress.enabled`. |
| `SKQUAD_PUBLIC_EGRESS_GRANT_REMOVAL_RELEASE` | unset | The release named in the `PublicEgressGrant` condition. |
| `SKQUAD_AGENT_CHAT_STREAMING` | unset | The default for streamed chat replies, passed to agent pods. |

## Layout

```
operator/
├── cmd/manager/main.go     # entrypoint: flags, manager, controllers, sweeps
├── internal/api/v1/        # Squad and Agent types
├── internal/controller/    # reconcilers, browser pods, embedder GPU placement, PVC and browser sweeps
├── Dockerfile
└── go.mod
```

## Build and test

```sh
cd operator && go vet ./... && go test ./...
docker build -t skquad-operator operator   # run from the repo root
```
