<div align="center">


   <img src="docs/images/logo/skquad-banner.png" style="width: 50%; height: auto;" alt="skquad">                                         
<br />
  <div>
    <a href="https://github.com/rossbrigoli/skquad/actions/workflows/ci.yml">
      <img src="https://github.com/rossbrigoli/skquad/actions/workflows/ci.yml/badge.svg" alt="CI">
    </a>
    <a href="https://github.com/rossbrigoli/skquad/actions/workflows/images.yml">
      <img src="https://github.com/rossbrigoli/skquad/actions/workflows/images.yml/badge.svg" alt="Images">
    </a>
    <a href="https://github.com/rossbrigoli/skquad/blob/main/LICENSE">
      <img src="https://img.shields.io/badge/License-Apache%202.0-brightgreen.svg?style=flat" alt="License: Apache 2.0">
    </a>
    <img src="https://img.shields.io/badge/Status-Early%20vertical%20slice-yellow?style=flat" alt="Status: early vertical slice">
  </div>
  <br />
</div>

Skquad is a Kubernetes-native control plane for building and operating governed squads of autonomous AI agents. 
It's designed with enterprise use case in mind where full observability, audit logging, identity and access controls are first class citizens.

Skquad models agent collaboration as squads, agents, Kanban tasks, messages,
resource grants, and task-scoped memory. It combines a Go control-plane API, a
Kubernetes operator, a Python agent runtime, and a central LiteLLM gateway so
that agent identity, permissions, model access, and lifecycle remain under
platform control.

> [!IMPORTANT]
> skquad is an early-stage project with a working vertical slice; it is not yet
> production-ready. See [Current status](#current-status) before deploying it.

## How it works

skquad separates management concerns from agentic AI workloads:

- The **control plane** runs the API server, LiteLLM gateway, web
  application, and Kubernetes operator in `skquad-system` namespace.
- The **data plane** runs each squad in its own Kubernetes namespace. Agent
  Deployments wake up for assigned work and scale back to zero after becoming
  idle.

```text
Clients ───────► Control-plane API
                      │
                      └── durable outbox ─► Squad and Agent CRs
                                                   │
                                               Operator
                                                   │
                                      per-squad namespaces and agent pods

Agent runtime ── tasks, messages, context ─────► Control-plane API
              └─ model requests ───────────────► LiteLLM gateway ─► providers
```

The control plane is the source of truth. Kubernetes custom resources are
derived execution state reconciled by the operator; agent runtimes do not
receive direct database access or provider credentials.

Read the [architecture overview](docs/ARCHITECTURE.md) and the
[runtime architecture ADR](docs/adr/0001-agent-runtime.md) for the design in
detail.

## Core concepts

| Concept | Meaning |
| --- | --- |
| **Squad** | A user-owned team of agents with a mission and operating model. Each squad is isolated in its own Kubernetes namespace. |
| **Agent** | A squad member with an independent runtime, identity, credentials, permissions, and bounded task context. |
| **Board and task** | Each squad has a Kanban board. Tasks are the durable unit of work assigned to agents. |
| **Resource registry** | The catalog of LLM providers, skills, tools, APIs, knowledge sources, and project workspaces available to the platform. |
| **Permission** | An explicit grant connecting an agent to a registry resource. |
| **Access grant** | Permission for another user to interact with a squad or one of its agents. |

## Components

| Component | Technology | Responsibility |
| --- | --- | --- |
| [`control-plane/`](control-plane/) | Go | REST API, human and agent authentication, domain state, authorization, audit events, and Kubernetes outbox. |
| [`operator/`](operator/) | Go, controller-runtime | Reconciles `Squad` and `Agent` resources into namespaces, workloads, and scale-to-zero lifecycle. |
| [`agent-runtime/`](agent-runtime/) | Python, FastAPI | Claims tasks, assembles context, loads granted plugins, calls models, drains messages, and reports outcomes. |
| [`llm-gateway/`](llm-gateway/) | LiteLLM | Central model proxy and per-agent virtual-key boundary. |
| [`web/`](web/) | Next.js | User interface with an authenticated shell plus squad, agent, task, registry, grant, admin, identity, and chat workflows. |
| [`embedder/`](embedder/) | llama.cpp (llama-server) | Embedding service for agent-memory RAG: Qwen3-Embedding-0.6B, OpenAI-compatible `/v1/embeddings`, CUDA/Vulkan/CPU runtime variants (see [embedder README](embedder/README.md), [ADR-0013](docs/adr/0013-embedder-runtime-selection.md)). |
| [`charts/skquad/`](charts/skquad/) | Helm | Installs the control plane, CRDs, operator, gateway, embedder, web app, and optional PostgreSQL. |

## Built-in Tools

Skquad ships three first-class platform tools (no external plugins required), available to agents when the platform admin enables them:

- **`exec`** — run terminal commands in the agent's environment.
- **`web_fetch`** — fetch a URL and extract readable content.
- **`web_search`** — web search (Brave/Perplexity backends).
- **`memory_search`** — semantic search over the agent's own stored memories (pgvector cosine ranking; query embedded through the gateway → embedder). See [embedder README §4](embedder/README.md).

Key properties:

- **Admin-only configuration.** Tools are enabled and policy-tuned exclusively by platform admins via the admin UI (backed by `GET/PATCH /api/v1/admin/tools`; every change is audit-logged). Agents read their effective config from `GET /api/v1/agents/me/tools` — never containing secrets.
- **Per-agent grants.** On top of the platform switch, squad owners grant built-ins per agent, by group (Files, Memory, Scheduling, Sessions, Kanban Board, Messaging, Subagents, Web, Shell). New agents get every group except Web and Shell. See [ADR-0023](docs/adr/0023-per-agent-builtin-tool-grants.md).
- **Kill switch.** The operator-level `SKQUAD_AGENT_BUILTIN_TOOLS_ENABLED` flag disables the whole built-in tools feature across the deployment, independent of per-tool config.
- **Search keys are control-plane-only.** Brave/Perplexity API keys live in the control plane and are used server-side; they are never sent to agents.
- All tools default to **disabled** until an admin turns them on.

See [ADR-0012: Built-in Platform Tools](docs/adr/0012-builtin-platform-tools.md) for the full contract.

## Getting Started

The fastest way to run skquad is a single-node cluster (k3s, kind, or
minikube) plus Helm. You need:

- **Kubernetes** — single node is fine for a demo; 4 vCPU / 8 GB RAM is a
  comfortable minimum. The CNI must enforce NetworkPolicy (all mainstream
  CNIs do; kind's default kindnet does).
- **Helm 3** and **kubectl** configured for the cluster.
- **A default StorageClass** (k3s `local-path` and kind `standard` work
  out of the box) — Postgres and per-agent workspace PVCs provision from it.
- **An LLM provider API key** (OpenAI, Anthropic, local vLLM, …) to add
  after install so agents can do model-backed work.
- **Optional GPU** for the memory-embedding service — auto-detected
  (NVIDIA/AMD/Intel); without a GPU the embedder runs on CPU.

```bash
git clone https://github.com/rossbrigoli/skquad && cd skquad

# One-time: the values the chart requires (the render fails without them);
# keep this file and reuse it on upgrades.
#  - the shared gateway<->CP internal token;
#  - the auth mode. dev means no login: every caller is a platform admin.
#    It needs the explicit acknowledgement, and allowRemote so the web app
#    can reach the API from its own pod. Development only.
cat > skquad-local-values.yaml <<EOF
toolGateway:
  internalToken: "$(openssl rand -hex 32)"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true
    allowRemote: true
EOF

helm upgrade --install skquad charts/skquad \
  --namespace skquad-system --create-namespace \
  -f skquad-local-values.yaml

kubectl -n skquad-system rollout status deployment/skquad-api-server
```

On kind, minikube or any cluster whose pod and service CIDRs are not k3s's
(`10.42.0.0/16`, `10.43.0.0/16`), also set `toolGateway.clusterCIDRs` in
`skquad-local-values.yaml` (kind: `10.244.0.0/16` and `10.96.0.0/16`).
Otherwise the tool gateway stays NotReady: its fence canary proves the
gateway cannot reach pod IPs, and with the wrong CIDRs it can. See
[installation §4](docs/installation.md#4-k3s-and-kind).

Open the UI (dev mode, no login):

```bash
kubectl -n skquad-system port-forward service/skquad-web 3000:80
# then open http://localhost:3000
```

From there: add an AI provider (Settings → AI Providers), create a squad
and an agent, file a task, and watch the operator wake the agent pod.

> [!WARNING]
> This install is development-grade: no human authentication
> (`authMode: dev` with remote callers allowed), a bundled Postgres with a
> known password, and a dev LiteLLM master key. With remote callers allowed,
> any pod that reaches the API, agent pods included, is a platform admin, so
> do not run untrusted agents or prompts on it. Before exposing skquad
> anywhere, configure OIDC (`apiServer.authMode: oidc`), externally managed
> secrets, your own database credentials, and TLS ingress. The chart has no
> default auth mode; see
> [Authentication mode](charts/skquad/README.md#authentication-mode).

For production-grade installs and per-flavor guides (**k3s, kubeadm,
EKS, AKS, OpenShift**) — storage classes, ingress/TLS, OIDC, GPU, CIDR
mapping, and gotchas — see the
[installation guide](docs/installation.md).

## Current status

The repository currently implements:

- squad, agent, board, task, access-grant, resource-registry, permission,
  messaging, audit, and metering-read APIs;
- explicit opt-in development authentication (loopback-only unless allowed;
  refuses requests that present agent credentials), OIDC token validation with IdP group →
  `platform_admin` binding (`apiServer.oidc.adminGroups`), a LAN/Tailscale-only
  break-glass admin login, and separate agent-service credentials;
- PostgreSQL persistence with a process-local in-memory option for API
  development and tests;
- durable outbox delivery of Squad and Agent custom-resource changes;
- operator reconciliation, deletion finalizers, workload wake-up, and
  idle scale-down;
- task claiming and completion, task-scoped context, bounded recent memory,
  lease-backed/fenced task execution, durable task-result summaries, inbox
  processing, and permission-filtered runtime plugins;
- LiteLLM gateway deployment and agent-scoped virtual-key provisioning;
- a tool gateway (`web`, `rest`, `mcp`, `git` drivers) with BYO per-agent
  credential custody, and browser-as-a-service in a quarantine namespace
  (TG-6, 0.1.269);
- risk-tiered grant approvals: owner Inbox, confirmation gates, standing
  grants, and a pre-effect grant-change linter (TG-8, 0.1.270); and
- Helm packaging plus CI validation and versioned container images.

Important gaps remain:

- the web application has initial squad, agent, task, registry, grant, admin,
  identity, and chat workflows, but rich detail views, charts, live updates,
  drag and drop, and guided onboarding are not complete;
- automatic memory embedding generation and durable artifact storage are planned;
- automatic task materialization for `delegate`/`handoff` messages is planned;
  and
- production ingress, TLS, external-database operations, and observability
  are not complete; network-policy hardening is in progress (the TG-9
  netpol-guard init-container and the egress except-list hotfix, PR #203,
  are not yet deployed — see
  [implementation status](docs/implementation-status.md)).

The detailed source-of-truth requirements are in
[`docs/REQUIREMENTS.md`](docs/REQUIREMENTS.md). The
[`implementation status ledger`](docs/implementation-status.md) reconciles the
design docs with what is implemented, what is in review, and what remains
deferred. Component READMEs describe the implemented slice and their next
steps.

## Development deployment

### Prerequisites

- a Kubernetes cluster and `kubectl` configured for it;
- Helm 3; and
- access to the container images configured in
  [`charts/skquad/values.yaml`](charts/skquad/values.yaml).

Install the development stack:

```bash
# One-time: the gateway<->CP internal token and an explicit dev auth mode
# (no login; every caller is a platform admin). The chart requires both;
# keep this file and reuse it on upgrades.
cat > skquad-local-values.yaml <<EOF
toolGateway:
  internalToken: "$(openssl rand -hex 32)"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true
    allowRemote: true
EOF

helm upgrade --install skquad charts/skquad \
  --namespace skquad-system \
  --create-namespace \
  -f skquad-local-values.yaml

kubectl --namespace skquad-system get pods
kubectl --namespace skquad-system rollout status deployment/skquad-api-server
```

Verify the API from another terminal:

```bash
kubectl --namespace skquad-system port-forward service/skquad-api-server 8080:80
curl --fail http://127.0.0.1:8080/healthz
```

This installation is suitable only for development. It enables a fixed
development admin identity for every caller, deploys an in-cluster PostgreSQL instance with a
development password, creates a development LiteLLM master key, and does not
enable ingress.

The default LiteLLM `model_list` is also empty. Before an agent can execute
model-backed work, configure at least one provider model and supply its
credentials through Kubernetes Secrets. The
[Helm chart guide](charts/skquad/README.md) covers provider configuration,
external secrets, image overrides, and production considerations.

## Local development

The toolchains currently used by CI are Go 1.26.8 (both Go modules declare
`go 1.26.8`; the earlier stdlib CVEs in the go1.26.0 toolchain are fixed as
of go1.26.6), Python 3.11, Node.js 20, and Helm 3.

Run the API without Kubernetes or PostgreSQL:

```bash
cd control-plane
go test ./...
SKQUAD_AUTH_MODE=dev SKQUAD_ADDR=127.0.0.1:8080 go run ./cmd/api
```

This starts the API in development-auth mode with process-local storage; all
data is lost when the process exits. `SKQUAD_AUTH_MODE` has no default: without
it the API refuses to start. Dev mode serves only loopback callers, so call it
on `127.0.0.1`. Set `SKQUAD_DATABASE_URL` for PostgreSQL,
or see the [control-plane guide](control-plane/README.md) for OIDC, Kubernetes,
runtime, and gateway configuration.

Run the main repository checks:

```bash
(cd control-plane && go vet ./... && go test ./...)
(cd operator && go vet ./... && go test ./...)
(cd agent-runtime && python -m pip install -e . && python -m unittest discover -s tests)
(cd web && npm ci && npm run build)
helm lint charts/skquad --set toolGateway.internalToken=dummy --set apiServer.authMode=oidc
helm template skquad charts/skquad --namespace skquad-system --include-crds --set toolGateway.internalToken=dummy --set apiServer.authMode=oidc >/dev/null
bash scripts/check_auth_mode_template.sh
python3 -m unittest discover -s tests/integration
```

The CI workflow also builds and smoke-tests the LiteLLM gateway container. See
the [CI/CD guide](docs/ci-cd.md) for image names, tags, and publishing behavior,
and the [testing strategy](docs/testing-strategy.md) for the integration smoke
suite and cluster-required checks.

## Documentation

| Area | Documents |
| --- | --- |
| Product scope | [Requirements](docs/REQUIREMENTS.md), [domain model](docs/domain-model.md) |
| System design | [Architecture](docs/ARCHITECTURE.md), [data model](docs/data-model.md), [API design](docs/api-design.md), [implementation status](docs/implementation-status.md), [ADRs](docs/adr/) |
| Agent execution | [Runtime](docs/agent-runtime.md), [task lifecycle](docs/kanban-task-lifecycle.md), [messaging](docs/collaboration-messaging.md), [plugins](docs/plugin-architecture.md) |
| Platform services | [LLM gateway](docs/llm-gateway.md), [tool gateway](docs/tool-gateway.md), [TG-6 browser service protocol](docs/tg6-browser-protocol.md), [TG-8 grant approvals spec](docs/tg8-grant-approvals-spec.md), [resource registry](docs/resource-registry.md), [operator and deployment](docs/deployment-operator.md), [operator runbook](docs/operator-runbook.md), [embedder / memory RAG](embedder/README.md) |
| Operations and security | [Identity and security](docs/identity-security.md), [threat model](docs/security-threat-model.md), [observability and metering](docs/observability-metering.md), [CI/CD](docs/ci-cd.md), [testing strategy](docs/testing-strategy.md) |
| Releases | [Versioning](docs/versioning.md) — `major.minor.build`, CI auto-increment, where the version is displayed |
| User experience | [Web application UX](docs/web-app-ux.md) |

## Security and production use

The security documentation describes the intended architecture as well as the
implemented controls; it should not be read as a certification of the current
release. At minimum, a non-development deployment must use OIDC, externally
managed secrets, a production PostgreSQL service, configured provider
credentials, TLS ingress, restrictive network policy, resource limits, and a
backup and monitoring strategy. Review the
[identity and security design](docs/identity-security.md),
[threat model](docs/security-threat-model.md), and
[chart guidance](charts/skquad/README.md) before exposing the system.

## License

Licensed under the [Apache License 2.0](LICENSE).
