# CI/CD

> **Status:** Implemented validation CI, container image build/publish, and a
> lab GitOps deployment target with immutable image-tag promotion.

The GitHub Actions workflow in `.github/workflows/ci.yml` is the main quality
gate for the monorepo. It runs on pushes to `main` and on pull requests. CI is
also the authoritative test backend for agent pods — see
[CI-offload](ci-offload.md) for the pod-fast-loop convention.

The image workflow in `.github/workflows/images.yml` builds deployable
containers for every charted component. Pull requests build the images without
publishing. Pushes to `main` and `v*.*.*` tags publish to GHCR. The workflow
also mirrors to Docker Hub when Docker Hub repository secrets are configured.

Publishing waits for CI on `main`: the `CI gate` job fails when the CI run
it follows did not succeed. A CI run that concurrency cancelled because a newer
push to `main` superseded it is the exception: the whole Images run is skipped
rather than failed, and the newer commit's run publishes.

Since S-141 the workflow opens with a `version` job that computes the release's
semantic version (`major.minor.build`, build auto-incremented from the run
number) and stamps it on every component image plus `SKQUAD_VERSION` /
`SKQUAD_COMMIT` build args. See [versioning](versioning.md).

The lab deployment is managed from a separate GitOps repo through
the ArgoCD Application `apps/app-skquad.yaml`. It tracks this repository's
`charts/skquad` path on `main`, deploys into `skquad-system`, pins the promoted
GHCR `sha-<short-sha>` image set, and sets `apiServer.authMode: oidc`
explicitly (the chart has no default auth mode since S-361).

Agent-side verification that a promotion actually landed is CD-tool-agnostic —
see [deploy verification](deploy-verification.md) and `scripts/deploycheck.sh`
(no CD-controller API is ever called; CI + registry + k8s read signals only).

## Validation Jobs

| Job | Checks |
|-----|--------|
| Versioning | unit tests for the release-version computation (`major.minor.build`) and a `version.json` load check |
| Scripts (python helpers) | unit tests for `scripts/*.py`, coverage gate 90%; offline security-drill probe tests; docs freshness check tests and the check itself in PR mode (see [Docs Freshness Check](#docs-freshness-check)) |
| Go version sync | `.go-version` matches every `go.mod`, Dockerfile and `setup-go` pin |
| Runner Go drift guard | self-hosted runner Go toolchain matches `.go-version` (self-hosted runner only) |
| Control plane | `go vet` and `go test` in `control-plane/`, with the Postgres store tests against a pgvector service, coverage gate 62% |
| Shared library | `go vet` and `go test` in `shared/` |
| Tool gateway | `go vet` and `go test` in `tool-gateway/`, coverage gate 78% |
| Terminal service | `go vet` and `go test` in `terminal-service/`, coverage gate 68% |
| Browser proxy | `go vet` and `go test` in `browser-proxy/`, coverage gate 74% |
| Browser service | `npm ci`, TypeScript build and `node --test` in `browser-service/` |
| K8s MCP server | `go vet` and `go test` in `k8s-mcp/`, coverage gate 70%, image build |
| Operator | `go vet` and `go test` in `operator/`, coverage gate 78% |
| Agent runtime | installs the Python package, runs the tests with coverage (gate 80%), and compiles runtime/test modules |
| LLM gateway | validates Python project metadata/config, builds the gateway image, imports the Skquad LiteLLM callback inside the image, checks generated Prisma client artifacts against Postgres, and smoke-tests LiteLLM readiness against Postgres |
| Integration smoke | representative cross-component API, outbox, operator, runtime and Helm contract checks from `tests/integration` |
| Helm chart | `helm lint`, the fence canary, per-agent browser and auth mode chart-shape checks (`scripts/check_*_template.sh`), default (`authMode=oidc`) and acknowledged dev-auth renders, provider-configured gateway and IngressRoute renders (all with a dummy `toolGateway.internalToken` and an explicit `apiServer.authMode`), and a check that the render fails without that token. The auth mode check (S-361) proves the render fails without `apiServer.authMode` and for `dev` without `apiServer.devAuth.acknowledgeInsecure` |
| Web | deterministic `npm ci`, tests with coverage, and `next build` |
| Security — SonarQube | SonarQube analysis of every component (Go, Python, TypeScript, chart) with Go coverage from each Go job, and a Critical/High severity gate that **fails the job** (self-hosted runner; skipped for Dependabot) |
| Security — SCA | `govulncheck` (control-plane, operator, shared, tool-gateway, browser-proxy, terminal-service, k8s-mcp), `pip-audit` (agent-runtime, llm-gateway) and `npm audit` (web and browser-service, high and above, dev dependencies included) on the self-hosted runner. The only ignores are the four orjson advisories on llm-gateway, which have no fixed release; each ignore in `ci.yml` carries its reason and the date it was last checked |
| Security — SAST (gosec) | `gosec -severity high` on every production Go module (control-plane, operator, tool-gateway, terminal-service, browser-proxy, shared, k8s-mcp) on the self-hosted runner; triaged false positives carry an inline `#nosec <rule> -- <reason>` |

Every Go module and the browser service has its own test job (S-363). Before
S-363, `terminal-service`, `browser-proxy` and `browser-service` were only
covered by vulnerability scanning.

Dependabot (`.github/dependabot.yml`) opens weekly update PRs for GitHub
Actions, every Go module, both npm projects, both Python projects, and the base
images of agent-runtime, llm-gateway, control-plane, tool-gateway, operator and
terminal-service. It cannot read a base image set by a build `ARG`
(browser-service, embedder, the agent-runtime `full` flavor, and every
`golang:${GO_VERSION}` build stage). Images on a tag without a version to move
(distroless `nonroot`, `node:22-alpine`) pick up their latest patch release on
every image build. The comments in `dependabot.yml` list these cases and the
reason for each ignore.

The **Image scan** workflow (`.github/workflows/image-scan.yml`, S-441) runs
[Grype](https://github.com/anchore/grype) against every published image's
`latest` tag after each Images run on main and once a day, so it also catches
CVEs published after an image was built. It sees what the dependency scanners
cannot: OS packages and binaries that come with the base images. Each job
writes a severity table and the fixable High/Critical findings to the run
summary and keeps the full JSON report as an artifact for 14 days. A job
fails on any High/Critical finding that has a fix and is not ignored
(`GATE: "true"` since 2026-12-15, after S-441 brought every image to zero).
A red scan does not block publishing or deploys; it means an image needs a
rebuild, a base image bump or a documented ignore. The Dockerfiles take OS
security updates at build time, so a rebuild fixes most findings. Findings
that do not apply or cannot be fixed yet go in `.grype.yaml`, each with a
reason, a card and the date it was last checked. Grype is a release binary
pinned by version and SHA-256, not a third-party action. A PR that changes the
workflow or `.grype.yaml` runs it too.

## Current Boundaries

- Image-tag promotion is currently a deliberate GitOps commit to the
  deployment repo's `apps/app-skquad.yaml`; fully automated image
  updater wiring is still optional follow-up work.
- Kubernetes server-side dry-runs are still done locally against the lab
  cluster when a chart change needs API admission validation.
- Lab deployment promotion is considered complete only after ArgoCD applies the
  pinned `sha-<short-sha>` image set and the deployed workloads become healthy.
- The web job builds the current authenticated app shell plus first-pass squad,
  agent, task, registry, grant, admin, identity, and chat workflow UI. Rich
  charts, drag and drop, live updates, and guided onboarding are tracked
  separately.

## Image Publishing

Published images use the GHCR namespace `rossbrigoli`:

| Component | Image |
|-----------|-------|
| API server | `ghcr.io/rossbrigoli/skquad-api-server` |
| Operator | `ghcr.io/rossbrigoli/skquad-operator` |
| Agent runtime | `ghcr.io/rossbrigoli/skquad-agent-runtime` |
| LLM gateway | `ghcr.io/rossbrigoli/skquad-llm-gateway` |
| Web | `ghcr.io/rossbrigoli/skquad-web` |
| Tool gateway (also runs the fence canary) | `ghcr.io/rossbrigoli/skquad-tool-gateway` |
| K8s MCP server | `ghcr.io/rossbrigoli/skquad-k8s-mcp` |
| Embedder | `ghcr.io/rossbrigoli/skquad-embedder` (CUDA variant: same image, tags with a `-cuda` suffix) |
| Terminal service | `ghcr.io/rossbrigoli/skquad-terminal-service` |
| Browser service | `ghcr.io/rossbrigoli/skquad-browser-service` |
| Egress proxy (`http-proxy`, built from `browser-proxy/`) | `ghcr.io/rossbrigoli/skquad-browser-proxy` and `ghcr.io/rossbrigoli/skquad-http-proxy`: the same build under both names (ADR-0029 D7); the chart pulls `skquad-browser-proxy` until clusters pin a tag published under both |
| Agent flavor `full` | `ghcr.io/rossbrigoli/skquad-agent-full` |

Tags:

- `sha-<short-sha>` on every publish.
- `<version>` (`major.minor.build`, e.g. `0.1.503`) and `<major>.<minor>` on
  every publish from `main` (after a successful CI run; see
  [versioning](versioning.md)).
- `latest` on the default branch.
- `<semver>` and `<major>.<minor>` on `v*.*.*` tags.

Docker Hub mirroring uses the namespace `brigss007` and expects GitHub Actions
secrets:

- `DOCKERHUB_USERNAME`
- `DOCKERHUB_TOKEN`

## Docs Freshness Check

`docs/ARCHITECTURE.md` is the architecture overview. Its
`Last reviewed: YYYY-MM-DD` line near the top records when someone last
re-checked it against the code and chart. `scripts/check_docs_freshness.sh` reads that line:

| Mode | Where | Fails when | Stale date (older than `MAX_AGE_DAYS`, default 45) |
|------|-------|------------|-----------------------------------------------------|
| PR mode (default) | CI `Scripts` job, on pull requests and pushes to `main` | the line is missing, malformed, not a real date, or in the future (one day of grace for time zones east of UTC) | `::warning::` annotation, exit 0 |
| `--enforce-age` | `.github/workflows/docs-freshness.yml`, weekly cron and `workflow_dispatch` | the same, plus a stale date | `::error::` annotation, exit 1 |

So a stale overview never fails an unrelated pull request; it fails only the
weekly scheduled run. That run's notice is GitHub's own scheduled-run failure
email (sent to whoever last changed the workflow's cron line) plus the failed
run in the Actions tab; unlike `go-drift-weekly.yml` it does not comment on a
task-board card, so it can stay on a GitHub-hosted runner. To clear it, re-check
the overview against the code and update the date. The script's own tests are
`scripts/tests/check_docs_freshness_test.sh`, run in the same CI job.

## Follow-Up Work

- Add slower cluster-backed end-to-end tests for real agent pod execution and
  GitOps rollout once representative fixtures are available.
- Optionally replace manual GitOps promotion commits with ArgoCD Image Updater
  or a guarded workflow that opens promotion pull requests.
