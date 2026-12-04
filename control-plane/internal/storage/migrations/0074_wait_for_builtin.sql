-- 0074: S-330 built-in WAIT_FOR — "wake me when an external condition
-- is true".
--
-- waits: durable outbound condition checks. The poller goroutine in the
-- API server claims due rows (enabled + next_check_at due, FOR UPDATE
-- SKIP LOCKED so replicas never double-check) and performs one HTTPS
-- GET + condition evaluation in plain code — no LLM, no tokens. A wait
-- fires its owning agent exactly once: matched (condition true) or
-- expired (deadline passed), either of which materializes a task on
-- the agent's board through the canonical wake path (same mechanism as
-- S-281 cron fires) and disables the row. Fetch/eval failures bump
-- fail_count; 5 consecutive failures disable the wait with the reason.
--
-- The check is generic (URL + done_when), so the platform holds no
-- CI/vendor-specific concept. Interval and deadline bounds are
-- enforced in Go (domain/waits.go): the 10-minute interval floor keeps
-- the platform out of minutes-scale waits by design.
CREATE TABLE IF NOT EXISTS waits (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id         uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    squad_id         uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    title            TEXT NOT NULL DEFAULT '',
    url              TEXT NOT NULL,
    bearer           TEXT NOT NULL DEFAULT '',
    task_id          uuid REFERENCES tasks(id) ON DELETE SET NULL,
    interval_seconds INTEGER NOT NULL CHECK (interval_seconds BETWEEN 600 AND 604800),
    deadline         TIMESTAMPTZ NOT NULL,
    done_when        JSONB NOT NULL,
    enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    next_check_at    TIMESTAMPTZ NOT NULL,
    last_check_at    TIMESTAMPTZ,
    last_check_status TEXT NOT NULL DEFAULT '',
    fail_count       INTEGER NOT NULL DEFAULT 0,
    disabled_reason  TEXT NOT NULL DEFAULT '',
    result_snippet   TEXT NOT NULL DEFAULT '',
    created_by_type  TEXT NOT NULL DEFAULT 'agent',
    created_by_id    uuid NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The poller's claim query is an (enabled, next_check_at) range scan.
CREATE INDEX IF NOT EXISTS waits_due_idx
    ON waits (enabled, next_check_at);

-- Agent-scoped listing (`wait_for list`).
CREATE INDEX IF NOT EXISTS waits_agent_idx
    ON waits (agent_id);

-- Widen the builtin_tools_config name CHECK to admit wait_for (same
-- pattern as 0055..0059) and seed it ENABLED: the blast radius is
-- bounded control-plane-side (agent-scoped rows, per-agent active cap,
-- https-only + private-address-blocked fetch, interval/deadline
-- floors, failure auto-disable). Default-enablement keeps the
-- capability visible, matching cron's posture.
ALTER TABLE builtin_tools_config
    DROP CONSTRAINT IF EXISTS builtin_tools_config_name_check;

ALTER TABLE builtin_tools_config
    ADD CONSTRAINT builtin_tools_config_name_check
    CHECK (name IN ('exec','web_fetch','web_search','send_message','send_inbox','notify_owner','memory_search','spawn_subagent','read','write','edit','apply_patch','process','cron','sessions_list','sessions_history','session_status','browser','board.create_task','board.assign','board.claim','board.complete','board.block','board.reopen','board.request_changes','board.approve','wait_for'));

INSERT INTO builtin_tools_config (name, enabled, policy)
    VALUES
        ('wait_for', TRUE, '{"maxActiveWaits": 5}')
    ON CONFLICT (name) DO NOTHING;
