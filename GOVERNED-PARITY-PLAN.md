# Governed Parity Plan (GP series): skquad agents take over skquad build work

**Date:** 2026-12-07 · **Revised:** 2026-12-08 (GP-1c: gitops-service retired, ADR-0019) · **Supersedes:** the earlier parity plan (P-series: P0/P1/P1b/P2 all landed; P3 folded in as optional)

**Goal:** skquad agents do everything the existing host-shell agents currently do for skquad build work — research → clone → code → test → PR → CI → merge → image → deploy → verify — without breaking any platform design principle.

## 0. Design invariants (what must NOT change)

1. **Agent pods carry no secrets and have no direct egress.** All external access via tool-gateway / browser-proxy. (ADR-0015, TG series)
2. **Tool gateway is the single authorization point.** Grants are three-party (owner/admin/agent), risk-tiered, fail-closed, audited. (TG-8)
3. **Flavor = capability, not authorization.** Toolchains in the pod change nothing about grants/egress. ([ADR-0018, agent flavors](docs/adr/0018-agent-flavors.md))
4. **Server enforces board transitions; no free-form status writes.** (ADR-0016)
5. **Budget = admission control, never mid-turn interruption.** (ADR-0017)
6. **Workspace-as-git.** Pods are disposable; workspace reproducible from git + PVC cache. (ADR-0009)
7. **ArgoCD is the only applier to the cluster.** GitOps repo is single source of truth.
8. **Everything metered and audited.**

**Core reframe:** a host-shell agent's power is *one trusted agent with a host shell*. skquad's power is *capability services behind a gateway, with scoped grants*. Closing the gaps never means "give the pod more access" — it means **promoting each host capability into a governed service or resource**.

## 1. Tool translation table

| Host-shell agent today | skquad governed equivalent | Way-of-working change |
|---|---|---|
| `exec` on lab host (worktrees, npm/go) | `exec` in pod, `full` flavor (Node 22, Go 1.26) | Disposable pod, no host state; anything needing a host shell stays with the human operator / SRE |
| `kubectl` read/logs/describe | `skquad-k8s-mcp` (granted, ns-scoped) | None — parity exists, just granted per-agent |
| `kubectl apply` / direct gitops edits | **git resource write grant (WP-DEPLOY, GP-1b)** → agent branch+PR to GitOps repo; repo-side policy (branch protection, required checks, CODEOWNERS) enforces scope | Imperative apply → declarative PR; ArgoCD remains only applier (invariant 7); policy lives in the GitOps repo, not a bespoke service |
| `gh` CLI: PRs, checks, comments | `github-rest` resource (scoped PAT ceiling) | `rest_call`; deny-paths enforced by ceiling, every call audited |
| direct `git push` | git driver via gateway proxy | Already live (0.1.390 e2e fix) |
| full test suite run locally | CI as test backend + check-runs polling (WP-CI) | Push early; CI ground truth; pod runs fast unit loops only |
| `docker build` + push (docker.token) | build-service kaniko, per-agent principals (MIG-8) | Already live; agent never holds registry creds |
| task-board CLI | task-board `rest` resource | Same API surface, gateway-audited |
| `sonarq` CLI | `sonarqube` rest resource | Same |
| `session_send` to other agents | `send_message` + `board.assign` + leader planning (ADR-0016) | Sync chat pings → async board-mediated collaboration; slower but budgeted + auditable |
| `sessions_spawn` subagents | `spawn_subagent` (+ task-subagent profile) | Equivalent already |
| cron + heartbeat | `cron` builtin + `notify_owner` | Equivalent |
| web_search / web_fetch | same builtins | PARITY-P0 fixed |
| MEMORY.md / daily files | `agent_memory` + `memory_search` | Files → structured store; WP-MEM closes quality gap |
| SSH to lab hosts | **none** (`ssh` type exists in schema, no gateway driver) | Out of scope for skquad build work; if ever needed: ssh driver w/ command allowlist |

## 2. Workstreams

### GP-0 — Ops hygiene (day 1)
- Unblock the skquad build agent (currently `status=blocked` in DB).
- Verify grant set: git, github-rest, build-service, k8s-mcp, task board, sonarqube.
- Set `full` flavor as default for build agents; add per-flavor pod resource class in chart (`agentFlavors` + requests/limits tier).
- **Accept:** build-agent pod: `node -v`, `go version`, git clone via proxy, rest_call to github-rest all succeed.

### GP-1 — Deploy path (closes G2/G6) — ⚠️ PIVOTED by GP-1b, see below
GP-1 as originally built (gitops-service) shipped and passed acceptance, but was **replaced as the critical-path deploy mechanism** the same day. See GP-1b.

### GP-1b — Deploy path = git resource write grant + repo-side policy (Ross decision, 2026-12-07)
**Why:** gitops-service hardcodes ArgoCD semantics and one repo's layout (`apps/app-skquad.yaml`, tag-line rewrite). Too customer-specific to be a platform component; a client on Flux/other CD gets nothing from it. The generic, CD-agnostic answer uses primitives skquad already has:
- **skquad side (no new code):** git resource for the GitOps repo with a per-agent **write** credential via the gateway git proxy (agents never hold the raw PAT; `receive-pack` push proven in GP-2). Agent flow: clone → edit → push branch → PR via `github-rest`.
- **GitOps repo side (portable policy layer):** branch protection on `main` (no direct push; PR + required checks), path-scoped CI policy check (e.g. allowlisted files / tag-line-only diffs), CODEOWNERS / auto-merge per client preference. Merge policy is the client's choice — that is the portability gitops-service lacked.
- **Risk ownership:** the git credential is repo-wide write; the platform owner accepts this exposure and manages it with repo-side guardrails. Do not re-litigate.
- **gitops-service:** **RETIRED 2026-12-08 (GP-1c, ADR-0019)** — reference deployment disabled (`gitopsService.enabled=false`), owner steps void. Code stays in-tree as a reference integration only; its policy ideas (component allowlist, tag validation) translate into the sample repo-side CI check.
- **Accept:** agent clones the GitOps repo via git proxy, pushes a branch, opens a PR (verified live); plan/docs reflect the pivot.

### GP-2 — CI-offload workflow (closes G4)
- Convention doc + prompt guidance: in-pod = fast iteration (`go test -run`, single vitest file); full matrix = CI.
- CI visibility now: poll check-runs via github-rest with `wait_for`/`cron`. Optional later: PARITY-P3 push hook (CI workflow posts completion → skquad API wakes task). **Recommend polling first** — zero platform change; add hook only if latency hurts.
- One-time load test: full `npm ci + vitest + go ./...` inside full-flavor pod; record pass/fail + duration → sets GP-0 resource class, identifies any CI-only suites.
- Long-build policy: >~5 min work goes to CI/build-service, not background `process` in the pod (scale-to-zero + lease semantics, ADR-0003).

### GP-3 — Memory maturity (closes G5)
- Wire `skquad-embedder` (already deployed) to auto-embed memory writes; default vector-ranked retrieval.
- Follow-up slice: distillation/approval workflow (ledger gap). Post-pilot priority.

### GP-4 — Boundary doc (closes G3 honestly)
- Explicit rule, in platform docs: **host-shell tasks are not translated.** k3s incident response, lab-host ops, cross-project host work stay with the human operator / SRE. skquad agents get cluster *observability* (k8s-mcp) and *governed writes* (git resource write grant → PR; see GP-1b) — not a shell.

### GP-5 — Pilot & promotion criteria
- 2 weeks, one workstream end-to-end (skquad board UI tasks #11/#12 first), the skquad build agent only, human reviewers via the web app.
- **Promote more work when:** ≥3 tasks complete full loop (claim→code→CI→merge→image→git-PR deploy→verify) with zero host-side code touches; interventions ≤1 per task; wall-clock within 2× the host-shell baseline.

## 3. Target loop

```mermaid
flowchart LR
  B[Board task\nclaim] --> P[Pod: full flavor\nedit + fast unit tests]
  P -->|git proxy| G[(GitHub\nskquad)]
  G --> CI[CI = ground truth]
  CI -->|check-runs via github-rest| P
  G -->|merge per policy| IMG[build-service\nkaniko]
  IMG --> GS[agent git proxy\nbranch+PR to the GitOps repo\nrepo-side policy checks]
  GS --> ARGO[ArgoCD]
  ARGO -->|verify via k8s-mcp| B
```

Every arrow: grant-checked, risk-tiered, audited, budgeted — strictly more governed than a flat host-shell trust model.

## 4. Sequencing

GP-0 (day 1) → GP-1/GP-1b (pivot same day) → GP-2 (convention + load test, days) → GP-5 pilot starts → GP-3 after pilot. GP-4 is a doc, do it with GP-1.

## 5. Revision log

- **2026-12-07 (GP-1b, Ross):** deploy critical path switched from gitops-service to git resource write grant + GitOps-repo-side policy. gitops-service demoted to reference integration. Rationale: platform portability (CD-tool agnostic, repo-layout agnostic); repo-wide write risk accepted by platform owner.
- **2026-12-08 (GP-1c, Ross):** gitops-service **retired** (deployment disabled, owner steps void) — binding principle: no CD-tool-specific component in a platform critical path (client may run Flux, not ArgoCD). Enforcement moves to the git boundary: proxy push-ref policy (S-345) + repo-side policy where the git host offers it. See ADR-0019.
