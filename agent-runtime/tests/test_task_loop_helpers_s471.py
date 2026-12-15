"""S-471: next_tool_reminder and error_streak, split out of
Runtime._task_loop (Sonar S3776). The loop's rules are unchanged."""

import unittest

from skquad_runtime.runtime import MAX_TOOL_REMINDERS, error_streak, next_tool_reminder


class _Plugin:
    def __init__(self, text: str) -> None:
        self.text = text
        self.calls = 0

    def pending_reminder(self) -> str:
        self.calls += 1
        return self.text


class NextToolReminderTest(unittest.TestCase):
    def test_returns_the_pending_reminder_below_the_cap(self) -> None:
        plugin = _Plugin("Submit the plan.")
        for sent in range(MAX_TOOL_REMINDERS):
            self.assertEqual(next_tool_reminder([plugin], sent), "Submit the plan.")

    def test_returns_nothing_at_the_cap_without_asking_the_plugins(self) -> None:
        plugin = _Plugin("Submit the plan.")
        self.assertEqual(next_tool_reminder([plugin], MAX_TOOL_REMINDERS), "")
        self.assertEqual(next_tool_reminder([plugin], MAX_TOOL_REMINDERS + 1), "")
        self.assertEqual(plugin.calls, 0)

    def test_returns_nothing_when_no_tool_is_waiting(self) -> None:
        self.assertEqual(next_tool_reminder([_Plugin("  ")], 0), "")
        self.assertEqual(next_tool_reminder([object()], 0), "")
        self.assertEqual(next_tool_reminder([], 0), "")


class ErrorStreakTest(unittest.TestCase):
    def test_counts_all_failed_rounds_and_resets_on_progress(self) -> None:
        self.assertEqual(error_streak(0, True), 1)
        self.assertEqual(error_streak(2, True), 3)
        self.assertEqual(error_streak(2, False), 0)
        self.assertEqual(error_streak(0, False), 0)


if __name__ == "__main__":
    unittest.main()
