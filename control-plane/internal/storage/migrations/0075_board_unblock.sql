-- 0075: S-341 board.unblock — the assignee returns its own BLOCKED task
-- to TO DO (ADR-0016 D9).
--
-- Blocks wait on a human by design, but a block raised by a platform
-- incident never clears itself: task #11 (2026-12-08) was blocked during
-- the prompt-fetch-500 incident and stayed blocked after the fix —
-- board.reopen is in-review-only, board.claim is todo-only, and the human
-- move/dependency endpoints refused the platform admin ("you do not own
-- this squad"), leaving direct DB surgery as the only recovery.
--
-- board.unblock -> POST /api/v1/agents/me/tasks/{id}/unblock
--   assignee-only, blocked-only, non-empty reason, rolling-24h cap
--   (board policy unblock_cap_per_day, default 3), audited task.unblock,
--   task thread event, squad owner notified via the new inbox kind.
--
-- (1) Widen the builtin_tools_config name CHECK to admit board.unblock
--     (same pattern as 0063/0074) and seed it ENABLED — the server-side
--     guards, not the tool surface, bound the transition.
ALTER TABLE builtin_tools_config
    DROP CONSTRAINT IF EXISTS builtin_tools_config_name_check;

ALTER TABLE builtin_tools_config
    ADD CONSTRAINT builtin_tools_config_name_check
    CHECK (name IN ('exec','web_fetch','web_search','send_message','send_inbox','notify_owner','memory_search','spawn_subagent','read','write','edit','apply_patch','process','cron','sessions_list','sessions_history','session_status','browser','board.create_task','board.assign','board.claim','board.complete','board.block','board.unblock','board.reopen','board.request_changes','board.approve','wait_for'));

INSERT INTO builtin_tools_config (name, enabled, policy)
    VALUES
        ('board.unblock', TRUE, '{}')
    ON CONFLICT (name) DO NOTHING;

-- (2) inbox_messages.kind gains 'task_unblocked': the owner-facing signal
--     that the wait announced by the earlier action_required row is over
--     (system-emitted only, same posture as task_completed).
--     NOTE: the list must carry EVERY kind admitted by 0049/0050
--     (grant_approved, grant_denied, confirmation_denied) — replacing a
--     CHECK re-validates all rows, and live rows already carry those
--     kinds (initial 0075 missed them; startup failed on a violated
--     constraint).
ALTER TABLE inbox_messages
    DROP CONSTRAINT IF EXISTS inbox_messages_kind_check;

ALTER TABLE inbox_messages
    ADD CONSTRAINT inbox_messages_kind_check
    CHECK (kind IN ('task_completed','action_required','agent_message','budget_warning','budget_stopped','grant_approved','grant_denied','confirmation_denied','task_unblocked'));
