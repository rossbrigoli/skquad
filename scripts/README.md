# scripts

Helper scripts for CI, releases and operations. CI runs most of them; the
rest are tools for operators. Their unit tests live in
[`tests/scripts`](../tests/scripts) and [`scripts/tests`](tests).

## Repository checks

| Script | What it checks | Where it runs |
| --- | --- | --- |
| `check_internal_names.sh` | No tracked file names internal hosts or tooling. Deliberate hits are listed in `internal-names-allowlist.txt`. `WORKLOG.md` is exempt. | CI, every PR |
| `check_docs_freshness.sh` | `docs/implementation-status.md` has a well-formed `Last reviewed:` date. `--enforce-age` also fails when the date is too old. | CI (format), weekly workflow (age) |
| `go-version-sync.py` | Every `go.mod`, Dockerfile and CI job uses the Go version in `.go-version` (`check`), and the CI runner's preinstalled Go matches it (`runner-drift`). | CI |

## Chart render checks

Each `check_*_template.sh` renders the Helm chart with `helm template` and
asserts one security-relevant shape, so a values change cannot quietly
weaken it. They run in CI's Helm chart job.

| Script | What it asserts |
| --- | --- |
| `check_auth_mode_template.sh` | `apiServer.authMode` has no default: the render fails unless it is `oidc` or `dev`. |
| `check_internal_listener_template.sh` | The api-server's internal listener, the tool gateway's workload identity (ADR-0021) and the api-server ingress policy. |
| `check_fence_canary_template.sh` | The tool gateway's fence canary can only be blocked by the gateway's cluster-CIDR exclusion, so the boundary probe means something. |
| `check_netpol_guard_template.sh` | The chart delivers the configuration for the agent pods' blocking `netpol-guard` init container. |
| `check_browser_proxy_template.sh` | The shared egress proxy is the browser's only way out (ADR-0027, ADR-0029). |
| `check_browser_per_agent_template.sh` | Per-agent browser pods render only when enabled, with their Role, quota and settings. |
| `check_runtimeclass_template.sh` | The optional sandboxed RuntimeClass for operator-built pods changes nothing unless set. |
| `check_tool_events_template.sh` | The in-pod tool-call audit switches render as exact `"true"`/`"false"` (ADR-0024). |
| `check_platform_services_template.sh` | The dashboard's platform-services list matches what the release installs (ADR-0026). |
| `check_chat_streaming_template.sh` | The chat streaming switch and the per-model opt-out reach the api-server and operator (ADR-0031). |

## CI reporting

| Script | Purpose |
| --- | --- |
| `go-coverage-gate.py` | Fails a job when a Go coverage profile is below its floor. |
| `testreport-to-sonar.py` | Converts Go, JUnit and Cobertura reports into SonarQube's formats, with repo-relative paths. |
| `sonar-severity-gate.py` | Fails the build on open critical or blocker bugs and vulnerabilities in SonarQube, and can mirror them to a task board. |

## Operations

| Script | Purpose |
| --- | --- |
| `deploycheck.sh` | "Did my change deploy?" Walks a commit through merged, published (image digest), green (CI), rolled out (digest running in the cluster) and live (health probe). Read-only, and independent of the CD tool. See [`docs/deploy-verification.md`](../docs/deploy-verification.md). |
| `chat_stream_parity.py` | Before chat streaming is turned on, checks per model that a streamed reply rebuilt as the agent runtime does matches a plain call, and that the provider reports usage on streamed calls (ADR-0031). |

## Security drills

[`security-drills/`](security-drills) holds drills that check the platform's
security properties against a running install. They are read-only against
the cluster.

| Drill | What it checks |
| --- | --- |
| `bypass_suite.sh` | Agent and browser pods have no direct internet egress, and cannot reach internal services. |
| `secret_probe.sh` | Agent pods carry no secrets in their environment. |
| `revocation_drill.sh` | How quickly a revoked grant stops working. |
| `tool_events_drill.sh` | The in-pod tool-call audit, run locally against a throwaway Postgres and control plane (ADR-0024). |
| `exec_tiers_drill.sh` | Exec risk tiers and the owner's approval, run locally the same way (ADR-0028). |

`drill-cronjob.yaml` is an example manifest that runs `bypass_suite.sh` and
`secret_probe.sh` weekly; the chart does not install it. `lib.sh` holds the
drills' shared helpers.

## Running the tests

```bash
python -m pytest tests/scripts -q              # Python helpers
bash scripts/tests/check_internal_names_test.sh
bash scripts/tests/check_docs_freshness_test.sh
bash scripts/security-drills/tests/secret_probe_test.sh
```
