-- 0078: plan item 2.1 / ADR-0024. In-pod tool-call events per task execution.
--
-- Every row is a claim by the agent pod (ADR-0024 D1). Ingest
-- (POST /agents/me/tasks/{id}/tool-events) validates and normalises each
-- event before the INSERT, so none of the CHECKs below can fail a batch;
-- resends hit the primary key or the one-close index and are skipped with
-- ON CONFLICT DO NOTHING (first write wins).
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
-- The gap check (reaper step, ADR-0024 D6) picks only '' rows, so
-- executions that ended before this migration are never checked.
ALTER TABLE task_executions
    ADD COLUMN tool_events_status text NOT NULL DEFAULT 'not_reported'
        CHECK (tool_events_status IN ('', 'complete', 'gap', 'not_reported')),
    ADD COLUMN tool_events_last_seq   integer,
    ADD COLUMN tool_events_checked_at timestamptz;
ALTER TABLE task_executions ALTER COLUMN tool_events_status SET DEFAULT '';
CREATE INDEX idx_task_exec_tool_events_pending ON task_executions (completed_at)
    WHERE tool_events_status = '' AND status <> 'active';
