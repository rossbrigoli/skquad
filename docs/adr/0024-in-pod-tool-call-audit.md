# ADR-0024: In-Pod Tool Calls Reach the Audit Trail (Task Executions)

- **Status:** Accepted (2026-12-14), v3. Architecture signed off by the
  reviewer (v2 and D4a); policy decided by Ross. See
  [Decisions taken](#decisions-taken).
- **Date:** 2026-12-14
- **Implemented:** PR 1 control plane + chart (#492), PR 2 runtime (#499),
  drain on SIGTERM (S-428, #505), local drill (#502), PR 3 web badge and
  list (S-417 PR 3).
- **Deciders:** Ross, the reviewer, Claude Code
- **Implements:** remediation plan item 2.1 ("In-pod tool calls (exec,
  files, processes) never reach the audit log. Add an agent-authenticated
  endpoint for tool-call events, which the control plane writes as audit
  events. Flag tasks that finish with gaps in their event sequence.")
  Card: S-417.
- **Amends:** [ADR-0012](0012-builtin-platform-tools.md): "denial
  recorded" for exec `deniedPatterns` becomes true on the task path (D3).
- **Related:** plan items 2.2, 2.3 ([ADR-0025](0025-git-push-approval-gate.md)), 2.6; threat model T3, T7.
- **Code references** are to commit 90b091b; implementation re-checks them.
- **Migration number:** 0078 if this lands before ADR-0025's PR 2, else 0079.

## Context

The threat model promises "**Audit** all agent actions (LLM calls, tool
calls, messages)" (T3, `docs/security-threat-model.md:111`) and "**Audit**
plugin invocations" (T7). At 90b091b the in-pod tools (`exec`, `process`,
`read`, `write`, `edit`, `apply_patch`, `spawn_subagent`, plugins) never
reach the control plane (CP); an exec deny-pattern hit is only a
`ToolResult` for the model (`builtin_tools.py:176-192`). Facts the design
depends on:

- **One dispatch point**, `invoke_plugin_tool(call, config, plugins)`
  (`runtime.py:3372-3400`), called by the task loop (`_run_tool_calls` →
  `invoke_tool`, `:3283, :3357`), chat (`:2392`), `spawn_subagent`
  children (`subagents.py:232`) and task-subagent children
  (`task_subagent.py:561`). It has no task context. Tool names come from
  the model and may be empty; call ids fall back to `tool-call-{index}`
  (`runtime.py:3738-3757`).
- **Threading.** `handle_task_with_timeout` (`runtime.py:4236-4252`) runs
  the handler on a fresh `ThreadPoolExecutor` thread (no contextvars). On
  timeout it calls `shutdown(wait=False)`; the thread keeps calling tools.
- **Terminal paths in `run_task_once`** (`runtime.py:4105-4180`): prompt
  fetch failure → `_fail_wake` before `start_task` (`:4137`); full disk →
  `_block_disk_full` (`:3961`); `start_task`, `_prepare_task_workspace`,
  `_attach_handler_sinks` run outside any `try` (`:4138-4152`); timeout
  and errors → `_fail_wake` (`:3988`); success → `_finalize_task_result`
  (`:3906`), which may call `complete_task` twice.
- **Executions.** Heartbeat, complete and block bind `id`, `agent_id`,
  `fencing_token` and `status = 'active'` in one `UPDATE`
  (`postgres.go:2822-2843, 2914-2937`); the reaper sets `completed_at` on
  expiry (`:2849-2865`) every 30 s on every replica (`reaper.go:23`).
- **The pod is untrusted:** `exec` can read the agent credential
  (`/var/run/skquad/credentials`, `runtime.py:116`).
- **Plumbing.** `_json` has no timeout or retry (`runtime.py:1452-1475`).
  `writeError` emits `{"error":{"code","message"}}` (`server.go:8054`);
  unknown routes get chi's plain-text 404; `decodeJSON` disallows unknown
  fields (`server.go:8031`), `drift_ingest.go:86` does not. Only
  `ReadHeaderTimeout` is set (`cmd/api/serve.go:31-39`); two API replicas.
  `WithPendingAudit` + `writePendingAuditsTx` (`postgres.go:2295`) write
  audit rows in the caller's transaction. Next migration: 0078.

## Decision

### D1. Scope

**In:** every call through `invoke_plugin_tool` for a task execution
claimed by the runtime's task loop (`claim_task`): the loop itself,
task-subagent children and `spawn_subagent` children inside the task, for
built-ins, gateway tools, plugins and unknown names alike.

**Out (follow-ups):** chat turns; chat-path executions (`board.claim` →
`POST /tasks/{id}/start`, `builtin_tools.py:4377`), which end
`not_reported`; cron runs outside tasks; the runtime's own git (plan
2.3); what a command does after its call returns.

Fail-closed (D4a) applies to the same scope: `exec` and `process` in a
chat turn are neither recorded nor gated until the chat follow-up.

Every event is a **claim by the agent pod**. The trail exposes crashes,
loss and clumsy tampering, not an agent that consistently omits calls (see
Threat analysis). No screen calls a trail "verified".

### D2. Storage: one table, three columns, gap rows in `audit_log`

Per-call rows stay out of `audit_log` (no idempotency key, no index on
`metadata->>'task_id'`, and the pages show only its last 50 or 15 rows).
It gets **one row per execution whose check finds a gap** (D6); other
statuses stay on the execution, as a row per task would crowd the views.

`control-plane/internal/storage/migrations/0078_task_tool_events.sql`:

```sql
-- 0078: plan item 2.1 / ADR-0024. In-pod tool-call events per task execution.
CREATE TABLE task_tool_events (
    execution_id uuid        NOT NULL REFERENCES task_executions(id) ON DELETE CASCADE,
    seq          integer     NOT NULL CHECK (seq >= 0),
    kind         text        NOT NULL CHECK (kind IN ('open','start','call','close')),
    tool         text        NOT NULL DEFAULT '',  -- normalised (D3)
    call_id      text        NOT NULL DEFAULT '',  -- runtime-assigned, 32 hex
    origin       text        NOT NULL DEFAULT 'task'
                 CHECK (origin IN ('task','task_subagent','spawn_subagent')),
    parent_seq   integer,
    start_seq    integer,                           -- call: its start event (D4a)
    started_at   timestamptz,                       -- runtime clock, display only
    duration_ms  integer,
    ok           boolean,
    error_class  text        NOT NULL DEFAULT '',
    args_bytes   integer,
    result_bytes integer,
    fields       jsonb       NOT NULL DEFAULT '{}', -- per-tool allowlist (D3)
    received_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (execution_id, seq),
    CHECK ((kind = 'open') = (seq = 0))
);
CREATE UNIQUE INDEX uq_task_tool_events_close ON task_tool_events (execution_id)
    WHERE kind = 'close';

-- Existing rows read as 'not_reported' without a rewrite; new rows get ''.
ALTER TABLE task_executions
    ADD COLUMN tool_events_status text NOT NULL DEFAULT 'not_reported'
        CHECK (tool_events_status IN ('', 'complete', 'gap', 'not_reported')),
    ADD COLUMN tool_events_last_seq   integer,
    ADD COLUMN tool_events_checked_at timestamptz;
ALTER TABLE task_executions ALTER COLUMN tool_events_status SET DEFAULT '';
CREATE INDEX idx_task_exec_tool_events_pending ON task_executions (completed_at)
    WHERE tool_events_status = '' AND status <> 'active';
```

- **Columns, not a side table:** written once per execution by the check,
  never by ingest (no heartbeat contention); the pending set is a partial
  index. A side table needs a row at claim time (three store methods, two
  stores) or an anti-join. `scanTaskExecution` is unchanged; the old
  replica's explicit-column inserts get `''` and are checked normally.
- **Cascade:** detail lives as long as its task; the gap row survives.
  Deleting the task is the MVP's way to remove a leaked secret.
- **Store** (Postgres and MemoryStore): `RecordToolEvents`,
  `ListToolEvents`, `ListToolEventStatuses` (per task, ≤ 20, newest
  first), `CheckEndedToolEvents(ctx, cutoff, limit, enabled)`.

### D3. Event schema and field allowlist

```json
{"v":1,"execution_id":"<uuid>","fencing_token":"<token>","events":[
  {"seq":0,"kind":"open","fields":{"runtime_version":"0.1.x"}},
  {"seq":1,"kind":"call","tool":"exec","call_id":"<32 hex>","origin":"task",
   "started_at":"2026-12-14T10:00:00Z","duration_ms":812,"ok":true,"error_class":"",
   "args_bytes":42,"result_bytes":1033,
   "fields":{"argv0":"git","background":false,"cmd_bytes":38,"exit_code":0}},
  {"seq":2,"kind":"close","fields":{"last_seq":1,"reason":"complete"}}]}
```

One `call` event per call, emitted when it returns. `exec` and `process`
calls are preceded by a `start` event (D4a); their `call` carries
`start_seq`. `call_id` is a fresh
`uuid4().hex` (the model's id is neither unique nor trusted), logged by
the runtime for correlation. `error_class` ∈ `""`, `tool_error`,
`exception`, `unknown_tool`, `denied`, `abandoned`, `audit_unavailable`;
anything else → `other`.

**Never stored:** command text, stdout/stderr, file contents, patch text,
`old_string`/`new_string`, process stdin, search queries, URL paths and
queries, browser typed text and selectors, request bodies, `wait_for`'s
`bearer`, the model's call id, any digest of arguments.

The allowlist is keyed by `kind` first, then by tool:

- `open`: `runtime_version` (≤ 32 bytes, `^[0-9A-Za-z.+-]+$` or `"?"`).
- `close`: `last_seq` (integer, validated before any key is dropped)
  and `reason` (enum `complete`, `blocked`, `error`, `timeout`,
  `disk_full`; anything else → `error`).
- `start`: the tool's pre-call fields (`exec`: `argv0`, `background`,
  `cmd_bytes`; `process`: `action`, `data_bytes`).
- `call`: the table below. `tool` is normalised only for `start` and
  `call`.

| Tool | Allowed `fields` on `call` |
|---|---|
| `exec` | `argv0` (basename of the first shell word), `background`, `cmd_bytes`, `exit_code`, `timed_out`, `denied` |
| `process` | `action` (enum), `data_bytes` |
| `read`, `write`, `edit` | `path`, `bytes` |
| `apply_patch` | `files` (count) |
| `web_fetch`, `wait_for` | `url_host` |
| `browser` | `action` (enum), `url_host` when navigating |
| all others | none |

`exec`/`process` return them in `ToolResult.details["audit"]` (chat forwards
only `details["subagent"]`). Deny hit → `denied`. `error_class` is set
explicitly: `invoke_plugin_tool`'s existing `except Exception` branch
passes `exception` to `events.end`; a `ToolResult(ok=False)` from the tool
is `tool_error`; a refusal under D4a is `audit_unavailable`.

**Normalise per event, never reject a batch** for model-influenced values.
Runtime (`tool_events.fields_for`) and CP (which never trusts the runtime)
apply the same rules; a replaced value sets `fields.normalised = true`:

- `tool`, `argv0`: redacted, then `^[A-Za-z0-9_.:+-]{1,64}$` or `"?"`
  (covers the empty name). `call_id`: `^[0-9a-f]{32}$` or `"?"`.
- `path`: control and invisible characters (Cc, Cf, Zl, Zp, variation
  selectors) → U+FFFD, workspace-relative; absolute or `..`-escaping →
  `"<outside-workspace>"`; ≤ 256 bytes; redacted.
- `url_host`: redacted before lowercasing, parsed as a host; userinfo, a
  path, an IPv6 zone or a long-run secret (below) → `"?"`. IPv6 literals
  are stored in canonical form.
- Integers non-negative except `exit_code`, which keeps its sign
  (clamped to [-255, 255], so a signal kill such as -9 stays visible);
  `duration_ms` ≤ 24 h; bad `origin` → `task`;
  `parent_seq` outside `[1, seq)` → null; unknown `fields` keys dropped
  (allowlist keyed by normalised tool); an event over 2 KiB has every
  string replaced by `"?"`.
- **Redaction** (`path`, `tool`, `argv0`, `url_host`) is done by the
  **CP on ingest, which is authoritative**; the runtime applies only its
  existing credential patterns before sending. The exact rule lives in
  `docs/agent-runtime.md` and the normaliser's table tests. In short:
  1. *Known credential shapes* (`sk-`, Bearer, `kb_`/`squ_`/`gh*_`/`xox*`,
     `github_pat_`, `AKIA`) are checked with separators (`/`, `.`, `:`,
     invisible and look-alike characters, `%XX` escapes) skipped, before
     any in-place replacement; a hit redacts the whole token run (paths)
     or the whole value (`"?"` for the others).
  2. *Unknown-format secrets:* a run of 32+ `[A-Za-z0-9+/=_-]` with both a
     digit and a letter, within a segment or across separators. In paths,
     only fragment-like segments are chained across `/`, so ordinary deep
     paths stay readable (measured on ~73k real paths: none lose a
     directory); a hit inside one segment replaces only that segment.
  Residual, both ways: some unknown-format secrets (no digit, under 32
  characters, split many times) are stored, and some long names with
  digits become `"?"` (listed in `docs/agent-runtime.md`).

### D4. Runtime emission and delivery

New `agent-runtime/skquad_runtime/tool_events.py`. `ToolEventRecorder`
has one lock over `next_seq`, the in-flight set and `closed`; `begin` is
one locked step (closed → `refused`, no seq; else the next seq), `end`
queues the event, `close(reason)` is idempotent. `ToolEventScope(recorder,
origin, parent_seq)` is the explicit context. A registry keyed by
`execution_id` serves terminal helpers that get only the task. Recorder
errors are logged; they never change a `ToolResult` or fail a tool.

```python
def invoke_plugin_tool(call, config, plugins, *, events: ToolEventScope | None = None):
    token = events.begin(call) if events is not None else None   # never raises
    if token is not None and token.refused:
        return ToolResult(content="tool refused: this task execution has ended", ok=False)
    result = None
    try:  # existing body; spawn_subagent gets events.child(token)
        result = ...
        return result
    finally:
        if token is not None:
            events.end(token, result)   # None → error_class "exception"
```

**Passing the scope.** `LiteLLMTaskHandler.handle_task`
(`runtime.py:2988`) calls `tool_events.scope_for(task.execution_id)` once
and passes it through `_task_loop` → `_run_task_tool_round` →
`_run_tool_calls` → `invoke_tool`, and as
`events=scope.with_origin("task_subagent")` to `ts.run_task_subagent`
(`runtime.py:2905`) → `_run_child_tool_round` (`task_subagent.py:545`).
`SubagentPlugin` (`subagents.py:102`) gains `invoke_with_events`, giving
children `scope.child(token)`. Chat passes nothing. Captured at
`handle_task` entry, the scope keeps an orphaned thread on its own closed
recorder, never the next task's.

**Terminal paths** (`run_task_once`):

- Right after `claim_task` returns a task with an `execution_id`: create
  the recorder, emit `open`, flush it synchronously (≤ 2 s, fail-open). The
  rest of the function sits in one `try/finally` that calls
  `close("error")`, covering the calls outside today's `try`.
- `_fail_wake`, `_block_disk_full` and `_finalize_task_result` call
  `tool_events.close(task.execution_id, reason)` before `block_task` or
  `complete_task`. `close` emits an `abandoned` event for each seq still
  in flight, then `close` at `last_seq + 1`, then flushes for up to 5 s
  (skipped while backing off). Complete/block proceed either way.
- **Timeout:** `_fail_wake` closes the recorder, so the orphaned thread's
  next `begin` is refused (logged locally, never sent); its in-flight call
  went out as `abandoned` and its late `end` is discarded.

**Delivery.** One daemon flusher per process, one queue per execution,
**strictly in emission order with one batch in flight**. It sends at 50
queued events or every 2 s, batches ≤ 200 events and ≤ 256 KiB, through a
new raw helper returning `(status, headers, body)` with a 5 s timeout.
Queue cap 5,000 events; overflow drops `call` events only (logged, shown
as a gap). `open`, `start`, `close` and `abandoned` are always queued, so
the close's `last_seq` still exposes the dropped seqs as `missing_seq`.

- **Bounded retry:** 5xx, 408, 401, other 404 codes (e.g. `not_found`
  from `authenticateAgent`), timeouts and network errors back off
  1 s → 30 s with jitter while the execution is live and **≤ 90 s after
  its terminal call** (inside the 2-minute grace, D6), then drop and log.
- **Endpoint absent:** a non-JSON 404 (older CP) or `tool_events_disabled`
  **before any batch of the execution was acknowledged** turns the
  recorder off for the whole execution, silently. After an acknowledgement
  it is transient, so a rolling update does not fake a gap.
- **Final** (drop, log): 404 `execution_not_found`, 409, 410, 422, 400;
  413 halves the batch. Apart from D4a, delivery is fail-open: no PVC
  outbox, so events in memory when the pod dies are lost and reported as
  a gap.

### D4a. Fail-closed `exec` and `process` (Ross, 2026-12-14)

`exec` and `process` (every action) run only after the CP has stored a
`start` event for the call. Everything else stays fail-open.

- **Mode comes from the CP, once per execution.** Every 200 carries
  `{"exec_mode":"fail_closed"|"fail_open"}`, from chart
  `apiServer.toolEvents.execFailClosed` (default `true`). The first
  successful response of an execution pins its mode; later values are
  ignored, so a mid-task config change or a mixed-version rollout cannot
  flip it. A response without the field means `fail_open`.
- **Before the tool runs**, `begin` assigns the seq and the runtime sends
  every queued event plus the `start` synchronously (one POST, 5 s
  timeout, no retry inside the call). The tool runs only when the
  response's `stored` or `duplicates` covers the `start`. On a timeout,
  network error, 5xx, 408 or 413 the call is refused:
  `ToolResult(ok=False, content="exec refused: the audit trail is
  unreachable (fail-closed); retry later")`, and its `call` event
  (`error_class = audit_unavailable`) is queued as usual.
- **Racing the flusher is safe.** The synchronous POST and the background
  flusher may send overlapping seqs; `ON CONFLICT DO NOTHING` keeps the
  first write and reports the rest as `duplicates`, which D4a accepts. No
  extra lock is added.
- **A large backlog blocks exec.** The synchronous POST carries every
  queued event and is not split; with more than 200 queued, the CP answers
  413 and the call is refused until the flusher drains the queue. That is
  fail-closed working as intended.
- **Recording off is not a failure.** A plain-text 404 (CP below PR 1),
  `tool_events_disabled` (kill switch) or `exec_mode = fail_open` lets
  the tool run. This includes `tool_events_disabled` arriving after
  earlier batches were acknowledged: D4 treats it as transient for
  delivery, but D4a deliberately lets the tool run, so the kill switch is
  an escape hatch for a misbehaving trail. So does an `open` that never got an answer *because the
  recorder turned itself off* (D4). An `open` that failed for any other
  reason is retried with the first `start`; if that also fails, the call
  is refused.
- **Classifier:** a `start` without a `call` naming it is an
  `abandoned` call, which the close already reports; it adds no new gap
  reason. A `call` naming a seq that is not a `start` is `invalid`.
- **Cost:** one in-cluster round trip per `exec`/`process` call and two
  rows per such call.
- **Past the seq cap** (20,000) a `start` is `capped`, never acknowledged,
  so `exec`/`process` are refused for the rest of that execution, which
  is already `gap/seq_cap`. No unrecorded `exec` runs.
- **Accepted:** while the CP is down or mid-rollout, `exec` and `process`
  are refused for up to the length of the outage; tasks see a tool error
  and can retry. Chat turns are out of scope (D1) and stay ungated.

This also closes the gap the threat table names for a call that kills
the runtime: its `start` is already stored.

### D5. Ingest endpoint

`POST /api/v1/agents/me/tasks/{taskID}/tool-events` in the `/agents/me`
group next to `/heartbeat` (`server.go:787`), behind `authenticateAgent`;
new `control-plane/internal/httpapi/tool_events.go`.

1. Disabled → 404 `tool_events_disabled`, before reading the body.
2. `http.MaxBytesReader` 256 KiB (413 `body_too_large`);
   `http.NewResponseController(w).SetReadDeadline(now + 10 s)` (408).
3. Lenient `json.Decoder` (no `DisallowUnknownFields`). Bad JSON or
   envelope types → 400; `v` ≠ 1 → 422; > 200 events → 413
   `batch_too_large`; an `execution_id` not in canonical 36-character UUID
   form → 404 (the read route treats task and execution ids the same way).
4. One transaction: `SELECT task_id, agent_id, fencing_token, status,
   tool_events_status FROM task_executions WHERE id = $1 FOR KEY SHARE`.
   Unknown, other task or other agent → 404 `execution_not_found`; fence
   via `subtle.ConstantTimeCompare` → 409 `fence_mismatch`. Accepted while
   `active` **or** ended but unchecked (`tool_events_status = ''`), else
   410 `tool_events_closed`. `FOR KEY SHARE` does not block heartbeats but
   conflicts with the check's `FOR UPDATE`, so nothing lands under a
   verdict.
5. Per event: validate, then normalise (D3). Skipped as `invalid`: a
   missing or negative `seq`; an unknown `kind`; `open` with seq ≠ 0;
   any other kind with seq 0; a close whose `last_seq` ≠ `seq - 1`; a
   `call` whose `start_seq` is not below its seq. Integers are clamped to
   int32 (`seq` and `parent_seq` above it → `invalid`). With these checks
   no table CHECK can fail a batch. A call or start with seq > 20,000 →
   skipped, `capped`. `INSERT … ON CONFLICT DO NOTHING`
   (no target: PK and the one-close index apply), so resends are
   idempotent and the first write wins. Rows are inserted in seq order,
   so two overlapping batches cannot deadlock.
6. `200 {"stored","duplicates","invalid","capped","exec_mode"}`
   (`stored` and `duplicates` list seqs, so D4a can see its `start`); a
   store error is 503, never swallowed. No per-request `audit_log` row. The caps bound an
   execution to 20,002 rows and a request to 200.

### D6. Gap check in the reaper tick

`RunExecutionReaper` gains a step that runs every tick, **whether or not
`ReapExpiredTaskExecutions` succeeded** (today the loop `continue`s on a
reap error): `CheckEndedToolEvents(ctx, now - 2 min, 50, enabled)`; no
new loop, no lease. Each execution gets one short transaction: `… WHERE status <>
'active' AND tool_events_status = '' AND completed_at < $cutoff ORDER BY
completed_at LIMIT 1 FOR UPDATE OF e SKIP LOCKED` (joined to `tasks`),
read `seq, kind, received_at`, classify, write the three columns and, for
a gap, insert the audit row itself in the same transaction (the store
method learns which execution it locked only inside the transaction, so
the caller cannot attach a pending audit entry in advance). The
grace applies after complete, block and expiry alike.

**`domain.ClassifyToolEvents`** (pure; the read route uses it too):

1. Ingest disabled → `not_reported` (events not read).
2. No rows → `not_reported` (older runtime, endpoint absent, chat-path
   execution). **Never a gap.**
3. `gap` if any of:
   - `missing_seq`: no `open`, or a seq in `1..min(L, 20000)` absent, L
     being the close's `last_seq` or else the highest call seq (≤ 20
     ranges kept);
   - `missing_close`: the execution ended without a close; metadata
     carries `execution_status` (`expired` reads "runtime stopped");
   - `post_close_activity`: a start or call above the close's seq.
     Arrival time is not used: a D4a synchronous POST in flight when a
     timed-out execution closes can be stored after the close, below its
     seq, by an honest runtime;
   - `seq_cap`: L > 20,000 or any capped event ("Gap: N calls past the
     cap not recorded").
4. Otherwise `complete`; `tool_events_last_seq` = L.

**Audit row** (gap only): `task.tool_events_gap` (the `task.<verb>`
style, like `task.memory_persist_failed`), actor type `system` with
`ActorID = uuid.Nil` and `actor_label: "tool-events-check"` in metadata
(as `budget_guard` does), resource the task, `squad_id`, metadata `{execution_id, agent_id, execution_status,
reasons[], last_seq, received, missing_ranges[]}`. No `gate`, `reason` or
`outcome` key and no `denied` suffix, so `auditDecision`
(`audit_query.go:223`) treats it as a plain change.

### D7. Read route and task view

- `GET /api/v1/squads/{squadID}/tasks/{taskID}/tool-events?execution_id=&after_seq=&limit=`:
  `loadOwnedOrAdminSquad`; 404 unless the task is in that squad and any
  `execution_id` is the task's (default: latest; any of the task's
  executions can be named, not only the 20 listed). Returns `executions[]`
  (an expired first attempt stays visible after a re-queue), `status`
  (`pending` while `''`), `reasons`, `missing_ranges`, `events[]` by seq
  (`limit` ≤ 500). No agent read route; `getTask` is unchanged.
  Shared-read users can open the task page but get 403 here; the page
  then hides the badge (jsdom test).
- **PR 3 web:** on the task view, a badge with the worst status across
  executions ("37 tool calls recorded", "Gap: 3 missing", "Gap: runtime
  stopped before the close", "Gap: activity after the close", "Not
  recorded (older runtime or recording off)") and a collapsed read-only
  list. Copy says "reported by the agent". UI v3 (S-416) does not touch
  `web/src/app/squads/[id]/tasks/[tid]/page.tsx` but rewrites
  `globals.css` and `web/src/lib/auditView.ts`, so PR 3 adds no CSS and
  starts after S-416 merges; if a
  later UI card reworks the task page first, PR 3 becomes a follow-up.
- Metrics: `tool_events_ingested_total`, `tool_events_checks_total{status}`.

### D8. Configuration

`SKQUAD_TOOL_EVENTS_ENABLED` (`envBool`, default `true`) from chart
`apiServer.toolEvents.enabled: true`, and `SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED`
(default `true`) from `apiServer.toolEvents.execFailClosed: true` (D4a),
both rendered `| quote` like
`memoryEmbeddings.enabled` (`api-server-deployment.yaml:192`), never via
`default` (it turns `false` into `true`). `envBool` falls back to the
default on a bad value; the chart only renders booleans. Older CP images
ignore it. Grace and caps are code constants; the runtime has none (D4).

## Consequences

### Threat analysis

| Event | Result |
|---|---|
| Crash, OOM kill, eviction, `kill -9` from `exec`, pod restart on rollout | `gap`: `missing_close` (`expired`), plus unsent seqs |
| Events lost (CP down past the retry window, queue overflow, a 400) | `gap`: `missing_seq` |
| Forged event above the close (stolen credential and fence) | `gap`: `post_close_activity`; a forged event filling a hole below the close is not caught (subverted-pod case) |
| Second close, or a differing resend | ignored (first write wins) |
| Timed-out handler thread | tools refused in-process; its LLM calls go on until its loop ends |
| Prompt-injected model, honest runtime | every call that returns is recorded by code it does not control; `exec`/`process` are recorded before they run (D4a), so one that kills the runtime still leaves its `start`; crafted names and paths are normalised and cannot wipe a batch |
| CP down or mid-rollout during a task | other tools run and their events retry; `exec`/`process` are refused until the CP answers (D4a) |
| Older runtime, chat-path execution, ingest off | `not_reported`, no audit row |

**Not caught:** a subverted pod holds credential and fence: it can send a
hole-free sequence that omits calls, lie inside fields, or never send
`open` (reads as an older runtime). Activity outside tool calls is not
recorded. Only a witness outside the pod (LLM gateway) catches omission.
**Secrets:** redaction is pattern-based; an odd-format secret can land in
`tool`, `path` or `url_host`, visible to owner and admins until the task
is deleted.

### Behaviour and cost

- Tools other than `exec`/`process` wait only on the open and close
  flushes; `exec`/`process` wait one round trip each (D4a). Per call one row
  (~300 B, ≈ 1.2 MB on a 4k-call day) and a share of a batched POST; per
  execution one check and at most one `audit_log` row.
- **Accepted:** a pod restarted mid-task (rollout, node drain) is
  `gap/missing_close/expired`, the crash signal working. A kill-switch
  flip or CP rollback during a task can do the same.

## Alternatives considered

- **Per-call rows in `audit_log`:** see D2.
- **contextvars or a thread-local:** contextvars do not cross the
  executor; a thread-local outlives the task on an orphaned thread.
- **Start and end rows per call:** twice the rows for what `abandoned`
  and `missing_close` already show.
- **Leased sweeper, ingest windows, rechecks, `incomplete`/`dropped`
  statuses** (first draft): the 410 after the check removes rechecks,
  `SKIP LOCKED` replaces the lease, and the CP cannot tell a crash from
  withholding anyway.
- **Fail-open `exec`/`process`** (v2): no CP dependency, but a call that
  kills the runtime leaves no record. Ross chose fail-closed.
- **A circuit breaker** (refuse `exec` only after a failed flush): cheaper,
  but a call can still run unrecorded before the breaker trips.
- **Fields on heartbeat/complete, status on `getTask`:** an older CP's
  `DisallowUnknownFields` would fail tasks; `getTask` would touch
  `scanTaskExecution` and show the status to shared-read users.

## Implementation plan

**PR 1, CP + chart + ADR + docs** (safe alone; nothing sends until PR 2):
`migrations/0078_task_tool_events.sql`; `domain/tool_events.go` (types,
`ClassifyToolEvents`); `storage/storage.go`, new `postgres_tool_events.go`
and `memory_tool_events.go`; `httpapi/tool_events.go` (ingest, read), new
`tool_events_normalise.go`, `reaper.go`, `server.go` (routes near :787 and
:919); `config/config.go`, `cmd/api/main.go`, `metrics/metrics.go`;
`charts/skquad/values.yaml`, `templates/api-server-deployment.yaml`.
Docs (`docs/`): `security-threat-model.md` T3/T7, `identity-security.md`
§8 and `tool-gateway.md` (gateway audit is stdout-only), ADR-0012,
`agent-runtime.md`, `execution-reaper.md`, `data-model.md`,
`api-design.md`, `implementation-status.md`, `adr/README.md`. Tests:
`tool_events_test.go`, `tool_events_normalise_test.go`,
`reaper_tool_events_test.go`, `domain/tool_events_test.go`, store parity.

**PR 2, runtime:** new `tool_events.py`; `runtime.py` (hook, scope
threading, raw helper, `run_task_once`, the three terminal helpers);
`subagents.py`, `task_subagent.py`, `builtin_tools.py`. Tests: new
`test_tool_events.py`, `test_tool_events_paths.py`; existing callers
(`test_wire_tool_name_s303.py`, `test_tg4d_rest_call.py`) pass unchanged
thanks to the keyword default.

**PR 3, web:** `web/src/app/squads/[id]/tasks/[tid]/page.tsx`,
`web/src/lib/api.ts`, `web/src/lib/auditView.ts` (gap sentence; older
images fall back to `humanise()`), jsdom tests.

## Rollout and chart/image skew

Order **chart → CP → runtime → web**; the chart reaches the k3s test
cluster before images. After each step a quick live check, then the next.

1. The reviewer signs off this ADR before PR 1 merges.
2. Chart: renders `SKQUAD_TOOL_EVENTS_ENABLED="true"`; the old CP ignores it.
3. CP image: 0078 runs. Check via `/proxy` (e2e credentials, no secrets
   printed): `GET /api/v1/squads/{id}/tasks/{tid}/tool-events` answers
   200 JSON with `status` `not_reported` or `pending` (a CP without the
   route answers a plain-text 404). An unauthenticated POST is no proof:
   every `/agents/me` path answers 401. The wrong-fence 409 is covered by
   Go tests and the local drill (it needs an agent credential).
4. Runtime image: a task using `exec`, `write`, `web_fetch` ends
   `complete` with the right count and no command text in the rows.
5. Web image.

**Skew:** new CP + old runtime → `not_reported`; old CP + new runtime →
plain 404 on `open`, recorder off for that execution, tasks unaffected
(`exec` runs: recording off is not a D4a failure).
**Rollback:** a CP below PR 1 ignores the table and columns; executions
started meanwhile end `not_reported`, ones running across it may show a
gap. A runtime below PR 2 yields `not_reported`, never a false gap.

## Testing and drills

**Go:** every ingest answer in D5 (401, 404 for a foreign or unknown
execution, 408 drip-fed body, 409, 410 after the check, 413, 422, 400 only
for envelope errors, 503 on a store error, unknown fields accepted).
Honest `open` and `close` round-trip with `last_seq` intact and classify
`complete`. One bad event (each D5 step 5 rule) among good ones → 200,
`invalid: 1`, the good ones stored. Normalisation: empty tool names, `ghp_…`/`AKIA…` in tool and path,
control characters, `..` paths, a secret split over DNS labels, one bad
event among good ones. Store parity: idempotent resend, second close
ignored, seq cap, cascade, ingest blocked by a running check then 410.
Classifier: every status and reason. Reaper step: two concurrent checkers
write one audit row; row and status commit together; pre-0078 rows never
picked. Read route: cross-squad task or foreign `execution_id` → 404.

**Python:** seq monotonic across nested calls with correct
`origin`/`parent_seq`; chat sends nothing; every terminal path (prompt
fetch, disk full, `start_task` raising, timeout, handler error, complete,
self-approval retry) emits `open` and one close; `begin` racing `close`
never gets a seq above it; the orphan's tools are refused; recorder errors
never change a `ToolResult`; D4a: `exec` refused on a start timeout,
5xx and network error, allowed on plain 404, `tool_events_disabled` and
`fail_open`, never run before its `start` is acknowledged; secret-bearing arguments never reach a POST
body (property test); the response matrix. **Web:** badges, list, sentence.

**Drills** (`scripts/security-drills/tool_events_drill.sh`, settings from
env): on a local machine, CP stopped 30 s mid-task → `complete`;
a forged POST after the close → `gap/post_close_activity`; a wrong
fence → 409; CP stopped while the model calls `exec` → refused with
`audit_unavailable`, then runs once the CP is back; a timeout during
`exec sleep` → orphan refused, one `abandoned` event. On the k3s test
cluster (cluster actions by the SRE agent): **delete the agent pod
mid-task → `gap/missing_close`** with one `task.tool_events_gap` row;
**a task on the previous runtime image → `not_reported`**, no row; new
runtime against the previous CP image → tasks complete.

## Follow-ups

Cut from the first draft, each a card filed with 2.1: PVC outbox to
re-ship after a crash; LLM-gateway witness of model-issued `tool_calls`
(`/gateway/metering` decodes strictly, `server.go:4821`, so a lenient CP
decoder ships first); chat turns and chat-path executions; a "sticky"
check for an agent that reported before and now sends no `open`; CP sink
for the tool-gateway's stdout audit; admin scrub, prune and retention;
append-only trigger; conflicts table for differing resends; per-agent
request and daily caps; owner notification on a gap; redacting chat `extra.tool_calls` (raw arguments
today) and the rows already stored.

## Decisions taken

**Architecture (the reviewer, on v2, 2026-12-14):** a dedicated table
plus one `audit_log` row per gap; the check as a reaper step with
`FOR UPDATE SKIP LOCKED` and ingest under `FOR KEY SHARE`, 410 once
checked; a lenient decoder on this route only. D4a signed off on v3,
with the four clarifications above (mode pinned per execution, flusher
race, 413 backlog, kill switch after acknowledgement).

**Policy (Ross, 2026-12-14):**

1. `exec` and `process` fail closed (D4a); everything else fails open.
2. A gap shows as a badge on the task and one `task.tool_events_gap`
   audit row, no inbox message.
3. Retention: detail lives as long as its task, gap rows are kept
   (the recommended default; no prune in the MVP).

## References

- Remediation plan item 2.1; [ADR-0012](0012-builtin-platform-tools.md),
  [ADR-0023](0023-per-agent-builtin-tool-grants.md); threat model T3, T7.
