# ADR-0024: In-Pod Tool Calls Reach the Audit Trail (Task Executions)

- **Status:** Proposed (2026-12-14), v2, replacing an over-grown first
  draft (cuts under [Follow-ups](#follow-ups)). Needs the reviewer's
  sign-off and Ross's answers in [Open questions](#open-questions).
- **Date:** 2026-12-14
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
    kind         text        NOT NULL CHECK (kind IN ('open','call','close')),
    tool         text        NOT NULL DEFAULT '',  -- normalised (D3)
    call_id      text        NOT NULL DEFAULT '',  -- runtime-assigned, 32 hex
    origin       text        NOT NULL DEFAULT 'task'
                 CHECK (origin IN ('task','task_subagent','spawn_subagent')),
    parent_seq   integer,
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

One `call` event per call, emitted when it returns. `call_id` is a fresh
`uuid4().hex` (the model's id is neither unique nor trusted), logged by
the runtime for correlation. `error_class` ∈ `""`, `tool_error`,
`exception`, `unknown_tool`, `denied`, `abandoned`; anything else → `other`.

**Never stored:** command text, stdout/stderr, file contents, patch text,
`old_string`/`new_string`, process stdin, search queries, URL paths and
queries, browser typed text and selectors, request bodies, `wait_for`'s
`bearer`, the model's call id, any digest of arguments.

| Tool | Allowed `fields` |
|---|---|
| `exec` | `argv0` (basename of the first shell word), `background`, `cmd_bytes`, `exit_code`, `timed_out`, `denied` |
| `process` | `action` (enum), `data_bytes` |
| `read`, `write`, `edit` | `path`, `bytes` |
| `apply_patch` | `files` (count) |
| `web_fetch`, `wait_for` | `url_host` |
| `browser` | `action` (enum), `url_host` when navigating |
| all others | none |

`exec`/`process` return them in `ToolResult.details["audit"]` (chat forwards
only `details["subagent"]`, `runtime.py:2401`). Deny hit → `denied`.

**Normalise per event, never reject a batch** for model-influenced values.
Runtime (`tool_events.fields_for`) and CP (which never trusts the runtime)
apply the same rules; a replaced value sets `fields.normalised = true`:

- `tool`, `argv0`: redacted, then `^[A-Za-z0-9_.:+-]{1,64}$` or `"?"`
  (covers the empty name). `call_id`: `^[0-9a-f]{32}$` or `"?"`.
- `path`: control characters → U+FFFD, workspace-relative; absolute or
  `..`-escaping → `"<outside-workspace>"`; ≤ 256 bytes; redacted.
- `url_host`: redacted before lowercasing, parsed as a host; userinfo, a
  path or a label of 32+ characters → `"?"`.
- Integers non-negative, `duration_ms` ≤ 24 h; bad `origin` → `task`;
  `parent_seq` outside `[1, seq)` → null; unknown `fields` keys dropped
  (allowlist keyed by normalised tool); an event over 2 KiB has every
  string replaced by `"?"`.
- Redaction: the runtime's patterns (`builtin_tools.py:2791-2797`: `sk-`,
  Bearer, `kb_`/`squ_`/`gh*_`/`xox*`, `github_pat_`, `AKIA`) plus any run
  of 32+ `[A-Za-z0-9+/=_-]`, ported to Go next to the CP normaliser.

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
Queue cap 5,000 events; overflow is dropped, logged, and shows as a gap.

- **Bounded retry:** 5xx, 408, 401, other 404 codes (e.g. `not_found`
  from `authenticateAgent`), timeouts and network errors back off
  1 s → 30 s with jitter while the execution is live and **≤ 90 s after
  its terminal call** (inside the 2-minute grace, D6), then drop and log.
- **Endpoint absent:** a non-JSON 404 (older CP) or `tool_events_disabled`
  **before any batch of the execution was acknowledged** turns the
  recorder off for the whole execution, silently. After an acknowledgement
  it is transient, so a rolling update does not fake a gap.
- **Final** (drop, log): 404 `execution_not_found`, 409, 410, 422, 400;
  413 halves the batch. **Fail-open is the MVP policy**; no PVC outbox, so
  events in memory when the pod dies are lost and reported as a gap.

### D5. Ingest endpoint

`POST /api/v1/agents/me/tasks/{taskID}/tool-events` in the `/agents/me`
group next to `/heartbeat` (`server.go:787`), behind `authenticateAgent`;
new `control-plane/internal/httpapi/tool_events.go`.

1. Disabled → 404 `tool_events_disabled`, before reading the body.
2. `http.MaxBytesReader` 256 KiB (413 `body_too_large`);
   `http.NewResponseController(w).SetReadDeadline(now + 10 s)` (408).
3. Lenient `json.Decoder` (no `DisallowUnknownFields`). Bad JSON or
   envelope types → 400; `v` ≠ 1 → 422; > 200 events → 413
   `batch_too_large`; non-UUID `execution_id` → 404.
4. One transaction: `SELECT task_id, agent_id, fencing_token, status,
   tool_events_status FROM task_executions WHERE id = $1 FOR KEY SHARE`.
   Unknown, other task or other agent → 404 `execution_not_found`; fence
   via `subtle.ConstantTimeCompare` → 409 `fence_mismatch`. Accepted while
   `active` **or** ended but unchecked (`tool_events_status = ''`), else
   410 `tool_events_closed`. `FOR KEY SHARE` does not block heartbeats but
   conflicts with the check's `FOR UPDATE`, so nothing lands under a
   verdict.
5. Per event: normalise (D3). Missing `seq`/`kind` → skipped as
   `invalid`; a call with seq > 20,000 → skipped, `capped`; a close whose
   `last_seq` ≠ `seq - 1` → `invalid`. `INSERT … ON CONFLICT DO NOTHING`
   (no target: PK and the one-close index apply), so resends are
   idempotent and the first write wins.
6. `200 {"stored","duplicates","invalid","capped"}`; a store error is
   503, never swallowed. No per-request `audit_log` row. The caps bound an
   execution to 20,002 rows and a request to 200.

### D6. Gap check in the reaper tick

`RunExecutionReaper` gains a step after `ReapExpiredTaskExecutions`:
`CheckEndedToolEvents(ctx, now - 2 min, 50, enabled)`; no new loop, no
lease. Each execution gets one short transaction: `… WHERE status <>
'active' AND tool_events_status = '' AND completed_at < $cutoff ORDER BY
completed_at LIMIT 1 FOR UPDATE OF e SKIP LOCKED` (joined to `tasks`),
read `seq, kind, received_at`, classify, write the three columns and, for
a gap, the audit row via `WithPendingAudit` + `writePendingAuditsTx`. The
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
   - `post_close_activity`: a call above the close's seq or received
     after the close (the flusher ships in order).
4. Otherwise `complete`; `tool_events_last_seq` = L.

**Audit row** (gap only): `task.tool_events_gap` (the `task.<verb>`
style, like `task.memory_persist_failed`), actor `system`, resource the
task, `squad_id`, metadata `{execution_id, agent_id, execution_status,
reasons[], last_seq, received, missing_ranges[]}`. No `gate`, `reason` or
`outcome` key and no `denied` suffix, so `auditDecision`
(`audit_query.go:223`) treats it as a plain change.

### D7. Read route and task view

- `GET /api/v1/squads/{squadID}/tasks/{taskID}/tool-events?execution_id=&after_seq=&limit=`:
  `loadOwnedOrAdminSquad`; 404 unless the task is in that squad and any
  `execution_id` is the task's (default: latest). Returns `executions[]`
  (an expired first attempt stays visible after a re-queue), `status`
  (`pending` while `''`), `reasons`, `missing_ranges`, `events[]` by seq
  (`limit` ≤ 500). No agent read route; `getTask` is unchanged.
- **PR 3 web:** on the task view, a badge with the worst status across
  executions ("37 tool calls recorded", "Gap: 3 missing", "Gap: runtime
  stopped before the close", "Gap: activity after the close", "Not
  recorded (older runtime or recording off)") and a collapsed read-only
  list. Copy says "reported by the agent". UI v3 (S-416) does not touch
  `web/src/app/squads/[id]/tasks/[tid]/page.tsx` but rewrites
  `globals.css`, so PR 3 adds no CSS and starts after S-416 merges; if a
  later UI card reworks the task page first, PR 3 becomes a follow-up.
- Metrics: `tool_events_ingested_total`, `tool_events_checks_total{status}`.

### D8. Configuration

`SKQUAD_TOOL_EVENTS_ENABLED` (`envBool`, `config.go:578`, default `true`)
from chart `apiServer.toolEvents.enabled: true`, rendered `| quote` like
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
| Forged event above or after the close (stolen credential and fence) | `gap`: `post_close_activity` |
| Second close, or a differing resend | ignored (first write wins) |
| Timed-out handler thread | tools refused in-process; its LLM calls go on until its loop ends |
| Prompt-injected model, honest runtime | every call recorded by code it does not control; crafted names and paths are normalised and cannot wipe a batch |
| Older runtime, chat-path execution, ingest off | `not_reported`, no audit row |

**Not caught:** a subverted pod holds credential and fence: it can send a
hole-free sequence that omits calls, lie inside fields, or never send
`open` (reads as an older runtime). Activity outside tool calls is not
recorded. Only a witness outside the pod (LLM gateway) catches omission.
**Secrets:** redaction is pattern-based; an odd-format secret can land in
`tool`, `path` or `url_host`, visible to owner and admins until the task
is deleted.

### Behaviour and cost

- Tools wait only on the open and close flushes. Per call one row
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
- **Fail-closed `exec`/`process`:** the CP becomes a hard dependency.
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
   printed): the read route shows `not_reported`; a wrong fence gets 409.
4. Runtime image: a task using `exec`, `write`, `web_fetch` ends
   `complete` with the right count and no command text in the rows.
5. Web image.

**Skew:** new CP + old runtime → `not_reported`; old CP + new runtime →
plain 404 on `open`, recorder off for that execution, tasks unaffected.
**Rollback:** a CP below PR 1 ignores the table and columns; executions
started meanwhile end `not_reported`, ones running across it may show a
gap. A runtime below PR 2 yields `not_reported`, never a false gap.

## Testing and drills

**Go:** every ingest answer in D5 (401, 404 for a foreign or unknown
execution, 408 drip-fed body, 409, 410 after the check, 413, 422, 400 only
for envelope errors, 503 on a store error, unknown fields accepted).
Normalisation: empty tool names, `ghp_…`/`AKIA…` in tool and path,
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
never change a `ToolResult`; secret-bearing arguments never reach a POST
body (property test); the response matrix. **Web:** badges, list, sentence.

**Drills** (`scripts/security-drills/tool_events_drill.sh`, settings from
env): on a local machine, CP stopped 30 s mid-task → `complete`;
a forged POST after the close → `gap/post_close_activity`; a timeout during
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
request and daily caps; owner notification on a gap; fail-closed mode for
`exec`/`process`; redacting chat `extra.tool_calls` (raw arguments
today) and the rows already stored.

## Open questions

**For the reviewer (architecture):**

1. A dedicated table plus one `audit_log` row per gap: an acceptable
   reading of "writes as audit events"? *Recommended: yes.*
2. The check as a reaper step, one `FOR UPDATE SKIP LOCKED` transaction per
   execution, with ingest under `FOR KEY SHARE` and closed (410) once
   checked? *Recommended: yes; no loop, no lease, no rechecks.*
3. A lenient decoder on an agent-facing route? *Recommended: yes, this
   route only (precedent `drift_ingest.go`).*

**For Ross (policy):**

1. Fail-open: tool calls never wait on the trail beyond the open/close
   flushes. *Recommended: yes; revisit fail-closed for `exec` after 2.6.*
2. A pod restarted mid-task (even by a rollout) is a gap, shown on the
   task and in the audit log, no notification. *Recommended: accept.*
3. Detail lives as long as its task, gap rows forever. *Recommended: yes.*

## References

- Remediation plan item 2.1; [ADR-0012](0012-builtin-platform-tools.md),
  [ADR-0023](0023-per-agent-builtin-tool-grants.md); threat model T3, T7.
