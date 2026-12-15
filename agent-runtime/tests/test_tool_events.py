"""ADR-0024: the tool-event recorder, its delivery and the D4a gate.

``FakeToolEventsCP`` plays the control plane's ingest route: it applies
the structural rules of ADR-0024 D5 step 5 (the control plane's
normaliser) and answers ``stored``/``duplicates``/``invalid``/``capped``
/``exec_mode`` the way the real route does. ``cp_event_problems`` is the
contract check: the JSON the runtime sends must pass it untouched.
"""

from __future__ import annotations

import json
import os
import random
import re
import socket
import string
import threading
import time
import unittest
from datetime import datetime
from pathlib import Path
from unittest import mock

# Importing test_runtime installs the stubbed composed-prompt fetcher.
import test_runtime  # noqa: F401

from skquad_runtime import tool_events as te
from skquad_runtime.runtime import ToolCall, ToolResult, invoke_plugin_tool

EXEC_ID = "0f6c7d2e-1b2a-4c3d-9e8f-001122334455"
FENCE = "fence-token-value"

# --- the control plane's rules, as the contract test reads them -------------

CP_SEQ_CAP = 20000
CP_NAME_RE = re.compile(r"[A-Za-z0-9_.:+-]{1,64}")
CP_CALL_ID_RE = re.compile(r"[0-9a-f]{32}")
CP_VERSION_RE = re.compile(r"[0-9A-Za-z.+-]+")
CP_EVENT_KEYS = {
    "seq", "kind", "tool", "call_id", "origin", "parent_seq", "start_seq", "started_at",
    "duration_ms", "ok", "error_class", "args_bytes", "result_bytes", "fields",
}
CP_ERROR_CLASSES = {"", "tool_error", "exception", "unknown_tool", "denied", "abandoned", "audit_unavailable"}
CP_CLOSE_REASONS = {"complete", "blocked", "error", "timeout", "disk_full"}
CP_PROCESS_ACTIONS = {"list", "poll", "log", "write", "kill", "clear"}
CP_BROWSER_ACTIONS = {"open", "snapshot", "screenshot", "click", "type", "close"}
CP_START_FIELDS = {"exec": {"argv0", "background", "cmd_bytes"}, "process": {"action", "data_bytes"}}
CP_CALL_FIELDS = {
    "exec": {"argv0", "background", "cmd_bytes", "exit_code", "timed_out", "denied", "tier", "approval"},
    "process": {"action", "data_bytes"},
    "read": {"path", "bytes"},
    "write": {"path", "bytes"},
    "edit": {"path", "bytes"},
    "apply_patch": {"files"},
    "web_fetch": {"url_host"},
    "wait_for": {"url_host"},
    "browser": {"action", "url_host"},
}


def _is_int(value) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


def cp_event_problems(event: dict, raw_size: int = 0) -> list[str]:
    """Why the control plane would skip or rewrite ``event`` (empty: none).

    Structural faults (D5 step 5) mean "invalid"; the rest are values the
    normaliser would replace or keys it would drop. An honest runtime
    produces none of either for ordinary input.
    """
    problems: list[str] = []
    if raw_size > 2048:
        problems.append("event over 2 KiB")
    extra = set(event) - CP_EVENT_KEYS
    if extra:
        problems.append(f"unknown keys {sorted(extra)}")
    seq, kind = event.get("seq"), event.get("kind")
    if not _is_int(seq) or seq < 0 or seq > 2**31 - 1:
        return problems + ["invalid: seq"]
    fields = event.get("fields", {})
    if not isinstance(fields, dict):
        return problems + ["fields not an object"]
    allowed: set[str] = set()
    if kind == "open":
        if seq != 0:
            problems.append("invalid: open seq")
        allowed = {"runtime_version"}
        version = fields.get("runtime_version")
        if version is not None and (len(version) > 32 or not (version == "?" or CP_VERSION_RE.fullmatch(version))):
            problems.append("runtime_version")
    elif kind == "close":
        if seq == 0 or fields.get("last_seq") != seq - 1:
            problems.append("invalid: close last_seq")
        if fields.get("reason") not in CP_CLOSE_REASONS:
            problems.append("close reason")
        allowed = {"last_seq", "reason"}
    elif kind in ("start", "call"):
        if seq == 0:
            problems.append("invalid: seq 0")
        tool = event.get("tool", "")
        if not isinstance(tool, str) or not CP_NAME_RE.fullmatch(tool):
            problems.append("tool")
        if not CP_CALL_ID_RE.fullmatch(str(event.get("call_id", ""))):
            problems.append("call_id")
        if event.get("origin", "task") not in te.ORIGINS:
            problems.append("origin")
        parent = event.get("parent_seq")
        if parent is not None and not (_is_int(parent) and 1 <= parent < seq):
            problems.append("parent_seq")
        for key in ("args_bytes", "result_bytes"):
            if key in event and not (_is_int(event[key]) and 0 <= event[key] <= 2**31 - 1):
                problems.append(key)
        if "started_at" in event:
            try:
                datetime.fromisoformat(str(event["started_at"]).replace("Z", "+00:00"))
            except ValueError:
                problems.append("started_at")
        if kind == "start":
            allowed = CP_START_FIELDS.get(tool, set())
        else:
            start = event.get("start_seq")
            if start is not None and not (_is_int(start) and 0 <= start < seq):
                problems.append("invalid: start_seq")
            duration = event.get("duration_ms")
            if duration is not None and not (_is_int(duration) and 0 <= duration <= 24 * 3600 * 1000):
                problems.append("duration_ms")
            if "ok" in event and not isinstance(event["ok"], bool):
                problems.append("ok")
            if event.get("error_class", "") not in CP_ERROR_CLASSES:
                problems.append("error_class")
            allowed = CP_CALL_FIELDS.get(tool, set())
        problems += _field_value_problems(fields)
    else:
        problems.append("invalid: kind")
    dropped = set(fields) - allowed - {"normalised"}
    if dropped:
        problems.append(f"fields dropped {sorted(dropped)}")
    return problems


def _field_value_problems(fields: dict) -> list[str]:
    problems = []
    checks = {
        "argv0": lambda v: isinstance(v, str) and (v == "?" or CP_NAME_RE.fullmatch(v)),
        "background": lambda v: isinstance(v, bool),
        "timed_out": lambda v: isinstance(v, bool),
        "denied": lambda v: isinstance(v, bool),
        "tier": lambda v: v in {"low", "medium", "high", "?"},
        "approval": lambda v: v in {"auto", "once", "standing", "denied", "timeout", "error", "?"},
        "normalised": lambda v: v is True,
        "cmd_bytes": lambda v: _is_int(v) and v >= 0,
        "data_bytes": lambda v: _is_int(v) and v >= 0,
        "bytes": lambda v: _is_int(v) and v >= 0,
        "files": lambda v: _is_int(v) and v >= 0,
        "exit_code": lambda v: _is_int(v) and -255 <= v <= 255,
        "path": lambda v: isinstance(v, str) and len(v.encode("utf-8", "surrogatepass")) <= 256,
        "url_host": lambda v: isinstance(v, str) and v == v.lower(),
        "action": lambda v: v in CP_PROCESS_ACTIONS | CP_BROWSER_ACTIONS | {"?"},
    }
    for key, value in fields.items():
        check = checks.get(key)
        if check is not None and not check(value):
            problems.append(f"field {key}")
    return problems


class FakeToolEventsCP:
    """The ingest route: per-event rules, idempotent stores, exec_mode."""

    def __init__(self, exec_mode: str | None = "fail_closed") -> None:
        self.exec_mode = exec_mode
        self.stored: dict[int, dict] = {}
        self.bodies: list[bytes] = []
        self.paths: list[str] = []
        self.timeouts: list[float] = []
        self.invalid_events: list[tuple[dict, list[str]]] = []
        self.script: list[object] = []
        self.lock = threading.Lock()

    def __call__(self, path: str, body: bytes, timeout: float):
        with self.lock:
            self.paths.append(path)
            self.bodies.append(body)
            self.timeouts.append(timeout)
            if self.script:
                item = self.script.pop(0)
                if isinstance(item, BaseException):
                    raise item
                if callable(item):
                    return item(path, body, timeout)
                return item
            return self._ingest(body)

    def _ingest(self, body: bytes):
        if len(body) > te.MAX_BATCH_BYTES:
            return 413, {}, b'{"error":{"code":"body_too_large","message":"x"}}'
        env = json.loads(body.decode("utf-8"))
        if env.get("v") != 1:
            return 422, {}, b'{"error":{"code":"unsupported_version","message":"x"}}'
        if len(env["events"]) > te.MAX_BATCH_EVENTS:
            return 413, {}, b'{"error":{"code":"batch_too_large","message":"x"}}'
        stored, duplicates, invalid, capped = [], [], 0, 0
        for event in sorted(env["events"], key=lambda e: e.get("seq", -1)):
            problems = [p for p in cp_event_problems(event) if p.startswith("invalid")]
            if problems:
                invalid += 1
                self.invalid_events.append((event, problems))
                continue
            if event["kind"] in ("start", "call") and event["seq"] > CP_SEQ_CAP:
                capped += 1
                continue
            if event["seq"] in self.stored:
                duplicates.append(event["seq"])
                continue
            self.stored[event["seq"]] = event
            stored.append(event["seq"])
        answer = {"stored": stored or None, "duplicates": duplicates or None, "invalid": invalid, "capped": capped}
        if self.exec_mode is not None:
            answer["exec_mode"] = self.exec_mode
        return 200, {"Content-Type": "application/json"}, json.dumps(answer).encode()

    def sent_events(self) -> list[dict]:
        out = []
        for body in self.bodies:
            out.extend(json.loads(body.decode("utf-8"))["events"])
        return out

    def kinds(self) -> list[tuple[int, str]]:
        return [(seq, self.stored[seq]["kind"]) for seq in sorted(self.stored)]


class FakeClock:
    def __init__(self) -> None:
        self.now = 1000.0

    def __call__(self) -> float:
        return self.now


def json_error(status: int, code: str):
    return status, {}, json.dumps({"error": {"code": code, "message": "x"}}).encode()


PLAIN_404 = (404, {}, b"404 page not found\n")
AMBIGUOUS_404S = {
    "empty": (404, {}, b""),
    "json without error": (404, {}, b"{}"),
    "json error string": (404, {}, b'{"error":"not found"}'),
    "json without code": (404, {}, b'{"error":{"message":"x"}}'),
}


def make_recorder(cp=None, clock=None, rand=None):
    cp = cp if cp is not None else FakeToolEventsCP()
    recorder = te.ToolEventRecorder(
        task_id="task-1",
        execution_id=EXEC_ID,
        fencing_token=FENCE,
        transport=cp,
        clock=clock or FakeClock(),
        rand=rand or (lambda: 1.0),
    )
    return recorder, cp


class RecordingPlugin:
    """A tool that records whether (and when) it ran."""

    def __init__(self, name, result=None, on_invoke=None, workspace_dir="/workspace"):
        self.name = name
        self.calls = []
        self.result = result
        self.on_invoke = on_invoke
        self.context = type("Ctx", (), {"workspace_dir": workspace_dir})()

    def tools(self):
        return [{"type": "function", "function": {"name": self.name, "parameters": {}}}]

    def invoke(self, call, _config):
        self.calls.append(call)
        if self.on_invoke is not None:
            self.on_invoke(call)
        if self.result is not None:
            return self.result
        if self.name == "exec":
            return ToolResult(
                content="exit code: 0\nok",
                details={"audit": dict(te.exec_audit(call.arguments), exit_code=0)},
            )
        return ToolResult(content=f"{self.name}: ok")


def call(name, **arguments):
    return ToolCall(id="model-call-1", name=name, arguments=arguments)


class SeqAndScopeTest(unittest.TestCase):
    def test_open_is_seq_zero_with_envelope(self):
        recorder, cp = make_recorder()
        recorder.open()
        self.assertEqual(cp.paths, ["/api/v1/agents/me/tasks/task-1/tool-events"])
        env = json.loads(cp.bodies[0])
        self.assertEqual(env["v"], 1)
        self.assertEqual(env["execution_id"], EXEC_ID)
        self.assertEqual(env["fencing_token"], FENCE)
        self.assertEqual(env["events"][0]["seq"], 0)
        self.assertEqual(env["events"][0]["kind"], "open")
        self.assertIn("runtime_version", env["events"][0]["fields"])
        self.assertLessEqual(cp.timeouts[0], te.OPEN_FLUSH_SECONDS)

    def test_seq_monotonic_across_nested_calls_with_origin_and_parent(self):
        recorder, cp = make_recorder()
        recorder.open()
        scope = te.ToolEventScope(recorder)
        read = RecordingPlugin("read")
        exec_plugin = RecordingPlugin("exec")

        outer = scope.begin(call("spawn_subagent", task="x"), RecordingPlugin("spawn_subagent"))
        child = scope.child(outer)
        child_read = child.begin(call("read", path="a.txt"), read)
        child.end(child_read, ToolResult(content="hello"))
        child_exec_token = child.begin(call("exec", command="ls -la"), exec_plugin)
        child.end(child_exec_token, exec_plugin.invoke(call("exec", command="ls -la"), None))
        scope.end(outer, ToolResult(content="done"))
        sub = scope.with_origin(te.ORIGIN_TASK_SUBAGENT)
        sub_token = sub.begin(call("write", path="b.txt", content="data"), RecordingPlugin("write"))
        sub.end(sub_token, ToolResult(content="written"))
        recorder.close("complete")

        self.assertEqual(outer.seq, 1)
        self.assertEqual(child_read.seq, 2)
        self.assertEqual((child_exec_token.start_seq, child_exec_token.seq), (3, 4))
        self.assertEqual(sub_token.seq, 5)
        events = {seq: cp.stored[seq] for seq in cp.stored}
        self.assertEqual(sorted(events), [0, 1, 2, 3, 4, 5, 6])
        self.assertEqual(events[1]["origin"], "task")
        self.assertNotIn("parent_seq", events[1])
        for seq in (2, 3, 4):
            self.assertEqual(events[seq]["origin"], "spawn_subagent")
            self.assertEqual(events[seq]["parent_seq"], 1)
        self.assertEqual(events[3]["kind"], "start")
        self.assertEqual(events[4]["start_seq"], 3)
        self.assertEqual(events[5]["origin"], "task_subagent")
        self.assertEqual(events[6], {"seq": 6, "kind": "close", "fields": {"last_seq": 5, "reason": "complete"}})
        for event in events.values():
            self.assertEqual(cp_event_problems(event), [], event)

    def test_begin_racing_close_never_gets_a_seq_above_it(self):
        for _ in range(20):
            recorder, cp = make_recorder()
            recorder.open()
            scope = te.ToolEventScope(recorder)
            tokens: list = []
            barrier = threading.Barrier(9)

            def worker():
                barrier.wait()
                for _ in range(30):
                    tokens.append(scope.begin(call("read", path="x"), RecordingPlugin("read")))

            threads = [threading.Thread(target=worker) for _ in range(8)]
            for thread in threads:
                thread.start()
            barrier.wait()
            recorder.close("complete")
            for thread in threads:
                thread.join()
            close_seq = next(seq for seq, e in cp.stored.items() if e["kind"] == "close")
            granted = [t.seq for t in tokens if t.seq is not None]
            self.assertTrue(all(seq < close_seq for seq in granted))
            self.assertEqual(len(granted), len(set(granted)))
            self.assertTrue(all(t.refused for t in tokens if t.seq is None))
            # Every granted seq is accounted for: abandoned before the close.
            abandoned = {seq for seq, e in cp.stored.items() if e.get("error_class") == "abandoned"}
            self.assertEqual(abandoned, set(granted))
            self.assertEqual(set(cp.stored), set(range(close_seq + 1)))

    def test_orphan_is_refused_and_its_late_end_discarded(self):
        recorder, cp = make_recorder()
        recorder.open()
        scope = te.ToolEventScope(recorder)
        plugin = RecordingPlugin("read")
        in_flight = scope.begin(call("read", path="slow.txt"), plugin)
        recorder.close("timeout")
        bodies = len(cp.bodies)

        result = invoke_plugin_tool(call("read", path="later.txt"), None, [plugin], events=scope)
        scope.end(in_flight, ToolResult(content="late"))

        self.assertFalse(result.ok)
        self.assertEqual(result.content, te.REFUSED_ENDED)
        self.assertEqual(plugin.calls, [])
        self.assertEqual(len(cp.bodies), bodies, "nothing is sent after the close")
        self.assertEqual(cp.stored[in_flight.seq]["error_class"], "abandoned")
        self.assertEqual(cp.stored[2]["fields"], {"last_seq": 1, "reason": "timeout"})

    def test_close_is_idempotent(self):
        recorder, cp = make_recorder()
        recorder.open()
        recorder.close("complete")
        recorder.close("error")
        closes = [e for e in cp.sent_events() if e["kind"] == "close"]
        self.assertEqual(len(closes), 1)
        self.assertEqual(closes[0]["fields"]["reason"], "complete")

    def test_unknown_close_reason_becomes_error(self):
        recorder, cp = make_recorder()
        recorder.open()
        recorder.close("weird")
        self.assertEqual(cp.stored[1]["fields"]["reason"], "error")


class ErrorClassTest(unittest.TestCase):
    def _run(self, plugins, tool_call):
        recorder, cp = make_recorder(FakeToolEventsCP(exec_mode="fail_open"))
        recorder.open()
        result = invoke_plugin_tool(tool_call, None, plugins, events=te.ToolEventScope(recorder))
        recorder.close("complete")
        return result, cp.stored[1]

    def test_ok_tool_error_exception_unknown_and_denied(self):
        _, event = self._run([RecordingPlugin("read")], call("read", path="a"))
        self.assertEqual((event["ok"], event["error_class"]), (True, ""))

        failing = RecordingPlugin("read", result=ToolResult(content="nope", ok=False))
        _, event = self._run([failing], call("read", path="a"))
        self.assertEqual((event["ok"], event["error_class"]), (False, "tool_error"))

        def boom(_call):
            raise RuntimeError("kaput")

        result, event = self._run([RecordingPlugin("read", on_invoke=boom)], call("read", path="a"))
        self.assertIn("kaput", result.content)
        self.assertEqual(event["error_class"], "exception")

        result, event = self._run([], call("ghp_" + "A" * 30))
        self.assertIn("not available", result.content)
        self.assertEqual((event["tool"], event["error_class"]), ("?", "unknown_tool"))
        self.assertTrue(event["fields"]["normalised"])

    def test_denied_exec_call(self):
        recorder, cp = make_recorder(FakeToolEventsCP(exec_mode="fail_open"))
        recorder.open()
        denied = RecordingPlugin(
            "exec", result=ToolResult(content="denied", ok=False, details={"audit": {"denied": True}})
        )
        invoke_plugin_tool(call("exec", command="rm -rf /"), None, [denied], events=te.ToolEventScope(recorder))
        recorder.close("complete")
        event = cp.stored[2]
        self.assertEqual(event["error_class"], "denied")
        self.assertTrue(event["fields"]["denied"])
        self.assertEqual(event["fields"]["argv0"], "rm")


class RecorderErrorsTest(unittest.TestCase):
    def test_recorder_errors_never_change_a_tool_result(self):
        expected = ToolResult(content="read: ok")
        failures = [
            ("transport raises", lambda: FakeToolEventsCP(), {"script": [OSError("down")] * 50}),
            ("fields_for raises", lambda: FakeToolEventsCP(), {"patch": "fields_for"}),
            ("queue raises", lambda: FakeToolEventsCP(), {"patch": "_enqueue_locked"}),
            ("args sizing raises", lambda: FakeToolEventsCP(), {"patch": "_args_bytes"}),
        ]
        for label, make_cp, how in failures:
            with self.subTest(label):
                cp = make_cp()
                cp.script = list(how.get("script", []))
                recorder, _ = make_recorder(cp)
                recorder.open()
                scope = te.ToolEventScope(recorder)
                plugin = RecordingPlugin("read")
                target = how.get("patch")
                patcher = None
                if target == "_enqueue_locked":
                    patcher = mock.patch.object(te.ToolEventRecorder, target, side_effect=RuntimeError("x"))
                elif target is not None:
                    patcher = mock.patch.object(te, target, side_effect=RuntimeError("x"))
                if patcher is not None:
                    patcher.start()
                try:
                    with mock.patch.object(te.LOGGER, "disabled", True):
                        result = invoke_plugin_tool(call("read", path="a.txt"), None, [plugin], events=scope)
                        recorder.close("complete")
                finally:
                    if patcher is not None:
                        patcher.stop()
                self.assertEqual(result, expected)
                self.assertEqual(len(plugin.calls), 1)

    def test_scope_none_is_the_old_behaviour(self):
        plugin = RecordingPlugin("read")
        self.assertEqual(invoke_plugin_tool(call("read", path="a"), None, [plugin]), ToolResult(content="read: ok"))


class DeliveryMatrixTest(unittest.TestCase):
    """D4 response matrix for the background delivery."""

    def _recorder_with_call(self, script, acked=False):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        if acked:
            recorder.open()
        else:
            cp.script = [OSError("down")]
            recorder.open()  # the open stays queued
            clock.now += 60
        scope = te.ToolEventScope(recorder)
        token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
        scope.end(token, ToolResult(content="x"))
        cp.script = list(script)
        clock.now += 60
        outcome = recorder.send_once()
        return recorder, cp, clock, outcome

    def test_200_acknowledges_and_drains(self):
        recorder, cp, _, outcome = self._recorder_with_call([])
        self.assertEqual(outcome, "ok")
        self.assertEqual(recorder.pending, 0)
        self.assertEqual(recorder.exec_mode, "fail_closed")
        self.assertEqual(sorted(cp.stored), [0, 1])

    def test_retryable_answers_back_off_and_keep_the_events(self):
        cases = {
            "500": (500, {}, b"oops"),
            "503": json_error(503, "store_unavailable"),
            "408": json_error(408, "request_timeout"),
            "401": json_error(401, "unauthorized"),
            "404 not_found": json_error(404, "not_found"),
            "429": (429, {}, b""),
            "timeout": socket.timeout("timed out"),
            "network": ConnectionRefusedError("refused"),
            "200 garbage": (200, {}, b"<html>"),
        }
        for label, answer in cases.items():
            with self.subTest(label):
                recorder, cp, clock, outcome = self._recorder_with_call([answer], acked=True)
                self.assertEqual(outcome, "retry")
                self.assertEqual(recorder.pending, 1)
                self.assertFalse(recorder.off)
                # Backing off: nothing is sent until the delay has passed.
                self.assertIsNone(recorder.send_once())
                clock.now += te.BACKOFF_MAX_SECONDS + 1
                self.assertEqual(recorder.send_once(), "ok")
                self.assertEqual(recorder.pending, 0)

    def test_backoff_doubles_to_thirty_seconds(self):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        recorder.open()
        token = te.ToolEventScope(recorder).begin(call("read", path="a"), RecordingPlugin("read"))
        recorder.end(token, ToolResult(content="x"))
        delays = []
        for _ in range(8):
            cp.script = [(503, {}, b"")]
            before = clock.now
            recorder.send_once()
            delays.append(recorder._backoff_until - before)
            clock.now = recorder._backoff_until
        self.assertEqual(delays, [1.0, 2.0, 4.0, 8.0, 16.0, 30.0, 30.0, 30.0])

    def test_endpoint_absent_before_ack_turns_recording_off(self):
        for answer in (PLAIN_404, json_error(404, "tool_events_disabled")):
            with self.subTest(answer[2][:30]):
                cp = FakeToolEventsCP()
                cp.script = [answer]
                recorder, _ = make_recorder(cp)
                recorder.open()
                self.assertTrue(recorder.off)
                scope = te.ToolEventScope(recorder)
                plugin = RecordingPlugin("exec")
                result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=scope)
                recorder.close("complete")
                self.assertTrue(result.ok)
                self.assertEqual(len(plugin.calls), 1)
                self.assertEqual(len(cp.bodies), 1, "silent: nothing more is sent")

    def test_endpoint_absent_after_ack_is_transient(self):
        for answer in (PLAIN_404, json_error(404, "tool_events_disabled")):
            with self.subTest(answer[2][:30]):
                recorder, cp, _, outcome = self._recorder_with_call([answer], acked=True)
                self.assertEqual(outcome, "retry")
                self.assertFalse(recorder.off)
                self.assertEqual(recorder.pending, 1)

    def test_ambiguous_404_is_retried_and_never_turns_recording_off(self):
        # Empty bodies (a read cut short) and JSON without a known code are
        # not an older CP's plain-text 404.
        for answer in AMBIGUOUS_404S.values():
            for acked in (False, True):
                with self.subTest(body=answer[2], acked=acked):
                    recorder, cp, _, outcome = self._recorder_with_call([answer], acked=acked)
                    self.assertEqual(outcome, "retry")
                    self.assertFalse(recorder.off)
                    self.assertGreaterEqual(recorder.pending, 1)

    def test_final_answers_drop_the_batch(self):
        for answer in (
            json_error(404, "execution_not_found"),
            json_error(409, "fence_mismatch"),
            json_error(410, "tool_events_closed"),
            json_error(422, "unsupported_version"),
            json_error(400, "bad_request"),
        ):
            with self.subTest(answer[0]):
                recorder, cp, _, outcome = self._recorder_with_call([answer], acked=True)
                self.assertEqual(outcome, "final")
                self.assertEqual(recorder.pending, 0)
                self.assertFalse(recorder.off)

    def test_413_halves_the_batch_then_drops_a_single_event(self):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        for _ in range(8):
            token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
            scope.end(token, ToolResult(content="x"))
        too_large = json_error(413, "batch_too_large")
        cp.script = [too_large]
        self.assertEqual(recorder.send_once(), "split")
        self.assertEqual(recorder._batch_limit, 4)
        self.assertEqual(recorder.send_once(), "ok")
        self.assertEqual(len(json.loads(cp.bodies[-1])["events"]), 4)
        cp.script = [too_large, too_large, too_large]
        recorder.send_once()
        recorder.send_once()
        self.assertEqual(recorder._batch_limit, 1)
        self.assertEqual(recorder.send_once(), "final")
        self.assertEqual(recorder.pending, 3)

    def test_retry_window_after_the_terminal_call(self):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        recorder.open()
        token = te.ToolEventScope(recorder).begin(call("read", path="a"), RecordingPlugin("read"))
        recorder.end(token, ToolResult(content="x"))
        cp.script = [(503, {}, b"")] * 100
        recorder.close("complete")
        self.assertEqual(recorder.pending, 2)
        clock.now += 60
        recorder.send_once()
        self.assertEqual(recorder.pending, 2, "still retrying inside the window")
        clock.now += 31
        self.assertIsNone(recorder.send_once())
        self.assertEqual(recorder.pending, 0, "dropped after 90 s")
        self.assertTrue(recorder.finished())

    def test_close_flush_counts_the_wait_for_a_batch_in_flight(self):
        # The flusher holds the send lock during a slow POST when close()
        # runs; the close's own POST gets only what is left of its budget.
        cp = FakeToolEventsCP()
        recorder = te.ToolEventRecorder(
            task_id="task-1", execution_id=EXEC_ID, fencing_token=FENCE, transport=cp, clock=time.monotonic
        )
        recorder.open()
        token = te.ToolEventScope(recorder).begin(call("read", path="a"), RecordingPlugin("read"))
        recorder.end(token, ToolResult(content="x"))
        entered = threading.Event()
        timeouts = []

        def transport(path, body, timeout):
            timeouts.append(timeout)
            if len(timeouts) == 1:
                entered.set()
                time.sleep(0.6)  # slow but successful
                return cp(path, body, timeout)
            time.sleep(timeout)  # the CP hangs until the POST times out
            raise socket.timeout("timed out")

        recorder._transport = transport
        flusher = threading.Thread(target=recorder.send_once)
        flusher.start()
        self.assertTrue(entered.wait(5))
        started = time.monotonic()
        with mock.patch.object(te, "CLOSE_FLUSH_SECONDS", 1.0):
            recorder.close("timeout")
        elapsed = time.monotonic() - started
        flusher.join(5)
        self.assertLess(elapsed, 1.0 + 0.3)
        self.assertLessEqual(timeouts[1], 0.5)

    def test_close_skips_the_flush_while_backing_off(self):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        cp.script = [OSError("down")]
        recorder.open()
        sent = len(cp.bodies)
        recorder.close("complete")
        self.assertEqual(len(cp.bodies), sent)
        self.assertEqual(recorder.pending, 2)


class BatchingTest(unittest.TestCase):
    def test_batches_hold_at_most_200_events(self):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp, clock=clock)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        for _ in range(450):
            token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
            scope.end(token, ToolResult(content="x"))
        recorder.close("complete")
        sizes = [len(json.loads(body)["events"]) for body in cp.bodies]
        self.assertTrue(all(size <= 200 for size in sizes), sizes)
        self.assertEqual(sorted(cp.stored), list(range(452)))

    def test_batches_stay_under_256_kib(self):
        recorder, cp = make_recorder()
        recorder.open()
        scope = te.ToolEventScope(recorder)
        long_path = "d/" * 120 + "f"
        for _ in range(199):
            token = scope.begin(call("read", path=long_path), RecordingPlugin("read"))
            scope.end(token, ToolResult(content="x"))
        # Pad the queued events so 199 of them exceed the body cap.
        with recorder._lock:
            for item in recorder._queue:
                item.data = item.data[:-1] + b"," + b'"pad":"' + b"p" * 1500 + b'"}'
        recorder.flush(5)
        self.assertGreater(len(cp.bodies), 1)
        self.assertTrue(all(len(body) <= te.MAX_BATCH_BYTES for body in cp.bodies))

    def test_due_at_fifty_events_or_two_seconds(self):
        clock = FakeClock()
        recorder, _ = make_recorder(clock=clock)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
        scope.end(token, ToolResult(content="x"))
        self.assertFalse(recorder.due())
        clock.now += te.SEND_EVERY_SECONDS
        self.assertTrue(recorder.due())
        recorder.send_once()
        for _ in range(49):
            token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
            scope.end(token, ToolResult(content="x"))
        self.assertFalse(recorder.due())
        token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
        scope.end(token, ToolResult(content="x"))
        self.assertTrue(recorder.due())

    def test_queue_cap_drops_only_call_events(self):
        cp = FakeToolEventsCP()
        cp.script = [OSError("down")]
        recorder, _ = make_recorder(cp)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        with mock.patch.object(te, "QUEUE_CAP", 5):
            for _ in range(6):
                token = scope.begin(call("read", path="a"), RecordingPlugin("read"))
                scope.end(token, ToolResult(content="x"))
            in_flight = scope.begin(call("read", path="b"), RecordingPlugin("read"))
            self.assertEqual(recorder.dropped_calls, 2)
            with recorder._lock:
                recorder._backoff_until = 0
            recorder._mode = "fail_open"
            exec_token = scope.begin(call("exec", command="ls"), RecordingPlugin("exec"))
            recorder.close("complete")
        kinds = [(item.seq, item.kind, item.abandoned) for item in recorder._queue] if recorder.pending else []
        stored = cp.kinds()
        everything = {seq for seq, _ in stored} | {seq for seq, _, _ in kinds}
        self.assertIn(exec_token.start_seq, everything, "start is always queued")
        self.assertIn(in_flight.seq, everything, "abandoned is always queued")
        self.assertTrue({5, 6}.isdisjoint(everything), "the calls past the cap are dropped")
        close_seq = max(everything)
        self.assertEqual(close_seq, exec_token.seq + 1)


class FlusherTest(unittest.TestCase):
    def test_run_once_sends_due_batches_and_forgets_finished_executions(self):
        flusher = te.ToolEventFlusher(start=False)
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder = te.ToolEventRecorder(
            task_id="task-1", execution_id=EXEC_ID, fencing_token=FENCE, transport=cp, flusher=flusher, clock=clock
        )
        flusher.add(recorder)
        recorder.open()
        token = te.ToolEventScope(recorder).begin(call("read", path="a"), RecordingPlugin("read"))
        recorder.end(token, ToolResult(content="x"))
        flusher.run_once()
        self.assertNotIn(1, cp.stored)
        clock.now += 3
        flusher.run_once()
        self.assertIn(1, cp.stored)
        cp.script = [OSError("down")]
        recorder.close("complete")
        self.assertEqual(flusher.recorders(), [recorder])
        clock.now += 40
        flusher.run_once()
        self.assertIn(2, cp.stored)
        self.assertEqual(flusher.recorders(), [])

    def test_thread_delivers_in_the_background(self):
        flusher = te.ToolEventFlusher(tick=0.01)
        cp = FakeToolEventsCP()
        recorder = te.ToolEventRecorder(
            task_id="task-1", execution_id=EXEC_ID, fencing_token=FENCE, transport=cp, flusher=flusher
        )
        flusher.add(recorder)
        cp.script = [OSError("down")]
        recorder.open()
        with recorder._lock:
            recorder._backoff_until = 0
            recorder._last_send = -100
        done = threading.Event()
        for _ in range(200):
            if 0 in cp.stored:
                done.set()
                break
            threading.Event().wait(0.01)
        flusher.stop()
        self.assertTrue(done.is_set())


class ShutdownDrainTest(unittest.TestCase):
    """S-428: SIGTERM gives queued events one last delivery, backoff ignored."""

    def _backing_off(self, flusher=None, execution_id=EXEC_ID):
        clock = FakeClock()
        cp = FakeToolEventsCP()
        recorder = te.ToolEventRecorder(
            task_id="task-1", execution_id=execution_id, fencing_token=FENCE, transport=cp,
            flusher=flusher, clock=clock, rand=lambda: 1.0,
        )
        if flusher is not None:
            flusher.add(recorder)
        cp.script = [OSError("down")]
        recorder.open()  # the open fails: queued, backing off
        token = te.ToolEventScope(recorder).begin(call("read", path="a"), RecordingPlugin("read"))
        recorder.end(token, ToolResult(content="x"))
        recorder.close("complete")  # backing off: the close is not flushed
        self.assertGreater(recorder._backoff_until, clock.now)
        self.assertEqual(recorder.pending, 3)
        return recorder, cp, clock

    def test_drain_delivers_despite_the_backoff(self):
        recorder, cp, clock = self._backing_off()
        recorder.drain(clock.now + 5)
        self.assertEqual(recorder.pending, 0)
        self.assertEqual(cp.kinds(), [(0, "open"), (1, "call"), (2, "close")])

    def test_drain_stops_at_the_first_failure(self):
        recorder, cp, clock = self._backing_off()
        posts = len(cp.bodies)
        cp.script = [OSError("still down")]
        recorder.drain(clock.now + 5)
        self.assertEqual(len(cp.bodies), posts + 1)
        self.assertEqual(recorder.pending, 3)

    def test_drain_sends_nothing_past_the_deadline(self):
        recorder, cp, clock = self._backing_off()
        posts = len(cp.bodies)
        recorder.drain(clock.now)
        self.assertEqual(len(cp.bodies), posts)

    def test_drain_survives_a_send_in_flight_that_fails(self):
        # The flusher's send holds the send lock and fails while drain
        # waits for it: its retry re-arms the backoff, which must not
        # cancel the drain's own attempt.
        recorder, cp, clock = self._backing_off()
        in_flight = threading.Event()
        release = threading.Event()

        def hanging_failure(path, body, timeout):
            in_flight.set()
            release.wait(5)
            raise OSError("still down")

        cp.script = [hanging_failure]
        posts = len(cp.bodies)
        with recorder._lock:
            recorder._backoff_until = 0.0
        flusher_send = threading.Thread(target=recorder.send_once, args=(0.0, 5.0))
        flusher_send.start()
        self.assertTrue(in_flight.wait(5))
        drainer = threading.Thread(target=recorder.drain, args=(clock.now + 5,))
        drainer.start()
        time.sleep(0.2)  # the drain is now waiting for the send lock
        release.set()
        flusher_send.join(5)
        drainer.join(5)
        # The flusher's POST failed (backing off again), then the drain's
        # own POST delivered everything.
        self.assertEqual(len(cp.bodies), posts + 2)
        self.assertEqual(recorder.pending, 0)
        self.assertEqual(cp.kinds(), [(0, "open"), (1, "call"), (2, "close")])

    def test_drain_does_nothing_when_off_or_empty(self):
        recorder, cp = make_recorder()
        recorder.open()
        posts = len(cp.bodies)
        recorder.drain(recorder._clock() + 5)  # empty queue
        self.assertEqual(len(cp.bodies), posts)
        off, off_cp = make_recorder()
        off_cp.script = [PLAIN_404]
        off.open()  # a plain 404 before any ack: recording off
        self.assertTrue(off.off)
        posts = len(off_cp.bodies)
        off.drain(off._clock() + 5)
        self.assertEqual(len(off_cp.bodies), posts)

    def test_module_drain_covers_every_execution(self):
        flusher = te.ToolEventFlusher(start=False)
        first, cp1, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000001")
        second, cp2, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000002")
        with mock.patch.object(te, "_FLUSHER", flusher):
            te.drain(5.0)
        self.assertEqual((first.pending, second.pending), (0, 0))
        self.assertEqual(len(cp1.stored), 3)
        self.assertEqual(len(cp2.stored), 3)

    def test_module_drain_shares_one_deadline(self):
        flusher = te.ToolEventFlusher(start=False)
        first, cp1, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000001")
        second, cp2, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000002")
        wall = FakeClock()

        def slow(path, body, timeout):
            wall.now += 10  # the first execution's POST spends the whole budget
            return cp1._ingest(body)

        cp1.script = [slow]
        posts = len(cp2.bodies)
        with mock.patch.object(te, "_FLUSHER", flusher):
            te.drain(5.0, clock=wall)
        self.assertEqual(first.pending, 0)
        self.assertEqual(len(cp2.bodies), posts)
        self.assertEqual(second.pending, 3)

    def test_module_drain_without_a_flusher_or_with_a_failing_recorder(self):
        with mock.patch.object(te, "_FLUSHER", None):
            te.drain(5.0)  # no execution ever recorded: nothing to do
        flusher = te.ToolEventFlusher(start=False)
        broken, _, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000001")
        healthy, cp, _ = self._backing_off(flusher, "00000000-0000-4000-8000-000000000002")
        with mock.patch.object(te, "_FLUSHER", flusher), \
                mock.patch.object(broken, "drain", side_effect=RuntimeError("boom")):
            te.drain(5.0)
        self.assertEqual(healthy.pending, 0)
        self.assertEqual(len(cp.stored), 3)

    def test_app_shutdown_drains(self):
        from fastapi.testclient import TestClient
        from skquad_runtime.runtime import create_app

        with mock.patch.object(te, "drain") as drain:
            with TestClient(create_app()) as client:
                self.assertEqual(client.get("/healthz").status_code, 200)
                drain.assert_not_called()
        drain.assert_called_once_with()

    def test_app_shutdown_stops_the_task_loop_before_draining(self):
        from fastapi.testclient import TestClient
        from skquad_runtime.runtime import create_app

        stop = threading.Event()
        seen = []
        with mock.patch.object(te, "drain", side_effect=lambda: seen.append(stop.is_set())):
            with TestClient(create_app(stop_event=stop)):
                self.assertFalse(stop.is_set())
        self.assertEqual(seen, [True])


class D4aTest(unittest.TestCase):
    """Fail-closed exec/process: run only once the start is stored."""

    def _exec(self, cp, *, tool="exec", arguments=None, prepare=None, open_first=True):
        recorder, _ = make_recorder(cp)
        if open_first:
            recorder.open()
        if prepare is not None:
            prepare(recorder, cp)
        ran_with_start_stored = []

        def check(_call):
            token_start = max((s for s, e in cp.stored.items() if e["kind"] == "start"), default=None)
            ran_with_start_stored.append(token_start)

        plugin = RecordingPlugin(tool, on_invoke=check)
        args = arguments if arguments is not None else ({"command": "make test"} if tool == "exec" else {"action": "list"})
        result = invoke_plugin_tool(ToolCall(id="c", name=tool, arguments=args), None, [plugin], events=te.ToolEventScope(recorder))
        return recorder, plugin, result, ran_with_start_stored

    def test_runs_only_after_the_start_is_stored(self):
        for tool in ("exec", "process"):
            with self.subTest(tool):
                cp = FakeToolEventsCP()
                recorder, plugin, result, seen = self._exec(cp, tool=tool)
                self.assertTrue(result.ok)
                self.assertEqual(seen, [1], "the start (seq 1) was stored before the tool ran")
                recorder.close("complete")
                self.assertEqual(cp.stored[2]["start_seq"], 1)
                self.assertEqual(cp.stored[2]["error_class"], "")

    def test_start_in_duplicates_counts(self):
        cp = FakeToolEventsCP()

        def prepare(_recorder, cp_):
            cp_.stored[1] = {"seq": 1, "kind": "start"}

        _, plugin, result, _ = self._exec(cp, prepare=prepare)
        self.assertTrue(result.ok)
        self.assertEqual(len(plugin.calls), 1)

    def test_refused_when_the_start_is_not_stored(self):
        cases = {
            "timeout": socket.timeout("timed out"),
            "network": ConnectionResetError("reset"),
            "500": (500, {}, b""),
            "503": json_error(503, "store_unavailable"),
            "408": json_error(408, "request_timeout"),
            "413": json_error(413, "batch_too_large"),
            "409": json_error(409, "fence_mismatch"),
            "410": json_error(410, "tool_events_closed"),
            "404 execution_not_found": json_error(404, "execution_not_found"),
            "200 without the start": (200, {}, b'{"stored":[0],"duplicates":null,"exec_mode":"fail_closed"}'),
            "200 garbage": (200, {}, b"not json"),
        }
        for label, answer in cases.items():
            for tool in ("exec", "process"):
                with self.subTest(label=label, tool=tool):
                    cp = FakeToolEventsCP()

                    def prepare(_recorder, cp_, answer=answer):
                        cp_.script = [answer]

                    recorder, plugin, result, _ = self._exec(cp, tool=tool, prepare=prepare)
                    self.assertFalse(result.ok)
                    self.assertEqual(
                        result.content, f"{tool} refused: the audit trail is unreachable (fail-closed); retry later"
                    )
                    self.assertEqual(plugin.calls, [], "never run before the start is acknowledged")
                    recorder.close("complete")
                    calls = [e for e in cp.sent_events() if e["kind"] == "call"]
                    self.assertEqual(calls[-1]["error_class"], "audit_unavailable")
                    self.assertEqual(calls[-1]["start_seq"], 1)

    def test_allowed_when_recording_is_off(self):
        cases = {
            "plain 404": PLAIN_404,
            "tool_events_disabled": json_error(404, "tool_events_disabled"),
            "fail_open": (200, {}, b'{"stored":[0,1],"exec_mode":"fail_open"}'),
            "no exec_mode": (200, {}, b'{"stored":[0]}'),
        }
        for label, answer in cases.items():
            with self.subTest(label):
                cp = FakeToolEventsCP()
                cp.script = [OSError("down")]  # the open got no answer

                def prepare(_recorder, cp_, answer=answer):
                    cp_.script = [answer]

                _, plugin, result, _ = self._exec(cp, prepare=prepare)
                self.assertTrue(result.ok, label)
                self.assertEqual(len(plugin.calls), 1)

    def test_kill_switch_after_ack_still_lets_exec_run(self):
        cp = FakeToolEventsCP()

        def prepare(_recorder, cp_):
            cp_.script = [json_error(404, "tool_events_disabled")]

        recorder, plugin, result, _ = self._exec(cp, prepare=prepare)
        self.assertTrue(result.ok)
        self.assertFalse(recorder.off, "after an ack the kill switch is transient for delivery")

    def test_plain_404_after_ack_refuses_exec(self):
        # A pinned fail_closed execution meeting an older replica (or an
        # ingress 404) mid-rollout: the start is not stored, so no exec.
        for tool in ("exec", "process"):
            with self.subTest(tool):
                cp = FakeToolEventsCP()

                def prepare(_recorder, cp_):
                    cp_.script = [PLAIN_404]

                recorder, plugin, result, _ = self._exec(cp, tool=tool, prepare=prepare)
                self.assertEqual(recorder.exec_mode, "fail_closed")
                self.assertFalse(result.ok)
                self.assertEqual(result.content, te.refused_unavailable(tool))
                self.assertEqual(plugin.calls, [])
                self.assertFalse(recorder.off)

    def test_ambiguous_404_refuses_exec_before_and_after_ack(self):
        for label, answer in AMBIGUOUS_404S.items():
            for open_first in (True, False):
                with self.subTest(label=label, acked=open_first):
                    cp = FakeToolEventsCP()
                    if not open_first:
                        cp.script = [OSError("down")]

                    def prepare(recorder, cp_, answer=answer, open_first=open_first):
                        if not open_first:
                            recorder.open()  # no answer: nothing acknowledged
                        cp_.script = [answer]

                    recorder, plugin, result, _ = self._exec(cp, prepare=prepare, open_first=False)
                    self.assertFalse(result.ok)
                    self.assertEqual(plugin.calls, [])
                    self.assertFalse(recorder.off, "only a plain-text 404 or the kill switch turns recording off")

    def test_close_while_the_start_is_in_flight_refuses_the_tool(self):
        # The task times out on the main thread while the handler thread
        # waits on the gate POST; the POST then answers 200.
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        entered, release = threading.Event(), threading.Event()
        worker: list[threading.Thread] = []

        def transport(path, body, timeout):
            if threading.current_thread() is worker[0] and not entered.is_set():
                entered.set()
                release.wait(5)
            return cp(path, body, timeout)

        recorder._transport = transport
        plugin = RecordingPlugin("exec")
        results = []
        worker.append(
            threading.Thread(
                target=lambda: results.append(
                    invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
                )
            )
        )
        worker[0].start()
        self.assertTrue(entered.wait(5))
        recorder.close("timeout")
        release.set()
        worker[0].join(5)
        self.assertEqual(plugin.calls, [], "no tool starts after the close")
        self.assertFalse(results[0].ok)
        self.assertEqual(results[0].content, te.REFUSED_ENDED)
        self.assertEqual(cp.stored[2]["error_class"], "abandoned")
        self.assertEqual(cp.kinds(), [(0, "open"), (1, "start"), (2, "call"), (3, "close")])

    def test_close_before_the_gate_refuses_without_a_post(self):
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        original_gate = recorder._gate

        def close_first(token):
            recorder.close("timeout")
            original_gate(token)

        recorder._gate = close_first
        plugin = RecordingPlugin("exec")
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
        self.assertEqual(plugin.calls, [])
        self.assertEqual(result.content, te.REFUSED_ENDED)
        self.assertEqual(len(cp.bodies), 2, "the open and the close; no gate POST")

    def test_recorder_turned_off_by_the_open_lets_exec_run(self):
        cp = FakeToolEventsCP()
        cp.script = [PLAIN_404]
        recorder, plugin, result, _ = self._exec(cp)
        self.assertTrue(recorder.off)
        self.assertTrue(result.ok)
        self.assertEqual(len(cp.bodies), 1, "no synchronous POST when recording is off")

    def test_failed_open_is_retried_with_the_first_start(self):
        cp = FakeToolEventsCP()
        cp.script = [OSError("down")]
        _, plugin, result, _ = self._exec(cp)
        self.assertTrue(result.ok)
        seqs = [e["seq"] for e in json.loads(cp.bodies[1])["events"]]
        self.assertEqual(seqs, [0, 1])
        self.assertEqual(cp.timeouts[1], te.POST_TIMEOUT_SECONDS)

    def test_mode_is_pinned_by_the_first_success(self):
        # Pinned fail_open: later answers saying fail_closed are ignored
        # and exec runs without a synchronous POST.
        cp = FakeToolEventsCP(exec_mode="fail_open")
        recorder, _ = make_recorder(cp)
        recorder.open()
        cp.exec_mode = "fail_closed"
        posts = len(cp.bodies)
        plugin = RecordingPlugin("exec")
        cp.script = [OSError("down")] * 5
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
        self.assertTrue(result.ok)
        self.assertEqual(len(cp.bodies), posts)
        self.assertEqual(recorder.exec_mode, "fail_open")

        # Pinned fail_closed: a later fail_open answer does not relax it.
        cp = FakeToolEventsCP(exec_mode="fail_closed")
        recorder, _ = make_recorder(cp)
        recorder.open()
        cp.script = [(200, {}, b'{"stored":null,"exec_mode":"fail_open"}')]
        plugin = RecordingPlugin("exec")
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
        self.assertFalse(result.ok)
        self.assertEqual(plugin.calls, [])
        self.assertEqual(recorder.exec_mode, "fail_closed")

    def test_start_past_the_seq_cap_is_refused(self):
        cp = FakeToolEventsCP()

        def prepare(recorder, _cp):
            with recorder._lock:
                recorder._next_seq = CP_SEQ_CAP + 1

        _, plugin, result, _ = self._exec(cp, prepare=prepare)
        self.assertFalse(result.ok)
        self.assertEqual(plugin.calls, [])

    def test_start_already_sent_by_the_flusher_is_sent_again(self):
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        original_gate = recorder._gate

        def flusher_first(token):
            recorder.send_once()  # the background delivery wins the race
            original_gate(token)

        recorder._gate = flusher_first
        plugin = RecordingPlugin("exec")
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
        self.assertTrue(result.ok)
        self.assertEqual([e["seq"] for e in json.loads(cp.bodies[-1])["events"]], [1])

    def test_chat_style_call_without_scope_is_not_gated(self):
        plugin = RecordingPlugin("exec")
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin])
        self.assertTrue(result.ok)
        self.assertEqual(len(plugin.calls), 1)

    def test_gate_error_refuses_exec(self):
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        plugin = RecordingPlugin("exec")
        with mock.patch.object(te.ToolEventRecorder, "_begin", side_effect=RuntimeError("bug")):
            result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=te.ToolEventScope(recorder))
            other = invoke_plugin_tool(call("read", path="a"), None, [RecordingPlugin("read")], events=te.ToolEventScope(recorder))
        self.assertFalse(result.ok)
        self.assertEqual(plugin.calls, [])
        self.assertTrue(other.ok, "other tools stay fail-open")


class FieldsTest(unittest.TestCase):
    def test_exec_fields_never_carry_command_text(self):
        fields = te.fields_for("call", "exec", {"command": "/usr/bin/git commit -m 'secret plan'"}, None)
        self.assertEqual(fields, {"argv0": "git", "background": False, "cmd_bytes": 36})

    def test_exec_audit_details_are_filtered(self):
        result = ToolResult(
            content="x",
            ok=False,
            details={"audit": {"exit_code": -9, "timed_out": False, "denied": False, "stdout": "leak"}},
        )
        fields = te.fields_for("call", "exec", {"command": "sleep 100", "background": True}, result)
        self.assertEqual(
            fields,
            {"argv0": "sleep", "background": True, "cmd_bytes": 9, "exit_code": -9, "timed_out": False, "denied": False},
        )
        tiered = te.fields_for("call", "exec", {"command": "go"}, ToolResult(content="", details={"audit": {"tier": "medium", "denied": True}}))
        self.assertEqual((tiered["tier"], tiered["denied"]), ("medium", True))
        unknown = te.fields_for("call", "exec", {"command": "go"}, ToolResult(content="", details={"audit": {"tier": "unknown"}}))
        self.assertEqual(unknown["tier"], "?")
        approved = te.fields_for("call", "exec", {"command": "go"}, ToolResult(content="", details={"audit": {"tier": "high", "approval": "once"}}))
        self.assertEqual(approved["approval"], "once")
        odd = te.fields_for("call", "exec", {"command": "go"}, ToolResult(content="", details={"audit": {"approval": "mine"}}))
        self.assertEqual(odd["approval"], "?")
        clamped = te.fields_for("call", "exec", {"command": "x"}, ToolResult(content="", details={"audit": {"exit_code": 1000}}))
        self.assertEqual(clamped["exit_code"], 255)

    def test_argv0_normalisation(self):
        self.assertEqual(te.exec_audit({"command": "FOO=bar make"})["argv0"], "?")
        self.assertEqual(te.exec_audit({"command": "ghp_" + "a" * 20 + " push"})["argv0"], "?")
        self.assertTrue(te.fields_for("start", "exec", {"command": "ghp_" + "a" * 20})["normalised"])
        self.assertEqual(te.exec_audit({"command": "echo 'unterminated"})["argv0"], "echo")
        self.assertEqual(te.exec_audit({"command": ""})["argv0"], "?")

    def test_process_fields(self):
        self.assertEqual(
            te.fields_for("start", "process", {"action": "WRITE", "sessionId": "s", "data": "héllo"}),
            {"action": "write", "data_bytes": 6},
        )
        self.assertEqual(te.fields_for("call", "process", {"action": "dance"}), {"action": "?", "data_bytes": 0, "normalised": True})

    def test_file_fields(self):
        ws = "/workspace/task"
        self.assertEqual(te.fields_for("call", "write", {"path": "src/a.py", "content": "abc"}, None, ws), {"path": "src/a.py", "bytes": 3})
        self.assertEqual(te.fields_for("call", "read", {"path": "/workspace/task/b.txt"}, ToolResult(content="12345"), ws), {"path": "b.txt", "bytes": 5})
        self.assertEqual(
            te.fields_for("call", "edit", {"path": "../../etc/passwd", "edits": [{"oldText": "a", "newText": "xyz"}]}, None, ws),
            {"path": "<outside-workspace>", "bytes": 3, "normalised": True},
        )
        self.assertEqual(te.fields_for("call", "read", {"path": "/etc/shadow"}, None, ws)["path"], "<outside-workspace>")
        redacted = te.fields_for("call", "read", {"path": "keys/sk-" + "a" * 20 + "/x"}, None, ws)
        self.assertEqual(redacted["path"], "keys/[REDACTED]/x")
        self.assertTrue(redacted["normalised"])
        long_path = te.fields_for("call", "read", {"path": "é" * 300}, None, ws)["path"]
        self.assertLessEqual(len(long_path.encode()), 256)

    def test_patch_url_and_browser_fields(self):
        patch = "*** Begin Patch\n*** Add File: a\n+x\n*** Update File: b\n*** Delete File: c\n*** End Patch"
        self.assertEqual(te.fields_for("call", "apply_patch", {"patch": patch}), {"files": 3})
        self.assertEqual(te.fields_for("call", "web_fetch", {"url": "https://Docs.Example.com:8443/a?q=1"}), {"url_host": "docs.example.com:8443"})
        self.assertEqual(te.fields_for("call", "web_fetch", {"url": "https://user:pw@example.com/"}), {"url_host": "?", "normalised": True})
        self.assertEqual(te.fields_for("call", "wait_for", {"url": "not a url"}), {"url_host": "?", "normalised": True})
        self.assertEqual(te.fields_for("call", "wait_for", {"action": "list"}), {})
        self.assertEqual(te.fields_for("call", "browser", {"action": "open", "url": "http://example.org/x"}), {"action": "open", "url_host": "example.org"})
        self.assertEqual(te.fields_for("call", "browser", {"action": "type", "text": "hunter2", "selector": "#pw"}), {"action": "type"})
        self.assertEqual(te.fields_for("call", "send_message", {"to": "x", "text": "y"}), {})
        self.assertEqual(te.fields_for("start", "read", {"path": "a"}), {})

    def test_url_host_follows_the_control_plane_host_rule(self):
        cases = {
            "https://Docs.Example.com:8443/a": "docs.example.com:8443",
            "https://example.com./x": "example.com.",
            "http://10.0.0.1:80/": "10.0.0.1:80",
            "http://[::1]:8080/": "[::1]:8080",
            "http://[fe80::1%25eth0]/": "?",
            "https://hooks.example.com\\services\\T0AB\\XYZSECRETPATH99": "?",
            "https://api.example.com:s3cr3tPassw0rd/": "?",
            "https://api.example.com:0/": "?",
            "https://api.example.com:65536/": "?",
            "https://api.example.com:/": "?",
            "https://a;b.example.com/": "?",
            "https://" + "a" * 32 + ".example.com/": "?",
            "https://" + "a" * 300000 + ".example.com/x": "?",
            "https://" + ".".join(["abcdefghij"] * 24) + "/": "?",
        }
        for url, want in cases.items():
            with self.subTest(url=url[:60]):
                host, normalised = te.url_host(url)
                self.assertEqual(host, want)
                self.assertEqual(normalised, want == "?")

    def test_events_over_two_kib_are_blanked_before_queuing(self):
        recorder, _ = make_recorder()
        with recorder._lock:
            item = recorder._enqueue_locked(
                1, "call", {"seq": 1, "kind": "call", "tool": "web_fetch", "call_id": "x" * 32, "fields": {"url_host": "h" * 4000, "bytes": 3}}
            )
        event = json.loads(item.data)
        self.assertLessEqual(len(item.data), te.MAX_EVENT_BYTES)
        self.assertEqual(event["kind"], "call")
        self.assertEqual(event["tool"], "?")
        self.assertEqual(event["fields"], {"url_host": "?", "bytes": 3, "normalised": True})

    def test_a_huge_url_host_neither_blocks_exec_nor_fakes_a_gap(self):
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        url = "https://" + "a" * 300000 + ".example.com/x"
        invoke_plugin_tool(call("web_fetch", url=url), None, [RecordingPlugin("web_fetch")], events=scope)
        plugin = RecordingPlugin("exec")
        result = invoke_plugin_tool(call("exec", command="ls"), None, [plugin], events=scope)
        self.assertTrue(result.ok)
        recorder.close("complete")
        self.assertEqual(sorted(cp.stored), [0, 1, 2, 3, 4])
        self.assertEqual(cp.stored[1]["fields"], {"url_host": "?", "normalised": True})


# --- secrets never reach a POST body (property-style) -------------------------

SECRET_ALNUM = string.ascii_letters + string.digits


def _rand(rng, alphabet, low, high):
    return "".join(rng.choice(alphabet) for _ in range(rng.randint(low, high)))


def generate_secret(rng: random.Random) -> str:
    kind = rng.randrange(5)
    if kind == 0:
        return "sk-" + _rand(rng, SECRET_ALNUM + "_-", 12, 48)
    if kind == 1:
        return rng.choice(["Bearer ", "bearer  ", "BEARER\t"]) + _rand(rng, string.ascii_lowercase + string.digits + "._-", 12, 48)
    if kind == 2:
        prefix = rng.choice(["kb", "squ", "ghp", "gho", "ghu", "ghs", "ghr", "xoxb", "xoxa", "xoxp", "xoxr", "xoxs"])
        return prefix + "_" + _rand(rng, SECRET_ALNUM, 10, 48)
    if kind == 3:
        return "github_pat_" + _rand(rng, SECRET_ALNUM + "_-", 10, 60)
    return "AKIA" + _rand(rng, string.ascii_uppercase + string.digits, 16, 16)


def embed(rng: random.Random, secret: str) -> str:
    before = rng.choice(["", "dir/", "a b ", "x.", "--token=", "./", "k:"])
    after = rng.choice(["", "/file.txt", " tail", ".", "?q=1", "#frag", ":8080"])
    return before + secret + after


class SecretsNeverSentTest(unittest.TestCase):
    TOOLS = ("exec", "process", "read", "write", "edit", "apply_patch", "web_fetch", "wait_for", "browser", "rest_call")

    def _arguments(self, rng, tool, value, marker):
        if tool == "exec":
            return {"command": rng.choice([value + " " + marker, "echo " + marker + " " + value, "cd " + value + " && " + marker])}
        if tool == "process":
            return {"action": "write", "sessionId": value, "data": value + marker}
        if tool in ("read", "write"):
            return {"path": value, "content": value + marker}
        if tool == "edit":
            return {"path": value, "edits": [{"oldText": marker + value, "newText": value}]}
        if tool == "apply_patch":
            return {"patch": f"*** Begin Patch\n*** Add File: {value}\n+{marker}\n*** End Patch"}
        if tool in ("web_fetch", "wait_for"):
            return {
                "url": rng.choice(
                    [
                        rng.choice(["https://", "http://user:"]) + value + "/" + marker,
                        "https://hooks.example.com\\" + value + "\\" + marker,
                        "https://api.example.com:" + value + marker + "/",
                        "https://api.example.com;" + marker + "/",
                    ]
                ),
                "bearer": value,
            }
        if tool == "browser":
            return {"action": rng.choice(["open", "type"]), "url": "https://" + value, "text": value + marker}
        return {"path": "/" + value, "body": marker, "headers": {"Authorization": value}}

    def test_secret_bearing_arguments_never_reach_a_post_body(self):
        rng = random.Random(int(os.environ.get("SKQUAD_PROPERTY_SEED", "2417")))
        for case in range(400):
            secret = generate_secret(rng)
            value = embed(rng, secret)
            tool = rng.choice(self.TOOLS)
            marker = f"MARKER{case}x{rng.randrange(10**9)}"
            arguments = self._arguments(rng, tool, value, marker)
            cp = FakeToolEventsCP(exec_mode=rng.choice(["fail_closed", "fail_open"]))
            recorder, _ = make_recorder(cp)
            recorder.open()
            scope = te.ToolEventScope(recorder)
            plugin = RecordingPlugin(tool, result=ToolResult(content=value + marker, details={"audit": {"exit_code": 0}}))
            invoke_plugin_tool(ToolCall(id=value, name=tool, arguments=arguments), None, [plugin], events=scope)
            # The model may also name a tool after the secret.
            invoke_plugin_tool(ToolCall(id="x", name=value, arguments=arguments), None, [plugin], events=scope)
            invoke_plugin_tool(ToolCall(id="y", name=value, arguments=arguments), None, [plugin], events=scope.child(None))
            recorder.close("complete")
            # Hosts are lowercased, so compare without case.
            blob = b"".join(cp.bodies).decode("ascii").lower()
            with self.subTest(case=case, tool=tool):
                self.assertNotIn(secret.lower(), blob)
                self.assertNotIn(marker.lower(), blob)
                for event in cp.sent_events():
                    raw = len(json.dumps(event))
                    structural = [p for p in cp_event_problems(event, raw) if p.startswith("invalid") or "dropped" in p]
                    self.assertEqual(structural, [], event)


# --- contract: what the runtime sends is what the control plane accepts -------


class ContractTest(unittest.TestCase):
    def _emit_everything(self):
        cp = FakeToolEventsCP()
        recorder, _ = make_recorder(cp)
        recorder.open()
        scope = te.ToolEventScope(recorder)
        ws = "/workspace"
        samples = [
            ("exec", {"command": "git status", "background": False}),
            ("process", {"action": "poll", "sessionId": "abc"}),
            ("read", {"path": "README.md"}),
            ("write", {"path": "/workspace/out/x.txt", "content": "hello"}),
            ("edit", {"path": "src/a.py", "edits": [{"oldText": "a", "newText": "b"}]}),
            ("apply_patch", {"patch": "*** Begin Patch\n*** Add File: z\n+1\n*** End Patch"}),
            ("web_fetch", {"url": "https://example.com/path?q"}),
            ("wait_for", {"action": "add", "url": "https://[2001:db8::1]:8443/x"}),
            ("browser", {"action": "open", "url": "https://example.net/"}),
            ("board.claim", {"task_id": "t"}),
            ("send_message", {"to": "a", "text": "b"}),
        ]
        for name, arguments in samples:
            plugin = RecordingPlugin(name, workspace_dir=ws)
            invoke_plugin_tool(ToolCall(id="m", name=name, arguments=arguments), None, [plugin], events=scope)
        invoke_plugin_tool(ToolCall(id="m", name="missing_tool", arguments={}), None, [], events=scope)
        spawn = RecordingPlugin("spawn_subagent")
        token = scope.begin(ToolCall(id="m", name="spawn_subagent", arguments={}), spawn)
        child = scope.child(token)
        invoke_plugin_tool(ToolCall(id="m", name="read", arguments={"path": "a"}), None, [RecordingPlugin("read")], events=child)
        dangling = child.begin(ToolCall(id="m", name="exec", arguments={"command": "sleep 1"}), RecordingPlugin("exec"))
        self.assertIsNotNone(dangling)
        recorder.close("timeout")
        return cp

    def test_runtime_events_pass_the_control_plane_rules_untouched(self):
        cp = self._emit_everything()
        self.assertEqual(cp.invalid_events, [])
        events = cp.sent_events()
        self.assertEqual({e["kind"] for e in events}, {"open", "start", "call", "close"})
        for event in events:
            with self.subTest(seq=event["seq"]):
                self.assertEqual(cp_event_problems(event, len(json.dumps(event))), [])
                self.assertNotIn("normalised", event.get("fields", {}), "ordinary input needs no normalising")
        seqs = sorted(cp.stored)
        self.assertEqual(seqs, list(range(len(seqs))), "no holes")
        close = cp.stored[seqs[-1]]
        self.assertEqual(close["fields"]["last_seq"], seqs[-1] - 1)
        error_classes = {e.get("error_class") for e in events if e["kind"] == "call"}
        self.assertLessEqual({"", "unknown_tool", "abandoned"}, error_classes)

    def test_runtime_vocabulary_matches_the_control_plane_source(self):
        """When the control plane's normaliser is in the tree, every value
        and field key the runtime can send must appear in it."""
        root = Path(os.environ.get("SKQUAD_CONTROL_PLANE_SRC", Path(__file__).resolve().parents[2] / "control-plane"))
        normaliser = root / "internal/httpapi/tool_events_normalise.go"
        domain = root / "internal/domain/tool_events.go"
        if not normaliser.is_file() or not domain.is_file():
            self.skipTest("control-plane tool-events source not in this tree")
        go = normaliser.read_text(encoding="utf-8") + domain.read_text(encoding="utf-8")
        vocabulary = set()
        for fields in list(te.START_FIELDS.values()) + list(te.CALL_FIELDS.values()):
            vocabulary |= set(fields)
        vocabulary |= {"runtime_version", "last_seq", "reason", "normalised", "started_at", "start_seq", "parent_seq",
                       "call_id", "args_bytes", "result_bytes", "duration_ms", "error_class", "origin", "tool", "ok"}
        vocabulary |= set(te.ERROR_CLASSES - {""}) | set(te.CLOSE_REASONS) | set(te.PROCESS_ACTIONS) | set(te.BROWSER_ACTIONS)
        vocabulary |= set(te.ORIGINS) | {te.KIND_OPEN, te.KIND_START, te.KIND_CALL, te.KIND_CLOSE}
        missing = sorted(word for word in vocabulary if f'"{word}"' not in go)
        self.assertEqual(missing, [])
        # The per-tool allowlists match the Go switch (tool names it keys on).
        for tool in te.CALL_FIELDS:
            self.assertIn(f'"{tool}"', go)
        self.assertIn("toolEventsMaxBatch = 200", (root / "internal/httpapi/tool_events.go").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
