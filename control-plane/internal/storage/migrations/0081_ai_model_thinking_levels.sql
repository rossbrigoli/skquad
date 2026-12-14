-- 0081: per-model thinking-level capabilities (S-438 follow-up to S-178).
--
-- Root cause of the Albert outage (2026-12-14): an agent's thinking_level
-- rode every LLM request as reasoning_effort, but gpt-4.1-mini is a
-- non-reasoning model and LiteLLM rejected the request outright
-- (UnsupportedParamsError). Providers expose no capability API, so the
-- allowed effort values must be declared at model registration.
--
-- ai_models.thinking_levels is the ordered set of reasoning_effort values
-- the model accepts ('{}' = the model supports no thinking knob). The
-- control-plane derives it onto the Agent CR (spec.modelThinkingLevels),
-- the operator injects SKQUAD_MODEL_THINKING_LEVELS, and the runtime only
-- emits reasoning_effort when the agent's level is in the set.
ALTER TABLE ai_models
    ADD COLUMN IF NOT EXISTS thinking_levels text[] NOT NULL DEFAULT '{}';

-- The runtime now also accepts 'minimal' (OpenAI reasoning models accept
-- minimal|low|medium|high); widen the agent-side check to match.
ALTER TABLE agents
    DROP CONSTRAINT IF EXISTS agents_thinking_level_check;

ALTER TABLE agents
    ADD CONSTRAINT agents_thinking_level_check
    CHECK (thinking_level IN ('', 'minimal', 'low', 'medium', 'high'));
