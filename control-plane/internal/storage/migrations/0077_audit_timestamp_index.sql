-- 0077: S-402 audit log paging.
--
-- The Audit page queries audit_log newest first, ordered by
-- (timestamp DESC, id DESC), within a time window and often with no other
-- filter (GET /audit?paged=1). The existing indexes all lead with another
-- column (squad_id, actor_id, action), so that query sorted the whole
-- table. This index serves the window, the order and the cursor
-- ((timestamp, id) < (...)) directly.
--
-- A plain CREATE INDEX (the runner wraps each migration in a transaction,
-- so CONCURRENTLY is not available). It blocks audit inserts only while it
-- builds; on the test cluster the table was ~8k rows / 4.6 MB on
-- 2026-12-14, so that is well under a second.

CREATE INDEX IF NOT EXISTS idx_audit_time_id
    ON audit_log ("timestamp" DESC, id DESC);
