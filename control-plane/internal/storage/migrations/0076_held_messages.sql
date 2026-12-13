-- 0076: held task-thread messages (T-15).
--
-- Widens the messages status CHECK to admit 'held': a task-thread message
-- (e.g. an image attached while creating a Backlog card) is parked as
-- 'held' until the assignee claims the task, per ADR-0016 D6 — a task is
-- invisible to the agent until claimed. Held messages never enter the
-- pending inbox and are excluded from chat history; they are released to
-- 'pending' on claim.
ALTER TABLE messages
    DROP CONSTRAINT IF EXISTS messages_status_check;

ALTER TABLE messages
    ADD CONSTRAINT messages_status_check
    CHECK (status IN ('pending','delivered','expired','dead','cancelled','held'));
