-- S-437: remember which LiteLLM gateway deployment belongs to each model.
--
-- Rationale: LiteLLM keys deployments by id, not by model_name. Names are
-- unique per provider only (two providers can both serve "gpt-4o"), and a
-- deleted or deprecated model used to leave its deployment behind, so one
-- name could have several deployments and /model/info cannot say which
-- provider wrote one (the key is redacted, unknown model_info fields are
-- dropped). Matching by name could therefore write one provider's key into
-- another provider's deployment. The id returned by /model/new is now
-- stored here and used for update, rename, reconcile, the provider sync
-- and removal.
--
-- Empty string = not known yet (rows from before S-437, or dev mode
-- without a gateway). Reconcile and the provider sync adopt the id only
-- where exactly one unclaimed deployment has the model's name and no other
-- active model without an id shares that name.
ALTER TABLE ai_models
    ADD COLUMN IF NOT EXISTS gateway_deployment_id TEXT NOT NULL DEFAULT '';
