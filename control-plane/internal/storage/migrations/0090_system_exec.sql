-- 0090: ADR-0028 D3 (S-457) — the owner's approval for exec at tier high.
--
-- 1. Resource type 'exec'. No driver serves it and it is not grantable:
--    the API's registry and grant type lists leave it out, and the
--    agent_permissions resource_type check (0051) does not include it.
-- 2. The system-exec resource (fixed UUID, system principal, no owner
--    attribute). Exec confirmations and standing grants hang off it; the
--    decider is the agent's squad owner, not a resource owner.
-- 3. pending_confirmations.exec_argv: the argv an exec confirmation is
--    bound to, so "approve this and future" can build its scope from the
--    real words (the display text is normalised and cannot be parsed
--    back). NULL on every other confirmation.
--
-- Idempotent: fixed UUID with ON CONFLICT DO NOTHING, IF NOT EXISTS.

ALTER TABLE registry_resources DROP CONSTRAINT IF EXISTS registry_resources_type_check;
ALTER TABLE registry_resources ADD CONSTRAINT registry_resources_type_check CHECK (
    type IN ('skill','tool','api','rest','web','mcp','git','ssh','exec','knowledge_base','project_workspace')
);

INSERT INTO registry_resources (
    id, type, name, description, endpoint, auth_ref, manifest, status,
    registered_by, endpoint_config, policy_ceiling, risk_tier, egress_class
)
VALUES (
    '736b7175-6164-4000-8000-000000000003',
    'exec',
    'system-exec',
    'Owner approvals for exec commands of agents at exec tier high (ADR-0028). Not grantable.',
    '', '', '{}', 'active',
    '736b7175-6164-4000-8000-000000000001',
    '{}', '{}',
    'high',
    -- No network path at all; 'internal' is the closest allowed class.
    'internal'
)
ON CONFLICT (id) DO NOTHING;

ALTER TABLE pending_confirmations ADD COLUMN IF NOT EXISTS exec_argv jsonb NULL;
