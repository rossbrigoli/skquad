# ADR-0018: The Host Shell Is Not a Capability — Boundary of Agent Translation

- **Status:** Accepted
- **Date:** 2026-12-07
- **Deciders:** Ross, Juan, Sherlock
- **Implements:** GOVERNED-PARITY-PLAN §GP-4 (card S-336 series, skquad board).
- **Supersedes nothing;** complements ADR-0015 (three-party grant model) and ADR-0017 (budget admission control).

## Context

The governed-parity work (GP-0…GP-5) translates how the team's agent
(Sherlock) works from OpenClaw — one trusted process with a shell on the
lab host — into skquad's model: capability services behind a tool gateway,
each call grant-checked, risk-tiered, audited, budgeted.

Most OpenClaw tools translate cleanly (see table below). One does not, and
the honest way to close that gap is to declare it a **non-goal**, not to
pretend parity is total:

> OpenClaw's power is *one trusted agent with a host shell*. skquad's
> power is *scoped capabilities behind a gateway*. Closing gaps never
> means "give the pod more access" — it means promoting each host
> capability into a governed service, **or refusing to promote it.**

## Decision

**Rule (explicit, binding): host-shell tasks are not translated.**

Work that requires a shell on a host — k3s incident response at the node
level, Strix Halo operations, cross-project host file access, anything
needing root, systemd, firewalld, mounts, or SSH — stays with OpenClaw
(Sherlock/Ross) and Groot (host admin). skquad agents get:

- **Cluster observability:** `skquad-k8s-mcp` read access (namespaced,
  grant-checked) — the `kubectl get/describe/logs` equivalent.
- **Governed writes:** git resource write grant → agent branch+PR to the
  GitOps repo (repo-side policy: branch protection + required checks) →
  ArgoCD remains the only applier (invariant: no imperative apply, ever).
  (Revised same-day per GP-1b; `gitops-service` remains an optional
  reference integration.)
- **Pod exec:** the `full` flavor container — disposable, egress-restricted
  to DNS + `skquad-system`, no host state, no secrets.

They never get: a host shell, `kubectl apply`, registry credentials,
host filesystem, or SSH.

**Tasks that need a host shell are bounced, not forced.** A skquad agent
that receives such a task moves it back with a `needs-host-shell` note
(board-mediated hand-off to OpenClaw/Groot), rather than attempting a
crippled translation of it.

### Tool translation table (reference)

| OpenClaw today | skquad governed equivalent | Way-of-working change |
|---|---|---|
| `exec` on lab host (worktrees, npm/go) | `exec` in pod, `full` flavor (Node 22, Go 1.26) | Disposable pod, no host state; anything needing a host shell stays OpenClaw/Groot |
| `kubectl` read/logs/describe | `skquad-k8s-mcp` (granted, ns-scoped) | Parity, granted per-agent |
| `kubectl apply` / direct gitops edits | **git resource write grant** → branch+PR to GitOps repo; repo-side policy checks | Imperative apply → declarative PR; ArgoCD only applier |
| `gh` CLI: PRs, checks, comments | `github-rest` resource (scoped PAT ceiling) | `rest_call`; ceiling-enforced, every call audited |
| direct `git push` | git driver via gateway proxy | Already live |
| full test suite locally | CI as test backend + check-runs polling | Push early; CI ground truth; pod = fast zero-dep loop only |
| `docker build` + push (docker.token) | build-service kaniko, per-agent principals | Agent never holds registry creds |
| `kb` CLI (Kanbunny) | `kanbunny` rest resource | Same API, gateway-audited |
| `sonarq` CLI | `sonarqube` rest resource | Same |
| `session_send` to Groot/Pedro | `send_message` + board assignment (ADR-0016) | Sync pings → async, budgeted, auditable |
| `sessions_spawn` subagents | `spawn_subagent` | Equivalent |
| cron + heartbeat | `cron` builtin + `notify_owner` | Equivalent |
| web_search / web_fetch | same builtins | Equivalent |
| MEMORY.md / daily files | `agent_memory` + `memory_search` | Files → structured store (see `docs/memory-semantic-search.md`) |
| **SSH to strix/lab** | **none** — `ssh` resource type exists in the registry schema, **no gateway driver** | Out of scope; see below |

### SSH stance

The resource registry schema accepts an `ssh` type, but the gateway has no
SSH driver and none is planned for build work. If a governed SSH path is
ever genuinely needed, it ships as its own card with: command allowlist
(no arbitrary shells), bastion-only routing, per-command grant + audit —
never a passthrough `ssh user@host -- anything`.

## Consequences

- The skquad↔OpenClaw split is **permanent by design**, not a migration
  state awaiting completion. Promotion criteria (GP-5) apply to
  build-loop work only.
- Routing discipline lands on the board: Juan/OpenClaw side keeps
  host-shell tasks out of skquad queues; skquad agents bounce strays.
- The boundary is honest parity language: we tell Ross "skquad cannot do
  X" where X needs a host shell, instead of over-claiming coverage.
- No code changes; this doc is the enforceable reference for review
  ("is this task translatable?") and for future capability proposals
  (each new governed service cites this ADR + which row it promotes).
