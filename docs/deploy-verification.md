# Deploy verification (CD-tool-agnostic)

> **Status:** Implemented as `scripts/deploycheck.sh` + this procedure (GP-1e,
> [ADR-0019](adr/0019-cd-tool-agnostic-deploy-path.md)). Agents answering
> "did my change deploy?" use ONLY the generic signals below. No CD-controller
> (ArgoCD/Flux) write API is ever called by an agent.

## Why

skquad's governed deploy path must not assume any particular CD tool
([ADR-0019](adr/0019-cd-tool-agnostic-deploy-path.md)): a client may run Flux,
ArgoCD, Jenkins, or `kubectl set image` in a runbook. The *outcome* of a deploy
is observable without asking any CD controller about itself, through signals
that exist no matter which tool produced them. Verification against the outcome
also survives CD upgrades; verification against a CD's own status API does not.

Two hard rules:

1. **No CD-controller write credentials, ever.** A token that can trigger
   sync/rollback/delete collapses the review gate: push + self-sync = direct
   write access to production state. Governance lives at the git boundary
   (tool-gateway push-ref policy, S-345) — verification is read-only.
2. **Digests, not tags.** Mutable tags (`latest`, even `0.1.427` reused across
   rebuilds) are not proof. The OCI manifest digest is the artifact's identity;
   the verification chain ends by comparing digests.

## The five generic signals

| # | Stage | Question | Generic source | Catches |
|---|-------|----------|----------------|---------|
| 1 | MERGED | Is the commit on the deployment branch? | `git ls-remote` (agent's existing git-proxy access) | merged-to-PR-branch only; rebase lost the commit |
| 2 | PUBLISHED | Does the built artifact exist? | OCI registry HTTP API (anonymous pull token + manifest HEAD) | CI build failed/never ran; tag never pushed |
| 3 | GREEN | Did CI pass on the merge commit? | git-host commit-status/check-runs API (read-only REST resource) | merge with failing/flaky checks; required-check bypass |
| 4 | ROLLED | Is the running workload the artifact? | k8s read surface (`status.imageID` digest + rollout counters) — via k8s-mcp read or kubectl get | CD never synced; stuck/partial rollout; wrong digest running |
| 5 | LIVE | Does the app answer? | app health endpoint (HTTP 2xx) | rolled but broken (config/runtime failure) |

Stage 4 is the heart of the design: `kubectl get pod -o json` shows
`containerStatuses[].imageID` — the **digest actually running** — regardless of
whether ArgoCD, Flux, or a human put it there. Any CD tool that results in a
Kubernetes workload satisfies this; a CD tool that doesn't touch k8s is out of
scope for this platform.

### Stage semantics

- **MERGED**: `git ls-remote origin refs/heads/main` contains the expected
  commit SHA (exact match on the ref line, not `contains`).
- **PUBLISHED**: `HEAD /v2/<repo>/manifests/<tag>` (with the registry's
  anonymous pull token — GHCR and Docker Hub both support this) returns 200 and
  a `Docker-Content-Digest`. Record it.
- **GREEN**: optional re-confirm — CI already gated the merge. If richer CI
  detail is needed, register a **read-only generic REST resource** on the
  git-host's status API through the tool-gateway (allow-listed GET paths only);
  keep the API boundary tool-agnostic (commit-status is git-host, not
  CD-tool-specific).
- **ROLLED**: for each target workload:
  `metadata.generation <= status.observedGeneration`,
  `status.updatedReplicas == spec.replicas`,
  `status.readyReplicas == spec.replicas`, and every pod's
  `imageID` digest ∈ {manifest digest, its child image digests}.
- **LIVE**: `GET /healthz` (or the service's documented probe) returns 2xx.

## Tool

`scripts/deploycheck.sh` runs stages 1–2 always, 4 when `kubectl` + a
kubecontext are available (otherwise it prints the exact read-only queries for
the k8s-mcp read surface), and 5 when `--url` is given. Exit 0 only if every
attempted stage passed; each stage prints one `STAGE <name> PASS|FAIL|SKIP`
line for machine reading.

```bash
scripts/deploycheck.sh \
  --repo https://github.com/rossbrigoli/skquad.git \
  --expect-sha "$(git rev-parse origin/main)" \
  --image ghcr.io/rossbrigoli/skquad-api-server:0.1.427 \
  --namespace skquad-system --workload deploy/skquad-api-server \
  [--kubectl] [--url https://skquad.rossbrigoli.com/api/healthz]
```

Inside an agent pod (no kubectl): run without `--kubectl`, execute the two
printed k8s-mcp reads, and confirm the digest matches the printed
`PUBLISHED digest`.

## Failure-mode map

| Symptom | Stage that fails | Likely cause |
|---------|-----------------|--------------|
| SHA not on main | MERGED | PR merged elsewhere / force-push rewrote history |
| 401/404 manifest | PUBLISHED | images workflow failed; wrong tag formula |
| Checks red | GREEN | bad merge; check bypass |
| digest ≠ published | ROLLED | CD hasn't synced; pin not bumped; rollback happened |
| `updatedReplicas < replicas` | ROLLED | stuck rollout (image pull fail, crashloop, PDB) |
| ready but 5xx | LIVE | runtime/config break |

## Anti-patterns (rejected by design)

- Calling ArgoCD/Flux APIs (even read-only) in the critical path — status
  schemas are tool-specific and versioned; they leak a CD dependency into every
  agent workflow.
- Any agent holding sync/rollback credentials — see rule 1.
- Trusting `kubectl apply` exit codes as verification — apply is not the
  deployer here, and apply-success ≠ rollout-complete.
- Comparing image *tags* in `spec` — spec says what *should* run;
  `status.imageID` says what *is* running.
