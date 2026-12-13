"""S-330 tests — the built-in `wait_for` tool (external-condition waits client).

Same shape as the cron tool tests: unittest + fake urlopen, no real
network. Covers add/list/cancel round trips, client-side pre-validation
(non-https URL, interval below the 10-minute floor, bad deadline,
incomplete done_when), the maxActiveWaits guard, and registry
registration.
"""

import io
import json
import pathlib
import tempfile
import time
import unittest
from unittest import mock
from urllib import error

from skquad_runtime import builtin_tools as bt
from skquad_runtime.runtime import ToolCall

WAITS_PATH = "/api/v1/agents/me/waits"


def wait(wait_id="wait-1", enabled=True, **overrides):
    payload = {
        "id": wait_id,
        "agent_id": "agent-xyz",
        "squad_id": "squad-1",
        "title": "ci green",
        "url": "https://checks.example/api/status",
        "interval_seconds": 600,
        "deadline": "2026-12-03T00:00:00Z",
        "done_when": {"json_field": "status", "equals": "success"},
        "enabled": enabled,
        "next_check_at": "2026-12-02T10:00:00Z",
        "last_check_status": "pending",
        "fail_count": 0,
    }
    payload.update(overrides)
    return payload


def tc(args):
    return ToolCall(id="call-1", name="wait_for", arguments=args)


def future_deadline(hours=2):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + hours * 3600))


class WaitToolTestBase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.ctx = bt.BuiltinToolContext(
            workspace_dir=str(pathlib.Path(self._tmp.name) / "ws"),
            control_plane_url="http://control-plane",
            agent_credential="cred-1",
            agent_id="agent-xyz",
        )

    def tool(self, policy=None):
        return bt.WaitTool(policy or {}, self.ctx)


class FakeHTTPResponse:
    def __init__(self, status, payload):
        self.status = status
        self._payload = payload
        self.headers = {}

    def __enter__(self):
        return self

    def __exit__(self, *_exc):
        return False

    def read(self, amt=None):
        return self._payload if amt is None else self._payload[:amt]


class WaitAddRoundTripTests(WaitToolTestBase):
    def _run(self, args, list_waits=None, created=None):
        calls = []

        def fake_urlopen(req, timeout=None):
            calls.append(req)
            if req.get_method() == "GET":
                return FakeHTTPResponse(200, json.dumps({"waits": list_waits or []}).encode())
            return FakeHTTPResponse(201, json.dumps(created or wait("wait-new")).encode())

        with mock.patch("skquad_runtime.builtin_tools.request.urlopen", side_effect=fake_urlopen):
            result = self.tool().invoke(tc(args), None)
        return result, calls

    def test_add_posts_body_and_auth(self):
        result, calls = self._run(
            {
                "action": "add",
                "title": "ci green",
                "url": "https://checks.example/api/status",
                "deadline": future_deadline(),
                "done_when": {"json_field": "status", "equals": "success"},
            }
        )
        self.assertTrue(result.ok, result.content)
        posts = [c for c in calls if c.get_method() == "POST"]
        self.assertEqual(len(posts), 1)
        self.assertEqual(posts[0].full_url, "http://control-plane" + WAITS_PATH)
        self.assertEqual(posts[0].get_header("Authorization"), "Bearer cred-1")
        sent = json.loads(posts[0].data.decode())
        self.assertEqual(sent["url"], "https://checks.example/api/status")
        self.assertEqual(sent["interval_seconds"], 600)
        self.assertEqual(sent["done_when"], {"json_field": "status", "equals": "success"})
        self.assertIn("wait-new", result.content)

    def test_add_rejects_http_url(self):
        result, _ = self._run(
            {
                "action": "add",
                "url": "http://checks.example/x",
                "deadline": future_deadline(),
                "done_when": {"contains": "x"},
            }
        )
        self.assertFalse(result.ok)
        self.assertIn("https", result.content)

    def test_add_rejects_short_interval(self):
        # Platform policy: minutes-scale waits stay agent-side.
        result, _ = self._run(
            {
                "action": "add",
                "url": "https://checks.example/x",
                "interval_seconds": 300,
                "deadline": future_deadline(),
                "done_when": {"contains": "x"},
            }
        )
        self.assertFalse(result.ok)
        self.assertIn("600", result.content)

    def test_add_rejects_bad_deadline(self):
        result, _ = self._run(
            {
                "action": "add",
                "url": "https://checks.example/x",
                "deadline": "not-a-date",
                "done_when": {"contains": "x"},
            }
        )
        self.assertFalse(result.ok)
        self.assertIn("deadline", result.content)

    def test_add_rejects_incomplete_done_when(self):
        result, _ = self._run(
            {
                "action": "add",
                "url": "https://checks.example/x",
                "deadline": future_deadline(),
                "done_when": {"json_field": "status"},
            }
        )
        self.assertFalse(result.ok)
        self.assertIn("done_when", result.content)

    def test_add_cap_blocks_before_post(self):
        active = [wait(f"w{i}") for i in range(bt.WAIT_DEFAULT_MAX_ACTIVE)]
        result, calls = self._run(
            {
                "action": "add",
                "url": "https://checks.example/x",
                "deadline": future_deadline(),
                "done_when": {"contains": "x"},
            },
            list_waits=active,
        )
        self.assertFalse(result.ok)
        self.assertIn("maxActiveWaits", result.content)
        self.assertFalse([c for c in calls if c.get_method() == "POST"])


class WaitListCancelTests(WaitToolTestBase):
    def test_list_renders_states(self):
        waits = [wait("w1"), wait("w2", enabled=False, last_check_status="matched")]

        def fake_urlopen(req, timeout=None):
            return FakeHTTPResponse(200, json.dumps({"waits": waits}).encode())

        with mock.patch("skquad_runtime.builtin_tools.request.urlopen", side_effect=fake_urlopen):
            result = self.tool().invoke(tc({"action": "list"}), None)
        self.assertTrue(result.ok, result.content)
        self.assertIn("[active]", result.content)
        self.assertIn("[matched]", result.content)

    def test_cancel_round_trip(self):
        calls = []

        def fake_urlopen(req, timeout=None):
            calls.append(req)
            return FakeHTTPResponse(204, b"")

        with mock.patch("skquad_runtime.builtin_tools.request.urlopen", side_effect=fake_urlopen):
            result = self.tool().invoke(tc({"action": "cancel", "wait_id": "w9"}), None)
        self.assertTrue(result.ok, result.content)
        self.assertEqual(calls[0].get_method(), "DELETE")
        self.assertTrue(calls[0].full_url.endswith(WAITS_PATH + "/w9"))

    def test_cancel_requires_id(self):
        result = self.tool().invoke(tc({"action": "cancel"}), None)
        self.assertFalse(result.ok)


class WaitRegistryTests(unittest.TestCase):
    def test_registered(self):
        self.assertIs(bt._BUILTIN_REGISTRY["wait_for"], bt.WaitTool)

    def test_http_error_detail_surfaced(self):
        exc = error.HTTPError(
            "http://control-plane/api", 409, "Conflict", {}, io.BytesIO(b'{"error":{"message":"too many"}}')
        )
        self.assertIn("too many", bt.WaitTool._http_detail(exc))
