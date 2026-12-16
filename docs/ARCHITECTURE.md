# skquad Architecture

Last reviewed: 2026-12-17

This is the top-level architecture of skquad: the components, how they talk,
and where each security boundary sits. Detailed designs live in the linked
documents, and the decisions behind them are recorded in [`adr/`](adr/).
Product requirements are in [`REQUIREMENTS.md`](REQUIREMENTS.md) and the
vocabulary in [`domain-model.md`](domain-model.md).

The `Last reviewed` line records when this overview was last re-checked
against the code and the Helm chart. CI checks its format and, weekly, its age
(see [`ci-cd.md`](ci-cd.md#docs-freshness-check)).

---

## 1. Overview

skquad runs on vanilla Kubernetes and is installed with one Helm chart. It
uses four kinds of namespace:

- **Control plane** (`skquad-system`, always on). It holds the API server,
  the web app, the operator, the LLM gateway, the tool gateway, the embedder
  and Postgres. It is the enforcement point for identity, RBAC, grants,
  approvals, audit and metering.
- **Quarantine namespaces** (optional). `skquad-browser` holds headless
  browsers. `skquad-terminal` holds governed SSH (terminal-service and
  step-ca). Agents reach the browsers and SSH only through the tool gateway.
- **Egress namespace** (optional, `skquad-egress`). It holds only the shared
  egress proxy (`http-proxy`), whose log names every caller's hosts. Browser
  pods and, with agent egress on, agent pods reach the internet through it.
- **Squad namespaces** (the data plane). There is one namespace per squad and
  one pod per agent. Agents scale to zero when idle and wake for work.

One organization runs its own install. The design keeps the core small, adds
capabilities through the resource registry and plugins, and treats isolation
between squads and agents as a security boundary.

```mermaid
flowchart TB
    subgraph Client["Client"]
        BR["Browser"]
    end

    subgraph CP["Control plane: skquad-system"]
        WEB["Web app<br/>(Next.js; OIDC login, /proxy)"]
        API["API server<br/>(public :8080, internal :8081, metrics :9091)"]
        OP["Operator<br/>(squads, agents, browsers,<br/>embedder placement)"]
        GW["LLM gateway<br/>(LiteLLM :4000; virtual keys,<br/>metering callback)"]
        TG["Tool gateway<br/>(web, rest, mcp, git, ssh, browser)"]
        FC["Fence canary"]
        EMB["Embedder<br/>(llama.cpp)"]
        DB[("Postgres<br/>+ pgvector")]
        K8M["k8s-mcp (optional)"]
    end

    subgraph QB["skquad-browser (optional)"]
        BRS["Browser service, or<br/>one browser pod per agent"]
    end

    subgraph QE["skquad-egress (optional)"]
        PX["Shared egress proxy<br/>(http-proxy)"]
    end

    subgraph QT["skquad-terminal (optional)"]
        TS["Terminal service<br/>+ step-ca"]
    end

    subgraph DP["Squad namespace (one per squad)"]
        A1["Agent pod<br/>(runtime, workspace PVC)"]
    end

    NET(("Internet and<br/>external services"))
    PROM["Prometheus<br/>(cluster-provided)"]

    BR -->|HTTPS| WEB
    WEB -->|"/proxy, SSE"| API
    API --> DB
    API -->|"Squad and Agent CRs<br/>(durable outbox)"| OP
    OP -->|"namespace, policies,<br/>Deployment, PVC, scale"| A1
    OP --> BRS
    A1 -->|"tasks, messages, chat,<br/>memory, approvals"| API
    A1 -->|"model calls<br/>(virtual key)"| GW
    A1 -->|"tool calls<br/>(agent credential)"| TG
    A1 -.->|"squad host list<br/>(agent egress on)"| PX
    GW -->|"usage, failures"| API
    GW --> DB
    API -->|"embeddings"| GW
    GW --> EMB
    GW --> NET
    TG -->|"policy, credentials, usage<br/>(internal :8081, SA token)"| API
    TG -.->|"boundary probe,<br/>must fail"| FC
    TG --> BRS
    TG --> TS
    TG --> K8M
    TG --> NET
    BRS --> PX
    PX --> NET
    PROM -.->|"scrape :9091"| API
```

---

## 2. Control-plane components

| Component | Responsibility | Notes |
| --- | --- | --- |
| **API server** | The single entry point. Authenticates people (OIDC), agents (agent credentials) and platform workloads (ServiceAccount tokens). Enforces RBAC, grants and budgets. Owns all domain data. | Three listeners: public REST on :8080, the internal API on :8081 ([ADR-0021](adr/0021-cp-internal-workload-identity.md)), metrics on :9091. Runs the background workers in §4. See [`api-design.md`](api-design.md). |
| **Web app** | The console: dashboard, inbox, squads, boards, agents and chat, resources, costs, audit, settings. | In OIDC mode it runs the login, keeps the session in an encrypted cookie and forwards every API call, including event streams, through its server-side `/proxy` route. |
| **Operator** | Turns `Squad` and `Agent` resources into namespaces, network policies, RBAC, agent Deployments, workspace PVCs and per-agent browsers. Places the embedder on a GPU when one exists. | controller-runtime, leader-elected. See [`deployment-operator.md`](deployment-operator.md). |
| **LLM gateway** | The one path to models. Checks each agent's virtual key and model allow-list, applies the retry and fallback policy, and reports usage and failures. | LiteLLM proxy with skquad callbacks ([ADR-0002](adr/0002-llm-gateway.md), [ADR-0010](adr/0010-ai-model-binding.md)). See [`llm-gateway.md`](llm-gateway.md). |
| **Tool gateway** | The one path to external tools. Authenticates the agent, resolves its grants from the control plane (fail-closed), adds credentials on the server side, enforces ceilings and confirmation gates, then audits and meters the call. | Stateless Go service with an HPA. Drivers: `web`, `rest`, `mcp`, `git`, `ssh`, `browser` ([ADR-0013](adr/0013-tool-gateway.md)). See [`tool-gateway.md`](tool-gateway.md). |
| **Fence canary** | A listener the tool gateway must fail to reach. The gateway stays NotReady until its egress fence is proven. | Needs correct `toolGateway.clusterCIDRs`. |
| **Embedder** | Embeddings for agent memory: llama.cpp with Qwen3-Embedding-0.6B. | Reached through the LLM gateway. CUDA, Vulkan or CPU image, chosen per node ([ADR-0013](adr/0013-embedder-runtime-selection.md)). See [`../embedder/README.md`](../embedder/README.md). |
| **Postgres** | Domain data, messages, agent memory (pgvector), audit, metering. LiteLLM keeps its keys and spend in a separate `litellm` schema. | Also carries the wake-up and chat stream notifications (`LISTEN/NOTIFY`). |
| **Browser service** (optional) | Headless Chromium as an MCP server, one session per Chromium, with navigation ceilings. | A shared pool, or one pod per agent ([ADR-0022](adr/0022-per-agent-browser-pods.md)). See [`tg6-browser-protocol.md`](tg6-browser-protocol.md). |
| **Shared egress proxy** (optional) | A forward proxy with an SSRF floor. Browser pods use it for all traffic. With caller rules, it identifies each caller by pod IP and allows an agent only its squad's host list. | One Deployment with an HPA, alone in its own namespace ([ADR-0027](adr/0027-shared-browser-proxy.md), [ADR-0029](adr/0029-agent-egress-proxy.md)). See [`../browser-proxy/README.md`](../browser-proxy/README.md). |
| **Terminal service** (optional) | Governed SSH: exec, PTY sessions and applies with short-lived step-ca certificates, plus a drift-check CronJob. | Reached only through the gateway's `ssh` driver. See [`../terminal-service/README.md`](../terminal-service/README.md). |
| **k8s-mcp** (optional) | A scoped, read-mostly Kubernetes and Argo CD MCP server. | Granted to agents as an `mcp` resource. See [`../k8s-mcp/README.md`](../k8s-mcp/README.md). |
| **Break-glass login** (optional) | An emergency admin login for allowlisted networks. | `breakGlass.enabled`. |
| **Prometheus** (external) | Scrapes the API server's metrics port. | Not shipped by the chart. Only `apiServer.metrics.allowedNamespaces` may reach :9091. See [`observability-metering.md`](observability-metering.md). |

---

## 3. Data-plane components

| Component | Responsibility | Notes |
| --- | --- | --- |
| **Agent pod** | Runs the agent runtime: the work loop, chat turns, built-in tools and plugins ([ADR-0001](adr/0001-agent-runtime.md)). | One per agent, scaled between 0 and 1. The `agent-full` flavor adds Node and Go ([ADR-0018](adr/0018-agent-flavors.md)). Optional RuntimeClass, such as gVisor. See [`agent-runtime.md`](agent-runtime.md). |
| **Agent Secrets** | The agent credential, the LLM gateway virtual key, and workspace Secrets of granted resources. | Per agent, in the squad namespace, written by the API server. Upstream tool credentials never enter the pod. |
| **Network policies** | Default deny for the namespace. Agent pods may reach DNS, the API server, the LLM gateway and the tool gateway, plus the squad's granted CIDRs. With agent egress on, squads with a host list may also reach the shared proxy. | A `netpol-guard` init container holds each agent until enforcement is confirmed. |
| **Workspace PVC** | The agent's durable workspace, kept across scale to zero. | Created by the operator. Orphans are swept. See [`agent-storage-ops.md`](agent-storage-ops.md). |
| **ResourceQuota** | Caps pods, CPU and memory per squad. | Operator-managed. |

---

## 4. Control-plane background work

The API server runs this background work next to the REST API. Each piece is
safe to run on several replicas.

| Worker | What it does |
| --- | --- |
| Kubernetes outbox | Writes `Squad` and `Agent` resource changes queued by API transactions, so the database and the cluster converge even after a crash. |
| Work mirroring | Not a loop: task and message writes mirror assigned tasks and pending messages into each `Agent` resource, so the operator wakes the agent. The retention sweep re-mirrors agents it touches. |
| Execution reaper | Requeues task executions whose lease lapsed because the worker died ([`execution-reaper.md`](execution-reaper.md)). |
| Stuck-task scanner | Alerts the squad owner about tasks that are in progress but making no progress. |
| Scheduler | Fires scheduled jobs (routines). Each run becomes a task assigned to the agent. |
| Wait-for poller | Checks an agent's `wait_for` conditions without spending tokens, and wakes the agent once on a match or at the deadline. |
| Chat stream hub | Receives chat stream events over `LISTEN/NOTIFY` and fans them out to open browser streams ([ADR-0031](adr/0031-streaming-chat-replies.md)). |
| Retention | Trims old notifications and delivered outbox rows. |

---

## 5. Key flows

### 5.1 Onboarding

1. A user signs in through the web app (OIDC).
2. The user creates a squad. The API server records it and queues a `Squad`
   resource. The operator creates the namespace, policies, RBAC and quota.
3. The user adds an agent and picks its model, with an optional fallback. The
   API server creates the agent identity: a service credential and an LLM
   gateway virtual key limited to the bound models. It then queues an `Agent`
   resource. The operator creates the Deployment at 0 replicas and the
   workspace PVC.
4. The agent is ready to take tasks and chat.

### 5.2 Task execution

```mermaid
sequenceDiagram
    autonumber
    participant U as User
    participant API as API server
    participant OP as Operator
    participant RT as Agent runtime
    participant GW as LLM gateway
    participant TG as Tool gateway

    U->>API: create task, assign to agent
    API->>OP: Agent resource shows pending work (outbox)
    OP->>RT: scale Deployment 0 → 1
    RT->>API: long-poll wakes, claim task (lease, fencing token)
    API-->>RT: task context: grants, memory, prompt layers
    loop until done or limits reached
        RT->>GW: model call (virtual key, agent/squad/task metadata)
        GW-->>API: usage and cost
        RT->>TG: tool call (agent credential)
        TG->>API: grants, credentials (internal API)
        RT->>API: tool event (audit), lease heartbeat
    end
    RT->>API: complete or block (fenced), summary, memory
    Note over OP,RT: idle timeout passes → scale to 0
```

- The runtime's context is reset for every task. Nothing is cached across
  tasks, so grant and memory changes apply at once.
- A dead worker's lease lapses, and the reaper requeues the task. A task that
  is claimed again resumes from its journal.
- Long work can go to a task subagent. The context window is compacted in
  tiers as it fills ([`subagent-task-execution.md`](subagent-task-execution.md)).
- See [`kanban-task-lifecycle.md`](kanban-task-lifecycle.md).

### 5.3 Chat

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant WEB as Web app /proxy
    participant API as API server
    participant DB as Postgres
    participant RT as Agent runtime

    B->>WEB: send chat message
    WEB->>API: POST chat (user token)
    API->>DB: queue inbox message, mirror work
    B->>WEB: open event stream
    WEB->>API: GET /agents/{id}/chat/stream (SSE)
    RT->>API: wake, take message
    loop as the model writes
        RT->>API: POST /agents/me/chat/stream (token batches)
        API->>DB: NOTIFY
        DB-->>API: every replica's hub
        API-->>B: delta events (through /proxy)
    end
    RT->>API: store final reply
    API-->>B: done
```

The stored reply is the record. The stream only makes the reply appear
sooner, and a page that loses it falls back to polling. Streaming is off by
default (`chatStreaming.enabled`). Without it, the page polls for the reply.

### 5.4 Governed tool calls and approvals

Every tool call outside the pod goes through the tool gateway:

1. The gateway checks the agent's identity (`X-Skquad-Agent-ID` and the agent
   credential).
2. It fetches the agent's effective policy for the resource from the
   internal API. If the policy cannot be fetched, the call is refused.
3. It enforces the grant's ceilings and the netguard SSRF floor.
4. For a gated action, such as a risky MCP tool, an SSH apply or a Git push
   ([ADR-0025](adr/0025-git-push-approval-gate.md)), it refuses with
   `confirmation_required` and the control plane opens a confirmation. The
   squad owner decides in the Inbox. The agent retries with
   `X-Skquad-Confirmation-Id`, and the gateway consumes the approval once.
5. It adds the upstream credential on the server side, runs the driver, then
   records audit and usage.

Standing grants let an owner pre-approve a class of action
([`tg8-grant-approvals-spec.md`](tg8-grant-approvals-spec.md)).

**Shell commands** run inside the agent pod. They follow the agent's exec risk
tier ([ADR-0028](adr/0028-exec-risk-tiers.md)):

- At tier `high`, a command that is not on the agent's allowed list waits for
  the owner's approval. The runtime asks the control plane, and the owner
  approves once, or for that exact command or command family.
- Every call is reported as a tool event for the audit log
  ([ADR-0024](adr/0024-in-pod-tool-call-audit.md)).

### 5.5 Agent-to-agent messaging

1. Agent A asks the API server to message or hand work to agent B.
2. The API server checks the access grants. Within a squad this is allowed.
   Across squads, it needs an explicit grant.
3. The message is queued in B's inbox, or a task is created on B's board. The
   operator wakes B if it is scaled down.
4. A busy agent is not interrupted: it drains its inbox between tasks.
   Messages retry, expire or go to dead letters.
5. A per-chain message budget stops runaway reply loops.

See [`collaboration-messaging.md`](collaboration-messaging.md).

### 5.6 Metering

1. The LLM gateway posts the tokens and cost of every model call, tagged with
   the agent, squad and task, to the API server.
2. The tool gateway posts the usage of each tool call to the internal API.
3. The API server stores both in Postgres and checks the budgets
   ([`observability-metering.md`](observability-metering.md)).
4. The web app shows cost per squad, per agent and for the platform.

---

## 6. Isolation and egress

- **A squad is a namespace.** Agents of different squads cannot reach each
  other's pods. All cross-squad interaction goes through the API server,
  which enforces access grants.
- **An agent is a pod.** Each agent has its own identity, credentials,
  grants and workspace.
  - Model access is limited by its virtual key.
  - Tool access is resolved per call by the tool gateway, fail-closed.
  - Upstream credentials stay in the control plane.
- **Agent egress** is default-deny. An agent pod may reach:
  - DNS;
  - the API server, the LLM gateway and the tool gateway;
  - its squad's granted CIDRs. These should be private ranges; a public
    range is flagged on the `Squad` resource.
  - With `agentEgress.enabled`, the shared proxy, which allows only the
    squad's host list ([ADR-0029](adr/0029-agent-egress-proxy.md)). The
    proxy identifies callers by pod IP, so the chart turns this on only after
    a source-spoofing drill has passed on the cluster's network plugin.
- **Browsers** egress only through the shared proxy, which blocks private and
  metadata addresses. Only the tool gateway can reach a browser pod.
- **The shared proxy** runs alone in its namespace: default-deny, Pod
  Security restricted, and not readable through k8s-mcp, because its log
  names every caller's hosts.
- **The control plane's internal API** admits the tool gateway only with a
  projected ServiceAccount token checked by TokenReview, and the drift runner
  only with its ingest token. An ingress NetworkPolicy limits who can reach
  the port ([ADR-0021](adr/0021-cp-internal-workload-identity.md)).
- **The tool gateway's own egress** is fenced from the cluster's pod and
  service ranges. The fence canary proves this before the gateway serves.

See [`identity-security.md`](identity-security.md) and
[`security-threat-model.md`](security-threat-model.md).

---

## 7. Technology choices

| Layer | Choice | Rationale |
| --- | --- | --- |
| API server, operator, tool gateway, terminal service, egress proxy, k8s-mcp | **Go** | Kubernetes-native, one toolchain. The services share `shared/netguard` (SSRF and dial guard), `shared/mcppolicy` and `shared/confirmgate`. |
| Operator framework | **controller-runtime** | The standard for Kubernetes operators. |
| Agent runtime | **Python** | LiteLLM is Python-first, with a rich plugin and ML ecosystem. |
| LLM gateway | **LiteLLM proxy** | Model-agnostic, with virtual keys and metering built in. |
| Messaging | **Postgres-backed queue** | No new infrastructure. `LISTEN/NOTIFY` carries wake-ups and chat streams. |
| Data store | **Postgres with pgvector** | One store for data, memory, audit and metering. |
| Web app | **Next.js** (TypeScript, React) | Server-side auth and proxying, with a large ecosystem. |
| Browser service | **TypeScript and Playwright** | Headless Chromium behind an MCP interface. |
| Embedder | **llama.cpp** (Qwen3-Embedding-0.6B) | Small and fast, with CUDA, Vulkan or CPU builds. |
| Deployment | **Helm and a custom operator** | Vanilla Kubernetes, no OLM. |
| Metrics | **Prometheus** (cluster-provided) | A dedicated metrics port; the chart ships no Prometheus. |

---

## 8. Architectural properties

- **Simplicity.** The core is small: the API server, the two gateways, the
  operator and Postgres. Everything else is a registry entry, a plugin, or
  an optional service behind the tool gateway.
- **Extensibility.** Tools, skills, model providers and resource connectors
  are added without changing the core.
- **Security.** The control plane is the enforcement point. Identity is
  separate for people, agents and workloads. Defaults fail closed, egress is
  default-deny, credentials stay on the server side, and every action is
  audited.
- **Isolation.** A squad is a namespace and an agent is a pod. Agents scale
  to zero.
- **Boring technology.** Postgres, vanilla Kubernetes, a standard operator
  and LiteLLM.

---

## 9. Detailed design index

| Concern | Document |
| --- | --- |
| Agent runtime | [`agent-runtime.md`](agent-runtime.md), [`subagent-task-execution.md`](subagent-task-execution.md), [`execution-reaper.md`](execution-reaper.md) |
| Tasks and boards | [`kanban-task-lifecycle.md`](kanban-task-lifecycle.md) |
| Messaging | [`collaboration-messaging.md`](collaboration-messaging.md) |
| LLM gateway | [`llm-gateway.md`](llm-gateway.md) |
| Tool gateway and approvals | [`tool-gateway.md`](tool-gateway.md), [`tg8-grant-approvals-spec.md`](tg8-grant-approvals-spec.md) |
| Browsers | [`tg6-browser-protocol.md`](tg6-browser-protocol.md), [`browser-per-agent.md`](browser-per-agent.md) |
| Memory | [`memory-semantic-search.md`](memory-semantic-search.md), [`../embedder/README.md`](../embedder/README.md) |
| Resource registry and plugins | [`resource-registry.md`](resource-registry.md), [`plugin-architecture.md`](plugin-architecture.md) |
| Identity and security | [`identity-security.md`](identity-security.md), [`security-threat-model.md`](security-threat-model.md), [`security/layered-prompt-threat-model.md`](security/layered-prompt-threat-model.md) |
| Deployment and operations | [`deployment-operator.md`](deployment-operator.md), [`installation.md`](installation.md), [`operator-runbook.md`](operator-runbook.md), [`agent-storage-ops.md`](agent-storage-ops.md) |
| Observability and metering | [`observability-metering.md`](observability-metering.md) |
| Data and API | [`data-model.md`](data-model.md), [`api-design.md`](api-design.md), [`domain-model.md`](domain-model.md) |
| Web app | [`web-app-ux.md`](web-app-ux.md) |
| Decisions | [`adr/`](adr/) |
