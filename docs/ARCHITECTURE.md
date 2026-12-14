# skquad — High-Level Architecture

> **Status:** Draft v1 · **Companion to:** [`REQUIREMENTS.md`](REQUIREMENTS.md), [`domain-model.md`](domain-model.md)
>
> This is the top-level architecture. Detailed designs live in the linked
> documents. Key decisions are recorded in [`adr/`](adr/).
>
> Implementation status is tracked in
> [`implementation-status.md`](implementation-status.md); this architecture is
> partially implemented and still has documented hardening gaps.

---

## 1. Overview

skquad runs on **vanilla Kubernetes** in three kinds of namespace:

- **Control plane**: always on, in `skquad-system`. It holds the API server,
  web app, operator, LLM gateway, tool gateway, embedder and Postgres. It is the
  enforcement point for **identity, RBAC, access grants, tool grants and
  metering**.
- **Quarantine zones** (optional): `skquad-browser` for headless browsing (a
  shared browser-service, or one operator-managed browser pod per agent,
  ADR-0022) and `skquad-terminal` for governed SSH (terminal-service +
  step-ca). Agents reach them only through the tool gateway.
- **Data plane**: the **agent pods**, one per agent, grouped by **squad
  namespace**. Agents are **scale-to-zero**: they only consume resources while
  working.

The v1 deployment model is a **single organization operating its own Kubernetes
install** through the Helm chart and Skquad operator. The design optimises for
**simplicity** (a small, boring core) and **extensibility** (capabilities added
via **plugins**), while keeping **security** (OIDC, two-layer RBAC, audit) and
squad/agent isolation load-bearing.

```mermaid
flowchart TB
    subgraph Client["Client"]
        BR["Browser"]
    end

    subgraph CP["Control Plane — namespace: skquad-system"]
        WEB["Web App<br/>(Next.js, OIDC login, /proxy)"]
        API["API Server<br/>(REST :8080, internal API :8081,<br/>metrics :9091; OIDC, RBAC,<br/>registry, messaging, outbox)"]
        GW["LLM Gateway<br/>(LiteLLM proxy: virtual keys,<br/>model routing, metering callback)"]
        TG["Tool Gateway<br/>(web, rest, mcp, git, ssh,<br/>browser drivers; grants, audit)"]
        FC["Fence canary"]
        EMB["Embedder<br/>(llama.cpp)"]
        OP["Operator<br/>(squad/agent lifecycle,<br/>scale-to-zero)"]
        DB[("Postgres<br/>(+ pgvector)")]
    end

    subgraph Q["Quarantine namespaces (optional)"]
        BRS["skquad-browser:<br/>browser-service or per-agent<br/>browser pods → shared egress proxy"]
        TS["skquad-terminal:<br/>terminal-service + step-ca"]
    end

    subgraph DP["Data Plane — one namespace per squad"]
        A1["Agent Pod<br/>(runtime + plugins)"]
    end

    PROM["External Prometheus<br/>(e.g. monitoring namespace)"]

    BR -->|HTTPS| WEB
    WEB -->|"/proxy"| API
    API --> DB
    API -->|"Squad/Agent CRs via outbox"| OP
    OP -->|"ns, Deployment, PVC, netpol, scale"| A1
    A1 -->|"tasks, messages, memory"| API
    A1 -->|"LLM calls, virtual key"| GW
    A1 -->|"governed tool calls"| TG
    GW -->|"usage callback"| API
    GW -->|"virtual keys, spend (litellm schema)"| DB
    API -->|"embeddings"| GW
    GW --> EMB
    TG -->|"policy, credentials, usage<br/>(internal :8081, SA token)"| API
    TG -.->|"boundary probe, must fail"| FC
    TG --> BRS
    TG --> TS
    PROM -.->|"scrape :9091"| API
```

---

## 2. Control Plane Components

| Component | Responsibility | Notes |
|-----------|----------------|-------|
| **API Server** | REST API for the web app + external clients. AuthN (OIDC), AuthZ (RBAC). CRUD for squads, agents, boards, tasks, registry, metering. | The single entry point. Enforces user RBAC + access grants. Public REST on :8080. Internal API on :8081: tool-gateway routes accept a projected ServiceAccount token checked with TokenReview (ADR-0021), and terminal drift-runner routes accept a drift ingest bearer. Prometheus metrics on :9091. |
| **Web App** | Next.js app for users: squads, boards, chat, costs and metering, registry and admin. | Separate `skquad-web` Deployment. In OIDC mode it handles the login and forwards API calls server-side through `/proxy/*`. In dev mode the browser calls the API directly. |
| **Resource Registry** | Catalog of LLM providers, skills, tools, APIs, knowledge bases, project workspaces. | Registered by platform admin; granted to agents by squad owner. |
| **Identity & AuthZ** | OIDC integration, RBAC engine, agent identity + credential management. | Two-layer RBAC: user (admin-managed) + agent (owner-managed). |
| **LLM Gateway** | Model-agnostic gateway all agent LLM calls flow through. Token metering, per-token pricing → cost, BYOM routing, agent permission enforcement. | Central to metering + BYOM. |
| **Message Queue** | Async agent↔agent messaging (delegate, consult, cross-squad ping). | Postgres-backed for v1; swappable interface. Served by the API server (`/api/v1/agents/me/messages`), not a separate component. |
| **Operator** | K8s operator: squad/agent lifecycle, namespace isolation, scale-to-zero. | controller-runtime / kubebuilder. |
| **Postgres** | Data persistence + agent long-term memory (pgvector) + audit log + metering. | Single primary store. |
| **Tool Gateway** | Governed egress plane for agent tool calls: authenticates the agent credential, resolves grants and ceilings from the CP (fail-closed), injects BYO credentials server-side, enforces confirmation gates and rate limits, audits and meters each call. Drivers: `web`, `rest`, `mcp`, `git`, `ssh` (via terminal-service), `browser` (via browser-service). | Stateless Go service with an HPA. Calls the CP only on its internal listener with a projected ServiceAccount token ([ADR-0013, tool gateway](adr/0013-tool-gateway.md); ADR-0021). |
| **Fence canary** | Tiny in-cluster listener that the tool gateway must fail to reach. The gateway stays NotReady and refuses dispatch until its egress fence is confirmed. | On by default (S-364). Needs correct `toolGateway.clusterCIDRs`. |
| **Embedder** | llama.cpp + Qwen3-Embedding-0.6B for agent-memory RAG. The operator picks the runtime (CUDA/Vulkan/CPU) from the available GPU. | One shared Deployment in skquad-system. The control plane calls it through the LLM gateway at memory write and search time. See [`embedder/README.md`](../embedder/README.md). |
| **k8s-mcp** (optional) | Scoped, read-mostly Kubernetes/ArgoCD MCP server. | Granted to agents as an `mcp` resource through the tool gateway; never mounted in agent pods. |
| **Break-glass login** (optional) | LAN-only emergency admin login. | `breakGlass.enabled`. |
| **Prometheus** (external) | Not shipped by the chart. A cluster Prometheus scrapes the api-server metrics port (:9091), which only `apiServer.metrics.allowedNamespaces` (default `monitoring`) may reach. | See [`observability-metering.md`](observability-metering.md). |

---

## 3. Data Plane Components

| Component | Responsibility | Notes |
|-----------|----------------|-------|
| **Agent Pod** | Runs the **agent runtime** (thin custom runtime + LiteLLM + plugins). Picks up tasks, calls the LLM gateway, uses permitted resources, sends/receives async messages. | One pod per agent. Scales 0↔1. |
| **Agent Secrets** | The agent's credentials (LLM keys, resource credentials). | Per-agent, in the squad namespace. |
| **Network Policies** | Default-deny ingress and egress for the squad namespace. Egress is allowed only to DNS, to the API server, LLM gateway and tool gateway in skquad-system (port `http`), and to any CIDRs in the squad's egress allowlist. A blocking `netpol-guard` init container holds each agent pod until enforcement is confirmed. | Enforce squad isolation. External tools are reached through the tool gateway, never directly. |
| **Workspace PVC** | Durable per-agent workspace volume, kept across scale-to-zero. | Created and garbage-collected by the operator. |
| **ResourceQuota** | Caps pods, CPU and memory per squad namespace. | Operator-managed. |

---

## 4. Key Request Flows

### 4.1 Onboarding — the "minutes" flow
```
1. User logs in (OIDC) through the web app, which keeps the IdP token in its
   session cookie and forwards it to the API Server.
2. User creates a Squad → API records it and writes a Squad CR through the
   durable outbox → Operator creates the squad namespace, network policies and
   quota.
3. User adds an Agent and picks its AI Model (plus an optional fallback) → API
   records it and auto-provisions the agent identity (service credential +
   LLM-gateway virtual key limited to the bound models) → an Agent CR is
   written → Operator creates the Deployment (0 replicas) and the workspace PVC.
4. Done: the agent can pick up tasks.
```

### 4.2 Task execution
```
1. User creates a Task on the squad board (web app) → API records it.
2. Task assigned to an Agent → API signals the Operator (or Operator watches).
3. Operator scales the agent Deployment 0 → 1.
4. Agent pod starts → resets working context → picks up the Task → executes:
   - calls the LLM via the LLM Gateway (metered),
   - uses permitted tools / skills / knowledge bases.
5. LLM Gateway counts tokens → its callback posts usage to the API server,
   which records metering (agent + squad).
6. Agent completes the Task → updates status → scales back to 0 after idle timeout.
```

### 4.3 Cross-squad communication
```
1. Agent A (squad 1) wants to hand off a task to Agent B (squad 2).
2. Agent A calls the API (messaging endpoint) → API checks the access grant
   (may squad 1's agent talk to squad 2's agent?).
3. If permitted → API enqueues a message / creates a task on squad 2's board + pings B.
4. Operator scales Agent B 0 → 1 → B picks up the task.
5. If B is busy → the message is queued (delivered only when B is free).
```

### 4.4 Metering
```
1. All agent LLM calls flow through the LLM Gateway; all governed tool calls
   flow through the Tool Gateway.
2. The LLM Gateway counts input/output tokens per call and its callback posts
   usage (agent, squad, task, cost) to the API server. The Tool Gateway posts
   per-call resource usage to the API server's internal API.
3. The API server records metering in Postgres. LiteLLM keeps only its own
   virtual-key and spend state (a separate `litellm` schema when it uses the
   bundled database).
4. If the provider has per-token pricing → computes cost.
5. Web app displays metering per agent / per squad.
```

---

## 5. Isolation Model

- **Squad boundary = K8s namespace.** Agents of different squads cannot reach
  each other's pods directly. Cross-squad interaction goes through the
  **control plane / message queue**, which enforces **access grants**.
- **Agent boundary = pod.** Each agent has its own identity, credentials and
  permission set. An agent can only use registry resources it is **granted**.
  Model access is enforced by its LLM-gateway virtual key, which allows only
  its bound models. Tool and API access is enforced by the tool gateway, which
  resolves grants and ceilings from the control plane, fail-closed, on every
  call.
- **Control plane** (skquad-system) is the always-on, cross-squad enforcement
  point for RBAC, access grants and metering. Its internal API (:8081) admits
  the tool gateway only with a projected ServiceAccount token checked by
  TokenReview (ADR-0021) and the terminal drift runner only with its ingest
  bearer. An ingress NetworkPolicy lets only those pods reach the port.
  Optional quarantine namespaces (skquad-browser, skquad-terminal) hold
  browsing and SSH. Nothing in them is reachable from agent pods except
  through the tool gateway.

---

## 6. Technology Choices

| Layer | Choice | Rationale |
|-------|--------|-----------|
| Control-plane API server | **Go** | K8s-native, single language with the operator, strong typing. |
| Operator | **Go** (controller-runtime / kubebuilder) | Standard for K8s operators. |
| Agent runtime | **Python** | LiteLLM is Python-first; rich plugin/ML ecosystem. |
| LLM gateway | **LiteLLM proxy** (Python) | Model-agnostic, virtual keys, budgeting, metering built in. |
| Message queue | **Postgres-backed** (v1) | No new infra; swappable interface (NATS later). |
| Data store | **Postgres + pgvector** | Single store for data, memory, audit, metering. |
| Web app | **React / Next.js** (TypeScript) | Fast to build, large ecosystem. |
| Deployment | **Helm + custom operator** | Vanilla K8s, no OLM. |
| Tool gateway, terminal-service, browser egress proxy, k8s-mcp | **Go** | Same toolchain as the CP. The tool gateway, browser proxy and CP web_fetch share an SSRF/dial guard (`shared/netguard`). The gateway and the CP share the MCP policy fold (`shared/mcppolicy`) and the confirmation gate (`shared/confirmgate`). |
| Browser service | **TypeScript + Playwright** (MCP server) | Headless Chromium in the skquad-browser quarantine namespace. |
| Embedder | **llama.cpp** (llama-server, Qwen3-Embedding-0.6B) | CUDA/Vulkan/CPU variants, chosen per node GPU ([ADR-0013, embedder runtime selection](adr/0013-embedder-runtime-selection.md)). |
| Metrics | **Prometheus** (cluster-provided) | The api-server exposes a dedicated metrics port; the chart ships no Prometheus. |

> The exact framework/runtime decision is recorded in
> [`adr/0001-agent-runtime.md`](adr/0001-agent-runtime.md).

---

## 7. Architectural Properties

- **Simplicity:** the core is small (API server with registry and
  Postgres-backed messaging, LLM gateway, tool gateway, operator). Everything
  else is a plugin, a registry entry, or an optional quarantined service
  behind the tool gateway.
- **Extensibility:** skills, tools, LLM providers, and resource connectors are
  plugins/registry entries — added without modifying the core.
- **Security:** OIDC + two-layer RBAC + audit + namespace/pod isolation. The
  control plane is the enforcement point.
- **Multi-tenancy:** squad = namespace; agent = pod; scale-to-zero.
- **Boring technology:** Postgres, vanilla K8s, standard operator, LiteLLM.

---

## 8. Detailed Design Index

| Concern | Document |
|---------|----------|
| Agent runtime | [`agent-runtime.md`](agent-runtime.md) |
| LLM gateway | [`llm-gateway.md`](llm-gateway.md) |
| Tool gateway & governed egress | [`tool-gateway.md`](tool-gateway.md), [`tg8-grant-approvals-spec.md`](tg8-grant-approvals-spec.md) |
| Browser service | [`tg6-browser-protocol.md`](tg6-browser-protocol.md), [`browser-per-agent.md`](browser-per-agent.md) |
| Memory & semantic search | [`memory-semantic-search.md`](memory-semantic-search.md), [`../embedder/README.md`](../embedder/README.md) |
| Task execution internals | [`subagent-task-execution.md`](subagent-task-execution.md), [`execution-reaper.md`](execution-reaper.md) |
| Operations | [`installation.md`](installation.md), [`operator-runbook.md`](operator-runbook.md), [`agent-storage-ops.md`](agent-storage-ops.md) |
| Identity & security | [`identity-security.md`](identity-security.md) |
| Resource registry | [`resource-registry.md`](resource-registry.md) |
| Kanban & task lifecycle | [`kanban-task-lifecycle.md`](kanban-task-lifecycle.md) |
| Collaboration & messaging | [`collaboration-messaging.md`](collaboration-messaging.md) |
| Deployment & operator | [`deployment-operator.md`](deployment-operator.md) |
| Observability & metering | [`observability-metering.md`](observability-metering.md) |
| Data model | [`data-model.md`](data-model.md) |
| API design | [`api-design.md`](api-design.md) |
| Web app & UX | [`web-app-ux.md`](web-app-ux.md) |
| Plugin architecture | [`plugin-architecture.md`](plugin-architecture.md) |
| Security & threat model | [`security-threat-model.md`](security-threat-model.md) |
| Key decisions | [`adr/`](adr/) |
