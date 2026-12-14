"""S-439: the chat tool budget comes from SKQUAD_CHAT_MAX_TOOL_STEPS
(per-agent Settings value or the platform default, injected by the
operator), clamped to the API/CRD range."""

import unittest

from skquad_runtime.runtime import (
    DEFAULT_CHAT_TOOL_STEPS,
    MAX_CHAT_TOOL_STEPS,
    MIN_CHAT_TOOL_STEPS,
    chat_max_tool_steps_from_env,
    load_bootstrap_config,
)


class ChatToolBudgetEnvTest(unittest.TestCase):
    def test_unset_or_malformed_uses_default(self) -> None:
        for env in ({}, {"SKQUAD_CHAT_MAX_TOOL_STEPS": ""}, {"SKQUAD_CHAT_MAX_TOOL_STEPS": "lots"}):
            self.assertEqual(chat_max_tool_steps_from_env(env), DEFAULT_CHAT_TOOL_STEPS)

    def test_in_range_value_is_used(self) -> None:
        self.assertEqual(chat_max_tool_steps_from_env({"SKQUAD_CHAT_MAX_TOOL_STEPS": "32"}), 32)

    def test_out_of_range_values_are_clamped(self) -> None:
        self.assertEqual(chat_max_tool_steps_from_env({"SKQUAD_CHAT_MAX_TOOL_STEPS": "1"}), MIN_CHAT_TOOL_STEPS)
        self.assertEqual(chat_max_tool_steps_from_env({"SKQUAD_CHAT_MAX_TOOL_STEPS": "999"}), MAX_CHAT_TOOL_STEPS)
        # Zero and negatives are "unset" for env_int, so the default applies.
        self.assertEqual(chat_max_tool_steps_from_env({"SKQUAD_CHAT_MAX_TOOL_STEPS": "0"}), DEFAULT_CHAT_TOOL_STEPS)

    def test_bootstrap_config_carries_the_budget(self) -> None:
        self.assertEqual(load_bootstrap_config({}).chat_max_tool_steps, DEFAULT_CHAT_TOOL_STEPS)
        config = load_bootstrap_config({"SKQUAD_CHAT_MAX_TOOL_STEPS": "24"})
        self.assertEqual(config.chat_max_tool_steps, 24)


if __name__ == "__main__":
    unittest.main()
