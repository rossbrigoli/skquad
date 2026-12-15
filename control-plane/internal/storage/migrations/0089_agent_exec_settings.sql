-- 0089: S-457 (ADR-0028) exec risk tiers.
--
-- One row per agent whose owner set exec settings: a tier (low, medium,
-- high) and the commands the agent may run without asking. No row means
-- tier low with no list: today's behaviour, so nothing changes for
-- existing agents.
--
-- A table of its own, not a column on agent_builtin_grants: revoking exec
-- deletes the grant row, and a re-grant must not silently drop the agent
-- back to tier low (the same reason agent_system_web_parked exists).
--
-- updated_by follows agent_builtin_grants.granted_by (0076): the owner who
-- last changed the settings, NULL once that user is deleted. The audit log
-- keeps the full history.
CREATE TABLE IF NOT EXISTS agent_exec_settings (
    agent_id         uuid PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    tier             text NOT NULL CHECK (tier IN ('low', 'medium', 'high')),
    allowed_commands text[] NOT NULL DEFAULT '{}',
    updated_by       uuid REFERENCES users(id) ON DELETE SET NULL,
    updated_at       timestamptz NOT NULL DEFAULT now()
);
