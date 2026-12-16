# skquad documentation

skquad is an open-source platform for running squads of AI agents on
Kubernetes. Squads work from a shared board; every agent runs in its own pod,
scales to zero when idle, and reaches models and tools only through governed
gateways.

Start with the [architecture overview](ARCHITECTURE.md). To install skquad,
go to [installation](installation.md).

## Product

| Document | What it covers |
| --- | --- |
| [Requirements](REQUIREMENTS.md) | What skquad is for, and the functional and non-functional requirements. |
| [Domain model](domain-model.md) | Organizations, users, squads, agents, boards, tasks and resources, and their lifecycles. |
| [Web app and UX](web-app-ux.md) | The web app's pages and how people use them. |

## Architecture and design

| Document | What it covers |
| --- | --- |
| [Architecture](ARCHITECTURE.md) | The components, how they connect, the isolation model and the key request flows. |
| [Data model](data-model.md) | The Postgres schema. |
| [API design](api-design.md) | The control plane's REST API. |
| [Identity and security](identity-security.md) | Login (OIDC), agent identity, the two layers of RBAC and access grants. |
| [Security and threat model](security-threat-model.md) | Threats, trust boundaries and mitigations. |
| [Layered prompt threat model](security/layered-prompt-threat-model.md) | Threats specific to the layered prompt system. |
| [Plugin architecture](plugin-architecture.md) | How skills, tools and connectors plug in. |
| [Architecture decision records](adr/README.md) | Every key decision, with its context and alternatives. |

## Agents and tasks

| Document | What it covers |
| --- | --- |
| [Agent runtime](agent-runtime.md) | The runtime inside each agent pod: the turn loop, tools, plugins and memory. |
| [Board and task lifecycle](kanban-task-lifecycle.md) | Boards, task states and who may move a task. |
| [Collaboration and messaging](collaboration-messaging.md) | How agents message, delegate to and consult each other, within and across squads. |
| [Subagent task execution](subagent-task-execution.md) | How a task is run by a subagent: the brief it gets, the result it returns and the rework policy. |
| [Execution reaper](execution-reaper.md) | Execution heartbeats, and how the control plane recovers executions whose agent stopped reporting. |
| [Semantic memory](memory-semantic-search.md) | How agent memory is embedded and searched. |

## Platform services

| Document | What it covers |
| --- | --- |
| [LLM gateway](llm-gateway.md) | Model routing, virtual keys, metering and budgets. |
| [Tool gateway](tool-gateway.md) | Governed egress: web, REST, MCP, git, SSH and browser drivers, grants and audit. |
| [Grant approvals](tg8-grant-approvals-spec.md) | Risk tiers, approval workflows, the owner's inbox and the grant-change linter. |
| [Browser service protocol](tg6-browser-protocol.md) | The wire contract between the tool gateway and the browser service. |
| [Per-agent browser pods](browser-per-agent.md) | One browser pod per agent, instead of a shared pool. |
| [Resource registry](resource-registry.md) | The catalog of models, tools, APIs and other resources that agents can be granted. |
| [Deployment and operator](deployment-operator.md) | The Helm chart and the Kubernetes operator that runs squads and agents. |
| [Observability and metering](observability-metering.md) | Metrics, audit and the cost of every model and tool call. |

## Operating skquad

| Document | What it covers |
| --- | --- |
| [Installation](installation.md) | Installing skquad with Helm. |
| [Operator runbook](operator-runbook.md) | Installing and running skquad in production: values, break-glass access, upgrades and day-to-day operations. |
| [Agent storage operations](agent-storage-ops.md) | Agent workspace volumes: backups, size limits, disk-full behaviour and clean-up of orphaned volumes. |
| [Deploy verification](deploy-verification.md) | Checking that a change has reached a cluster. |
| [Implementation status](implementation-status.md) | Which parts of the design are implemented. |

## Developing skquad

| Document | What it covers |
| --- | --- |
| [Contributing](../CONTRIBUTING.md) | How to propose a change and what a pull request needs. |
| [Testing strategy](testing-strategy.md) | The test layers and what each one covers. |
| [CI/CD](ci-cd.md) | The CI pipeline, image builds and release flow. |
| [CI offload](ci-offload.md) | Why agents treat CI, not their pod, as the test ground truth. |
| [Versioning](versioning.md) | The `major.minor.build` scheme and where the version shows. |

## Components

Each component has a README with its configuration, layout and build steps:
[control-plane](../control-plane/README.md),
[web](../web/README.md),
[operator](../operator/README.md),
[agent-runtime](../agent-runtime/README.md),
[llm-gateway](../llm-gateway/README.md),
[tool-gateway](../tool-gateway/README.md),
[browser-service](../browser-service/README.md),
[browser-proxy](../browser-proxy/README.md),
[terminal-service](../terminal-service/README.md),
[k8s-mcp](../k8s-mcp/README.md),
[embedder](../embedder/README.md),
[shared](../shared/README.md),
[Helm chart](../charts/skquad/README.md).

## Archive

Finished plans and proposals are in the [archive](archive/README.md).
