# CI-offload: pod = fast loop, CI = test backend

> **Status:** Convention (GP-2, GOVERNED-PARITY-PLAN §GP-2). Closes G4:
> agents stopped treating the pod as the test ground truth. CI is the
> ground truth; the pod is a scratchpad with a fast inner loop.

## Why

Agent pods are ephemeral, resource-tiered (`agentFlavors` resources, GP-0),
and scale to zero between wakes (ADR-0003 lease semantics). A full test
matrix run inside a pod is slow, competes with the agent's own turn budget,
and — critically — is **not authoritative**: nothing downstream trusts a
green suite that only ran inside someone's transient container. GitHub
Actions already runs the full matrix on every PR and every push to `main`;
making it the single test backend costs the agent one push and one wait.

## The convention

| Where | What runs | Examples |
|-------|-----------|----------|
| **In pod** (fast loop, seconds) | zero-dependency checks on code you just wrote | `gofmt -l`, `node --check`, `python -m py_compile`, `git diff` review, scripts from the stdlib only |
| **CI** (ground truth, minutes) | everything that resolves dependencies, always, before merge | `go vet`/`go test ./...` (any module fetch), vitest/`next build` (any `npm ci`), integration smoke, helm contract, SCA/Sonar |

If a future flavor image pre-warms the dependency caches, `go test -run
TestName ./pkg/...` and single-file vitest graduate into the in-pod loop;
until then they will simply fail on the fetch (see load test).

Rules of thumb:

1. **Never trust in-pod green as merge evidence.** CI green is the merge
   gate; the pod loop only tells you whether it's worth pushing.
2. **The full matrix is CI-only by construction** (see load test below):
   pods have no artifact-registry egress, so anything that resolves
   dependencies cannot run in-pod at all. Plan for push-early, CI-verifies.
3. **Anything expected to exceed ~5 minutes goes to CI or build-service —
   never a background `process` in the pod.** The pod may scale to zero
   mid-run and the lease dies with it; a CI job or a build-service job is
   durable, observable, and leaves an artifact.

## CI visibility from the pod

There is no push hook (deliberately — PARITY-P3 stays optional until
polling latency actually hurts). The agent drives CI like any external
system:

1. `git push` the branch through the git gateway proxy, open the PR via
   `github-rest` (`POST /repos/{owner}/{repo}/pulls`).
2. Watch it with **`wait_for`** (S-330): the platform polls an HTTPS GET +
   condition on your behalf — zero LLM tokens while waiting — and wakes you
   with a task carrying the outcome. Minimum interval is 600 s; for a
   sub-10-min suite a short in-turn poll loop is fine instead.

   ```text
   wait_for add
     title: "CI for PR #NNN"
     url:   https://api.github.com/repos/rossbrigoli/skquad/actions/runs?head_sha=<sha>&per_page=1
     done_when: {json_field: "workflow_runs.0.status", equals: "completed"}
     deadline: <now + ~1h>
   ```

   `conclusion` (`success`/`failure`) is the field to branch on once the
   run completes; a failure means read the annotations via `github-rest`,
   fix, push, repeat.
3. Merge per repo policy (squash, all checks green). Tag bumps in the
   GitOps repo go through the agent **git resource write grant** branch+PR
   flow (GP-1b), never a hand-edit of k3s-cluster.

## One-time load test (full-flavor pod, 2026-12-07)

Run inside the live full-flavor pod (GP-0 class `250m/1Gi → 2/2Gi`, agent
`48da5ca3`), results on card 9139564b:

| Suite | In full-flavor pod | Verdict |
|-------|--------------------|---------|
| `git clone` via gateway proxy | **3.1 s** | fast loop fetch ✅ |
| `gofmt -l` (whole control-plane) | **0.2 s** | in-pod ✅ (zero-dep check) |
| `go mod download` | **fails ~22 s**: `proxy.golang.org … connection refused` | **CI-only** |
| `go vet` / `go test ./...` | hangs on module fetch (killed at 30 s) | **CI-only** |
| `npm ci` (web) | hangs on blocked registry; killed at 4 m 10 s | **CI-only** |
| `vitest` full suite | not runnable (no `node_modules`) | **CI-only** |

Why: agent-pod egress is DNS + `skquad-system` platform services only
(`default-deny` + `allow-skquad-platform-egress` NetworkPolicies) — there is
no route to `proxy.golang.org` or `registry.npmjs.org`, and the flavor image
ships toolchains but no dependency cache. So the split is **structural, not
preferential**: anything that resolves dependencies is CI-only until either
(a) the full-flavor image pre-warms the skquad repo's module/npm caches, or
(b) an artifact-proxy route is added through the gateway (wider attack
surface; not recommended). Until then the in-pod fast loop is exactly:
git via proxy, `gofmt`/`node --check`/`python -m py_compile`, diff review —
and **CI is the first place any dependency-touching check can run**. Push
early, let CI be the loop.

Also found: the runtime container's PATH omits `/usr/local/go/bin` (the
operator's exec env overrides the image ENV); the flavor image now symlinks
`go`/`gofmt` into `/usr/local/bin` so the fast loop works regardless.

## Related

- `docs/ci-cd.md` — what CI runs and how images publish
- `docs/execution-reaper.md`, ADR-0003 — lease/scale-to-zero semantics
- `gitops-service/README.md` — reference integration: policy-holding tag
  promotes (GP-1, superseded on the critical path by GP-1b)
