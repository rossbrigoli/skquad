# skquad Agent Runtime

The agent harness that runs inside each agent pod. It is a thin, custom
harness written in Python on LiteLLM, with a plugin interface, and it does
not depend on any particular model. It owns:

- the agent's lifecycle and the work loop for tasks and inbox messages;
- chat turns;
- the context for each task;
- the tools the agent may call.

See also:

- Design: [`docs/agent-runtime.md`](../docs/agent-runtime.md)
- Decision: [ADR-0001](../docs/adr/0001-agent-runtime.md)

## How it works

### Bootstrap and health

- The runtime reads its configuration from the `SKQUAD_*` env vars that the
  operator sets.
- It reads the agent credential and the LLM gateway virtual key from the
  mounted Secret directories. Their values are never logged or returned.
- It serves `/healthz`, `/readyz`, `/status` and Prometheus text at
  `/metrics` (FastAPI). These carry counters and state only, never task
  payloads, summaries, messages or credentials.
- `/readyz` checks that the runtime can actually work. With the task loop on,
  the control-plane and gateway settings and both mounted Secrets must be
  present.

### Work loop

With `SKQUAD_TASK_LOOP_ENABLED` set (the operator sets it for agent pods),
the runtime runs its loop alongside the health server.

- **One iteration.** It drains a bounded batch of inbox messages, then works
  at most one task. This way neither messages nor tasks starve. After an idle
  iteration it long-polls the control plane for new work, and falls back to
  the poll interval.
- **Claiming tasks.**
  - Tasks are claimed with a lease. A background thread refreshes the lease
    every `SKQUAD_HEARTBEAT_INTERVAL_SECONDS` (default 40 s, about a third of
    the lease), so the control plane's reaper does not mistake a long task
    for a dead worker.
  - The heartbeat thread stops before the final complete, block or idle call.
  - Completion and blocking are fenced by the lease.
- **Limits.** `SKQUAD_TASK_TIMEOUT_SECONDS`, `SKQUAD_MAX_LLM_STEPS` and
  `SKQUAD_TASK_SUMMARY_MAX_CHARS` bound each task.
- **Context.** Each task loads its own context: granted active resources and
  recent scoped memory. Nothing is cached across tasks, so grant and memory
  changes apply without a restart.
- **Large tasks.** A long task can hand work to a task subagent. The context
  window is compacted in tiers as it fills.
- **Resuming.** A task that is re-claimed after a crash resumes from its
  per-task journal.
- **Results.** Completion summaries go back to the control plane, which
  stores them as the task result and, optionally, as agent memory.
- **Inbox failures.** If an inbox handler fails, the runtime reports it, so
  the message can be retried, expire or move to the dead-letter state.

### Model calls

The default `LiteLLMTaskHandler` calls the OpenAI-compatible LLM gateway with
the mounted virtual key and the bound model (`SKQUAD_DEFAULT_MODEL`, with an
optional fallback). Every call carries agent, squad and task metadata, so the
gateway can attribute usage and failures.

### Chat streaming

Chat replies can stream ([ADR-0031](../docs/adr/0031-streaming-chat-replies.md)).
With `SKQUAD_CHAT_STREAMING` on, the chat loop calls the model with
`stream=True` and publishes tokens to the control plane as they arrive. It
rebuilds the full response from the chunks, so tool calls and usage work as
before. `SKQUAD_CHAT_STREAMING_DISABLED_MODELS` turns streaming off for named
models.

### Tools

The agent sees three kinds of tools. Only the ones it is granted at that
moment are offered to the model.

- **Built-in tools** ([ADR-0012](../docs/adr/0012-builtin-platform-tools.md),
  [ADR-0023](../docs/adr/0023-per-agent-builtin-tool-grants.md)).
  - They are loaded each wake from `GET /api/v1/agents/me/tools`. A tool
    needs both the platform flag and a per-agent grant.
  - They cover files (`read`, `write`, `edit`, `apply_patch`),
    `memory_search`, scheduling (`cron`, `wait_for`), sessions, the board,
    messaging (`send_message`, `send_inbox`, `notify_owner`), subagents, the
    web (`web_fetch`, `web_search`), the shell (`exec`, `process`) and
    `browser`.
  - `browser` needs a granted Web Browser resource instead of a flag.
  - `SKQUAD_BUILTIN_TOOLS_ENABLED=false` removes them all.
- **Gateway-backed tools.** These are built at wake time from the resources
  the agent is granted. Examples are REST, MCP, SSH and Git. Their calls go
  through the [tool gateway](../tool-gateway/README.md).
- **Plugins.** Modules listed in `SKQUAD_PLUGIN_MODULES` are loaded with
  importlib, optionally filtered by `SKQUAD_ENABLED_PLUGINS`. A call to an
  unknown tool, or a plugin that fails, blocks the task with a clear reason.

**Shell risk tiers** ([ADR-0028](../docs/adr/0028-exec-risk-tiers.md)).
The control plane sends the agent's exec tier and allowed command list with
its tools.

- At tier `high`, a command that is not on the list runs only after the
  squad owner approves it. The runtime asks for approval through the control
  plane and waits for the decision.

**Audit** ([ADR-0024](../docs/adr/0024-in-pod-tool-call-audit.md)). Every
tool call made during a task execution is sent to the control plane as a
tool event for the audit log.

### Git access

Agents use plain `git clone`, `fetch` and `push` against the tool gateway's
Git proxy, authenticated as the agent itself.

- **Git in the image.** The image installs `git` and `ca-certificates`.
- **Credential helper.** The image configures `credential.helper =
  skquad-git-credential` for the `skquad` user. It also ships the symlink
  `git-credential-skquad-git-credential`, because Git looks a bare helper
  name up as `git-credential-<name>`. The helper is the
  `skquad-git-credential` console script (`skquad_runtime/git_credential.py`).
- **The helper answers only for the tool gateway.**
  - On `get`, it compares the request's host and its separate `port` field
    with the host and port of `SKQUAD_TOOL_GATEWAY_URL`. Default ports are
    normalised both ways. It stays silent for any other host, or when
    identity material is missing.
  - When it answers, it gives `username = SKQUAD_AGENT_ID` and
    `password = <agent credential>`.
  - It reads the credential at call time from `SKQUAD_AGENT_CREDENTIAL_PATH`
    (default `/var/run/skquad/credentials/agent`). That path is the mounted
    Secret directory, and the helper tries the keys `token`, `credential`,
    `api_key` and `value` in that order. A plain file also works for local
    setups.
  - Nothing is written to disk: the credential goes only to the pipe Git
    reads, and `store` and `erase` do nothing.
- **The gateway does the rest.** The tool gateway checks the agent's
  identity and its Git grant (`repos_allow`, `allow_push`), then adds the
  real upstream token on the server side. The upstream credential never
  enters the pod.

## Images

| Image | Built from | Contents |
| --- | --- | --- |
| `skquad-agent-runtime` | `agent-runtime/Dockerfile` | Python 3.14 slim, git, the runtime and the credential helper. Runs as non-root uid 65532. |
| `skquad-agent-full` | `agent-runtime/flavors/full/` | The runtime image plus Node 22 and a Go toolchain, so agents can build and test code locally ([ADR-0018](../docs/adr/0018-agent-flavors.md)). CI builds it from the runtime image of the same commit. |

## Layout

```
agent-runtime/
├── skquad_runtime/
│   ├── runtime.py              # bootstrap, health, work loop, task and chat handlers
│   ├── builtin_tools.py        # built-in tools
│   ├── builtin_tools_config.py # /agents/me/tools fetch and kill switch
│   ├── synthetic_tools.py      # gateway-backed tools built from grants
│   ├── exec_tiers.py, exec_approval.py   # shell risk tiers and owner approval
│   ├── chat_stream.py          # streamed chat turns
│   ├── tool_events.py          # tool-call audit events
│   ├── subagents.py, task_subagent.py    # spawn_subagent and task subagents
│   ├── context_compaction.py, journal.py, memory_plan.py, prompt_fetch.py
│   └── git_credential.py, git_workspace.py, workspace.py
├── flavors/full/               # the agent-full image
├── tests/                      # unittest suites (test_*.py)
├── Dockerfile
└── pyproject.toml
```

## Test

```sh
cd agent-runtime
pip install -e .
python -m unittest discover -s tests
```
