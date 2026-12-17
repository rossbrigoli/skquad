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
  </div>
  <br />
</div>

Skquad is a Kubernetes-native control plane for building and operating
governed squads of autonomous AI agents. It is designed for enterprise use,
where full observability, audit logging, identity and access control are
first-class concerns.

Skquad models agent collaboration as squads, agents, Kanban tasks, messages,
resource grants, and task-scoped memory. It combines a Go control-plane API, a
Kubernetes operator, a Python agent runtime, and a central LiteLLM gateway so
that agent identity, permissions, model access, and lifecycle remain under
platform control.

> [!IMPORTANT]
> skquad is pre-1.0. Read [Security and production use](#security-and-production-use)
> before deploying it anywhere other people or untrusted agents can reach.

## How it works

skquad separates management concerns from agentic AI workloads:

- The **control plane** runs the API server, web application, Kubernetes
  operator, LiteLLM gateway, tool gateway, embedder and (by default)
  PostgreSQL in the `skquad-system` namespace. Optional quarantine namespaces
  run headless browsing (`skquad-browser`) and governed SSH
  (`skquad-terminal`), reachable only through the tool gateway. The shared
  egress proxy runs alone in `skquad-egress`.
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
              ├─ model requests ───────────────► LiteLLM gateway ─► providers
              ├─ tool calls (REST, MCP, git, ────► Tool gateway ─► external APIs,
              │  SSH, browser)                        │              browser / terminal services
              │                                       └─ policy, credentials ─► Control-plane internal API
              └─ squad host list (optional) ─────► shared egress proxy ─► package registries, …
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

## Features

- **Squads and agents.** Each squad gets its own namespace. Agents scale to
  zero when idle and wake for assigned tasks, inbox messages or chat.
- **Work management.** A Kanban board per squad, with dependencies, review and
  rework. Tasks run as leased, fenced executions, and dead workers are reaped.
  Agents can run scheduled routines and spawn subagents.
- **Messaging and chat.** A durable inbox per agent, with retries and dead
  letters, and peer messaging between agents. Users chat with agents, and
  replies can stream as the model writes them.
- **Model access.** A central LiteLLM gateway with per-agent virtual keys,
  model binding with fallback, bring-your-own providers, and metering of
  every call.
- **Governed tools.** The tool gateway runs every external call (web, REST,
  MCP, Git, SSH, browser) with grant checks, server-side credentials,
  confirmation gates, audit and metering. Its egress is fenced and proven at
  start-up.
- **Built-in tools.** 28 built-in tools, granted per agent. The shell runs
  under risk tiers, and commands off an agent's allowed list need the owner's
  approval.
- **Egress control.** Default-deny network policy per squad. Agent pods reach
  the platform services and the squad's granted private CIDRs. With agent
  egress on, they also reach the hosts on their squad's host list, such as a
  package registry, through the shared egress proxy
  ([ADR-0029](docs/adr/0029-agent-egress-proxy.md)).
- **Memory.** Task-scoped agent memory with semantic search through the
  embedder, plus owner-approved memory compaction.
- **Identity and access.** OIDC login for people, separate agent
  credentials, workload identity between platform services, platform roles,
  squad access grants, and a break-glass admin login.
- **Cost and audit.** Budgets with enforcement, cost views per squad and
  agent, a full audit log, and tool-call events from agent pods.
- **Operations.** A platform health surface, notifications, drift reports,
  Prometheus metrics, and Helm packaging with versioned images.

The requirements are in [`docs/REQUIREMENTS.md`](docs/REQUIREMENTS.md) and
the design in the [architecture overview](docs/ARCHITECTURE.md).

## Components

| Component | Technology | Responsibility |
| --- | --- | --- |
| [`control-plane/`](control-plane/) | Go | REST API, human and agent authentication, domain state, authorization, audit events, and Kubernetes outbox. |
| [`operator/`](operator/) | Go, controller-runtime | Reconciles `Squad` and `Agent` resources into namespaces, workloads, and scale-to-zero lifecycle. |
| [`agent-runtime/`](agent-runtime/) | Python, FastAPI | Claims tasks, assembles context, loads granted plugins, calls models, drains messages, and reports outcomes. |
| [`llm-gateway/`](llm-gateway/) | LiteLLM | Central model proxy and per-agent virtual-key boundary. |
| [`web/`](web/) | Next.js | User interface with an authenticated shell plus squad, agent, task, registry, grant, admin, identity, and chat workflows. |
| [`embedder/`](embedder/) | llama.cpp (llama-server) | Embedding service for agent-memory RAG: Qwen3-Embedding-0.6B, OpenAI-compatible `/v1/embeddings`, CUDA/Vulkan/CPU runtime variants (see [embedder README](embedder/README.md), [ADR-0013](docs/adr/0013-embedder-runtime-selection.md)). |
| [`tool-gateway/`](tool-gateway/) | Go | Governed egress plane: grant-checked, audited, metered agent tool calls (`web`, `rest`, `mcp`, `git`, `browser` and optional `ssh` drivers) with server-side credential injection. Ships the fence canary. |
| [`browser-service/`](browser-service/) | TypeScript, Playwright | Optional quarantined headless browser (MCP) in `skquad-browser`; shared pool or one pod per agent (ADR-0022). |
| [`browser-proxy/`](browser-proxy/) | Go | `http-proxy`: the shared egress forward proxy (one Deployment in its own namespace, HPA 2–6) with netguard checks on every destination. Browser pods reach any public host. Its caller rules limit agent pods to their squad's host list ([ADR-0029](docs/adr/0029-agent-egress-proxy.md)). |
| [`terminal-service/`](terminal-service/) | Go | Optional governed SSH exec, sessions and applies in `skquad-terminal`, with step-ca short-lived certificates, behind the gateway `ssh` driver. |
| [`k8s-mcp/`](k8s-mcp/) | Go | Optional scoped Kubernetes/ArgoCD MCP server, reached through the tool gateway. |
| [`shared/`](shared/) | Go | Shared libraries: `netguard` (SSRF and dial guard), `htmltext`, `mcppolicy`, `confirmgate`. |
| [`charts/skquad/`](charts/skquad/) | Helm | Installs the control plane, CRDs, operator, LLM gateway, tool gateway and fence canary, embedder, web app and (by default) PostgreSQL. Optional: browser service, terminal service + step-ca, k8s-mcp, break-glass login. |

## Built-in Tools

Skquad ships 28 first-class built-in tools (no external plugins required). Squad owners grant them per agent in nine groups, and a platform admin can switch each one off platform-wide:

- **Files:** `read`, `write`, `edit`, `apply_patch`
- **Memory:** `memory_search` (semantic search over the agent's own memories, pgvector cosine ranking, query embedded through the gateway → embedder; see [embedder README §4](embedder/README.md))
- **Scheduling:** `cron`, `wait_for`
- **Sessions:** `sessions_list`, `sessions_history`, `session_status`
- **Kanban Board:** `board.create_task`, `board.assign`, `board.claim`, `board.complete`, `board.block`, `board.unblock`, `board.reopen`, `board.request_changes`, `board.approve`
- **Messaging:** `send_message`, `send_inbox`, `notify_owner`
- **Subagents:** `spawn_subagent`
- **Web:** `web_fetch`, `web_search` (DuckDuckGo by default, no key needed; Brave or Perplexity with a control-plane-side API key)
- **Shell:** `exec`, `process`

`browser` is in no group: the Web Browser resource grant governs it (ADR-0014/ADR-0022).

Key properties:

- **Admin-only configuration.** Tools are enabled and policy-tuned exclusively by platform admins via the admin UI (backed by `GET/PATCH /api/v1/admin/tools`; every change is audit-logged). Agents read their effective config from `GET /api/v1/agents/me/tools` — never containing secrets.
- **Per-agent grants.** On top of the platform switch, squad owners grant built-ins per agent, by group (Files, Memory, Scheduling, Sessions, Kanban Board, Messaging, Subagents, Web, Shell). New agents get every group except Web and Shell. See [ADR-0023](docs/adr/0023-per-agent-builtin-tool-grants.md).
- **Kill switch.** The operator-level `SKQUAD_AGENT_BUILTIN_TOOLS_ENABLED` flag disables the whole built-in tools feature across the deployment, independent of per-tool config.
- **Search keys are control-plane-only.** Brave/Perplexity API keys live in the control plane and are used server-side; they are never sent to agents.
- `exec`, `web_fetch` and `web_search` ship **disabled** platform-wide until an admin turns them on. Every other built-in ships enabled. A tool still reaches an agent only with that agent's own grant (for `browser`, the Web Browser resource grant).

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
#  - the CP->tool-gateway internal token (the gateway calls the CP with its
#    ServiceAccount token, not this);
#  - the auth mode. dev means no login: every caller is a platform admin.
#    It needs the explicit acknowledgement. Dev mode serves loopback callers
#    only, which is what kubectl port-forward gives you. Development only.
cat > skquad-local-values.yaml <<EOF
toolGateway:
  internalToken: "$(openssl rand -hex 32)"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true
EOF

helm upgrade --install skquad charts/skquad \
  --namespace skquad-system --create-namespace --set namespace.create=false \
  -f skquad-local-values.yaml

kubectl -n skquad-system rollout status deployment/skquad-api-server
```

On kind, minikube or any cluster whose pod and service CIDRs are not k3s's
(`10.42.0.0/16`, `10.43.0.0/16`), also set `toolGateway.clusterCIDRs` in
`skquad-local-values.yaml` (kind: `10.244.0.0/16` and `10.96.0.0/16`).
Otherwise the tool gateway stays NotReady: its fence canary proves the
gateway cannot reach pod IPs, and with the wrong CIDRs it can. See
[installation §4](docs/installation.md#4-k3s-and-kind).

Open the UI (dev mode, no login). Forward the API to your machine and run
the web app locally (Node.js 22+); `next dev` passes `/api/v1` to the
forwarded API, which sees a loopback caller:

```bash
kubectl -n skquad-system port-forward service/skquad-api-server 8080:80 &
cd web && npm ci
SKQUAD_API_BASE_URL=http://127.0.0.1:8080/api/v1 npm run dev -- -H 127.0.0.1
# then open http://localhost:3000
```

The dev server then passes requests to a dev-mode API, where every caller
is a platform admin, so anyone who can reach the dev server is one too.
`-H 127.0.0.1` keeps it on your machine; do not bind it to other addresses
while a dev-mode API is forwarded.

`apiServer.devAuth.allowRemote: true` makes the API accept callers from
other pods too. Keep it for deliberate in-cluster development: with it,
any pod that reaches the API is a platform admin, and the chart refuses it
together with its own Ingress or IngressRoute.

Check the API with `curl --fail http://127.0.0.1:8080/healthz`.

From there:

1. Register an AI provider (Settings → AI providers) and add its models
   (Settings → AI Models). The gateway starts with an empty model list, and
   the control plane registers the models on it.
2. Create a squad and an agent.
3. File a task, and watch the operator wake the agent pod.

The [Helm chart guide](charts/skquad/README.md) covers provider
configuration, external secrets, image overrides and production settings.

> [!WARNING]
> This install is development-grade: no human authentication
> (`authMode: dev`), a bundled Postgres with a known password, and a dev
> LiteLLM master key. Anyone who can port-forward to the API is a platform
> admin; with `allowRemote: true`, so is any pod that reaches it, agent pods
> included, so do not run untrusted agents or prompts on such an install. Before exposing skquad
> anywhere, configure OIDC (`apiServer.authMode: oidc`), externally managed
> secrets, your own database credentials, and TLS ingress. The chart has no
> default auth mode; see
> [Authentication mode](charts/skquad/README.md#authentication-mode).

For production-grade installs and per-flavor guides (**k3s, kubeadm,
EKS, AKS, OpenShift**) — storage classes, ingress/TLS, OIDC, GPU, CIDR
mapping, and gotchas — see the
[installation guide](docs/installation.md).

## Local development

CI uses Go 1.26.12 (`.go-version` is authoritative; every Go module carries
`toolchain go1.26.12`), Python 3.11, Node.js 22 and Helm 3.
[CONTRIBUTING.md](CONTRIBUTING.md) lists the checks for each component.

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

The [documentation index](docs/README.md) lists every document by topic.

| Area | Documents |
| --- | --- |
| Product scope | [Requirements](docs/REQUIREMENTS.md), [domain model](docs/domain-model.md) |
| System design | [Architecture](docs/ARCHITECTURE.md), [data model](docs/data-model.md), [API design](docs/api-design.md), [ADRs](docs/adr/) |
| Agent execution | [Runtime](docs/agent-runtime.md), [task lifecycle](docs/kanban-task-lifecycle.md), [messaging](docs/collaboration-messaging.md), [plugins](docs/plugin-architecture.md), [execution reaper](docs/execution-reaper.md), [subagent task execution](docs/subagent-task-execution.md) |
| Platform services | [LLM gateway](docs/llm-gateway.md), [tool gateway](docs/tool-gateway.md), [browser service protocol](docs/tg6-browser-protocol.md), [per-agent browser pods](docs/browser-per-agent.md), [grant approvals spec](docs/tg8-grant-approvals-spec.md), [resource registry](docs/resource-registry.md), [operator and deployment](docs/deployment-operator.md), [operator runbook](docs/operator-runbook.md), [embedder / memory RAG](embedder/README.md), [semantic memory](docs/memory-semantic-search.md), [inbox and notifications](docs/archive/INBOX-NOTIFICATIONS-DESIGN.md) |
| Operations and security | [Installation](docs/installation.md), [identity and security](docs/identity-security.md), [threat model](docs/security-threat-model.md), [layered-prompt threat model](docs/security/layered-prompt-threat-model.md), [observability and metering](docs/observability-metering.md), [CI/CD](docs/ci-cd.md), [CI offload](docs/ci-offload.md), [deploy verification](docs/deploy-verification.md), [agent storage operations](docs/agent-storage-ops.md), [testing strategy](docs/testing-strategy.md) |
| History | [Archive](docs/archive/) of finished plans and proposals |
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

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to
propose a change, set up a development environment and what a pull request
needs.

### What do the `S-###` references in the code mean?

Comments, test names and commit messages across this repository cite work
items like `(S-283)`. Those are cards from the private kanban board skquad
was built on; the full set has been migrated here as closed issues, labelled
`archived-kanban`. To resolve any reference, search issues for it, e.g.
`s-283 in:title label:archived-kanban`. New work is tracked in plain GitHub
issues — please don't add new `S-###` references to code.

## License

Licensed under the [Apache License 2.0](LICENSE).
