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
| **In pod** (fast loop, seconds) | the narrowest check that answers the current question | `go test -run TestName ./pkg/...`, one vitest file (`npx vitest run src/x.test.ts`), `go vet` on a package, `tsc --noEmit` while iterating, lint on changed files |
| **CI** (ground truth, minutes) | everything else, always, before merge | full `go test ./...` matrix, full vitest suite, integration smoke, helm contract, SCA/Sonar, cross-component builds |

Rules of thumb:

1. **Never trust in-pod green as merge evidence.** CI green is the merge
   gate; the pod loop only tells you whether it's worth pushing.
2. **Never run the full matrix in the pod by default.** The one-time load
   test (below) exists to find the rare suite that CI cannot run; absent a
   documented CI-only suite, CI covers everything.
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
3. Merge per repo policy (squash, all checks green). Tag promotes go
   through **gitops-service** (GP-1), never a hand-edit of k3s-cluster.

## One-time load test (full-flavor pod)

Run once inside the full-flavor agent pod (GP-0 resource class
`250m/1Gi → 2/2Gi`) to (a) validate the tier is sized for the fast loop and
(b) find CI-only suites. Results live on the GP-2 card; summary:

| Suite | In full-flavor pod | Verdict |
|-------|--------------------|---------|
| _(filled by load test — see card 9139564b)_ | | |

## Related

- `docs/ci-cd.md` — what CI runs and how images publish
- `docs/execution-reaper.md`, ADR-0003 — lease/scale-to-zero semantics
- `gitops-service/README.md` — governed tag promotes (GP-1)
