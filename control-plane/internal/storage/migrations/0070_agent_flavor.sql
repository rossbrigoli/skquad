-- S-294: selectable agent flavors (container toolchain profiles).
-- A flavor is a NAME ("base", "node-dev", ...) resolved to an
-- admin-approved image by the control-plane flavor map
-- (SKQUAD_AGENT_FLAVORS, chart agentFlavors). The resolved image lands
-- in the Agent CR's spec.image; a flavor edit rolls the agent pod.
-- NOT NULL DEFAULT 'base' backfills existing agents onto the current
-- default agent image, i.e. a no-op behavior change for them.
ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS flavor TEXT NOT NULL DEFAULT 'base';
