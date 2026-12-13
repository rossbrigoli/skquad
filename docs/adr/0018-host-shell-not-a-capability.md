# ADR-0018: The Host Shell Is Not a Capability — Boundary of Agent Translation

- **Status:** Accepted
- **Date:** 2026-12-07
- **Deciders:** Ross, the reviewer
- **Implements:** GOVERNED-PARITY-PLAN §GP-4 (card S-336 series, skquad board).
- **Supersedes nothing;** complements ADR-0015 (three-party grant model) and ADR-0017 (budget admission control).

## Context

The governed-parity work (GP-0…GP-5) translates how a trusted host-based
agent works (one process with a shell on a lab host) into skquad's model:
capability services behind a tool gateway, each call grant-checked,
risk-tiered, audited, budgeted.

Most host-based agent tools translate cleanly (see table below). One does
not, and the honest way to close that gap is to declare it a
**non-goal**, not to pretend parity is total:

> A host-based agent's power is *one trusted agent with a host shell*. skquad's
> power is *scoped capabilities behind a gateway*. Closing gaps never
> means "give the pod more access" — it means promoting each host
> capability into a governed service, **or refusing to promote it.**

## Decision

**Rule (explicit, binding): host-shell tasks are not translated.**

Work that requires a shell on a host — k3s incident response at the node
level, inference-host operations, cross-project host file access, anything
needing root, systemd, firewalld, mounts, or SSH — stays with the
host-based agent setup (the reviewer and the owner) and the SRE (host
admin). skquad agents get:

- **Cluster observability:** `skquad-k8s-mcp` read access (namespaced,
  grant-checked) — the `kubectl get/describe/logs` equivalent.
- **Governed writes:** git resource write grant → agent branch+PR to the
  GitOps repo (repo-side policy: branch protection + required checks) →
  ArgoCD remains the only applier (invariant: no imperative apply, ever).
  (Revised same-day per GP-1b. `gitops-service` was later retired by
  [ADR-0019](0019-cd-tool-agnostic-deploy-path.md) and removed in #400.)
- **Pod exec:** the `full` flavor container — disposable, egress-restricted
  to DNS + `skquad-system`, no host state, no secrets.

They never get: a host shell, `kubectl apply`, registry credentials,
host filesystem, or SSH.

**Tasks that need a host shell are bounced, not forced.** A skquad agent
that receives such a task moves it back with a `needs-host-shell` note
(board-mediated hand-off to the host-based agent or the SRE), rather than
attempting a crippled translation of it.

### Tool translation table (reference)

| Host-based agent today | skquad governed equivalent | Way-of-working change |
|---|---|---|
| `exec` on lab host (worktrees, npm/go) | `exec` in pod, `full` flavor (Node 22, Go 1.26) | Disposable pod, no host state; anything needing a host shell stays with the host-based agent or the SRE |
| `kubectl` read/logs/describe | `skquad-k8s-mcp` (granted, ns-scoped) | Parity, granted per-agent |
| `kubectl apply` / direct gitops edits | **git resource write grant** → branch+PR to GitOps repo; repo-side policy checks | Imperative apply → declarative PR; ArgoCD only applier |
| `gh` CLI: PRs, checks, comments | `github-rest` resource (scoped PAT ceiling) | `rest_call`; ceiling-enforced, every call audited |
| direct `git push` | git driver via gateway proxy | Already live |
| full test suite locally | CI as test backend + check-runs polling | Push early; CI ground truth; pod = fast zero-dep loop only |
| `docker build` + push (docker.token) | none in the pod. Image builds run in the project's own CI, triggered by push/PR ([ADR-0020](0020-build-service-retired.md); build-service retired) | Agent never holds registry creds |
| task-board CLI | task-board `rest` resource | Same API, gateway-audited |
| `sonarq` CLI | `sonarqube` rest resource | Same |
| `session_send` to other agents | `send_message` + board assignment (ADR-0016) | Sync pings → async, budgeted, auditable |
| `sessions_spawn` subagents | `spawn_subagent` | Equivalent |
| cron + heartbeat | `cron` builtin + `notify_owner` | Equivalent |
| web_search / web_fetch | same builtins | Equivalent |
| MEMORY.md / daily files | `agent_memory` + `memory_search` | Files → structured store (see `docs/memory-semantic-search.md`) |
| **SSH to lab hosts** | **none for host-shell work.** The gateway has a governed `ssh` driver (TG-10 #205) that brokers `ssh_exec` and PTY sessions through terminal-service, with short-lived CA certs, session recording and a deny-pattern confirmation gate, all within the resource ceiling and grant. Agents get only `ssh_exec` (MIG-6 #279); the session tools are routable at the gateway but not registered to agents. By this ADR, no `ssh` grant to the lab host or cluster nodes is issued for build work | Out of scope; see below |

### SSH stance

The gateway's `ssh` driver (TG-10 #205) brokers `ssh_exec` and PTY
sessions through terminal-service. Agents get only `ssh_exec` (MIG-6
#279); the session tools are routable at the gateway but not registered
to agents. Hosts are default-deny (`hosts_allow`), a `command_allow`
allowlist is optional (unset by default), and deny-pattern hits go to
owner confirmation. This ADR's rule stands as a policy, not something the
code enforces: the driver is not used to give agents a shell
on the lab host or cluster nodes for build work, and no such grant is to be
issued. Any widening of it ships as its own card with: command allowlist
(no arbitrary shells), bastion-only routing, per-command grant + audit —
never a passthrough `ssh user@host -- anything`.

## Consequences

- The skquad / host-based-agent split is **permanent by design**, not a migration
  state awaiting completion. Promotion criteria (GP-5) apply to
  build-loop work only.
- Routing discipline lands on the board: the host-based side keeps
  host-shell tasks out of skquad queues; skquad agents bounce strays.
- The boundary is honest parity language: we tell Ross "skquad cannot do
  X" where X needs a host shell, instead of over-claiming coverage.
- No code changes; this doc is the enforceable reference for review
  ("is this task translatable?") and for future capability proposals
  (each new governed service cites this ADR + which row it promotes).
