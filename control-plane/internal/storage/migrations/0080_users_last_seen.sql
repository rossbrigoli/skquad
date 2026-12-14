-- 0080: S-431 (ADR-0026) — when each user was last seen.
--
-- users.last_seen_at is stamped by the auth middleware on a signed-in
-- request, at most once every 5 minutes per user: the UPDATE carries the
-- 5-minute guard (the cross-replica guarantee) and the API server keeps an
-- in-memory throttle in front of it, so an ordinary request writes
-- nothing. The dashboard counts users seen in the last 15 minutes.
--
-- NULL until the user's first request after this migration; existing rows
-- are deliberately not backfilled (created_at would claim activity that
-- never happened).
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS last_seen_at TIMESTAMPTZ NULL;
