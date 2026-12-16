"""ADR-0024: tool events along the runtime's real paths.

Every terminal path of ``run_task_once`` emits ``open`` and exactly one
``close`` (before complete/block); the scope reaches the task loop, the
task subagent and ``spawn_subagent`` children explicitly; chat sends
nothing; a timed-out handler thread is refused.
"""

from __future__ import annotations

import io
import json
import tempfile
import threading
import time
import unittest
from dataclasses import replace
from pathlib import Path
from unittest import mock
from urllib import error

# Importing test_runtime installs the stubbed composed-prompt fetcher.
from test_runtime import (
    FakeChatClient,
    FakeControlPlaneClient,
    FakeResponse,
    StaticTaskHandler,
    fake_completion,
    fake_multi_tool_completion,
    fake_task,
    fake_tool_completion,
    ready_config,
    s263_config,
    user_msg,
)
from test_task_subagent_wiring_s293 import handle_env, result_block, scripted_completion
from test_tool_events import FakeToolEventsCP, RecordingPlugin

from skquad_runtime import runtime as rt
from skquad_runtime import tool_events as te
from skquad_runtime.prompt_fetch import PromptFetchError
from skquad_runtime.runtime import (
    ControlPlaneClient,
    LiteLLMTaskHandler,
    LLMMessageHandler,
    TaskResult,
    ToolCall,
    ToolResult,
    invoke_plugin_tool,
    run_task_once,
)
from skquad_runtime.subagents import SubagentPlugin


class ToolEventsClient(FakeControlPlaneClient):
    """Fake control plane with the tool-events route and an ordered log."""

    def __init__(self, claimed_task, tool_cp=None):
        super().__init__(claimed_task)
        self.tool_cp = tool_cp or FakeToolEventsCP()
        self.order: list[str] = []
        self.complete_calls: list[dict] = []
        self.start_error: Exception | None = None
        self.complete_errors: list[Exception] = []

    def post_tool_events(self, path, body, timeout):
        events = json.loads(body)["events"]
        for event in events:
            if event["kind"] in ("open", "close"):
                self.order.append(event["kind"] + ":" + event.get("fields", {}).get("reason", ""))
        return self.tool_cp(path, body, timeout)

    def start_task(self, task_id, prompt_sha=None):
        if self.start_error is not None:
            raise self.start_error
        return super().start_task(task_id, prompt_sha)

    def complete_task(self, task, status="in-review", summary="", persist_memory=False, **kwargs):
        self.order.append("complete")
        self.complete_calls.append(dict(kwargs, status=status))
        if self.complete_errors:
            raise self.complete_errors.pop(0)
        return super().complete_task(task, status, summary, persist_memory)

    def block_task(self, task, summary=""):
        self.order.append("block")
        return super().block_task(task, summary)


class _PathsBase(unittest.TestCase):
    def setUp(self):
        flusher = te.ToolEventFlusher(start=False)
        patcher = mock.patch.object(te, "_FLUSHER", flusher)
        patcher.start()
        self.addCleanup(patcher.stop)
        self.addCleanup(te._REGISTRY.clear)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def config(self, **changes):
        return replace(ready_config(self.tmp.name), workspace_enabled=False, **changes)

    def assert_open_and_one_close(self, client, reason):
        kinds = client.tool_cp.kinds()
        self.assertEqual(kinds[0], (0, "open"))
        closes = [seq for seq, kind in kinds if kind == "close"]
        self.assertEqual(len(closes), 1, kinds)
        close = client.tool_cp.stored[closes[0]]
        self.assertEqual(close["fields"]["reason"], reason)
        self.assertEqual(close["fields"]["last_seq"], closes[0] - 1)
        self.assertIsNone(te.recorder_for(client.claimed_task.execution_id), "released")
        return close


class TerminalPathsTest(_PathsBase):
    def test_complete(self):
        client = ToolEventsClient(fake_task("task-1"))
        run_task_once(self.config(), StaticTaskHandler(TaskResult(status="done", summary="ok")), client)
        self.assert_open_and_one_close(client, "complete")
        self.assertEqual(client.order, ["open:", "close:complete", "complete"])

    def test_blocked_result(self):
        client = ToolEventsClient(fake_task("task-1"))
        run_task_once(self.config(), StaticTaskHandler(TaskResult(status="blocked", summary="stuck")), client)
        self.assert_open_and_one_close(client, "blocked")
        self.assertEqual(client.order, ["open:", "close:blocked", "block"])

    def test_prompt_fetch_failure(self):
        class FailingPrompt:
            def __init__(self, _config):
                pass

            @property
            def prompt_sha(self):
                raise PromptFetchError("composed prompt unavailable")

        client = ToolEventsClient(fake_task("task-1"))
        with mock.patch.object(rt, "PromptedRuntime", FailingPrompt):
            run_task_once(self.config(), StaticTaskHandler(TaskResult(status="done")), client)
        self.assert_open_and_one_close(client, "error")
        self.assertEqual(client.order, ["open:", "close:error", "block"])
        self.assertEqual(client.started, [])

    def test_disk_full(self):
        client = ToolEventsClient(fake_task("task-1"))
        config = replace(ready_config(self.tmp.name), workspace_base=str(Path(self.tmp.name) / "pvc"), min_free_bytes=1000)
        with mock.patch("skquad_runtime.runtime.check_free_space", return_value=(False, 10)):
            run_task_once(config, StaticTaskHandler(TaskResult(status="done")), client)
        self.assert_open_and_one_close(client, "disk_full")
        self.assertEqual(client.order, ["open:", "close:disk_full", "block"])

    def test_start_task_raising(self):
        client = ToolEventsClient(fake_task("task-1"))
        client.start_error = RuntimeError("control-plane request failed: 503")
        with self.assertRaises(RuntimeError):
            run_task_once(self.config(), StaticTaskHandler(TaskResult(status="done")), client)
        self.assert_open_and_one_close(client, "error")

    def test_handler_error(self):
        class Boom:
            def handle_task(self, _task, _config):
                raise ValueError("handler exploded")

        client = ToolEventsClient(fake_task("task-1"))
        run_task_once(self.config(), Boom(), client)
        self.assert_open_and_one_close(client, "error")
        self.assertEqual(client.order[-1], "block")

    def test_invalid_handler_status(self):
        client = ToolEventsClient(fake_task("task-1"))
        run_task_once(self.config(), StaticTaskHandler(TaskResult(status="weird")), client)
        self.assert_open_and_one_close(client, "error")

    def test_self_approval_retry_closes_once(self):
        client = ToolEventsClient(fake_task("task-1"))
        client.complete_errors = [RuntimeError("control-plane request failed: 409")]
        result = TaskResult(status="done", summary="ok", review_needed=False, justification="tests pass")
        run_task_once(self.config(), StaticTaskHandler(result), client)
        self.assert_open_and_one_close(client, "complete")
        self.assertEqual(client.order, ["open:", "close:complete", "complete", "complete"])
        self.assertTrue(client.complete_calls[1]["review_needed"])

    def test_timeout_refuses_the_orphan(self):
        plugin = RecordingPlugin("read")
        orphan = {"done": threading.Event(), "late": None}

        class SlowHandler:
            def handle_task(self, task, config):
                scope = te.scope_for(task.execution_id)
                token = scope.begin(ToolCall(id="c1", name="read", arguments={"path": "slow"}), plugin)
                time.sleep(0.4)  # the timeout fires here
                scope.end(token, ToolResult(content="late result"))
                orphan["late"] = invoke_plugin_tool(
                    ToolCall(id="c2", name="read", arguments={"path": "after"}), config, [plugin], events=scope
                )
                orphan["done"].set()
                return TaskResult(status="done")

        client = ToolEventsClient(fake_task("task-1"))
        run_task_once(self.config(task_timeout_seconds=0.1), SlowHandler(), client)
        sent_at_return = len(client.tool_cp.bodies)
        self.assertTrue(orphan["done"].wait(5))
        close = self.assert_open_and_one_close(client, "timeout")
        abandoned = client.tool_cp.stored[1]
        self.assertEqual((abandoned["kind"], abandoned["error_class"], abandoned["ok"]), ("call", "abandoned", False))
        self.assertEqual(close["seq"], 2)
        self.assertFalse(orphan["late"].ok)
        self.assertEqual(orphan["late"].content, te.REFUSED_ENDED)
        self.assertEqual(plugin.calls, [], "the orphan's tool never ran")
        self.assertEqual(len(client.tool_cp.bodies), sent_at_return, "nothing sent for the orphan")

    def test_old_control_plane_turns_recording_off_and_tasks_run(self):
        tool_cp = FakeToolEventsCP()
        tool_cp.script = [(404, {}, b"404 page not found\n")]
        client = ToolEventsClient(fake_task("task-1"), tool_cp)
        plugin = RecordingPlugin("exec")

        class ExecHandler:
            def handle_task(self, task, config):
                scope = te.scope_for(task.execution_id)
                result = invoke_plugin_tool(
                    ToolCall(id="c", name="exec", arguments={"command": "ls"}), config, [plugin], events=scope
                )
                return TaskResult(status="done" if result.ok else "blocked", summary=result.content)

        run_task_once(self.config(), ExecHandler(), client)
        self.assertEqual(len(plugin.calls), 1, "recording off is not a D4a failure")
        self.assertEqual(client.completed, [("task-1", "done")])
        self.assertEqual(len(client.tool_cp.bodies), 1)

    def test_clients_without_the_route_record_nothing(self):
        client = FakeControlPlaneClient(fake_task("task-1"))
        run_task_once(self.config(), StaticTaskHandler(TaskResult(status="done")), client)
        self.assertEqual(client.completed, [("task-1", "done")])
        self.assertIsNone(te.recorder_for("exec-task-1"))

    def test_task_without_execution_records_nothing(self):
        task = replace(fake_task("task-1"), execution_id="")
        client = ToolEventsClient(task)
        run_task_once(self.config(), StaticTaskHandler(TaskResult(status="done")), client)
        self.assertEqual(client.tool_cp.bodies, [])


class ScopeThreadingTest(_PathsBase):
    def _recorder(self, task):
        cp = FakeToolEventsCP()
        recorder = te.ToolEventRecorder(
            task_id=task.id, execution_id=task.execution_id, fencing_token=task.fencing_token, transport=cp
        )
        te.register(recorder)
        recorder.open()
        return recorder, cp

    def test_task_loop_records_every_tool_call(self):
        task = fake_task("task-1")
        recorder, cp = self._recorder(task)
        read, exec_plugin = RecordingPlugin("read"), RecordingPlugin("exec")
        steps = []

        def completion(**kwargs):
            steps.append(kwargs)
            if len(steps) == 1:
                return fake_multi_tool_completion(
                    [("m1", "read", {"path": "a.txt"}), ("m2", "exec", {"command": "make test"}), ("m3", "nope", {})]
                )
            return fake_completion("SKQUAD_STATUS: done\nfinished")

        handler = LiteLLMTaskHandler(plugins=[read, exec_plugin], completion=completion, discover_resources=False)
        result = handler.handle_task(task, s263_config(self.tmp.name))
        recorder.close("complete")

        self.assertEqual(result.status, "done")
        self.assertEqual(len(exec_plugin.calls), 1)
        stored = cp.stored
        self.assertEqual([stored[s]["kind"] for s in sorted(stored)], ["open", "call", "start", "call", "call", "close"])
        self.assertEqual(stored[1]["tool"], "read")
        self.assertEqual(stored[1]["fields"], {"path": "a.txt", "bytes": 8})
        self.assertEqual((stored[2]["tool"], stored[3]["start_seq"]), ("exec", 2))
        self.assertEqual(stored[3]["fields"]["argv0"], "make")
        self.assertEqual(stored[4]["error_class"], "unknown_tool")
        self.assertTrue(all(stored[s].get("origin", "task") == "task" for s in stored))

    def test_task_subagent_children_carry_their_origin(self):
        task = fake_task("task-1")
        recorder, cp = self._recorder(task)
        read = RecordingPlugin("read")
        completion = scripted_completion(
            [
                fake_tool_completion("m1", "read", {"path": "notes.md"}),
                fake_completion(result_block()),
            ]
        )
        handler = LiteLLMTaskHandler(plugins=[read], completion=completion, discover_resources=False)
        with mock.patch.dict("os.environ", handle_env(), clear=False):
            handler.handle_task(task, s263_config(self.tmp.name))
        recorder.close("complete")
        self.assertEqual(len(read.calls), 1)
        self.assertEqual(cp.stored[1]["origin"], "task_subagent")
        self.assertNotIn("parent_seq", cp.stored[1])

    def test_spawn_subagent_children_point_at_their_parent(self):
        task = fake_task("task-1")
        recorder, cp = self._recorder(task)
        read = RecordingPlugin("read")
        turns = []

        def completion(**kwargs):
            turns.append(kwargs)
            if len(turns) == 1:
                return fake_tool_completion("m1", "read", {"path": "deep/file.txt"})
            return fake_completion("found it")

        spawn = SubagentPlugin(
            system_prompt="sys",
            completion=completion,
            plugins=[read],
            kwargs_factory=lambda _messages, _tools: {},
            origin="task:task-1",
        )
        scope = te.scope_for(task.execution_id)
        invoke_plugin_tool(ToolCall(id="s", name="spawn_subagent", arguments={"task": "look"}), None, [spawn, read], events=scope)
        invoke_plugin_tool(ToolCall(id="r", name="read", arguments={"path": "x"}), None, [spawn, read], events=scope)
        recorder.close("complete")
        stored = cp.stored
        self.assertEqual(stored[1]["tool"], "spawn_subagent")
        self.assertEqual(stored[1]["origin"], "task")
        self.assertEqual((stored[2]["origin"], stored[2]["parent_seq"]), ("spawn_subagent", 1))
        self.assertEqual(stored[3]["origin"], "task")
        self.assertNotIn("parent_seq", stored[3])
        # Chat keeps using invoke(): no events, same answer.
        self.assertTrue(spawn.invoke(ToolCall(id="s2", name="spawn_subagent", arguments={"task": "again"}), None).ok)

    def test_chat_sends_nothing(self):
        task = fake_task("task-1")
        recorder, cp = self._recorder(task)
        before = len(cp.bodies)
        plugin = RecordingPlugin("exec")
        calls = []

        def completion(**kwargs):
            calls.append(kwargs)
            if len(calls) == 1:
                return fake_tool_completion("m1", "exec", {"command": "ls"})
            return {"choices": [{"message": {"content": "done"}}]}

        client = FakeChatClient(claimed_task=None, messages=[])
        handler = LLMMessageHandler(completion=completion, client=client, plugins=[plugin])
        result = handler.handle_message(user_msg("m-1", "run ls"), s263_config(self.tmp.name))
        self.assertTrue(result.ok)
        self.assertEqual(len(plugin.calls), 1, "chat exec is neither recorded nor gated")
        self.assertEqual(len(cp.bodies), before)
        self.assertEqual(recorder.pending, 0)
        tool_calls = client.replies[-1][3]["tool_calls"]
        self.assertNotIn("audit", json.dumps(tool_calls))


class RawHelperTest(unittest.TestCase):
    def test_returns_status_headers_and_body_and_passes_the_timeout(self):
        seen = []

        def opener(req, timeout=None):
            seen.append((req, timeout))
            return FakeResponse(200, b'{"stored":[0]}')

        client = ControlPlaneClient("http://cp", "agent-1", "credential", opener=opener)
        status, _headers, body = client.post_tool_events("/api/v1/agents/me/tasks/t/tool-events", b'{"v":1}', 5.0)
        self.assertEqual((status, body), (200, b'{"stored":[0]}'))
        req, timeout = seen[0]
        self.assertEqual(timeout, 5.0)
        self.assertEqual(req.get_method(), "POST")
        self.assertEqual(req.full_url, "http://cp/api/v1/agents/me/tasks/t/tool-events")
        self.assertEqual(req.headers["Content-type"], "application/json")

    def test_http_errors_are_answers_not_exceptions(self):
        def opener(req):
            raise error.HTTPError(req.full_url, 404, "Not Found", {"Content-Type": "text/plain"}, io.BytesIO(b"404 page not found"))

        client = ControlPlaneClient("http://cp", "agent-1", "credential", opener=opener)
        status, headers, body = client.post_tool_events("/x", b"{}", 5.0)
        self.assertEqual((status, body), (404, b"404 page not found"))
        self.assertEqual(headers["Content-Type"], "text/plain")

    def test_an_error_body_cut_short_raises(self):
        # A JSON 404 whose body cannot be read must not pass for an older
        # control plane's plain-text one: it is a network error.
        from http.client import IncompleteRead

        class Truncated(io.BytesIO):
            def read(self, *_args):
                raise IncompleteRead(b'{"error":{"co', 40)

        def opener(req):
            raise error.HTTPError(req.full_url, 404, "Not Found", {"Content-Type": "application/json"}, Truncated())

        client = ControlPlaneClient("http://cp", "agent-1", "credential", opener=opener)
        with self.assertRaises(IncompleteRead):
            client.post_tool_events("/x", b"{}", 5.0)

    def test_network_errors_raise(self):
        def opener(req):
            raise error.URLError("connection refused")

        client = ControlPlaneClient("http://cp", "agent-1", "credential", opener=opener)
        with self.assertRaises(OSError):
            client.post_tool_events("/x", b"{}", 5.0)


class ExecProcessAuditTest(unittest.TestCase):
    def test_exec_and_process_report_audit_details(self):
        from skquad_runtime.builtin_tools import BuiltinToolContext, ExecTool, ProcessTool

        with tempfile.TemporaryDirectory() as tmp:
            context = BuiltinToolContext(workspace_dir=tmp, control_plane_url="", agent_credential="")
            exec_tool = ExecTool({}, context)
            ok = exec_tool.invoke(ToolCall(id="1", name="exec", arguments={"command": "exit 3"}), None)
            self.assertEqual(ok.details["audit"], {"argv0": "exit", "background": False, "cmd_bytes": 6, "tier": "low", "exit_code": 3})
            denied = exec_tool.invoke(ToolCall(id="2", name="exec", arguments={"command": "shutdown now"}), None)
            self.assertTrue(denied.details["audit"]["denied"])
            slow = ExecTool({"timeoutSeconds": 0.2}, context).invoke(
                ToolCall(id="3", name="exec", arguments={"command": "sleep 2"}), None
            )
            self.assertTrue(slow.details["audit"]["timed_out"])
            listed = ProcessTool({}, context).invoke(ToolCall(id="4", name="process", arguments={"action": "list"}), None)
            self.assertEqual(listed.details["audit"], {"action": "list", "data_bytes": 0})
            self.assertNotIn("exit 3", json.dumps(ok.details))


if __name__ == "__main__":
    unittest.main()
