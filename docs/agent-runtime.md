# skquad — Agent Runtime Design

> **Status:** Draft v1 · **Decision:** [ADR-0001](adr/0001-agent-runtime.md)
>
> The agent runtime is the **thin custom harness** that runs inside each agent
> pod. It owns the agent's lifecycle, task-scoped context, the core work loop,
> and the plugin interface. It is **model-agnostic** (via LiteLLM) and
> **extensible** (via plugins).
>
> Current runtime behavior is partial but functional. See
> [`implementation-status.md`](implementation-status.md) for implemented
> features and remaining runtime safety gaps.

---

## 1. Responsibilities

The agent runtime:

1. **Boots** the agent (loads config, identity, permissions, plugins).
2. **Waits for work** — a task assigned to it, or a message in its inbox.
3. **Resets its working context** before starting a new task.
4. **Runs the core loop** — plan → act (via plugins) → observe → complete.
5. **Calls the LLM** through the **LLM gateway** (model-agnostic, metered).
6. **Uses permitted resources** — tools, skills, knowledge bases, workspaces.
7. **Sends/receives async messages** (delegate, consult, cross-squad).
8. **Persists long-term memory** (Postgres + pgvector).
9. **Reports status** (idle/busy) so the operator can scale it to zero.

It does **not** own: identity creation, RBAC, metering storage, or scaling —
those live in the control plane / operator.

---

## 2. Agent Lifecycle (inside the pod)

```mermaid
stateDiagram-v2
    [*] --> Booting
    Booting --> Idle: config + plugins loaded
    Idle --> Working: task assigned OR message pending
    Working --> Idle: task done + inbox drained
    Working --> Error: crash / health failure
    Error --> Idle: recovered (restart)
    Idle --> [*]: scale-to-zero (operator)
```

- **Booting:** load agent config (role, permissions, default provider), the
  agent identity/credential, and the enabled plugins. Connect to the LLM
  gateway, message queue, and Postgres.
- **Idle:** no pending work. The runtime reports `idle` to the control plane.
  After the idle timeout, the operator scales the pod to 0.
- **Working:** a task is active (or a message is being handled). The runtime
  reports `busy`. Incoming messages are **queued** (not delivered) until the
  current task completes — protecting the task context.
- **Error:** crashloop / health failure. Surfaced to the owner; the operator may
  restart the pod.

---

## 3. Task-Scoped Context

A core requirement (FR-3): the agent's **working context / chat history is
reset just before starting a new task** from the Kanban board.

- **Working context** (ephemeral, in-memory): the conversation + scratch state
  for the *current* task. **Cleared** when a new task starts.
- **Long-term memory** (persistent, Postgres + pgvector): facts, decisions, and
  learnings that survive across tasks. The runtime can **write to** and
  **retrieve from** it during a task.

```
new task starts
  → clear working context
  → (optionally) retrieve relevant long-term memory into context
  → run the core loop for the task
  → on completion, distill durable facts into long-term memory
```

This gives each task a clean slate while letting the agent accumulate durable
knowledge over time.

---

## 4. Core Loop

```mermaid
flowchart LR
    A[Pick up task] --> B[Plan]
    B --> C[Act via plugins]
    C --> D[Observe result]
    D --> E{Done?}
    E -->|no| C
    E -->|yes| F[Update task + memory]
    F --> G[Report idle]
```

1. **Pick up task** — load the task (title, description, any attached context).
2. **Plan** — use the LLM (via the gateway) to break the task into steps, given
   the agent's role and the operating model.
3. **Act** — execute steps by calling **plugins** (tools, skills) and the LLM.
4. **Observe** — feed results back; iterate until the task is complete.
5. **Complete** — update the task status, distill durable facts into long-term
   memory, and report idle.

The loop is intentionally small. Complexity is pushed into **plugins** and the
**LLM**, not the harness.

Current implementation note: the runtime has a handler-driven `run_task_once`
primitive that performs the lifecycle boundary around one task: claim, report
busy with the active execution fence, invoke a supplied handler, complete to
`in-review`/`done`, block on handler failure or invalid status, then report
idle. Claim returns an execution ID, worker ID, fencing token, and lease expiry;
the runtime sends that fence on busy heartbeats and terminal complete/block
calls so duplicate pods cannot finish stale work. The default
`LiteLLMTaskHandler` now reads the mounted LLM gateway virtual key, fetches
task-scoped context from `/api/v1/agents/me/tasks/:id/context`, calls the
OpenAI-compatible gateway through LiteLLM, exposes only currently granted plugin
tool schemas, invokes plugin tool calls, and maps `SKQUAD_STATUS: done|blocked`
markers into task completion state. The fetched context includes only the
assigned task, active granted resource descriptors, and recent scoped memory
rows; provider API-key refs and resource auth refs are not exposed to the
runtime. Context is fetched for each task invocation and is not cached on the
long-lived handler, so resource revocations, grants, and memory updates take
effect without restarting the pod.

---

## 5. LLM Calls (via LiteLLM + the LLM Gateway)

- The runtime uses **LiteLLM** to call models in a **model-agnostic** way.
- All calls go to the **central LLM gateway** (LiteLLM proxy) using the agent's
  **virtual key** — so calls are metered, attributed, and permission-checked
  centrally (see [llm-gateway.md](llm-gateway.md)).
- The runtime requests a **model** (from the agent's permitted providers); the
  gateway routes to the correct upstream provider.
- The runtime never holds upstream provider credentials — only its own virtual
  key.

```python
# Current runtime shape
handler = LiteLLMTaskHandler(plugins=enabled_plugins)
result = handler.handle_task(task, config)

# Internally this calls:
litellm.completion(
    model=config.default_model,         # LiteLLM/gateway model alias
    messages=working_context.messages,
    api_base=config.llm_gateway_url,    # central gateway
    api_key=agent.virtual_key,          # per-agent virtual key
    metadata={...},                     # agent/squad/task attribution
    tools=enabled_tool_schemas,         # from plugins
)
```

The runtime includes agent, squad, and task metadata on every LiteLLM call so
the gateway callback can attribute metering records and failure audit entries
without exposing upstream provider credentials to the pod.

---

## 6. Plugin Interface

Capabilities are **plugins** (see [plugin-architecture.md](plugin-architecture.md)).
The runtime exposes a small interface that plugins implement:

```python
class Plugin(Protocol):
    name: str
    def manifest(self) -> Manifest: ...        # name, version, capabilities
    def tools(self) -> list[ToolSchema]: ...   # callable functions exposed to the LLM
    def skills(self) -> list[Skill]: ...       # packaged capabilities
    async def invoke(self, call: ToolCall) -> Result: ...
```

- **Tools** — callable functions the LLM can invoke (e.g. "run query", "read
  file", "call API").
- **Skills** — packaged, reusable capabilities (prompt + logic) the agent can
  apply.
- **Resource connectors** — plugins that connect to registry resources
  (knowledge bases, git/Jira/Confluence workspaces). They use the agent's
  permissions + credentials.

The runtime loads configured plugin modules but exposes tools per task only
when the current task context includes a matching granted `skill` or `tool`
resource.
Current loading is importlib-based: `SKQUAD_PLUGIN_MODULES` names modules or
module attributes, and `SKQUAD_ENABLED_PLUGINS` optionally filters by plugin
name. Permission-scoped registry discovery informs task context; automatic
conversion from granted registry descriptors to import specs is a later
packaging/registry slice.

### `exec` risk tiers (ADR-0028)

The `exec` policy from `GET /agents/me/tools` carries the agent's
effective `tier` and `allowedCommands` (`skquad_runtime/exec_tiers.py`):

- `low`, or no `tier` (an older control plane): `/bin/sh -c <command>`
  and the denylist, as before.
- `medium`: the command is parsed with POSIX shell-word rules and run as
  one argv **without a shell**, only if it matches an `allowedCommands`
  entry (`go test` matches exactly those words; `go test *` also matches
  any further arguments). Anything else is refused with a tool error.
  Shell control syntax and expansion (`;`, `&`, `|`, a backtick, `$`,
  `<`, `>`, newlines) are refused even inside quotes. The program is resolved on the
  runtime's own fixed PATH
  (`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`), never
  the agent's, and compared by real path with the listed program, so a
  `./git` or `/tmp/git` the agent wrote never passes for `git`. Globs and
  `~` are not expanded.
- `high`: listed commands run as in `medium`. Anything else runs only
  with the owner's approval (ADR-0028 D3, `skquad_runtime/exec_approval.py`),
  also as one argv without a shell. It must still be plain words and its
  program must resolve (a bare name on the fixed PATH, a path as
  written); the runtime then asks the control plane
  (`POST /agents/me/exec/confirmations` with the argv and the resolved
  program) and polls the consume route every 3 seconds for up to the exec
  policy's `approvalWaitSeconds` (default 300, at most 3600; `0` checks
  once). Keep it well below the agent's turn and tool-call budget, so the
  agent sees this wait end rather than its turn being cut off; an owner
  who approves later is still honoured when the command is run again (an
  approval lasts 15 minutes). A standing approval or an earlier unused one runs at once. With
  no answer in time nothing runs and the tool error names the
  confirmation: running the same command again later uses the owner's
  approval. A denial given while the runtime waits is reported with the
  owner's reason; one given after the wait ended only closes that
  request, and running the command again asks the owner again (a new
  ask may have a new reason). Just before an
  approved command runs, its program is resolved again and must be the
  path the owner saw; the owner approves a path, not the file's bytes, so
  a script the agent can rewrite can change after approval. The wait does
  not count against `timeoutSeconds`, which starts with the command. Asks
  for the same argv wait for each other inside one runtime, and an
  approval another call used sends this call back to ask again (at most
  three asks).
- A `tier` the runtime does not know refuses every command.

The denylist still applies in every tier, before any approval is asked
for, and `exec` with `background: true` goes through the same checks
(D6). Each `exec` call event carries the `tier` it ran under and, at
`high` for an unlisted command, `approval` (`auto`, `once`, `standing`,
`denied`, `timeout` or `error`).

---

## 7. Knowledge Base Access (RAG)

- A **RAG plugin** connects to the agent's permitted **knowledge bases**
  (registered vector DBs).
- During a task, the runtime can **retrieve** relevant chunks (semantic search)
  and inject them into the working context.
- The agent's **own long-term memory** (Postgres + pgvector) is a separate,
  built-in store (see §3).

---

## 8. Messaging (async)

- The runtime has an **inbox** (per-agent queue, see
  [collaboration-messaging.md](collaboration-messaging.md)).
- While **working**, new messages are **queued** (not delivered) — protecting
  the task context.
- When the task completes and the runtime is **idle**, it drains the inbox:
  - **Consultation** → answer using the LLM + context, send the reply.
  - **Delegation / task handoff** → create/assign a task (possibly on another
    squad's board, if permitted).
- All messaging is **asynchronous** and goes through the control plane (which
  enforces access grants).

Current implementation note: the runtime client can fetch pending inbox
messages, fetch the agent's full chat history
(`GET /api/v1/agents/me/messages/history`), and acknowledge each message after
an injected handler succeeds. The default runtime loop handles a bounded inbox
batch and then at most one task per iteration, so a hot inbox and a hot task
queue cannot starve each other.

The shipped message handler (`LLMMessageHandler`) powers the agent chat window:

- **User-authored messages** (sent from the web UI via
  `POST /api/v1/agents/:id/chat`) are answered by calling the LLM gateway with
  the agent's recent chat history as context. The system prompt is the
  composed four-tier prompt fetched at wake (S-PROMPT WP3; the legacy
  `SKQUAD_AGENT_SYSTEM_PROMPT` env path was removed in WP6/S-147). The LLM
  response is posted back into the agent's own chat history as an
  agent-authored `reply` (correlated to the original message).
- **Chat tool calls (S-122):** when the agent has plugins loaded, their tool
  schemas are offered to the model on the chat path too. If the model issues
  tool calls, the handler executes them (bounded by the chat tool budget,
  default 8 model steps; see below) and feeds results back before producing the final reply. Every
  invocation is recorded into the reply's `payload.tool_calls` array as
  `{name, arguments, ok, result}` (result truncated to
  `CHAT_TOOL_RESULT_MAX_CHARS`, default 500) so the web chat can render an
  expandable "what the agent did" block. S-418: `arguments` are the
  ADR-0024 call-event fields of the tool (`tool_events.chat_tool_arguments`),
  never the raw arguments, and result text is credential-redacted before
  the trim (`chat_tool_text`). Subagent threads (the chat `subagent` entry
  and the task subagent's published snapshot) follow the same rules, and
  the control plane applies them again on write. A turn that exhausts the tool budget
  without a final answer is failed (retried/dead-lettered) rather than posted
  as a partial reply.
- **Chat tool budget (S-439):** the number of model steps one chat reply may
  take. The last step is always kept for the text answer: when the model
  still asks for a tool there, the runtime tells it the budget is spent and
  forces a text-only reply, so the default of 8 allows 7 tool rounds. The
  value comes from `SKQUAD_CHAT_MAX_TOOL_STEPS` (clamped to 2..128; unset
  falls back to 8). The operator sets it from the agent's own setting
  (agent Settings, "Chat tool budget", 2..128, stored as
  `agents.chat_max_tool_steps` and written to the Agent CR as
  `spec.chatMaxToolSteps`) or, when that is empty, from its own
  `SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS` (chart `agent.chatMaxToolSteps`,
  default `"8"`). Claimed tasks have their own budget, the task turn
  budget (docs/subagent-task-execution.md).
- **Context-size reporting (S-122):** the handler reads the prompt-token count
  the gateway reported for the final chat call (`usage.prompt_tokens`, with an
  `input_tokens` fallback) and stores it on the reply as
  `payload.context_tokens`. The web chat's tiny status bar shows the most
  recent agent reply's `context_tokens` — the real context size of the last
  LLM turn, not an estimate. It is absent until a runtime that reports usage
  answers, in which case the UI shows a waiting placeholder.
- **Reset thread (S-162):** `POST /api/v1/agents/:id/chat/reset` moves the
  agent's `chat_reset_at` boundary to now. Messages created at or before it
  stop being returned by the chat history API and stop being included in the
  runtime's contextual prompt. Before the boundary moves, the visible
  transcript is archived into `agent_memory` (provenance `chat_reset`,
  trust `distilled`) so the agent can still recall it semantically. The
  web chat exposes this as a "Reset chat" button with a confirm.
- **Restart agent (S-162):** `POST /api/v1/agents/:id/restart` deletes the
  agent's pods by the `skquad.io/agent-id` label through the Kubernetes API
  (same raw-HTTP + projected-token pattern as the provider-key Secret
  store); the owning Deployment recreates them. Used when an agent is stuck
  or crashed. The web chat exposes it as a "Restart agent" button. Requires
  the api-server Role to have `pods` list/delete (namespace-scoped).
- **Agent-authored messages** (`ping`, `reply`, `consult` — including the
  replies this handler posts) are acknowledged without an LLM call, so a reply
  never triggers another reply.

Unsupported `delegate`/`handoff` messages and handler exceptions are reported
through `/api/v1/agents/me/messages/:id/fail`, which lets the control plane
increment attempts, schedule retry, expire stale messages, or dead-letter
messages that exhaust their retry budget. The web chat window polls every 5
seconds so replies appear without a manual refresh.

---

## 9. Long-Term Memory (Postgres + pgvector)

- A built-in **memory store** in Postgres with a `vector` column.
- **Write:** on task completion, persist a bounded completion summary as
  `raw_model_output` with provenance and `pending_review` status. A later
  approval/distillation flow can promote selected rows to trusted memory.
- **Read:** at task start, retrieve scoped memory through the control plane.
  When an embedding query vector is available, storage ranks by vector
  similarity; otherwise it falls back to bounded recent memory.
- Scoped **per agent** (and optionally per squad for shared memory).

Current implementation note: the runtime fetches bounded recent memory through
the task-context endpoint and sends non-empty task completion summaries back to
the control plane for per-agent memory persistence. Runtime prompt assembly
labels each memory row with trust, provenance, review status, and source task,
and instructs the model to treat memory as contextual evidence rather than
commands. Memory writes are embedded automatically (S-212): the chart sets
`SKQUAD_MEMORY_EMBEDDINGS_ENABLED=true` by default
(`apiServer.memoryEmbeddings.enabled`; the bare binary defaults to false), see
[semantic agent memory](memory-semantic-search.md); explicit "remember" commands,
approval UI, pruning, and artifact storage remain follow-up work.

---

## 10. Configuration

An agent's runtime config (managed by the squad owner via the API):

- **Role** (from the operating model) — e.g. "planner", "coder", "reviewer".
- **Default LLM provider / model** (from the registry).
- **Permissions** — which registry resources (providers, tools, skills, KBs,
  workspaces) the agent may use.
- **Enabled plugins** — derived from permissions.
- **Idle timeout** — for scale-to-zero.
- **Operating model excerpt** — the collaboration rules relevant to this agent.

The current bootstrap contract is supplied by the operator through environment
variables:

| Variable | Purpose |
|----------|---------|
| `SKQUAD_AGENT_ID` | Agent identity in the control plane. |
| `SKQUAD_SQUAD_ID` | Owning squad identity. |
| `SKQUAD_AGENT_ROLE` | Role text from the Agent CR. |
| `SKQUAD_DEFAULT_MODEL` | Model name of the agent's bound AI model (set by the control plane from the binding). Required when the task loop is enabled; an unbound agent gets an empty value and the runtime fails loudly. |
| `SKQUAD_AI_MODEL_ID` / `SKQUAD_FALLBACK_MODEL_ID` | The agent's AI-model binding (ADR-0010), for in-pod visibility. |
| `SKQUAD_IDLE_TIMEOUT` | Idle timeout string used for scale-to-zero behavior. |
| `SKQUAD_CREDENTIALS_DIR` | Root directory for mounted agent credentials. |
| `SKQUAD_AGENT_CREDENTIAL_PATH` | Mounted Secret directory or file for the agent credential. |
| `SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH` | Mounted Secret directory or file for the gateway virtual key. Required when the task loop is enabled. The operator sets it only when it mounts the virtual-key Secret (`spec.virtualKeySecret`); otherwise the runtime uses the default `/var/run/skquad/credentials/llm-gateway`. |
| `SKQUAD_CONTROL_PLANE_URL` | Control-plane URL for task claim/status/heartbeat calls. |
| `SKQUAD_LLM_GATEWAY_URL` | LLM gateway URL for model calls. |
| `SKQUAD_TASK_LOOP_ENABLED` | Starts the runtime task loop when true. Defaults to true in the process entrypoint and is set true by the operator. |
| `SKQUAD_TASK_POLL_INTERVAL_SECONDS` | Positive task-loop fallback poll interval and work-wait timeout. Runtime default is `5`; the Helm/operator default is `30` because idle agents long-poll for wake-ups. |
| `SKQUAD_INBOX_POLL_INTERVAL_SECONDS` | Positive inbox fallback poll interval and work-wait timeout. Runtime default is `5`; the current loop waits for the lower of task/inbox intervals after an idle iteration. |
| `SKQUAD_INBOX_BATCH_SIZE` | Maximum inbox messages handled per loop iteration. Defaults to `5`. |
| `SKQUAD_TASK_TIMEOUT_SECONDS` | Maximum wall-clock seconds the runtime waits for a task handler before blocking the task. Defaults to `900`. |
| `SKQUAD_HEARTBEAT_INTERVAL_SECONDS` | In-flight lease heartbeat interval while a task handler runs. Defaults to `40` (≈ lease/3), so two consecutive missed ticks are required before the 2-minute lease lapses. |
| `SKQUAD_MAX_LLM_STEPS` | Maximum LiteLLM/tool-call iterations per task. Defaults to `8`. |
| `SKQUAD_TASK_SUMMARY_MAX_CHARS` | Maximum task completion summary sent back to the control plane. Defaults to `4000`. |
| `SKQUAD_PLUGIN_MODULES` | Comma-separated plugin import specs (`module`, `module:factory`, `module:plugin`, or `module:Plugin`). |
| `SKQUAD_ENABLED_PLUGINS` | Optional comma-separated allowlist of loaded plugin names. Missing enabled names fail startup. |
| `SKQUAD_BUILTIN_TOOLS_ENABLED` | Built-in tools kill switch (ADR-0012), default `true`. `false` skips the `GET /api/v1/agents/me/tools` fetch and runs the agent with no built-in tools, `spawn_subagent` included (S-390). |
| `SKQUAD_SUBAGENT_ENABLED` | Deployment kill switch for `spawn_subagent` (S-160), default `true`. It is one of two gates: the tool is wired only when this is on AND the wake's `/agents/me/tools` response lists `spawn_subagent` with `enabled: true` (platform flag and the agent's Subagents grant, ADR-0023). A missing entry, a 404 from an old control plane, or the built-in tools kill switch all leave it unwired. A subagent never gets `spawn_subagent` itself, and a loaded plugin that claims the name is dropped at composition. |
| `SKQUAD_SUBAGENT_MAX_TURNS` | LLM-turn cap for one `spawn_subagent` run. Defaults to `12`. |

The runtime readiness check reports only booleans for secret presence; it never
returns raw credential values. When the task loop is enabled, `/readyz` requires
agent identity, control-plane URL, LLM gateway URL, default model/provider hint,
agent credential, and LLM gateway virtual key. With the task loop disabled,
readiness only requires the base agent identity and credential.

`/status` returns readiness plus in-process runtime counters such as claimed,
completed, blocked, errored, timed-out, and inbox message totals. `/metrics`
exposes the same counters as Prometheus text without requiring the Prometheus
client library in the runtime image. The metrics endpoint does not include task
titles, message payloads, completion summaries, or credential material.

Current implementation includes a small control-plane client, a `poll_once`
claim/heartbeat primitive, a handler-driven `run_task_once` execution
primitive, a default LiteLLM/plugin handler, and permission-scoped runtime
resource discovery. After an idle loop iteration, the runtime calls
`GET /api/v1/agents/me/work/wait` so the control plane can wake it on
Postgres-backed task or inbox notifications (each control-plane replica holds
one LISTEN connection for all waiting agents, S-438; a wait holds no pooled
connection); if that wait path fails, the
runtime falls back to sleeping for the configured interval. The runtime process
starts the task loop when `SKQUAD_TASK_LOOP_ENABLED` is true while continuing
to serve health/readiness probes. Dynamic importlib plugin loading is
implemented; automatic registry package installation and richer plugin
lifecycle hooks land in later registry/runtime slices.

---

## 11. Error Handling & Health

- **Health endpoint** (`/healthz`, `/readyz`) for the operator's probes.
- **LLM errors** — retry with backoff; surface persistent failures to the task
  (mark `blocked`) and to the owner.
- **Plugin errors** — caught per-invocation; reported to the LLM as a tool
  result (so it can adapt) and logged.
- **Execution timeout** — if `SKQUAD_TASK_TIMEOUT_SECONDS` elapses, the runtime
  marks the task blocked and increments the timeout/error counters. Python
  cannot forcibly stop arbitrary plugin code inside the same process, so
  plugin authors should make long-running work cooperative and idempotent.
- **Execution limits** — `SKQUAD_MAX_LLM_STEPS` caps the agent/tool loop and
  `SKQUAD_TASK_SUMMARY_MAX_CHARS` bounds data persisted back to the control
  plane.
- **Crashloop** — the operator restarts the pod; the task is re-queued (idempotent
  pickup).
- **Audit** — significant actions (task start/complete, memory writes, messages)
  are reported to the control plane for the audit log.
- **Tool-call events (ADR-0024)** — the control plane accepts the task
  path's tool calls at `POST /api/v1/agents/me/tasks/{id}/tool-events`
  (`v: 1`, `open` at seq 0, one `call` per call, a `start` before each
  `exec`/`process` call, `close` carrying `last_seq`). Every 200 answers
  `stored`, `duplicates`, `invalid`, `capped` and `exec_mode`
  (`fail_closed` or `fail_open`). A `start` above seq 20,000 is only
  counted in `capped`, so under `fail_closed` every `exec`/`process` call
  past the cap is refused (the verdict shows `seq_cap`). The runtime side is the next bullet.
  Chat turns are out of scope.

  Redaction of `tool`, `argv0`, `path` and `url_host` is done by the
  **control plane on ingest, which is authoritative**; nothing reaches
  the table without it. The runtime only applies its existing credential
  patterns before sending and does not reimplement the rules below:

  - *Separators* are `/`, `.`, `:` and invisible characters. A path first
    has control, format (Cf), line/paragraph separator, variation
    selector and other default-ignorable characters (such as U+034F and
    the Hangul fillers), U+2800 and every space but U+0020 replaced by
    U+FFFD; that U+FFFD is a separator. In a path the joined checks also
    read across any other non-ASCII character outside the CJK scripts (a
    look-alike letter such as Cyrillic `е`) and a `%XX` escape of a token
    character or separator (`%2F`, `%2B`, `%2E`; not `%20`). The stored
    path keeps them.
  - *Credential shapes* are the redactor's `sk-`, `Bearer`, `kb_`/`squ_`/
    `gh[pousr]_`/`xox[baprs]_`, `github_pat_` and `AKIA` patterns. They
    are checked on the value as is, on the value with every character
    outside `[A-Za-z0-9+/=_-]` removed (names and hosts), and from every
    start not preceded by a word character with the separators skipped;
    that split form needs 20 characters after the prefix (`AKIA`: 16 upper
    case or digits) so `kb_articles/intro` is not a token. In a path this
    check runs first, on each token run (a maximal run of
    `[A-Za-z0-9+/=_.:-]`, separators and escapes), before anything is
    replaced. `Bearer` may be followed by any white space.
  - *Long run*: 32 or more characters of `[A-Za-z0-9+/=_-]` count as a
    secret only if they hold at least one ASCII digit and one ASCII
    letter. For a name or host it is checked on the value and on the
    value with the separators removed (a host without its `:port`). For a
    path it is checked on each piece between separators, on each
    `/`-segment with its separators removed (a last `.`-piece of 1-4
    letters, the extension, left out), and across `/` on chains of
    segments that may be pieces of a token. A segment is such a
    *fragment* if it has a credential prefix or a piece (between
    non-alphanumeric characters) that does not read as a word. A word is
    up to 3 characters; capitals, lower case or camel case (each hump with
    a vowel) followed by up to 5 digits (`MessageList2`, `es2015`); or
    letter runs with a vowel split by at most two runs of up to 5 digits,
    with a letter outside a-f (`area120tables`, `v1alpha1`). A chain is
    consecutive fragments, with at most one short segment (up to 3
    characters, or 8 hex digits) between two of them and one of up to 3
    characters at either end. The segment after a credential prefix
    always joins, and a fragment equal to the one before it starts a new
    chain (a Go package and its file). A hit must cross a `/`.
  - *Result*: any hit gives `?` for `tool`, `argv0` and `url_host`. In a
    path, a credential or a long run across `/` replaces its whole token
    run by `[REDACTED]`. A long run seen only inside one `/`-segment
    replaces that segment and keeps the extension
    (`tests/__pycache__/[REDACTED].pyc`). A piece that is a long run on
    its own is replaced in place (`build/[REDACTED].log`). In a path,
    `Bearer`, white space and a token run whose first 12 characters
    (separators removed) are `[A-Za-z0-9_-]` become one `[REDACTED]`.
  - Kept: `mcp:playwright:browser_navigate_back`,
    `skquad-api-server.skquad.svc.cluster.local`,
    `web/src/components/Chat/MessageList2.tsx`,
    `migrations/0014_drop_legacy_llm_provider.sql`. Redacted:
    `src/ghp_abcdefghij/klmnopqrstuvwxyz0123.txt` and
    `3f2a9c18b07d44e0a1c2/d3e4f5a6b7c8d9e0f1a2` (whole),
    `3f2a9c18b07d.44e0a1c2d3e4f5a6b7c8d9e0f1a2.attacker.example` (`?`).
  - Accepted, both ways. A value with a 32+ run holding a digit and a
    letter is redacted even when it is a name:
    `mcp__context7__resolve-library-id` and
    `postgres-0.postgres-headless.skquad.svc.cluster.local` give `?`, a
    UUID segment or `0024_consult_timeout_dead_letter.sql` is replaced,
    and `kb_` plus 10 letters is a credential shape (`kb_searcharticles`).
    A secret is kept when no single run, segment or chain reaches 32
    characters with a digit and a letter. That covers a token split by
    `/` into pieces that read as words (lower-case letters only, for
    example), a token split by a visible space, and anything shorter
    than 32 characters.
- **Tool-call events, runtime side (ADR-0024)** —
  `skquad_runtime/tool_events.py` reports every tool call a claimed task
  execution makes through `invoke_plugin_tool` to
  `POST /api/v1/agents/me/tasks/{id}/tool-events`: the task loop, task
  subagent children (`origin: task_subagent`) and `spawn_subagent` children
  (`origin: spawn_subagent`, `parent_seq` = the spawn call's seq). Chat
  turns, chat-path executions and cron runs outside tasks pass no scope
  and send nothing.
  - *Lifecycle.* `run_task_once` opens the recorder right after the claim
    (`open` at seq 0, flushed synchronously for at most 2 s, fail-open). The
    prompt-fetch failure, disk-full, error, timeout and finish paths close
    it with their reason (`error`, `disk_full`, `timeout`, `blocked`,
    `complete`) before `block_task`/`complete_task`; any other exit closes
    it with `error`. The close reports each call still running as an
    `abandoned` call, then sends `close` with `last_seq` and flushes for at
    most 5 s (skipped while backing off). After the close, `begin` is
    refused: a timed-out handler thread keeps the scope it captured at
    `handle_task` entry, so its later calls fail with "tool refused: this
    task execution has ended" and are not sent. The scope is passed
    explicitly (no contextvars or thread-locals).
  - *Events.* One `call` per call when it returns, with a fresh 32-hex
    `call_id` (the model's id is only logged locally), `duration_ms`,
    `ok`, `error_class` (`tool_error`, `exception`, `unknown_tool`,
    `denied`, `abandoned`, `audit_unavailable`), `args_bytes`,
    `result_bytes` and the per-tool `fields` allowlist: `exec` `argv0`
    (basename of the first shell word), `background`, `cmd_bytes`,
    `exit_code`, `timed_out`, `denied`, `tier`, `approval` (the last five
    from `ToolResult.details["audit"]`; `tier` is the ADR-0028 exec tier the
    call ran under, `low`, `medium` or `high`; `approval` how an unlisted
    command at `high` got the owner's answer); `process` `action`, `data_bytes`;
    `read`/`write`/`edit` a workspace-relative `path` and `bytes` (read:
    the content returned, write: the content written, edit: the
    replacement text); `apply_patch` `files`; `web_fetch`/`wait_for`
    `url_host`; `browser` `action`, plus `url_host` for `open`. No command
    text, output, file content, URL path or argument digest is sent. The
    runtime applies its existing credential patterns (the
    `builtin_tools` redactor) to `tool`, `argv0`, `path` and `url_host`,
    and the control plane's host rule to `url_host` (labels of
    `[a-z0-9_-]{1,31}`, at most 253 bytes, an IP literal, a port of
    1-65535; anything else, such as a backslash, a non-numeric port or
    userinfo, is `?`). An event whose JSON is over 2 KiB has every string
    replaced by `?`, as the control plane would. It sets
    `fields.normalised` when it replaced a value; the control plane's
    redaction on ingest is authoritative.
  - *Delivery.* One daemon flusher per process sends each execution's
    queue in emission order with one batch in flight: at 50 queued events
    or every 2 s, at most 200 events and 256 KiB per request, 5 s timeout.
    5xx, 408, 401, 429, a JSON 404 other than `execution_not_found`,
    timeouts and network errors back off 1 s to 30 s with jitter while the
    execution is live and for 90 s after its close, then drop and log.
    On shutdown (SIGTERM, through uvicorn's lifespan), the task loop
    stops claiming, and every queued event gets one last delivery attempt
    with the backoff ignored. The attempt has 5 s in total and stops at
    the first failure (S-428). An execution that ended before the stop,
    even during a control-plane blip, then keeps its trail. One still
    running at SIGTERM has queued no close and reads as `missing_close`.
    A plain-text 404 (older control plane) or `tool_events_disabled`
    before the first acknowledged batch turns recording off for the
    execution; after an acknowledgement both are retried. An empty 404,
    a JSON 404 without a known code, or an error body that cannot be read
    in full is retried like a network error. 404
    `execution_not_found`, 400, 409, 410 and 422 drop the batch; 413
    halves it. The queue holds 5,000 events and drops only `call` events
    past that (the close's `last_seq` still exposes them as a gap).
  - *Fail-closed `exec` and `process` (D4a).* The first 200 of an
    execution pins its `exec_mode` (missing means `fail_open`). Unless
    the mode is pinned `fail_open` or recording is off, the `start` and
    every queued event go out in one synchronous POST (5 s, no retry)
    before the tool runs, and the tool runs only when the answer lists
    the `start` seq in `stored` or `duplicates`. Anything else (timeout,
    network error, 5xx, 408, 413, 409, 410, a capped `start` past seq
    20,000) refuses the call with "exec refused: the audit trail is
    unreachable (fail-closed); retry later" and records it with
    `error_class: audit_unavailable`. `tool_events_disabled` lets the
    tool run, also after an acknowledgement (the kill switch); a
    plain-text 404 lets it run only before the first acknowledgement,
    when it turns recording off. An `exec`/`process` whose start POST is
    still in flight when the execution closes is refused with "tool
    refused: this task execution has ended" whatever the answer. The open
    and close flushes count the wait for a batch already in flight
    against their 2 s and 5 s budgets.

---

## 12. Pod Layout

```
agent pod
├── agent-runtime (Python)          # the harness (this component)
│   ├── core loop
│   ├── context manager (task-scoped)
│   ├── memory store client (pgvector)
│   ├── message client (inbox)
│   └── plugin loader
├── plugins/                         # enabled plugins (tools, skills, connectors)
└── config (mounted)                 # agent config + virtual key (secret)
```

The pod is **stateless** with respect to working context (it is reset per task
and the pod can scale to zero). Durable state lives in Postgres.

---

## 13. Git Workspace Sync (S-84 v1)

When a task's agent holds an active `project_workspace` grant of kind
`git`, the runtime treats the repo as the durable working area (see
ADR-0009):

1. The operator mounts the workspace HTTPS-token Secret read-only at
   `/var/run/skquad/workspaces/<resourceId>/token` (from
   `spec.workspaceSecrets` on the Agent CR, derived from grants by the
   control-plane outbox worker).
2. Before the handler runs, the runtime clones the workspace endpoint and
   checks out `skquad/<agent>/<task-id>` (created from
   `manifest.default_branch`).
3. On handler success the runtime commits all changes, pushes the branch,
   and reports `{workspaceResourceId, branch, commitSha}` via
   `POST /api/v1/agents/me/tasks/{id}/workspace`.
4. The token is injected into the clone/push URL only and is scrubbed
   from `.git/config` after every operation; it never lands in commits.
5. **Commit authorship is per-agent**: the runtime sets
   `user.name = skquad/<agent-id[:8]>` and
   `user.email = <agent-id>@skquad.local`, so every commit maps back to
   the control-plane agent even though the workspace token is shared
   across granted agents (the token cannot provide attribution).

Workspace sync is **best-effort by design**: a missing token, clone
failure, or push rejection never blocks or fails the task — the runtime
logs and continues (task result stays authoritative; the owner sees the
missing refs on the task card).

| Env var | Purpose |
|---------|---------|
| `SKQUAD_WORKSPACE_ENABLED` | Master switch (default true; inert without mounted tokens). |
| `SKQUAD_WORKSPACES_DIR` | Root for mounted workspace tokens. Default `/var/run/skquad/workspaces`. |
| `SKQUAD_WORKSPACE_BASE` | Local checkout root for task work. |

---

## 14. Open Points

- **Planning strategy** — single-shot plan vs. iterative re-planning; decide
  during implementation (start simple: one plan, iterate on observations).
- **Shared squad memory** — whether agents in a squad share a memory space or
  keep per-agent memory (start per-agent; add shared later).
- **Context window management** — summarisation/eviction policy for long tasks.

Long-term memory operations (write-time embedding, backfill, vector search,
latency record): see [semantic agent memory](memory-semantic-search.md).
