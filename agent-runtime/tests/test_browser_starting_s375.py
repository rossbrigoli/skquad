"""S-375 tests — the browser tool waits for a per-agent browser pod.

With per-agent browser pods the gateway answers 503 browser_starting with
Retry-After while the agent's pod is starting, scaled to zero, or held by
a capacity limit. The tool retries after Retry-After, up to a total
budget, then returns a readable message. Other errors are unchanged.
"""

import io
import json
import unittest
from email.message import Message
from unittest import mock
from urllib import error

from skquad_runtime import builtin_tools as bt

from tests.test_browser_tool_s283 import (
    CALL_PATH,
    GATEWAY,
    BrowserToolTestBase,
    FakeHTTPResponse,
    call_result,
    tc,
)


def http_error(code, body, retry_after=None):
    headers = Message()
    if retry_after is not None:
        headers["Retry-After"] = retry_after
    return error.HTTPError(
        GATEWAY + CALL_PATH, code, "err", headers, io.BytesIO(json.dumps(body).encode("utf-8"))
    )


STARTING = {"error": "browser_starting", "message": "the agent's browser is not ready; retry shortly"}


class FakeClock:
    def __init__(self):
        self.now = 1000.0
        self.sleeps = []

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.now += seconds


class BrowserStartingTests(BrowserToolTestBase):
    def setUp(self):
        super().setUp()
        self.clock = FakeClock()
        for name, fn in (("_sleep", self.clock.sleep), ("_monotonic", self.clock.monotonic)):
            patcher = mock.patch.object(bt.BrowserTool, name, staticmethod(fn))
            patcher.start()
            self.addCleanup(patcher.stop)

    def test_retries_until_the_browser_is_ready(self):
        answers = [
            http_error(503, STARTING, "5"),
            http_error(503, STARTING, "5"),
            FakeHTTPResponse(200, json.dumps(call_result("browser.extract", {"text": "hello"})).encode()),
        ]

        def responder(_req):
            a = answers.pop(0)
            if isinstance(a, Exception):
                raise a
            return a

        calls = self.stub_gateway(responder)
        result = self.tool().invoke(tc({"action": "snapshot"}), None)
        self.assertTrue(result.ok, result.content)
        self.assertEqual(result.content, "hello")
        self.assertEqual(len(calls), 3)
        self.assertEqual(self.clock.sleeps, [5.0, 5.0])

    def test_gives_up_after_the_budget_with_a_readable_message(self):
        def responder(_req):
            raise http_error(503, STARTING, "5")

        calls = self.stub_gateway(responder)
        result = self.tool().invoke(tc({"action": "snapshot"}), None)
        self.assertFalse(result.ok)
        self.assertIn("not ready yet", result.content)
        self.assertNotIn("HTTP 503", result.content)
        self.assertLessEqual(sum(self.clock.sleeps), bt.BROWSER_STARTING_BUDGET_S)
        self.assertEqual(len(calls), 5)  # t=0,5,10,15,20

    def test_other_503_is_not_retried(self):
        def responder(_req):
            raise http_error(503, {"error": "gateway_disabled", "message": "tool gateway is disabled by kill switch"})

        calls = self.stub_gateway(responder)
        result = self.tool().invoke(tc({"action": "snapshot"}), None)
        self.assertFalse(result.ok)
        self.assertEqual(len(calls), 1)
        self.assertEqual(self.clock.sleeps, [])
        self.assertIn("HTTP 503", result.content)
        self.assertIn("kill switch", result.content)

    def test_other_errors_are_not_retried(self):
        def responder(_req):
            raise http_error(502, {"error": "mcp_failed", "message": "mcp call failed"})

        calls = self.stub_gateway(responder)
        result = self.tool().invoke(tc({"action": "snapshot"}), None)
        self.assertFalse(result.ok)
        self.assertEqual(len(calls), 1)
        self.assertIn("HTTP 502", result.content)

    def test_open_waits_on_navigate(self):
        answers = [
            http_error(503, STARTING, "2"),
            FakeHTTPResponse(200, json.dumps(call_result("browser.navigate", {"title": "T"})).encode()),
            FakeHTTPResponse(200, json.dumps(call_result("browser.extract", {"text": "body"})).encode()),
        ]

        def responder(_req):
            a = answers.pop(0)
            if isinstance(a, Exception):
                raise a
            return a

        self.stub_gateway(responder)
        result = self.tool().invoke(tc({"action": "open", "url": "https://example.com"}), None)
        self.assertTrue(result.ok, result.content)
        self.assertIn("title: T", result.content)
        self.assertEqual(self.clock.sleeps, [2.0])


class RetryAfterParsingTests(unittest.TestCase):
    def headers(self, value):
        m = Message()
        if value is not None:
            m["Retry-After"] = value
        return m

    def test_values(self):
        self.assertEqual(bt._retry_after_seconds(self.headers("3")), 3.0)
        self.assertEqual(bt._retry_after_seconds(self.headers("0")), 1.0)
        self.assertEqual(bt._retry_after_seconds(self.headers("120")), bt.BROWSER_STARTING_MAX_WAIT_S)
        self.assertEqual(bt._retry_after_seconds(self.headers("Wed, 21 Oct 2015 07:28:00 GMT")), bt.BROWSER_STARTING_DEFAULT_WAIT_S)
        self.assertEqual(bt._retry_after_seconds(self.headers(None)), bt.BROWSER_STARTING_DEFAULT_WAIT_S)
        self.assertEqual(bt._retry_after_seconds(None), bt.BROWSER_STARTING_DEFAULT_WAIT_S)


if __name__ == "__main__":
    unittest.main()
