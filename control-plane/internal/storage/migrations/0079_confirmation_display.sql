-- 0079: ADR-0025 D4.3 — owner-facing summary of a gated call.
--
-- pending_confirmations.display is the optional text the caller sends
-- with /internal/v1/confirmation/check (the git push gate sends one line
-- per gated ref). The control plane replaces control and format
-- characters (except newline) with a visible <U+XXXX> marker and caps
-- it at 2 KiB before it is stored; the CHECK is the backstop for that
-- cap. NULL for rows created without one (every row before 0079, and
-- callers that send none).
--
-- 0078 is taken by a separate change (ADR-0024). The migration runner
-- keys its ledger by file name and applies every file it has not
-- recorded, in name order, so this file does not depend on 0078 and
-- either may be applied first.
ALTER TABLE pending_confirmations
    ADD COLUMN IF NOT EXISTS display TEXT NULL;

ALTER TABLE pending_confirmations
    DROP CONSTRAINT IF EXISTS pending_confirmations_display_len;
ALTER TABLE pending_confirmations
    ADD CONSTRAINT pending_confirmations_display_len
    CHECK (display IS NULL OR octet_length(display) <= 2048);

-- Dedup lookup for /confirmation/check: the newest pending row for one
-- exact call (resource, agent, tool, args_hash).
CREATE INDEX IF NOT EXISTS idx_pending_confirmations_dedup
    ON pending_confirmations(resource_id, agent_id, tool, args_hash, created_at DESC)
    WHERE state = 'pending';
