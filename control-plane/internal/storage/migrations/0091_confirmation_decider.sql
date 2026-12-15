-- ADR-0028 D5 (S-457): an answered confirmation shows who answered and
-- when, in the Inbox and in the agent's chat.
--
-- decided_by: the user who approved or denied. SET NULL keeps the outcome
-- if that user is deleted (the audit log keeps the actor). NULL for rows
-- decided before this migration, and for expired rows.
-- decided_at: when. Reads use COALESCE(decided_at, approved_at), so rows
-- approved before this migration keep a time. Approvals write both
-- columns in the same UPDATE.
ALTER TABLE pending_confirmations
    ADD COLUMN IF NOT EXISTS decided_by UUID NULL REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE pending_confirmations
    ADD COLUMN IF NOT EXISTS decided_at TIMESTAMPTZ NULL;

-- The agent's chat lists its newest confirmations (agent_id has no FK and
-- had no index).
CREATE INDEX IF NOT EXISTS idx_pending_confirmations_agent_created
    ON pending_confirmations (agent_id, created_at DESC);
