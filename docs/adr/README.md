# Architecture Decision Records (ADRs)

This directory records skquad's key architectural decisions. Each ADR follows
the format: **Context → Decision → Consequences → Alternatives Considered**.

## Index

Two numbers are each used by two ADRs: **0013** and **0018**. In each case a
later ADR took a number that was already in use. The files keep their numbers,
because links, code comments and history depend on them. The letter suffixes
below (0013a/0013b, 0018a/0018b) exist **only in this index**, ordered by date
added.

| ADR | Title | Status |
|-----|-------|--------|
| [0001](0001-agent-runtime.md) | Agent Runtime — Thin Custom Runtime + LiteLLM + Plugin Interface | Accepted |
| [0002](0002-llm-gateway.md) | Central LLM Gateway — LiteLLM Proxy | Accepted; per-agent LLM access control replaced by [0010](0010-ai-model-binding.md) |
| [0003](0003-scale-to-zero.md) | Scale-to-Zero — Operator-Driven | Accepted |
| [0004](0004-message-bus.md) | Async Message Bus — Postgres-Backed Queue (v1) | Accepted |
| [0005](0005-persistence.md) | Data Persistence — Postgres + pgvector | Accepted |
| [0006](0006-deployment.md) | Deployment — Vanilla K8s, Custom Operator + Helm (No OLM) | Accepted |
| [0007](0007-agent-identity.md) | Agent Identity — Owner-Created, Platform-Facilitated | Accepted; LLM access control replaced by [0010](0010-ai-model-binding.md) |
| [0008](0008-languages.md) | Language & Runtime Choices | Accepted |
| [0009](0009-workspace-as-git.md) | Workspace as Git — Repos Are the Shared Squad Workspace | Accepted (v1 scope) |
| [0010](0010-ai-model-binding.md) | "AI Model" as the grantable unit, with per-agent primary/fallback binding | Accepted, implemented (WP8 / S-113) |
| [0011](0011-layered-prompt-system.md) | Layered Prompt System (Platform / Organization / Squad / Agent) | Accepted, implemented (S-PROMPT WP1–WP6) |
| [0012](0012-builtin-platform-tools.md) | Built-in Platform Tools (exec, web_fetch, web_search) | Accepted (v1 contract); amended by S-164 and [0023](0023-per-agent-builtin-tool-grants.md) |
| [0013a](0013-embedder-runtime-selection.md) | Embedder Runtime Selection (CUDA / Vulkan / CPU) | Accepted, implemented (0.1.193–0.1.196, S-212) |
| [0013b](0013-tool-gateway.md) | Dedicated Tool Gateway for Governed Agent Egress | Accepted, implemented (TG-1…TG-4c #195; git TG-4b #198) |
| [0014](0014-browser-as-a-service.md) | Browser-as-a-Service (quarantined Playwright MCP) | Accepted, implemented (TG-6, #201). The shared pool is superseded by [0022](0022-per-agent-browser-pods.md) when `browserService.perAgent.enabled` is on (default off); the quarantine model stays |
| [0015](0015-three-party-grant-model.md) | Three-Party Grant Model with No-Escalation Invariant | Accepted, implemented (#195 ceilings, TG-8 #202 approvals) |
| [0016](0016-agent-driven-board-transitions.md) | Agent-Driven Board Transitions with Agent-Decided Review | Accepted, implemented (#250; D9 #375) |
| [0017](0017-budget-admission-control.md) | Budget Enforcement Is Admission Control, Not Interruption | Accepted, implemented |
| [0018a](0018-agent-flavors.md) | Agent Flavors Are Named, Admin-Allowlisted Toolchain Profiles | Accepted, implemented (S-294, #311) |
| [0018b](0018-host-shell-not-a-capability.md) | The Host Shell Is Not a Capability — Boundary of Agent Translation | Accepted |
| [0019](0019-cd-tool-agnostic-deploy-path.md) | The Deploy Path Is CD-Tool-Agnostic — gitops-service Retired | Accepted, implemented (push-ref policy #366; gitops-service removed #400) |
| [0020](0020-build-service-retired.md) | build-service Retired — Image Builds Belong to Client CI | Accepted, implemented (#392) |
| [0021](0021-cp-internal-workload-identity.md) | Internal Control-Plane API Uses Workload Identity, Not Network Topology | Accepted, implemented (N-a #453, N-b #454, N+1 #457) |
| [0022](0022-per-agent-browser-pods.md) | Per-Agent Browser Pods | Accepted, implemented behind `browserService.perAgent.enabled` (default `false`) |
| [0023](0023-per-agent-builtin-tool-grants.md) | Per-Agent Built-in Tool Grants | Accepted, phase 1 implemented (#446, #449, #448); phase 2 open |
| [0024](0024-in-pod-tool-call-audit.md) | In-Pod Tool Calls Reach the Audit Trail (Task Executions) | Accepted, implemented: CP + chart #492, runtime #499; web badge open (S-417) |
| [0025](0025-git-push-approval-gate.md) | Owner Approval Gate for Git Pushes to Protected Refs | Accepted, implemented: gateway #491, control plane #495, web ceiling keys #490; web field and drill open (S-420) |
| [0026](0026-platform-health-surface.md) | Platform Health Surface on the Dashboard | Accepted, implemented (S-431) |
| [0027](0027-shared-browser-proxy.md) | One Shared Browser Egress Proxy | Accepted (S-376); flag and sidecar path removed (S-433) |
| [0028](0028-exec-risk-tiers.md) | Risk Tiers and a Command Allowlist for `exec` | Accepted |
| [0029](0029-agent-egress-proxy.md) | One Shared `http-proxy` for Agent and Browser Egress | Accepted (S-467) |
| [0030](0030-browser-pods-in-squad-namespace.md) | Per-Agent Browser Pods Run in the Squad's Namespace | Accepted (S-468 browser namespace) |
| [0031](0031-streaming-chat-replies.md) | Streaming Chat Replies to the Browser over SSE | Proposed (S-477) |

### Referencing a duplicated number

Never write a bare `ADR-0013` or `ADR-0018`. Add the title or link the file:

- `ADR-0013 (embedder runtime)` → [0013-embedder-runtime-selection.md](0013-embedder-runtime-selection.md)
- `ADR-0013 (tool gateway)` → [0013-tool-gateway.md](0013-tool-gateway.md)
- `ADR-0018 (agent flavors)` → [0018-agent-flavors.md](0018-agent-flavors.md)
- `ADR-0018 (host shell)` → [0018-host-shell-not-a-capability.md](0018-host-shell-not-a-capability.md)

The a/b suffixes are index labels only. Do not use them in file names, code
comments or commit messages.

> **ADR-0010 drill (2026-09-25, S-114):** live fallback drill confirmed
> primary→fallback failover and metering (`model_used`), and confirmed the L1
> caveat — a 400-class primary error still triggers the fallback once (see
> `docs/llm-gateway.md` §Fallback drill verification).

## How to add an ADR

1. Copy the format from an existing ADR.
2. Take the next free number after the highest file in `docs/adr/`. Check
   `origin/main` right before you merge, because another open branch may have
   taken the same number. 0013 and 0018 are each used twice for this reason
   (see the index). Never renumber a merged ADR.
3. Set **Status** to `Proposed`, then `Accepted` / `Rejected` / `Superseded`.
4. If a decision changes, mark the old ADR `Superseded by [NNNN]` and add the
   new one.
