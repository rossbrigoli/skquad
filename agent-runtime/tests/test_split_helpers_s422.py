"""S-422: helpers split out of functions Sonar flagged for cognitive
complexity. The behaviour is unchanged; these pin the helpers."""

import unittest
from dataclasses import dataclass
from types import SimpleNamespace

from skquad_runtime import tool_events as te
from skquad_runtime.builtin_tools import DEFAULT_YIELD_MS, ExecTool
from skquad_runtime.runtime import ControlPlaneClient, ToolCall, _note_uncommitted


class HostHelpersTest(unittest.TestCase):
    def test_split_host(self):
        self.assertEqual(te._split_host("example.com"), ("example.com", "", False))
        self.assertEqual(te._split_host("example.com:443"), ("example.com", "443", False))
        self.assertEqual(te._split_host("[::1]:8080"), ("::1", "8080", True))
        self.assertIsNone(te._split_host("[::1]x"))
        self.assertIsNone(te._split_host("[::1"))

    def test_port_ok(self):
        self.assertTrue(te._port_ok("a.com", ""))
        self.assertFalse(te._port_ok("a.com:", ""))
        self.assertFalse(te._port_ok("a.com:0", "0"))
        self.assertTrue(te._port_ok("a.com:65535", "65535"))
        self.assertFalse(te._port_ok("a.com:65536", "65536"))
        # Non-ASCII digits are never a port.
        self.assertFalse(te._port_ok("a.com:٣", "٣"))

    def test_input_and_labels(self):
        self.assertTrue(te._host_input_ok("a.com"))
        self.assertFalse(te._host_input_ok("user@a.com"))
        self.assertFalse(te._host_input_ok("a.com/x"))
        self.assertFalse(te._host_input_ok("a b"))
        self.assertTrue(te._host_labels_ok("a.example.com."))
        self.assertFalse(te._host_labels_ok(""))
        self.assertFalse(te._host_labels_ok("a..com"))


class ExecYieldTest(unittest.TestCase):
    def yield_ms(self, policy, args):
        return ExecTool._yield_ms(SimpleNamespace(policy=policy), ToolCall(id="c", name="exec", arguments=args))

    def test_yield_ms(self):
        self.assertEqual(self.yield_ms({}, {}), DEFAULT_YIELD_MS)
        self.assertEqual(self.yield_ms({"yieldMs": "bad"}, {}), DEFAULT_YIELD_MS)
        self.assertEqual(self.yield_ms({"yieldMs": 50}, {}), 50)
        self.assertEqual(self.yield_ms({"yieldMs": 50}, {"yieldMs": 7}), 7)
        self.assertEqual(self.yield_ms({}, {"yieldMs": -3}), 0)
        self.assertIsNone(self.yield_ms({}, {"yieldMs": "soon"}))


class ClientHeadersTest(unittest.TestCase):
    def test_request_headers(self):
        client = SimpleNamespace(credential="cred", agent_id="a1", worker_id="w1")
        get = ControlPlaneClient._request_headers(client, with_body=False)
        self.assertEqual(get["Authorization"], "Bearer cred")
        self.assertEqual(get["Accept"], "application/json")
        self.assertNotIn("Content-Type", get)
        post = ControlPlaneClient._request_headers(client, with_body=True)
        self.assertEqual(post["Content-Type"], "application/json")


@dataclass(frozen=True)
class _Decision:
    summary: str
    action: str = "complete"


class NoteUncommittedTest(unittest.TestCase):
    def test_names_at_most_ten_files(self):
        dirty = tuple(f"f{i}" for i in range(12))
        out = _note_uncommitted(_Decision("done"), dirty)
        self.assertEqual(out.summary, "done\n- uncommitted: " + ", ".join(dirty[:10]))
        self.assertEqual(out.action, "complete")


if __name__ == "__main__":
    unittest.main()
