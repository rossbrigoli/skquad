-- 0086: retire the S-390 skew-shim trigger (S-392, ADR-0023 D3).
--
-- 0076 installed an AFTER INSERT ON agents trigger that inserted the
-- new-agent default built-in grants, so agents created by a control plane
-- older than 0076 (during the rolling update or after a rollback) still
-- got tools. Every running control plane is now past 0076 and no rollback
-- past it is supported, so CreateAgent in Go is the only place that
-- decides new-agent defaults. Left in place, the trigger would silently
-- override any future per-agent default choice.
--
-- Forward-only, like every migration: an image older than 0076 is not
-- supported after this (its agents would get no built-in grants).
DROP TRIGGER IF EXISTS agents_builtin_grant_defaults ON agents;
DROP FUNCTION IF EXISTS skquad_agents_builtin_grant_defaults();
