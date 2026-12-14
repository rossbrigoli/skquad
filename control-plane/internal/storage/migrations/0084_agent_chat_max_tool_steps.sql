-- S-439: per-agent chat tool budget (model steps in one chat reply).
-- NULL = no per-agent override; the platform default (8) applies.
-- When set it flows to the Agent CR (spec.chatMaxToolSteps) and on to
-- the agent pod as SKQUAD_CHAT_MAX_TOOL_STEPS.
ALTER TABLE agents
    ADD COLUMN chat_max_tool_steps INTEGER
    CHECK (chat_max_tool_steps IS NULL OR chat_max_tool_steps BETWEEN 2 AND 128);
