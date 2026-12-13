# skquad Agent Runtime

The thin custom agent harness (Python, LiteLLM + plugin interface). Runs inside
each agent pod. Owns the agent's lifecycle, task-scoped context, the core work
loop, and the plugin interface. Model-agnostic and extensible.

- Design: [`docs/agent-runtime.md`](../docs/agent-runtime.md)
- Decision: [`docs/adr/0001-agent-runtime.md`](../docs/adr/0001-agent-runtime.md)

## Layout
```
agent-runtime/
├── skquad_runtime/
│   ├── runtime.py              # bootstrap, health/readiness, core loop/handler
│   ├── builtin_tools.py        # built-in tool implementations
│   ├── builtin_tools_config.py # /agents/me/tools fetch + kill switch
│   ├── subagents.py, task_subagent.py  # spawn_subagent and task subagents
│   ├── git_credential.py, git_workspace.py, workspace.py
│   └── context_compaction.py, journal.py, prompt_fetch.py, synthetic_tools.py
├── flavors/
├── tests/                      # unittest suites (test_*.py)
├── Dockerfile
└── pyproject.toml
```

## Current implementation

- Loads bootstrap config from the operator-provided `SKQUAD_*` environment.
- Reads mounted Kubernetes Secret directories for the agent credential and LLM
  gateway virtual key without returning raw secret values.
- Exposes `/healthz`, `/readyz`, `/status`, and dependency-free Prometheus text
  at `/metrics` through FastAPI. Runtime status/metrics include counters and
  state only; task payloads, summaries, message payloads, and credentials are
  not emitted.
- Provides a small control-plane client for agent-authenticated task listing,
  resource discovery, inbox listing/acknowledgement, task-context loading,
  lease-backed claiming, fenced completion/blocking, and idle/busy/error
  heartbeats.
- Provides `poll_once`, `run_inbox_once`, and `run_task_once` primitives. The
  runtime loop drains a bounded inbox batch and then processes at most one task
  per iteration so messages and tasks do not starve each other. After an idle
  iteration it long-polls the control plane for assigned task or inbox wake-ups
  before falling back to the configured poll interval.
- Enforces configurable task execution limits: `SKQUAD_TASK_TIMEOUT_SECONDS`,
  `SKQUAD_MAX_LLM_STEPS`, and `SKQUAD_TASK_SUMMARY_MAX_CHARS`.
- Keeps the execution lease alive while a task handler runs: a background
  thread refreshes the lease every `SKQUAD_HEARTBEAT_INTERVAL_SECONDS`
  (default 40s, ≈ lease/3) so long-running tasks are not mistaken for dead
  workers by the control-plane reaper. Heartbeat failures are logged and
  retried on the next tick; the thread is joined before the terminal
  complete/block/idle call so it can never heartbeat after the execution has
  left the active state.
- Provides a default `LiteLLMTaskHandler` that reads the mounted LLM gateway
  virtual key, calls the OpenAI-compatible gateway through LiteLLM using the
  explicit `SKQUAD_DEFAULT_MODEL` model alias, discovers fresh task-scoped
  context for each task, exposes only currently granted plugin tool schemas, and
  invokes authorized loaded plugin tool calls. Calls include agent, squad, and
  task metadata so the gateway can attribute metering and failure audit events.
- Loads plugin modules with importlib from `SKQUAD_PLUGIN_MODULES`, optionally
  filters them with `SKQUAD_ENABLED_PLUGINS`, and blocks tasks predictably for
  unknown tool calls or plugin invocation failures.
- Starts the task loop in the runtime process when `SKQUAD_TASK_LOOP_ENABLED`
  is true (the operator sets it true for agent pods) while still serving
  `/healthz` and `/readyz`.
- Treats `/readyz` as an execution-readiness check: when the task loop is
  enabled, required control-plane/gateway config plus both mounted Secret values
  must be present.
- Fetches task-scoped context for the assigned task before LLM execution,
  including granted active resources and recent scoped memory rows. Context is
  not cached across tasks, so permission and memory changes take effect without
  a pod restart.
- Sends non-empty completion summaries back to the control plane for bounded
  task-result and optional per-agent memory persistence.
- Provides the `skquad-agent-runtime` console script.
- Loads the agent's built-in tools each wake from `GET /api/v1/agents/me/tools`
  (platform flag AND per-agent grant, ADR-0012/ADR-0023; `browser` instead
  needs a granted Web Browser resource): files, memory_search, scheduling,
  sessions, board, messaging, spawn_subagent, web, shell and browser.
  `SKQUAD_BUILTIN_TOOLS_ENABLED=false` removes all of them.

Automatic registry package installation and artifact persistence are still
upcoming slices. Inbox handler failures are reported back
to the control plane so messages can retry, expire, or move to the dead-letter
state.

### Git access and the credential helper

The runtime image (S-T6) supports plain `git clone/fetch/push` against
the tool-gateway's git proxy, authenticated as the agent itself:

- **git is installed in the image.** The `python:3.14-slim` base image
  gets `git` and `ca-certificates` via `apt-get install
  --no-install-recommends` (see `Dockerfile`).
- **A global credential helper is configured in the image.** The
  Dockerfile writes `credential.helper = skquad-git-credential` into
  the `skquad` user's `~/.gitconfig`, so every git invocation in the
  pod uses it. Git resolves a bare helper name to the subcommand
  `git-credential-<name>`, so the image also ships a symlink
  `git-credential-skquad-git-credential → skquad-git-credential` on
  PATH (S-329: without it, plain `git clone` failed to authenticate in
  every pod). The helper is the `skquad-git-credential` console script
  over `skquad_runtime/git_credential.py`.
- **The helper answers only for the tool-gateway host.** On a git
  credential request (`get`), it compares the request's `host` **and
  separate `port` field** (protocol defaults normalised both ways — the
  live gateway listens on a non-default `:8080`, so honouring `port`
  is mandatory, S-329) against the host:port parsed from
  `SKQUAD_TOOL_GATEWAY_URL`, and stays silent for any other host, or
  when identity material is missing. When it does
  answer, it presents `username = SKQUAD_AGENT_ID` and
  `password = <agent credential>`, with the credential read at call
  time from `SKQUAD_AGENT_CREDENTIAL_PATH` (default
  `/var/run/skquad/credentials/agent`; the operator mounts the
  credential Secret there, so the path is a **directory whose files
  are the Secret keys** — the helper reads `token`/`credential`/
  `api_key`/`value` in that order, same resolution as the runtime;
  a plain file also works in dev setups). Nothing is ever written to
  disk: the credential is emitted only on the stdout pipe git reads
  from, and `store`/`erase` are deliberately no-ops so git never
  persists anything.
- **The gateway does the rest.** The tool-gateway authenticates the
  agent identity against the control-plane-delivered credential hash,
  enforces the agent's git grant (`repos_allow`, `allow_push`), and
  injects the real upstream PAT server-side. The upstream credential
  never exists in the pod — agents only ever see their own gateway
  credential, and only via this helper.
