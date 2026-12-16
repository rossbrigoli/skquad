# Contributing to skquad

Thanks for your interest in skquad. This guide covers how to propose a
change, how to set up a development environment, and what a pull request
needs before it can be merged.

## Ways to contribute

- **Report a bug** or **request a feature** with the
  [issue templates](https://github.com/rossbrigoli/skquad/issues/new/choose).
  Search existing issues first.
- **Improve the docs.** Corrections are always welcome; the docs should
  describe how skquad works today.
- **Send a pull request.** For anything larger than a small fix, open an
  issue first so the approach can be agreed before you write the code.

**Security problems:** please do not open a public issue. Report them
privately to the maintainers.

## Before you start

- **Read the architecture.** Start with
  [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) and the
  [documentation index](docs/README.md). The security model (default-deny
  networking, governed egress through the gateways, agents that hold no
  credentials) is load-bearing: a change must not weaken it.
- **Architecture changes need an ADR.** If your change alters how
  components talk to each other, adds a component, or changes a security
  boundary, write an [architecture decision record](docs/adr/README.md)
  first and get it reviewed. Use the next free number; never renumber an
  existing ADR.

## Repository layout

| Path | What it is | Language |
| --- | --- | --- |
| [`control-plane/`](control-plane/README.md) | API server: REST API, auth, RBAC, registry, messaging, metering | Go |
| [`web/`](web/README.md) | Web app | TypeScript, Next.js |
| [`operator/`](operator/README.md) | Kubernetes operator for squads and agents | Go |
| [`agent-runtime/`](agent-runtime/README.md) | The runtime inside each agent pod | Python |
| [`llm-gateway/`](llm-gateway/README.md) | LiteLLM proxy configuration and callbacks | Python |
| [`tool-gateway/`](tool-gateway/README.md) | Governed egress for agent tool calls | Go |
| [`browser-service/`](browser-service/README.md) | Headless browser as an MCP server | TypeScript |
| [`browser-proxy/`](browser-proxy/README.md) | Egress forward proxy for browsers and agents | Go |
| [`terminal-service/`](terminal-service/README.md) | Governed SSH | Go |
| [`k8s-mcp/`](k8s-mcp/README.md) | Scoped Kubernetes MCP server | Go |
| [`embedder/`](embedder/README.md) | Embedding server for agent memory | llama.cpp |
| [`shared/`](shared/README.md) | Security code shared by several Go services | Go |
| [`charts/skquad/`](charts/skquad/README.md) | Helm chart | Helm |
| [`scripts/`](scripts/README.md), [`tests/`](tests/README.md) | CI checks, drills and cross-component tests | Bash, Python |
| [`docs/`](docs/README.md) | Design and operations documentation | Markdown |

## Development setup

| Tool | Version | Needed for |
| --- | --- | --- |
| Go | the version in [`.go-version`](.go-version) | Go components |
| Python | 3.11 | agent-runtime, llm-gateway, scripts |
| Node.js | 22 | web, browser-service |
| npm | 11 | updating a `package-lock.json` (older npm drops platform fields) |
| Helm | 3 | the chart and its render checks |
| Docker | any recent | building images |
| PostgreSQL | 16 | the control-plane tests that need a database |

Every component builds and tests on its own; you only need the tools for the
parts you change. The component READMEs give the exact commands.

## Making a change

1. **Branch** from `main`. Keep each pull request to one logical change.
2. **Write tests** for the behaviour you add or change, and keep the existing
   tests passing. A refactor that splits a function should test the new
   pieces.
3. **Update the docs** in the same pull request:
   - the component's `README.md` when its configuration, endpoints or
     commands change;
   - the matching design doc in [`docs/`](docs/README.md) when behaviour or
     an API changes;
   - an ADR when an architectural decision changes.
4. **Log the change** in [`WORKLOG.md`](WORKLOG.md): append an entry at the
   bottom with the objective, the files changed, the commands you ran and the
   result.
5. **Open the pull request** with a title in the form
   `type(scope): summary`, for example `fix(tool-gateway): deny empty host`.
   Types: `feat`, `fix`, `refactor`, `docs`, `test`, `build`, `ci`, `chore`.
   Pull requests are squash-merged, so the title becomes the commit message.
   In the description, say what changed and why, how you tested it, and
   anything an operator must do when deploying it.

### Running the checks locally

| Component | Commands |
| --- | --- |
| Go modules (`control-plane`, `operator`, `tool-gateway`, `terminal-service`, `browser-proxy`, `k8s-mcp`, `shared`) | `go vet ./...` and `go test ./...` in the module folder |
| `control-plane` database tests | set `SKQUAD_TEST_DATABASE_URL` to a Postgres URL; without it those tests are skipped |
| `web` | `npm ci`, `npm test`, `npm run build` |
| `browser-service` | `npm ci`, `npm test` |
| `agent-runtime` | `pip install -e .`, then `python -m unittest discover -s tests` |
| `llm-gateway` | `python -m unittest discover -s tests -t tests` |
| Helm chart | `helm lint charts/skquad --set toolGateway.internalToken=dummy --set apiServer.authMode=oidc`, then the `scripts/check_*_template.sh` render checks |
| Cross-component | `python3 -m unittest discover -s tests/integration` and `python -m pytest tests/scripts` |

## What CI requires

Every CI job must pass before a pull request is merged:

- **Tests and coverage.** Each component's tests run in CI. Most components
  also have a coverage floor, and a change that drops coverage below it
  fails.
- **Code quality.** SonarQube analyses every pull request. The quality gate
  fails on new issues, and the build fails on any open critical or blocker
  bug or vulnerability. Fix findings in the code; mark one as a false
  positive only when it really is one, with a comment explaining why.
- **Security scans.** Dependency (SCA) and static (SAST) scans run on every
  pull request, and images are scanned when they are published.
- **Chart render checks.** The chart is linted and rendered, and the
  security-relevant shapes are asserted (see [`scripts/`](scripts/README.md)).
- **Repository hygiene.** No tracked file may contain private hostnames or
  internal tool names (`scripts/check_internal_names.sh`), and
  `docs/implementation-status.md` must keep a valid `Last reviewed:` date.

## Compatibility rules

- **The chart and the images can be upgraded separately.** A new chart
  value must work with the previous release's images, so new behaviour is
  either off by default or safe for an older image to ignore.
- **Database migrations only move forward.** Never edit a migration that
  has been released; add a new one.
- **Security defaults fail closed.** A missing or malformed setting must deny
  access, never widen it.

## Style

- **Go:** `gofmt`, small functions, errors wrapped with context. Keep
  cognitive complexity at 15 or below per function.
- **TypeScript:** the existing ESLint and Prettier settings (print width
  120). Do not reformat files you are not otherwise changing.
- **Python:** standard library first; type hints on new code.
- **Docs:** describe the product as it is, in the present tense. Plans and
  progress notes belong in issues and pull requests, not in `docs/`.

## License

skquad is licensed under the [Apache License 2.0](LICENSE). By contributing,
you agree that your contributions are licensed under the same terms.
