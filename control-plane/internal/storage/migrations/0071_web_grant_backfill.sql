-- S-324 (PARITY-P0): web_fetch 502 for agents created after 0046.
--
-- 0046_web_seed granted the system `web` resource only to agents that
-- existed when it ran. There is no creation-time grant path, so every
-- newer agent hits the tool-gateway with no web grant: the gateway
-- denies 403 no_web_grant and the control-plane surfaces it as the
-- generic 502 fetch_failed. Backfill the missing grants and keep
-- future agents covered with an AFTER INSERT trigger (same rule as the
-- seed: grant only while the builtin web_fetch is enabled — the CP
-- still gates execution on the builtin's enabled flag).
--
-- Idempotent: same fixed UUIDs + ON CONFLICT DO NOTHING as 0046.

-- ---------------------------------------------------------------------------
-- 1. Backfill: identical to 0046 §3, re-run for agents created since.
-- ---------------------------------------------------------------------------
INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
SELECT
    a.id,
    'web',
    '736b7175-6164-4000-8000-000000000002',
    '736b7175-6164-4000-8000-000000000001',
    '{}'
FROM agents a
WHERE EXISTS (
    SELECT 1
    FROM builtin_tools_config b
    WHERE b.name = 'web_fetch' AND b.enabled
)
ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 2. Ongoing coverage: new agents receive the system web grant at
--    creation. AFTER INSERT runs in the inserting transaction, so the
--    grant is visible the moment the agent row is.
-- ---------------------------------------------------------------------------
CREATE OR REPLACE FUNCTION skquad_agents_grant_system_web() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
    SELECT
        NEW.id,
        'web',
        '736b7175-6164-4000-8000-000000000002',
        '736b7175-6164-4000-8000-000000000001',
        '{}'
    WHERE EXISTS (
        SELECT 1
        FROM builtin_tools_config b
        WHERE b.name = 'web_fetch' AND b.enabled
    )
    ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS agents_grant_system_web ON agents;
CREATE TRIGGER agents_grant_system_web
    AFTER INSERT ON agents
    FOR EACH ROW
    EXECUTE FUNCTION skquad_agents_grant_system_web();
