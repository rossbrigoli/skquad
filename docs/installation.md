# Installing skquad

This guide covers deploying skquad with Helm on different Kubernetes flavors:
**k3s / kind, vanilla (kubeadm), EKS, AKS, and OpenShift**. For the
five-minute local path, see [Getting Started](../README.md#getting-started)
in the root README.

The authoritative install surface is
[`charts/skquad/values.yaml`](../charts/skquad/values.yaml) — every knob
mentioned here exists in that file. Component design lives in
[deployment-operator.md](deployment-operator.md) and the
[chart README](../charts/skquad/README.md).

> [!IMPORTANT]
> skquad is an early-stage project (see
> [Current status](../README.md#current-status)). This guide reflects the
> current vertical slice; some production hardening paths (observability,
> HA database, external secrets) are left to your environment standards.

---

## 1. What gets deployed

One Helm release installs the **control plane** into a single namespace
(default `skquad-system`):

| Component | Default replicas | Image (GHCR) | Purpose |
| --- | --- | --- | --- |
| API server | 2 | `skquad-api-server` | REST API, authN, outbox, registry |
| Operator | 1 | `skquad-operator` | Reconciles Squad/Agent CRs → namespaces, deployments, PVCs |
| LLM gateway | 2 | `skquad-llm-gateway` | LiteLLM proxy, agent virtual keys |
| Tool gateway | 2 (HPA 2–8) | `skquad-tool-gateway` | Governed egress plane (web/rest/mcp/git) |
| Web UI | 1 | `skquad-web` | Next.js single-page app |
| Embedder | 1 | `skquad-embedder` | llama.cpp embeddings for memory RAG (GPU auto-detect, CPU fallback) |
| Fence canary | 2 | `skquad-tool-gateway` (`skquad-fence-canary` binary) | In-cluster target the tool gateway's egress-fence probe must find blocked (`toolGateway.fenceCanary`) |
| PostgreSQL | 1 | `pgvector/pgvector:pg16` | Bundled dev database (replace for production) |

Optional components (disabled by default):

- **Browser service** (`browserService.*`) — quarantined Playwright pool in
  its own namespace (`skquad-browser`), TG-6.
- **Terminal service** (`terminalService.*`) — governed SSH + step-ca +
  session recordings in `skquad-terminal`, TG-10.

CRDs `squads.skquad.io` and `agents.skquad.io` install from
`charts/skquad/crds` before everything else. Squad and agent resources are
created through the API/UI, **not by hand**.

## 2. Cluster prerequisites

Every flavor needs the same four capabilities:

1. **A default StorageClass** that dynamically provisions PersistentVolumeClaims.
   The chart creates PVCs for:
   - PostgreSQL (`postgres.storage.size`, default `10Gi`);
   - each agent workspace, created by the operator at runtime
     (`apiServer.defaultAgentStorageSize` = `2Gi`, capped by
     `apiServer.maxAgentStorageSize` = `10Gi`; `apiServer.storageClass: ""`
     means "use the cluster default" — never tenant-selectable);
   - step-ca CA storage when `terminalService.enabled` (1 Gi).
2. **A CNI that enforces NetworkPolicy.** This is not optional in practice:
   every agent pod starts with a `netpol-guard` init-container that refuses
   to launch until egress enforcement is *confirmed* (N consecutive blocked
   canary probes). If your CNI does not enforce NetworkPolicy, the canary
   stays reachable and **agent pods fail closed** (init container exits 1
   after `agentNetpolGuard.maxWaitSeconds`, default 30 s). Calico, Cilium,
   and OVN-Kubernetes enforce NetworkPolicy; **plain Flannel does not
   implement it** — on k3s with the default Flannel CNI, either switch to
   a policy-enforcing CNI (Cilium/Calico) or set
   `agentNetpolGuard.enabled: false` (weakens the birth-race protection;
   see the TG-9 drill findings in [security-threat-model.md](security-threat-model.md)).
   TODO: verify the exact guard-configuration trade-off with the team before
   disabling it on any shared cluster.
3. **LLM provider credentials.** The default LiteLLM `model_list` is empty
   (`llmGateway.config`). Before agents can do model-backed work you must
   register at least one AI provider + model with real credentials
   (API keys stored in Kubernetes Secrets). See
   [llm-gateway.md](llm-gateway.md) and the chart README.
4. **Ingress + TLS** for anything beyond a laptop. The chart ships two
   routing options (pick one):
   - `ingress.*` — a standard Kubernetes `Ingress` (`/api` → API server,
     `/` → web), works with any IngressClass;
   - `ingressRoute.*` — a Traefik `IngressRoute` (`entryPoints: [web]`).

### Sizing

Sum of default pod *requests* for the control plane (with bundled Postgres):
≈ **2 vCPU / 3 GiB RAM**, before any squad workload. Practical minimums:

- **Laptop/demo:** one node (or single-node k3s/kind) with 4 vCPU / 8 GB.
- **Team:** 2–3 worker nodes, 4 vCPU / 8 GB each; control-plane components
  spread across nodes (anti-affinity is not chart-enforced — see
  `nodeSelector`/`tolerations` on each component).
- **Agent workloads:** budget per running agent pod on top (they scale to
  zero when idle, `agent.idleTimeout` default 15 min).
- **Embedder GPU (optional):** any node exposing `nvidia.com/gpu`,
  `amd.com/gpu`, or `gpu.intel.com/i915`. No GPU → automatic CPU fallback
  (slower embeddings, still functional). The embedder requests 1 CPU and
  1.5 GiB, but used about 3.6 GiB on CPU in testing (limit 5 GiB).

### Images

Release images are public GHCR images:
`ghcr.io/rossbrigoli/skquad-{api-server,operator,llm-gateway,tool-gateway,agent-runtime,web,embedder,browser-service,browser-proxy,http-proxy,terminal-service}`,
tagged `major.minor.build` (e.g. `0.1.299`) — see
[versioning.md](versioning.md). Override `image.*.repository`/`image.*.tag`
for private mirrors or `sha-<digest>` pinning.

### Sandboxed agent runtime (optional)

Agent pods run hardened, but they share the node's kernel: a kernel exploit
from an agent's shell reaches the node. If you want a second boundary, run
agent pods under a sandboxed container runtime: [gVisor](https://gvisor.dev)
(a user-space kernel, `runsc`) or [Kata Containers](https://katacontainers.io)
(a lightweight VM per pod). This is off by default and nothing else in the
install depends on it.

1. **Install the runtime on the nodes that will run agent pods**, following
   the project's own containerd guide. Kata needs hardware virtualization
   (KVM) on those nodes; on cloud VMs that means nested virtualization.
   gVisor does not.
2. **Register it with containerd.** On k3s, do not edit `config.toml`
   (k3s rewrites it): add a template next to it,
   `/var/lib/rancher/k3s/agent/etc/containerd/config.toml.tmpl` (k3s
   releases with containerd 2.x read `config-v3.toml.tmpl`), that starts
   with `{{ template "base" . }}` and appends the runtime. For gVisor on
   containerd 1.x:

   ```toml
   {{ template "base" . }}

   [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc]
     runtime_type = "io.containerd.runsc.v1"
   ```

   On containerd 2.x the table is
   `[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc]`.
   Restart k3s (`k3s` or `k3s-agent`) after. See the k3s docs, "Configuring
   containerd". Kata's `kata-deploy` sets up containerd and its
   RuntimeClasses for you; check that it supports your k3s version. On
   other distributions use the containerd config path they document.
3. **Create the RuntimeClass.** The `handler` must match the runtime name in
   the containerd config:

   ```yaml
   apiVersion: node.k8s.io/v1
   kind: RuntimeClass
   metadata:
     name: gvisor
   handler: runsc
   # Count the sandbox's own memory and CPU against quotas and scheduling.
   # Measure your own; gVisor needs tens of MiB, Kata more (its VM).
   overhead:
     podFixed:
       memory: 64Mi
       cpu: 50m
   # Only if the runtime is not on every node:
   # scheduling:
   #   nodeSelector:
   #     sandbox-runtime: gvisor
   ```

4. **Check it** with a throwaway pod before pointing agents at it:

   ```bash
   kubectl run rc-test --rm -it --restart=Never --image=busybox \
     --overrides='{"spec":{"runtimeClassName":"gvisor"}}' -- dmesg
   ```

   Under gVisor `dmesg` prints gVisor's own boot lines, not the host's.
5. **Turn it on:** `agent.runtimeClassName: gvisor` in your values
   (and optionally `browserService.perAgent.runtimeClassName` for per-agent
   browser pods). Every running agent pod restarts once. See the
   [chart README](../charts/skquad/README.md#sandboxed-agent-runtime-s-419)
   for the values and
   [deployment-operator.md](deployment-operator.md#91-sandboxed-runtimeclass-s-419)
   for what behaves differently inside the sandbox.

If the RuntimeClass does not exist, or its `scheduling.nodeSelector`
matches no node, agent pods cannot start and the ReplicaSet (or pod) shows
why. Running agents stop at once and do not come back. Idle agents
(scaled to zero) keep showing Ready (`ScaledToZero`) until they are woken,
so after turning it on, give one agent a task and check
`kubectl -n <squad-ns> get pods -l skquad.io/agent-id` reaches `Running`.
Clearing the value puts agents back on the default runtime.

## 3. Generic install (any flavor)

```bash
git clone https://github.com/rossbrigoli/skquad && cd skquad

# Review first:
helm lint charts/skquad -f my-values.yaml

# Dev-grade install (NOT for exposed environments):
helm upgrade --install skquad charts/skquad \
  --namespace skquad-system --create-namespace --set namespace.create=false \
  -f my-values.yaml

kubectl -n skquad-system rollout status deployment/skquad-api-server
kubectl -n skquad-system get pods
```

Verify the API:

```bash
kubectl -n skquad-system port-forward service/skquad-api-server 8080:80
curl --fail http://127.0.0.1:8080/healthz
```

`my-values.yaml` must at least provide two values that have no default, or the
render fails:

- the shared CP->gateway internal token, whenever `toolGateway.enabled` (the
  default): `toolGateway.internalToken` or `toolGateway.internalTokenSecret.name`;
- `apiServer.authMode`: `oidc`, or `dev` for a development install only. `dev`
  means no login, so every caller is a platform admin; the chart also requires
  `apiServer.devAuth.acknowledgeInsecure: true` for it. Dev mode serves only
  loopback callers (a `kubectl port-forward` to the api-server; a web app run
  locally with `next dev` and `SKQUAD_API_BASE_URL` set calls the API through
  it) unless `apiServer.devAuth.allowRemote: true`. With `allowRemote: true`,
  any pod that can reach the API, agent pods included, can send no
  credentials and get platform admin, so do not run untrusted agents or
  prompts on such an install. The render fails when `allowRemote` is combined
  with the chart's `ingress.enabled` or `ingressRoute.enabled` (S-394): an
  ingress needs `oidc`. See
  [Authentication mode](../charts/skquad/README.md#authentication-mode).

For a dev install, inline values are enough:

```yaml
toolGateway:
  internalToken: "<output of: openssl rand -hex 32>"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true
```

Then reach it over loopback:

```bash
kubectl -n skquad-system port-forward service/skquad-api-server 8080:80 &
cd web && npm ci && SKQUAD_API_BASE_URL=http://127.0.0.1:8080/api/v1 npm run dev -- -H 127.0.0.1
# open http://localhost:3000
```

`next dev` forwards `/api/v1` to the forwarded API, which sees a loopback
caller. Anyone who can reach the dev server is therefore a platform admin:
keep `-H 127.0.0.1` so it listens on your machine only.

Generate the token once and keep it: the control plane and the tool gateway
read the same Secret at startup, so changing it needs a restart of both.

Upgrading an install that relied on the old `authMode: dev` default: the
upgrade now fails with `apiServer.authMode is required` until you set the mode
explicitly, as above or as `oidc`.

The chart's other defaults are **development defaults**: a bundled Postgres
with a well-known password and a development LiteLLM master key. For any
non-local deployment you must at minimum:

- `apiServer.authMode: oidc` + `apiServer.oidc.{issuer,audience,adminGroups}`
  and `web.oidc.{enabled,clientId,redirectUrl}` (client secret in the
  Secret named by `web.oidc.secretName`, key `client-secret`, and the
  session cookie key in the same Secret, key `session-keys`: see
  [operator-runbook.md, Web Session Key](operator-runbook.md#web-session-key-s-405));
- `postgres.existingSecret` + `apiServer.databaseUrlSecret.name` pointing at
  externally managed credentials (SealedSecret/SOPS/ESO), or bring your own
  PostgreSQL and set `postgres.enabled: false` with
  `apiServer.databaseUrlSecret`;
- `llmGateway.masterKeySecret.name` (don't ship the default master key);
- `toolGateway.internalTokenSecret.name` for the CP↔gateway internal token
  (required: the render fails if neither it nor `toolGateway.internalToken`
  is set). The CP sends it to the gateway's MCP enumerate endpoint, its
  only use; the gateway authenticates to the CP with its projected
  ServiceAccount token instead (ADR-0021). The Secret must exist before the
  pods start, and both must be restarted after it changes;
- `apiServer.metrics.allowedNamespaces` (default `["monitoring"]`) if your
  Prometheus runs in another namespace: the api-server ingress
  NetworkPolicy opens the metrics port only to these namespaces;
- `toolGateway.internalServiceEgress` for any in-cluster REST/MCP resources
  the gateway must reach (empty by default);
- `breakGlass.allowedCIDRs` if you enable break-glass. There is no default,
  and enabling break-glass without it fails the render.
- ingress with TLS.

Without `apiServer.oidc.adminGroups` every OIDC user lands as a plain user
and **nobody can reach the admin UI** — bind your IdP group(s) to
`platform_admin` explicitly.

The sections below cover what changes per flavor.

---

## 4. k3s (and kind)

k3s is the reference environment for this project (development and CI run
on k3s), so chart defaults are pre-matched to it: pod CIDR `10.42.0.0/16`
and service CIDR `10.43.0.0/16` are already the
`toolGateway.clusterCIDRs` defaults.

**Storage:** k3s ships the `local-path` StorageClass — fine for single-node
and dev. For multi-node production-grade persistence use Longhorn,
Ceph-CSI, or an NFS/static provisioner and make it the default class (or
set `apiServer.storageClass` and `postgres.storage` accordingly).

**Ingress:** use the bundled Traefik via the chart's IngressRoute support:

```yaml
ingressRoute:
  enabled: true
  entryPoints: [websecure]   # web for plain HTTP only
```

Point DNS at your Traefik node/LB and terminate TLS with Traefik
certificates (or put cert-manager + Traefik provider in front).

**GPU (optional):** install the NVIDIA device plugin (with the container
toolkit) or AMD's GPU operator so nodes advertise `nvidia.com/gpu` /
`amd.com/gpu`. The embedder binds automatically. For NVIDIA set
`embedder.images.cuda` to the `-cuda` build (the default Vulkan image has
no NVIDIA proprietary ICD and silently CPU-falls back). For AMD hosts add
device mounts:

```yaml
embedder:
  gpu:
    mode: auto
    devicePaths: ["/dev/dri", "/dev/kfd"]
```

**kind (laptop):** default kindnet enforces NetworkPolicy, and the
`standard` StorageClass works out of the box. The chart's CIDR defaults
are k3s's, not kind's, so set `toolGateway.clusterCIDRs` to kind's ranges
(pod `10.244.0.0/16`, service `10.96.0.0/16`, unless your kind config sets
`networking.podSubnet` / `serviceSubnet`). Otherwise the fence canary,
which is on by default, reads `REACHABLE` and the tool gateway stays
`NotReady` (every tool call returns `503 boundary_unconfirmed`). The same
applies to minikube and any other cluster whose ranges differ from k3s.

```yaml
# my-values.yaml (kind), next to the internal token from §3
toolGateway:
  clusterCIDRs:
    - 10.244.0.0/16
    - 10.96.0.0/16
```

Create the cluster with a port mapping if you want ingress instead of
port-forward:

```yaml
# kind-config.yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: 80
        hostPort: 8080
```

Then `helm upgrade --install skquad charts/skquad -n skquad-system
--create-namespace --set namespace.create=false -f my-values.yaml` (with the internal token and auth mode from §3) and open `http://localhost:8080` through an Ingress
with `ingress.className: kind`. An ingress needs `apiServer.authMode: oidc`: in dev mode the API serves loopback callers only, and the chart refuses `apiServer.devAuth.allowRemote` with its own ingress (S-394). For a dev install on kind, use the port-forward and local web app from §3 instead.

## 5. Vanilla Kubernetes (kubeadm)

kubeadm clusters give you no defaults for storage or ingress — you bring both:

1. **StorageClass.** Options: Longhorn, rook-Ceph (`ceph-block` style),
   NFS subdir external provisioner, or local-static. Mark it default so the
   chart's `storageClassName: ""` omission picks it up:

   ```bash
   kubectl patch storageclass <your-class> \
     -p '{"metadata":{"annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}'
   ```

2. **Ingress.** ingress-nginx (DaemonSet behind a MetalLB pool or
   hostNetwork) is the common choice:

   ```yaml
   ingress:
     enabled: true
     className: nginx
     hosts:
       - host: skquad.example.com
         paths:
           - { path: /api, pathType: Prefix, service: apiServer }
           - { path: /,    pathType: Prefix, service: web }
     tls:
       - secretName: skquad-tls     # manage via cert-manager + Let's Encrypt
         hosts: [skquad.example.com]
   ```

3. **CIDRs.** kubeadm CNI CIDRs vary (Calico `192.168.0.0/16` +
   `10.96.0.0/12`, Cilium `10.244.0.0/16` + `10.96.0.0/12`, …).
   **Set `toolGateway.clusterCIDRs` to your actual pod+service CIDRs** —
   the chart defaults are k3s values and the gateway's egress fence is only
   correct if these match your cluster.

4. **OIDC.** Any IdP with `.well-known/openid-configuration` (Dex,
   Keycloak, Authservice…) works: set `apiServer.oidc.{issuer,audience}` +
   `adminGroups` (IdP groups → `platform_admin`) and the `web.oidc.*`
   block with a real `redirectUrl`
   (`https://skquad.example.com/...` per your IdP's redirect registration).

5. **GPU (optional):** nvidia device plugin DaemonSet (+ container
   runtime), or AMD GPU operator; same embedder notes as k3s.

## 6. Amazon EKS

- **Storage:** install the **EBS CSI driver** (add-on or helm) and make
  `gp3` the default StorageClass — without the CSI driver the Postgres PVC
  stays `Pending` forever. gp2 won't auto-provision on newer clusters.
- **Ingress:** two supported shapes:
  - **ALB Ingress Controller**: `ingress.className: alb`; the ALB Ingress
    in the chart routes `/api` and `/` to different services — model that
    as the two paths already templated, with an `IngressClass` referencing
    your `AlbConfig`. TLS terminates on the ALB via an **ACM certificate**
    (annotate per the ALB docs); set `web.publicBaseUrl` to the ALB DNS name.
  - **ingress-nginx behind an NLB**: classic, works like the vanilla
    section; pair with cert-manager for TLS.
- **CIDRs:** EKS pod CIDRs come from your VPC/subnet plan (VPC-CNI: pods
  get VPC IPs). Set `toolGateway.clusterCIDRs` to the VPC ranges that
  must be unreachable from governed egress (pods + services + anything
  private). The k3s defaults are wrong here — review explicitly.
- **OIDC:** use your corporate IdP (Entra ID, Okta, Cognito federation).
  EKS's own IAM OIDC provider is for the cluster, not for skquad user
  login — skquad needs a normal OIDC client/issuer pair per §3.
- **GPU:** EKS-optimized NVIDIA AMI or a GPU node pool + nvidia device
  plugin; set `embedder.images.cuda` to the `-cuda` embedder build. AMD
  MI-series: amd gpu operator, `devicePaths: [/dev/dri, /dev/kfd]`.
- **IRSA note:** the control plane itself needs no AWS credentials; only
  your storage/ingress add-ons do.

## 7. Azure AKS

- **Storage:** AKS ships Azure managed-disk CSI by default
  (`managed-premium` / `standardssd-lrs`). Ensure a default StorageClass
  exists; for cheaper dev disks use `managed-csi` standard SKU. Note
  minimum disk size is 32 GiB on managed disks — bump
  `postgres.storage.size` accordingly or use Azure Files NFS for small
  non-prod installs.
- **Ingress:** AGIC (Application Gateway Ingress Connector) or
  ingress-nginx behind a Standard LB. With AGIC, path rules
  `/api` → `skquad-api-server`, `/` → `skquad-web` map onto your
  Application Gateway's routing rules; TLS on the App Gateway (Key Vault
  cert). With ingress-nginx + cert-manager, same as vanilla.
- **OIDC:** Entra ID works as the user IdP: issuer
  `https://login.microsoftonline.com/<tenant>/v2.0`, client id/secret for
  the `skquad` app registration, `adminGroups` = Entra object IDs of your
  admin groups (Entra puts object IDs in the `groups` claim).
- **CIDRs:** AKS pod/service CIDRs depend on your kubenet vs Azure-CNI
  plan — set `toolGateway.clusterCIDRs` to match.
- **GPU:** AKS GPU node pools (NC/ND series) with the nvidia device
  plugin addon; set `embedder.images.cuda`.

## 8. OpenShift 4

OpenShift works, but its security model needs explicit attention:

- **SCC / UIDs.** The chart runs everything `runAsNonRoot` with
  `readOnlyRootFilesystem` and seccomp `RuntimeDefault`, which satisfies
  the `restricted` SCC **except** that two containers pin fixed UIDs
  (`web` = 65532, `embedder` = 1000). Under `restricted`, a fixed
  `runAsUser` must fall inside the namespace's allocated UID range or the
  pod is rejected. Options:
  1. set the namespace range to include those UIDs, or
  2. override `web.podSecurityContext.runAsUser` /
     `embedder.securityContext.runAsUser` to UIDs inside your namespace's
     range (`oc describe namespace skquad-system | grep openshift.io/sa.scc`), or
  3. grant `anyuid` SCC to the service accounts (weakest — dev only).
  TODO: verify per-release UID-range interplay against your cluster; the
  chart does not currently template OpenShift-specific SCC objects.
- **Routes/Ingress.** OpenShift's ingress operator reconciles standard
  `Ingress` objects into Routes. `ingress.enabled: true` with
  `className: openshift-default` (or omit for the cluster default class)
  and `tls:` with a Secret (cert-manager `openshift` route reconciler or
  manual). Edge termination on the router; set `web.publicBaseUrl` to the
  route hostname so redirects match.
- **CIDRs.** OpenShift defaults: pod network `10.128.0.0/14`, services
  `172.30.0.0/16` (verify with `oc get network-attachment-definitions`
  / `oc get clusternetwork`). Set `toolGateway.clusterCIDRs` accordingly
  — the k3s defaults are wrong for OpenShift.
- **Storage.** Use ODF/Ceph block, NFS-NFS CSI, or local-block as the
  default StorageClass. The bundled Postgres PVC works unchanged once a
  default class exists.
- **OIDC.** OpenShift itself can be the IdP: use the cluster OAuth server
  issuer (`https://api.<cluster>:6443`, client `openshift`-style
  registration or a dedicated `skquad` OAuthClient) with groups claims
  mapped into `apiServer.oidc.adminGroups` (e.g. an OpenShift group).
  Alternatively bring Keycloak/Entra as with other flavors.
- **GPU.** The OpenShift GPU Operator (NVIDIA) or AMD GPU operator
  advertise resources; the embedder's `/dev/dri`/`/dev/kfd` device
  mounts may require the GPU operator's security profiles or a tailored
  SCC — TODO: verify on your cluster. CPU fallback always works.
- **NetworkPolicy.** OVN-K enforces policies, so the agent `netpol-guard`
  confirms normally.

## 9. After install

1. **Health:** `curl /healthz` on the API (port-forward or via ingress).
2. **Log in.** Dev mode: the UI works with the fixed dev admin principal.
   OIDC mode: `web.oidc.enabled: true` gives authorization-code + PKCE
   login.
3. **Register an AI provider** (Settings → AI Providers) with a provider
   API key so agents get model access; the gateway provisions
   agent-scoped virtual keys from there.
4. **Create a squad + agent + task** in the UI and watch the operator
   materialize the squad namespace and agent deployment
   (`kubectl get squads,agents -A`).
5. **Verify governed egress** if you enabled the tool gateway: agent pods
   should start only after `netpol-guard` confirms enforcement — check
   `kubectl logs <agent-pod> -c netpol-guard`.

## 10. Upgrades, rollback, uninstall

- **Upgrade:** bump image tags (semantic release tags from the
  [releases workflow](ci-cd.md)) and re-run
  `helm upgrade --install`. If `embedder.backfillOnUpgrade=true`, a
  post-upgrade Job re-embeds memory rows whose model changed
  (idempotent).
- **Rollback:** `helm rollback skquad <revision> -n skquad-system`.
  Database migrations run forward-only at API startup — don't roll the
  chart back across incompatible schema revisions without checking
  [data-model.md](data-model.md) migrations.
- **Uninstall:** `helm uninstall skquad -n skquad-system` removes the
  control plane; CRDs and per-squad namespaces' data persist by design.
  Remove CRDs (`kubectl delete -f charts/skquad/crds`) only when you're
  done with all squads/agents.

## 11. Troubleshooting

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| Agent pods CrashLoop, `netpol-guard: canary REACHED` | CNI doesn't enforce NetworkPolicy (or egress to the canary is unexpectedly allowed) | Use a policy-enforcing CNI; or point `agentNetpolGuard.canaryUrl` at a destination that is truly unreachable from your agent network |
| Postgres PVC `Pending` | No default StorageClass / missing CSI driver | Install + default the flavor's storage class (§4–§8) |
| Admin UI unreachable after OIDC install | `apiServer.oidc.adminGroups` not set — everyone lands as plain user | Bind your IdP admin group(s) |
| Login redirect mismatch | `web.oidc.redirectUrl` / `web.publicBaseUrl` don't match IdP registration | Align both with the public origin |
| Embedder `Pending` with `gpu: force` | No node advertises the GPU resource | `mode: auto` (CPU fallback) or add a GPU node |
| Tool gateway 502s / wrong fence | `toolGateway.clusterCIDRs` don't match the cluster's real pod/service CIDRs | Set them to your cluster's ranges. The default fence canary (`toolGateway.fenceCanary.enabled`) catches a missing **pod**-CIDR exclusion (the canary reads `REACHABLE`); the service-CIDR entries are still not exercised. With the fence canary off, the API Service canary does not catch this: it proves NetworkPolicy enforcement on the canary path only |
| Tool gateway stays `NotReady`; `/readyz` says "network boundary fence not confirmed" and `/internal/verify-boundary` shows `canary ... REACHABLE` | (1) The CNI doesn't enforce NetworkPolicy. (2) On a managed cluster (GKE, AKS, EKS) the API server endpoint behind `kubernetes.default.svc` listens on 443 at an address outside the cluster CIDRs, so the gateway's `0.0.0.0/0:443` rule legitimately admits the API Service canary (used when `toolGateway.fenceCanary.enabled: false`). (3) The gateway egress policy admits the canary for another reason (S-364 probe verifier) | (1) Use a policy-enforcing CNI. (2) Do **not** switch to `static`: with a gateway image from S-364 step 1 or later, keep `toolGateway.fenceCanary.enabled: true` (the default) and leave `toolGateway.boundaryCanary` empty (a non-empty value overrides the fence canary). On an older image, set `toolGateway.boundaryCanary` to an in-cluster Service that has live endpoints, listens on 80 or 443 and is not an allowed gateway peer (not CP, DNS, the browser service or an `internalServiceEgress` entry). (3) Check `toolGateway.clusterCIDRs`. Only if NetworkPolicy truly isn't available, set `toolGateway.boundaryVerifier: static` and accept that the fence is unverified |
| `/internal/verify-boundary` shows `blocked (refused)` rather than `blocked (timeout)` | Normal: CNIs that REJECT (kube-router, e.g. k3s) give `refused`, CNIs that DROP give `timeout` | Nothing to fix. Expect `blocked (refused)` or `blocked (timeout)`, depending on the CNI, with `blocked streak 3/3` once ready |
| Tool gateway briefly `NotReady` at pod start, the note shows `REACHABLE` then `blocked` | Startup race: the canary can be reachable for a moment before the CNI programs the gateway NetworkPolicy for the new pod (observed on the lab: about 2s) | Nothing to fix. The pod needs 3 consecutive blocked dials, so it stays NotReady until the policy lands |
| Custom `toolGateway.boundaryCanary` reads `blocked (refused)` even on a cluster without NetworkPolicy enforcement | The canary is a Service with **no endpoints**: kube-proxy REJECTs it, which the probe counts as blocked | Point the canary at a Service with live endpoints that the gateway policy blocks, or use `toolGateway.fenceCanary` (headless: no REJECT path) |
| Tool gateway `NotReady`, note says `inconclusive (dns: ...)` or `inconclusive for 40s (last error: ...), longer than 32s; fence unconfirmed` | The canary name doesn't resolve from the gateway pod, or another dial error keeps the probe from reaching a conclusion. A confirmed fence is trusted for at most 3 intervals + the dial timeout (32s by default) without a conclusive result | With `toolGateway.fenceCanary.enabled`: check the fence-canary pods (next row). Otherwise fix DNS from the gateway pod, or point `toolGateway.boundaryCanary` at a resolvable host:port that the gateway policy blocks, e.g. the API Service ClusterIP `10.43.0.1:443` |
| With `toolGateway.fenceCanary.enabled`: tool calls fail with `503 boundary_unconfirmed`, gateway `NotReady`, and `/internal/verify-boundary` says `canary <release>-fence-canary.<ns>.svc:80: inconclusive (dns: ...)` (or `... inconclusive for 40s ...; fence unconfirmed`) | No fence-canary pod is Ready: its headless Service has DNS records only for Ready pods, so the probe cannot conclude and, after 32s, the fence reads as unconfirmed | `kubectl -n <ns> get pods -l app.kubernetes.io/component=fence-canary` and fix why they are not Ready (scheduling, image, eviction). Keep `toolGateway.fenceCanary.replicas` at 2 or more; consider `toolGateway.fenceCanary.priorityClassName` |
| Tool calls fail with `503 boundary_unconfirmed` | The gateway's egress fence is not confirmed (same cause as the `NotReady` rows above). Every tool dispatch route is gated, including kept-alive and direct-to-pod connections | See `/internal/verify-boundary` for the reason and fix the fence or canary as above |
| Managed cluster (EKS/GKE/AKS…): tool gateway never Ready, `canary kubernetes.default.svc:443: REACHABLE` | The API server listens on 443 outside the cluster CIDRs, which the gateway's public 80/443 rule legitimately admits; the API Service is the wrong canary there. The gateway probes it only when `toolGateway.fenceCanary.enabled: false` or `toolGateway.boundaryCanary` names it | With a gateway image from S-364 step 1 or later, set `toolGateway.fenceCanary.enabled: true` (the default) and leave `toolGateway.boundaryCanary` empty |
| With `toolGateway.fenceCanary.enabled`: gateway `NotReady`, `canary <release>-fence-canary.<ns>.svc:80` (or `:443`) `REACHABLE` | `toolGateway.clusterCIDRs` doesn't cover the real pod CIDR, so the `0.0.0.0/0:80,443` rule reaches in-cluster pods (or the CNI doesn't enforce NetworkPolicy). The fence canary detects this; the API Service canary could not | Set `toolGateway.clusterCIDRs` to the cluster's real pod and service CIDRs. To check your values before upgrading: `EXTRA_VALUES=my-values.yaml scripts/check_fence_canary_template.sh` |
| `/internal/verify-boundary` names a canary other than `<release>-fence-canary.<ns>.svc`, and no fence-canary pods run, although `toolGateway.fenceCanary.enabled` is on | A non-empty `toolGateway.boundaryCanary` always wins over the fence canary (e.g. an old values file that pinned `kubernetes.default.svc:443`), and the chart then does not render the canary | Remove `toolGateway.boundaryCanary` to use the fence canary, or keep the custom canary. (Chart versions from S-364 step 1 failed the render with `toolGateway.boundaryCanary overrides the fence canary` instead) |
| Gateway CrashLoop after a chart upgrade (the fence canary is on by default) or after enabling `fenceCanary`: `SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY must be host:port`; or fence-canary pod `StartError` (`skquad-fence-canary` not found) | The gateway image predates S-364 step 1 (no list support, no canary binary); the canary runs the same `image.toolGateway` | Upgrade `image.toolGateway.tag`. Until then set `toolGateway.fenceCanary.enabled: false` (API Service canary) |
| `helm template`/`upgrade` fails: `apiServer.authMode is required` | The chart has no default auth mode since S-361 (it used to default to `dev`) | Set `apiServer.authMode: oidc` (with `apiServer.oidc.*`), or `dev` with `apiServer.devAuth.acknowledgeInsecure: true` on a development install |
| `helm template`/`upgrade` fails: `apiServer.authMode=dev makes every caller of the API a platform admin` | `authMode: dev` without the acknowledgement | Add `apiServer.devAuth.acknowledgeInsecure: true` (development only), or use `oidc` |
| api-server exits at start: `load config: refusing to start ... SKQUAD_AUTH_MODE is required` | `SKQUAD_AUTH_MODE` unset or invalid (for example set through `apiServer.extraEnv`) | Set `apiServer.authMode` in the chart values; do not override `SKQUAD_AUTH_MODE` by hand |
| Dev install: the UI or API answers `401 dev_auth_loopback_only` | Dev mode serves only loopback callers; the in-cluster web app and an ingress are remote | Use `kubectl port-forward` to the api-server and run the web app locally with `SKQUAD_API_BASE_URL=http://127.0.0.1:8080/api/v1 npm run dev -- -H 127.0.0.1` (§3). `apiServer.devAuth.allowRemote: true` serves other pods too, for deliberate in-cluster development only |
| `helm template`/`upgrade` fails: `apiServer.devAuth.allowRemote=true cannot be combined with ingress.enabled or ingressRoute.enabled` | Dev mode with remote callers behind the chart's ingress would make anyone who reaches the ingress a platform admin (S-394) | Drop `allowRemote` and use `kubectl port-forward`, or switch to `apiServer.authMode: oidc` |
| Web image optimizer EACCES | `fsGroup` override removed | Keep `web.podSecurityContext.fsGroup: 65532` |

---

See also: [identity & security design](identity-security.md) ·
[operator runbook](operator-runbook.md) ·
[agent storage ops](agent-storage-ops.md) ·
[chart README](../charts/skquad/README.md)
