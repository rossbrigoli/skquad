-- 0082: thinking levels become model-defined lists (Ross, 2026-12-14).
--
-- 0081 shipped thinking_levels as a text[] but the UI could only offer the
-- fixed minimal/low/medium/high set. Models actually differ — GPT-6.1 Sol
-- accepts low/medium/high/xhigh/max — so the admin now defines an arbitrary
-- ordered list at registration, plus which entry is the model's default.
--
-- Consequence: agents.thinking_level can hold any declared token, so the
-- fixed CHECK constraint from 0081 must go (format is validated in the API
-- layer: ^[a-z][a-z0-9_-]{0,31}$).

ALTER TABLE agents
    DROP CONSTRAINT IF EXISTS agents_thinking_level_check;

ALTER TABLE ai_models
    ADD COLUMN IF NOT EXISTS default_thinking_level text NOT NULL DEFAULT '';
