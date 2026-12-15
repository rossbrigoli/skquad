-- Reporting is optional. Removing a manager keeps the direct reports
-- and their subtrees intact, with no implicit reassignment.
-- Early development databases may already have this column and index.
ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS reports_to_agent_id uuid REFERENCES agents(id) ON DELETE SET NULL
    CONSTRAINT agents_not_own_manager CHECK (reports_to_agent_id <> id);

CREATE INDEX IF NOT EXISTS idx_agents_reports_to ON agents (reports_to_agent_id)
    WHERE reports_to_agent_id IS NOT NULL;
