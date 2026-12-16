"""ADR-0028 PR 3b: the runtime asks the owner before running an unlisted
command at tier high, and waits for the answer."""

from __future__ import annotations

import json
import os
import pathlib
import shutil
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest import mock

from skquad_runtime import builtin_tools as bt
from skquad_runtime import exec_approval as ea
from skquad_runtime import exec_tiers as et
from skquad_runtime import tool_events as te
from skquad_runtime.runtime import ToolCall

ECHO = shutil.which("echo", path=et.TRUSTED_PATH)


class FakeControlPlane:
    """Answers the two exec approval routes from scripted replies.

    ``asks`` and ``consumes`` are lists of (status, body); the last reply
    repeats. Every request is recorded.
    """

    def __init__(self) -> None:
        self.asks: list[tuple[int, dict]] = [(200, {"mode": "pending", "confirmation_id": "c1"})]
        self.consumes: list[tuple[int, dict]] = [(200, {"allowed": True, "mode": "once"})]
        self.requests: list[tuple[str, dict, dict]] = []
        self.lock = threading.Lock()
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):  # noqa: N802
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])) or b"{}")
                with fake.lock:
                    fake.requests.append((self.path, body, {k.lower(): v for k, v in self.headers.items()}))
                    script = fake.consumes if self.path.endswith("/consume") else fake.asks
                    status, reply = script.pop(0) if len(script) > 1 else script[0]
                raw = json.dumps(reply).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def log_message(self, *_args):
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()

    def paths(self) -> list[str]:
        with self.lock:
            return [p for p, _, _ in self.requests]


class FakeClock:
    """A monotonic clock that moves only when sleep is called."""

    def __init__(self) -> None:
        self.now = 0.0
        self.sleeps: list[float] = []

    def __call__(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.sleeps.append(seconds)
        self.now += max(seconds, 0.001)


class ApproverTests(unittest.TestCase):
    def setUp(self):
        self.cp = FakeControlPlane()
        self.addCleanup(self.cp.close)
        self.clock = FakeClock()

    def approver(self, policy=None):
        return ea.ExecApprover(self.cp.url, "agent-1", "cred", policy or {}, sleep=self.clock.sleep, clock=self.clock)

    def test_auto_runs_without_consuming(self):
        self.cp.asks = [(200, {"mode": "auto", "matched_standing_grant_id": "g1"})]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got, ea.Approval(mode="auto"))
        self.assertEqual(self.cp.paths(), [ea.CONFIRMATIONS_PATH])
        _, body, headers = self.cp.requests[0]
        self.assertEqual(body, {"argv": ["git", "push"], "program": "/usr/bin/git"})
        self.assertEqual(headers["authorization"], "Bearer cred")
        self.assertEqual(headers["x-skquad-agent-id"], "agent-1")

    def test_waits_for_the_owner_then_runs(self):
        self.cp.consumes = [
            (200, {"allowed": False, "reason": "confirmation_pending"}),
            (200, {"allowed": False, "reason": "confirmation_pending"}),
            (200, {"allowed": True, "mode": "once"}),
        ]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got, ea.Approval(mode="once", confirmation_id="c1"))
        self.assertTrue(got.allowed)
        self.assertEqual(self.clock.sleeps, [ea.POLL_SECONDS, ea.POLL_SECONDS])
        self.assertEqual(self.cp.requests[1][1], {"argv": ["git", "push"]})
        self.assertTrue(self.cp.requests[1][0].endswith("/c1/consume"))

    def test_an_unknown_release_mode_fails_closed(self):
        self.cp.consumes = [(200, {"allowed": True, "mode": "forever"})]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got.mode, "error")
        self.assertFalse(got.allowed)
        self.assertIn("unknown mode", got.error)

    def test_an_earlier_approval_is_used(self):
        self.cp.asks = [(200, {"mode": "approved", "confirmation_id": "c0"})]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got, ea.Approval(mode="once", confirmation_id="c0"))
        self.assertEqual(self.clock.sleeps, [])

    def test_no_answer_in_time_runs_nothing_and_names_the_confirmation(self):
        self.cp.consumes = [(200, {"allowed": False, "reason": "confirmation_pending"})]
        got = self.approver({"approvalWaitSeconds": 10}).obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got.mode, "timeout")
        self.assertFalse(got.allowed)
        self.assertIn("confirmation c1", got.error)
        self.assertIn("run the same command again later", got.error)
        self.assertIn("the squad owner is asked again", got.error)
        self.assertNotIn("denial is reported", got.error)
        self.assertLessEqual(self.clock.now, 10.01)
        self.assertEqual(ea.CONFIRMATIONS_PATH, self.cp.paths()[0])
        self.assertEqual(self.cp.paths().count(ea.CONFIRMATIONS_PATH), 1, "one ask per wait")

    def test_zero_wait_checks_once(self):
        self.cp.consumes = [(200, {"allowed": False, "reason": "confirmation_pending"})]
        got = self.approver({"approvalWaitSeconds": 0}).obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got.mode, "timeout")
        self.assertEqual(len(self.cp.requests), 2)

    def test_denial_carries_the_owners_reason(self):
        self.cp.consumes = [(200, {"allowed": False, "reason": "denied_by_owner: not on main"})]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got.mode, "denied")
        self.assertIn("the squad owner denied this command: not on main", got.error)
        self.cp.consumes = [(200, {"allowed": False, "reason": "exec_tier_changed"})]
        self.assertIn("tier changed", self.approver().obtain(["git", "push"], "/usr/bin/git").error)

    def test_an_approval_used_by_another_call_means_ask_again(self):
        self.cp.asks = [
            (200, {"mode": "approved", "confirmation_id": "c0"}),
            (200, {"mode": "pending", "confirmation_id": "c2"}),
        ]
        self.cp.consumes = [
            (200, {"allowed": False, "reason": "denied_replayed"}),
            (200, {"allowed": True, "mode": "once"}),
        ]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got, ea.Approval(mode="once", confirmation_id="c2"))
        self.assertEqual(self.cp.paths().count(ea.CONFIRMATIONS_PATH), 2)

    def test_asking_again_is_bounded(self):
        self.cp.consumes = [(200, {"allowed": False, "reason": "denied_replayed"})]
        got = self.approver().obtain(["git", "push"], "/usr/bin/git")
        self.assertEqual(got.mode, "timeout")
        self.assertEqual(self.cp.paths().count(ea.CONFIRMATIONS_PATH), ea.MAX_ASKS)

    def test_control_plane_refusals_are_explained(self):
        cases = {
            (409, "exec_tier_not_high"): "no longer high",
            (409, "no_decider"): "no owner",
            (429, "too_many_pending"): "too many commands",
            (400, "invalid_exec_argv"): "will not show",
            (403, "tool_disabled"): "disabled by platform policy",
            (500, "internal"): "HTTP 500",
        }
        for (status, code), want in cases.items():
            with self.subTest(code=code):
                self.cp.asks = [(status, {"error": {"code": code, "message": "m"}})]
                got = self.approver().obtain(["git", "push"], "/usr/bin/git")
                self.assertEqual(got.mode, "error")
                self.assertIn(want, got.error)
        self.cp.asks = [(404, {"error": {"code": "not_found"}})]
        self.assertIn("does not offer exec approvals", self.approver().obtain(["git"], "/usr/bin/git").error)

    def test_unreachable_control_plane(self):
        got = ea.ExecApprover("http://127.0.0.1:9", "a", "c", {}).obtain(["git"], "/usr/bin/git")
        self.assertEqual(got.mode, "error")
        self.assertIn("nothing ran", got.error)

    def test_unprintable_words_are_not_sent(self):
        for argv in (["git", "a\tb"], ["git", "\u202e"], ["git", "\u200b"], ["git", "\u00a0"]):
            with self.subTest(argv=argv):
                got = self.approver().obtain(argv, "/usr/bin/git")
                self.assertEqual(got.mode, "error")
                self.assertIn("cannot be shown", got.error)
        self.assertEqual(self.cp.requests, [])

    def test_wait_seconds_policy(self):
        self.assertEqual(ea.wait_seconds({}), 300)
        self.assertEqual(ea.wait_seconds({"approvalWaitSeconds": 30}), 30)
        self.assertEqual(ea.wait_seconds({"approvalWaitSeconds": -5}), 0)
        self.assertEqual(ea.wait_seconds({"approvalWaitSeconds": 10**9}), ea.MAX_WAIT_SECONDS)
        for bad in ("60", True, None, [1]):
            self.assertEqual(ea.wait_seconds({"approvalWaitSeconds": bad}), 300)

    def test_same_argv_asks_one_at_a_time(self):
        entered = threading.Event()
        release = threading.Event()
        order: list[str] = []

        def slow(*_a, **_k):
            order.append("start")
            entered.set()
            release.wait(5)
            order.append("end")
            return {"mode": "auto"}

        approver = self.approver()
        with mock.patch.object(approver, "_ask", side_effect=slow):
            first = threading.Thread(target=approver.obtain, args=(["git", "push"], "/usr/bin/git"))
            first.start()
            self.assertTrue(entered.wait(5))
            second = threading.Thread(target=approver.obtain, args=(["git", "push"], "/usr/bin/git"))
            second.start()
            second.join(0.2)
            self.assertTrue(second.is_alive(), "the second ask waits for the first")
            release.set()
            first.join(5)
            second.join(5)
        self.assertEqual(order, ["start", "end", "start", "end"])
        self.assertEqual(ea._locks, {}, "lock entries are dropped after use")


@unittest.skipUnless(ECHO, "needs echo on the trusted PATH")
class ExecToolApprovalTests(unittest.TestCase):
    def setUp(self):
        self.cp = FakeControlPlane()
        self.addCleanup(self.cp.close)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.ws = pathlib.Path(tmp.name) / "ws"
        self.ctx = bt.BuiltinToolContext(
            workspace_dir=str(self.ws), control_plane_url=self.cp.url, agent_credential="c", agent_id="a1"
        )
        self.policy = {"tier": "high", "allowedCommands": [], "approvalWaitSeconds": 0}

    def call(self, command, policy=None, **extra):
        tool = bt.ExecTool(policy or self.policy, self.ctx)
        return tool.invoke(ToolCall(id="c1", name="exec", arguments={"command": command, **extra}), None)

    def test_approved_command_runs_without_a_shell(self):
        result = self.call("echo '*' approved")
        self.assertTrue(result.ok, result.content)
        self.assertIn("* approved", result.content)
        self.assertEqual(self.cp.requests[0][1], {"argv": ["echo", "*", "approved"], "program": os.path.realpath(ECHO)})
        audit = result.details["audit"]
        self.assertEqual((audit["tier"], audit["approval"], audit["exit_code"]), ("high", "once", 0))
        fields = te.fields_for("call", "exec", {"command": "echo"}, result)
        self.assertEqual(fields["approval"], "once")

    def test_listed_command_is_not_sent(self):
        result = self.call("echo listed", {**self.policy, "allowedCommands": ["echo *"]})
        self.assertTrue(result.ok, result.content)
        self.assertEqual(self.cp.requests, [])
        self.assertNotIn("approval", result.details["audit"])

    def test_refused_or_unanswered_command_never_starts(self):
        for consume in (
            {"allowed": False, "reason": "denied_by_owner: no"},
            {"allowed": False, "reason": "confirmation_pending"},
        ):
            with self.subTest(consume=consume):
                self.cp.consumes = [(200, consume)]
                with mock.patch("skquad_runtime.builtin_tools.subprocess.run") as run, \
                        mock.patch("skquad_runtime.builtin_tools.subprocess.Popen") as popen:
                    fg = self.call("echo hi")
                    bg = self.call("echo hi", background=True)
                run.assert_not_called()
                popen.assert_not_called()
                for r in (fg, bg):
                    self.assertFalse(r.ok)
                    self.assertTrue(r.details["audit"]["denied"])
                    self.assertIn("nothing ran", r.content)

    def test_denylist_runs_before_the_ask(self):
        result = self.call("echo forbidden", {**self.policy, "deniedPatterns": [r"\bforbidden\b"]})
        self.assertFalse(result.ok)
        self.assertIn("denied by policy", result.content)
        self.assertEqual(self.cp.requests, [], "the owner is never asked about a denied command")

    def test_program_that_changed_after_approval_is_refused(self):
        other = os.path.realpath(shutil.which("true", path=et.TRUSTED_PATH) or "/bin/true")
        # First lookup (the ask) finds echo; the one before running finds
        # another program.
        with mock.patch("skquad_runtime.exec_tiers.resolve_program", side_effect=[os.path.realpath(ECHO), other]), \
                mock.patch("skquad_runtime.builtin_tools.subprocess.run") as run:
            result = self.call("echo hi")
        run.assert_not_called()
        self.assertFalse(result.ok)
        self.assertIn("no longer resolves to", result.content)

    def test_the_wait_is_not_part_of_the_exec_timeout(self):
        seen = {}

        def fake_obtain(_self, argv, program):
            seen["argv"] = argv
            return ea.Approval(mode="once", confirmation_id="c1")

        with mock.patch.object(ea.ExecApprover, "obtain", fake_obtain), \
                mock.patch("skquad_runtime.builtin_tools.subprocess.run", wraps=__import__("subprocess").run) as run:
            result = self.call("echo timed", {**self.policy, "timeoutSeconds": 7})
        self.assertTrue(result.ok, result.content)
        self.assertEqual(run.call_args.kwargs["timeout"], 7)
        self.assertEqual(seen["argv"], ["echo", "timed"])


if __name__ == "__main__":
    unittest.main()
