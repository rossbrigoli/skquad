-- 0076: S-390 per-agent built-in tool grants (ADR-0023).
--
-- A built-in tool now reaches an agent only when the platform flag
-- (builtin_tools_config.enabled) AND the agent's own grant allow it.
-- Owners grant per group with per-tool toggles, so storage is per tool.
--
-- Idempotent end to end (IF [NOT] EXISTS + ON CONFLICT DO NOTHING) so a
-- test can re-run it against a live schema.

-- ---------------------------------------------------------------------------
-- 0. Hold agent inserts for the length of this migration (it runs in one
--    transaction). A pre-0076 replica inserting an agent between the
--    backfill (step 2) and the defaults trigger (step 6) would otherwise
--    leave that agent with no grant rows. Taken up front, at the strongest
--    level DROP TRIGGER needs anyway, so there is no lock upgrade later.
-- ---------------------------------------------------------------------------
LOCK TABLE agents IN ACCESS EXCLUSIVE MODE;

-- ---------------------------------------------------------------------------
-- 1. One row per (agent, granted built-in). No CHECK on tool_name: reads
--    ignore names this control plane does not know (rollback / skew
--    safety) and the Go write path validates names. granted_by is NULL
--    for platform-applied grants (this backfill, new-agent defaults) and
--    the acting owner for PUT /agents/{id}/builtin-grants.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS agent_builtin_grants (
    agent_id   uuid        NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    tool_name  text        NOT NULL,
    granted_by uuid        NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, tool_name)
);

-- ---------------------------------------------------------------------------
-- 2. Backfill: every EXISTING agent keeps today's surface, so it gets every
--    tool of every group (browser excluded: it stays governed by the Web
--    Browser resource grant). The list must equal
--    domain.AllGrantableBuiltinTools() (pinned by a Go test).
--
--    web_fetch is the one exception. Its grant now carries the system-web
--    resource grant (step 3), and before S-390 the system-web grant WAS
--    the owner's switch for gateway web_fetch: an owner could revoke it,
--    and the 0071 trigger only fired on INSERT, so the revocation stuck.
--    So web_fetch is backfilled only where that cannot undo an owner's
--    decision:
--      * the agent holds system-web today, or
--      * the platform web_fetch flag is off. Then 0046/0071 never granted
--        system-web to agents created meanwhile, so a missing row is not
--        evidence of a revocation. The grant stays inert while the flag is
--        off: the control plane leaves system-web out of the gateway
--        policy snapshot (ADR-0023 D6).
--    With the flag on, an agent without system-web was cut off by its
--    owner (or created before the flag was turned on, the S-324 gap); it
--    keeps having no web_fetch and its owner can grant it.
-- ---------------------------------------------------------------------------
INSERT INTO agent_builtin_grants (agent_id, tool_name, granted_by)
SELECT a.id, t.name, NULL
FROM agents a
CROSS JOIN (VALUES
    ('exec'),
    ('web_fetch'),
    ('web_search'),
    ('send_message'),
    ('send_inbox'),
    ('notify_owner'),
    ('memory_search'),
    ('spawn_subagent'),
    ('read'),
    ('write'),
    ('edit'),
    ('apply_patch'),
    ('process'),
    ('cron'),
    ('wait_for'),
    ('sessions_list'),
    ('sessions_history'),
    ('session_status'),
    ('board.create_task'),
    ('board.assign'),
    ('board.claim'),
    ('board.complete'),
    ('board.block'),
    ('board.unblock'),
    ('board.reopen'),
    ('board.request_changes'),
    ('board.approve')
) AS t(name)
WHERE t.name <> 'web_fetch'
   OR EXISTS (
        SELECT 1 FROM agent_permissions p
        WHERE p.agent_id = a.id
          AND p.resource_type = 'web'
          AND p.resource_id = '736b7175-6164-4000-8000-000000000002'
   )
   OR NOT EXISTS (
        SELECT 1 FROM builtin_tools_config b
        WHERE b.name = 'web_fetch' AND b.enabled
   )
ON CONFLICT (agent_id, tool_name) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 3. system-web invariant: an agent holds the system `web` resource grant
--    (0046) iff it holds the web_fetch built-in grant. Derived from the
--    rows step 2 just wrote, so it only ADDS system-web where the flag was
--    off (agents that already hold it keep their row and constraints).
-- ---------------------------------------------------------------------------
INSERT INTO agent_permissions (agent_id, resource_type, resource_id, granted_by, constraints)
SELECT
    g.agent_id,
    'web',
    '736b7175-6164-4000-8000-000000000002',
    '736b7175-6164-4000-8000-000000000001',
    '{}'
FROM agent_builtin_grants g
WHERE g.tool_name = 'web_fetch'
ON CONFLICT (agent_id, resource_type, resource_id) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 4. Parked system-web constraints. Revoking web_fetch removes the
--    system-web row; when that row carried owner-narrowed constraints
--    (deny_domains, max_bytes, ...) they are parked here and restored on
--    re-grant, so an off/on toggle never silently widens the grant to the
--    resource ceiling. One row per agent at most.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS agent_system_web_parked (
    agent_id    uuid        PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    constraints jsonb       NOT NULL,
    parked_at   timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------
-- 5. Retire the 0071 AFTER INSERT trigger. It granted system-web to every
--    new agent while platform web_fetch was enabled; new agents no longer
--    get web_fetch by default, so the trigger would break the invariant.
--    The Go store (CreateAgent / SetAgentBuiltinGrants / SetAgentPermissions)
--    is now the single derivation of the system-web grant.
-- ---------------------------------------------------------------------------
DROP TRIGGER IF EXISTS agents_grant_system_web ON agents;
DROP FUNCTION IF EXISTS skquad_agents_grant_system_web();

-- ---------------------------------------------------------------------------
-- 6. Version-skew shim: new-agent default grants as an AFTER INSERT
--    trigger. A control plane OLDER than 0076 (the other replica during
--    the rolling update, or an image rollback) inserts agents without
--    grant rows; without this they would have no built-in tools at all
--    on the new image, for good (0076 never re-runs). The new image's
--    CreateAgent inserts the same list in the same transaction, so for it
--    this is a no-op (ON CONFLICT DO NOTHING). The list must equal
--    domain.DefaultNewAgentBuiltinGrants() (pinned by a Go test); it holds
--    no web_fetch, so no system-web is derived here. A later migration
--    retires the trigger once no pre-0076 image can run; changing the
--    defaults before that needs a migration replacing this function.
-- ---------------------------------------------------------------------------
CREATE OR REPLACE FUNCTION skquad_agents_builtin_grant_defaults() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO agent_builtin_grants (agent_id, tool_name, granted_by)
    SELECT NEW.id, d.name, NULL
    FROM unnest(ARRAY[
        'send_message',
        'send_inbox',
        'notify_owner',
        'memory_search',
        'spawn_subagent',
        'read',
        'write',
        'edit',
        'apply_patch',
        'cron',
        'wait_for',
        'sessions_list',
        'sessions_history',
        'session_status',
        'board.create_task',
        'board.assign',
        'board.claim',
        'board.complete',
        'board.block',
        'board.unblock',
        'board.reopen',
        'board.request_changes',
        'board.approve'
    ]::text[]) AS d(name)
    ON CONFLICT (agent_id, tool_name) DO NOTHING;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS agents_builtin_grant_defaults ON agents;
CREATE TRIGGER agents_builtin_grant_defaults
    AFTER INSERT ON agents
    FOR EACH ROW
    EXECUTE FUNCTION skquad_agents_builtin_grant_defaults();
