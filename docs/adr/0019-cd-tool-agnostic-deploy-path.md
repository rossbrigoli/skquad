# ADR-0019: The Deploy Path Is CD-Tool-Agnostic — gitops-service Retired

- **Status:** Accepted
- **Date:** 2026-12-08
- **Deciders:** Ross, the reviewer
- **Implements:** GOVERNED-PARITY-PLAN §GP-1b follow-through (cards S-344/S-345/S-346).
- **Supersedes:** nothing; **completes** the GP-1b pivot ([ADR-0018, host shell](0018-host-shell-not-a-capability.md) sibling doc set).

## Context

GP-1 (2026-12-07) built `gitops-service`: a small in-cluster service holding
the GitOps-repo write credential, exposing a `POST /promote` endpoint that
rewrites exactly one image `tag:` line in an allowlisted file, opens a PR,
and merges per policy. It shipped, passed acceptance, and was demoted to a
reference integration the same day by GP-1b, because it hardcodes ArgoCD
semantics and one repo's layout.

Ross stated the binding principle behind the pivot:

> "We do not want the platform to be too specific on tooling. We want it to
> be generic. A company using skquad may not be using ArgoCD. They could be
> using Flux, for example."

Two follow-ups remained open:

1. The service still existed *deployed* in the reference deployment
   (`gitopsService.enabled=true`, ns `skquad-gitops`), with three blocked
   owner steps (PAT secret, control-plane registration, agent grant).
2. GP-1b assumed the portable policy layer lives in the GitOps repo
   (branch protection, required checks, CODEOWNERS). Live check (2026-12-08)
   found the reference GitOps repo **cannot host any of it** (private repo,
   free plan — GitHub returns 403 for protection/rulesets/CODEOWNERS).

## Decision

**1. Principle (binding, platform-wide): no CD-tool-specific component may
sit in a platform critical path.** Deploy governance must work whether the
client runs ArgoCD, Flux, Jenkins, or `git pull && kubectl apply` on a
cron. Governance attaches to the **git boundary** (the one universal CD
input), not to a CD controller API.

**2. `gitops-service` is retired from the deploy path.** At first it stayed
in-tree as a reference integration. It was deleted on 2026-12-12 (#400:
module, chart templates, CI job and image build). Its policy-allowlist and
tag-validation ideas belong in repo-side CI checks on the GitOps repo. At the
time of this decision:

- reference deployment sets `gitopsService.enabled=false` (in its GitOps
  repo),
- the three owner steps are void — never provision the PAT or register the
  REST resource,
- no new features.

**3. Deploy verification is generic too.** Agents answer "did my merge
deploy?" from CD-agnostic signals — CI status on the merge commit and
workload rollout/health through the existing k8s read surface — not from
an ArgoCD (or Flux) API. No CD-controller write credentials are ever
exposed to agents: push + sync in agent hands collapses the review gate.

**4. Where enforcement lives.** The capability boundary is the tool-gateway
git layer: per-agent git grants are folded (resource config ∧ ceiling ∧
constraints, ADR-0015 pattern) and the proxy refuses what the policy
refuses — repos and, since #366, **push-ref policy** (`push_refs_allow`;
e.g. deny `refs/heads/main`, allow `refs/heads/agent/*`), which replaces
branch protection where the host can't provide it (S-345). Repo-side policy
(branch protection, CODEOWNERS, required checks) is used **when the git
host offers it** — defense in depth, not a platform requirement.

## Consequences

- **Portability ↑:** the governed deploy path is now `branch → PR → merge →
  (their CD tool does its thing)` on any git host, any CD tool.
- **Push-ref policy** in the git driver (S-345 option B) landed in #366
  (`push_refs_allow`). It is the gate between an agent push and `main` on
  hosts without branch protection. Grant `refs/heads/agent/*`-style
  patterns, not `main`.
- **Reference deployment loses a moving part** (one service, one secret
  pair, one namespace workload gone); the dummy-secret/CrashLoop class of
  failure disappears from the deployment.
- **Cost of the principle:** generic layers are less ergonomic than the
  bespoke promote endpoint (no "just bump the tag" call). Accepted — the
  bespoke call was the anti-pattern.
