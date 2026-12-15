"""S-461: the memory_plan tool for a memory tidy-up task.

Covers the task-context parse (fail closed), the tool being offered only
on a tidy-up task, both actions against a fake control plane, the error
paths, and the client call it rides on. Fake tokens only.
"""

from __future__ import annotations

import json
import os
import tempfile
import unittest
import unittest.mock
from pathlib import Path
from urllib import error

os.environ.setdefault("SKQUAD_BUILTIN_TOOLS_ENABLED", "false")

import skquad_runtime.runtime as _rt_module  # noqa: E402
from skquad_runtime.memory_plan import (  # noqa: E402
    MEMORY_PLAN_TOOL_NAME,
    MemoryPlanTool,
    build_memory_plan_tools,
)
from skquad_runtime.prompt_fetch import PromptSource as _PromptSource  # noqa: E402
from skquad_runtime.runtime import (  # noqa: E402
    ControlPlaneClient,
    LiteLLMTaskHandler,
    RuntimeMemoryCompaction,
    RuntimeTask,
    RuntimeTaskContext,
    ToolCall,
    load_bootstrap_config,
    runtime_task_context,
)

FAKE_CRED = "FAKE-AGENT-CRED"
PLAN_ID = "11111111-2222-3333-4444-555555555555"
PLAN_PATH = f"/api/v1/agents/me/memory/compactions/{PLAN_ID}"


class _StubPromptFetcher:
    def fetch(self):
        return _PromptSource(
            "ok",
            '<skquad_platform trust="platform">stub composed prompt</skquad_platform>',
            "0" * 64,
        )


def _stubbed_fetcher_instance(self):
    explicit = getattr(self, "_fetcher", None)
    return explicit if explicit is not None else _StubPromptFetcher()


def config_for(tmp: str):
    Path(tmp, "agent").write_text(FAKE_CRED, encoding="utf-8")
    Path(tmp, "llm-gateway").write_text("virtual-key", encoding="utf-8")
    return load_bootstrap_config(
        {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(Path(tmp) / "llm-gateway"),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway",
            "SKQUAD_CONTROL_PLANE_URL": "http://cp.test",
            "SKQUAD_DEFAULT_MODEL": "model-1",
        }
    )


def compaction(**overrides) -> RuntimeMemoryCompaction:
    values = {"plan_id": PLAN_ID, "batch_size": 100, "max_ops": 500, "max_merge_sources": 20}
    values.update(overrides)
    return RuntimeMemoryCompaction(**values)


class FakeClient:
    """Records memory_plan_request calls and answers from a queue."""

    def __init__(self, *answers):
        self.answers = list(answers)
        self.calls: list[tuple[str, str, object]] = []

    def memory_plan_request(self, method, path, body, timeout):
        self.calls.append((method, path, json.loads(body) if body else None))
        answer = self.answers.pop(0)
        if isinstance(answer, BaseException):
            raise answer
        status, payload = answer
        raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode("utf-8")
        return status, {}, raw


def tool_with(client: FakeClient, **overrides) -> MemoryPlanTool:
    return MemoryPlanTool(compaction(**overrides), client_factory=lambda _config: client)


def call(**arguments) -> ToolCall:
    return ToolCall(id="call-1", name=MEMORY_PLAN_TOOL_NAME, arguments=arguments)


class TaskContextParseTest(unittest.TestCase):
    def test_block_is_parsed(self):
        context = runtime_task_context(
            {
                "task": {"id": "t-1"},
                "memory_compaction": {
                    "plan_id": PLAN_ID,
                    "batch_size": 100,
                    "max_ops": 500,
                    "max_merge_sources": 20,
                },
            }
        )
        self.assertEqual(context.memory_compaction, compaction())

    def test_missing_or_malformed_block_is_none(self):
        for block in (None, "plan", [], {}, {"plan_id": ""}, {"plan_id": "   "}):
            with self.subTest(block=block):
                payload = {"task": {"id": "t-1"}}
                if block is not None:
                    payload["memory_compaction"] = block
                self.assertIsNone(runtime_task_context(payload).memory_compaction)


class OfferTest(unittest.TestCase):
    def test_no_block_no_tool(self):
        self.assertEqual(build_memory_plan_tools(None), [])
        self.assertEqual(build_memory_plan_tools(compaction(plan_id="")), [])

    def test_block_offers_one_tool_with_its_limits(self):
        tools = build_memory_plan_tools(compaction())
        self.assertEqual(len(tools), 1)
        schema = tools[0].tools()[0]["function"]
        self.assertEqual(schema["name"], "memory_plan")
        self.assertIn("at most 500 changes", schema["description"])
        self.assertIn("2 to 20 memories", schema["description"])
        self.assertIn("seq starts at 0", schema["description"])
        self.assertIn("exactly one batch, the last, has final true", schema["description"])
        self.assertIn("a partial plan is better than none", schema["description"])
        self.assertEqual(schema["parameters"]["properties"]["action"]["enum"], ["read", "submit"])
        # No plan id parameter: the model can only touch the plan it was given.
        self.assertNotIn("plan_id", schema["parameters"]["properties"])

    def test_limits_left_out_when_unknown(self):
        schema = build_memory_plan_tools(compaction(max_ops=0, max_merge_sources=0))[0].tools()[0]["function"]
        self.assertNotIn("at most", schema["description"])


class ReadTest(unittest.TestCase):
    def test_reads_a_page_and_points_at_the_next(self):
        client = FakeClient(
            (
                200,
                {
                    "plan_id": PLAN_ID,
                    "offset": 0,
                    "next_offset": 100,
                    "entries": [
                        {
                            "id": "m-1",
                            "content": " Deploys run on Fridays. ",
                            "provenance": "task_completion",
                            "created_at": "2026-12-01T00:00:00Z",
                            "tags": ["ops"],
                        },
                        {"id": "m-2", "content": "The owner prefers short PRs.", "provenance": "user", "created_at": "x"},
                        "not an entry",
                    ],
                },
            )
        )
        result = tool_with(client).invoke(call(action="read"), None)
        self.assertTrue(result.ok)
        self.assertEqual(client.calls, [("GET", f"{PLAN_PATH}/entries?offset=0&limit=100", None)])
        self.assertIn("[memory m-1 | 2026-12-01T00:00:00Z | task_completion | tags: ops]\nDeploys run on Fridays.", result.content)
        self.assertIn("[memory m-2 | x | user]\nThe owner prefers short PRs.", result.content)
        self.assertTrue(result.content.endswith("read again with offset 100."))

    def test_last_page_and_empty_pages(self):
        client = FakeClient(
            (200, {"entries": [{"id": "m-9", "content": "c"}]}),
            (200, {"entries": []}),
            (200, {"entries": "junk"}),
        )
        tool = tool_with(client, batch_size=0)
        self.assertIn('That was the last page. Next, call memory_plan with action "submit"', tool.invoke(call(action="read", offset=200), None).content)
        self.assertEqual(client.calls[0][1], f"{PLAN_PATH}/entries?offset=200")
        self.assertTrue(tool.invoke(call(action="read", offset=300), None).content.startswith('No more memories. Next, call memory_plan with action "submit"'))
        self.assertIn("empty lists and final true", tool.invoke(call(action="read"), None).content)

    def test_bad_offset_never_calls_out(self):
        client = FakeClient()
        for offset in (-1, "abc", True, None, [1]):
            with self.subTest(offset=offset):
                result = tool_with(client).invoke(call(action="read", offset=offset), None)
                self.assertFalse(result.ok)
                self.assertIn("offset must be", result.content)
        self.assertEqual(client.calls, [])


class SubmitTest(unittest.TestCase):
    def test_sends_the_batch_and_asks_for_the_next(self):
        client = FakeClient((200, {"plan_id": PLAN_ID, "status": "planning", "ops": 3, "max_ops": 500, "tokens_before": 900, "tokens_after": 400}))
        result = tool_with(client).invoke(
            call(
                action="submit",
                seq=0,
                drop=[{"id": "m-1", "reason": "duplicate"}],
                merge=[{"ids": ["m-2", "m-3", 7], "content": "Merged.", "reason": "same topic"}],
            ),
            None,
        )
        self.assertTrue(result.ok)
        method, path, body = client.calls[0]
        self.assertEqual((method, path), ("POST", f"{PLAN_PATH}/batches"))
        self.assertEqual(
            body,
            {
                "seq": 0,
                "final": False,
                "drop": [{"id": "m-1", "reason": "duplicate"}],
                "merge": [{"ids": ["m-2", "m-3"], "content": "Merged.", "reason": "same topic"}],
            },
        )
        self.assertIn("Batch 0 saved. The plan holds 3 of at most 500 changes.", result.content)
        self.assertIn("900 tokens before, 400 after", result.content)
        self.assertIn("next batch as seq 1", result.content)
        self.assertIn("Send final now with what you have", result.content)

    def test_final_batch_says_the_plan_is_ready(self):
        client = FakeClient((200, {"status": "ready", "ops": 0, "max_ops": 500}))
        result = tool_with(client).invoke(call(action="submit", seq="2", final=True), None)
        self.assertTrue(result.ok)
        self.assertEqual(client.calls[0][2], {"seq": 2, "final": True, "drop": [], "merge": []})
        self.assertIn("ready for the owner to review", result.content)

    def test_bad_batches_never_call_out(self):
        client = FakeClient()
        cases = [
            ({}, "seq is required"),
            ({"seq": -1}, "seq is required"),
            ({"seq": 0, "drop": "m-1"}, "drop must be"),
            ({"seq": 0, "drop": ["m-1"]}, "drop must be"),
            ({"seq": 0, "merge": {"ids": []}}, "merge must be"),
            ({"seq": 0, "merge": [["m-1", "m-2"]]}, "merge must be"),
        ]
        for args, want in cases:
            with self.subTest(args=args):
                result = tool_with(client).invoke(call(action="submit", **args), None)
                self.assertFalse(result.ok)
                self.assertIn(want, result.content)
        self.assertEqual(client.calls, [])


class ErrorTest(unittest.TestCase):
    def test_unknown_action(self):
        result = tool_with(FakeClient()).invoke(call(action="apply"), None)
        self.assertFalse(result.ok)
        self.assertEqual(result.content, 'memory_plan: action must be "read" or "submit"')

    def test_closed_plan_tells_the_model_to_stop(self):
        for code in ("compaction_closed", "compaction_task_not_running"):
            with self.subTest(code=code):
                client = FakeClient((409, {"error": {"code": code, "message": "no longer taking changes"}}))
                result = tool_with(client).invoke(call(action="read"), None)
                self.assertFalse(result.ok)
                self.assertIn("HTTP 409: no longer taking changes (" + code + ")", result.content)
                self.assertIn("stop and complete the task", result.content)

    def test_invalid_plan_is_reported_so_the_model_can_fix_it(self):
        client = FakeClient((400, {"error": {"code": "invalid_plan", "message": "memory m-x is not one of this agent's memories"}}))
        result = tool_with(client).invoke(call(action="submit", seq=0, drop=[{"id": "m-x", "reason": "r"}]), None)
        self.assertFalse(result.ok)
        self.assertEqual(result.content, "memory_plan: HTTP 400: memory m-x is not one of this agent's memories (invalid_plan)")

    def test_unreadable_answers_and_transport_failures(self):
        cases = [
            ((500, b"<html>oops</html>"), "memory_plan: HTTP 500"),
            ((200, b"[1, 2]"), "memory_plan: HTTP 200"),
            ((200, b"\xff\xfe"), "memory_plan: HTTP 200"),
            ((502, b""), "memory_plan: HTTP 502"),
            (OSError("boom"), "memory_plan: request failed: OSError"),
            (error.URLError("down"), "memory_plan: request failed: URLError"),
        ]
        for answer, want in cases:
            with self.subTest(want=want):
                result = tool_with(FakeClient(answer)).invoke(call(action="read"), None)
                self.assertFalse(result.ok)
                self.assertEqual(result.content, want)

    def test_missing_credential_is_a_tool_error(self):
        def no_client(_config):
            raise RuntimeError("agent credential is not loaded")

        result = MemoryPlanTool(compaction(), client_factory=no_client).invoke(call(action="read"), None)
        self.assertFalse(result.ok)
        self.assertEqual(result.content, "memory_plan: request failed: RuntimeError")


class ClientRequestTest(unittest.TestCase):
    def test_request_carries_the_agent_credential_and_returns_errors(self):
        seen = []

        class Response:
            status = 200
            headers = {"Content-Type": "application/json"}

            def __enter__(self):
                return self

            def __exit__(self, *_):
                return False

            def read(self):
                return b'{"ok": true}'

        def opener(req):
            seen.append(req)
            return Response()

        client = ControlPlaneClient("http://cp.test", "agent-1", FAKE_CRED, opener=opener)
        status, _headers, body = client.memory_plan_request("POST", f"{PLAN_PATH}/batches", b"{}", 5)
        self.assertEqual((status, body), (200, b'{"ok": true}'))
        self.assertEqual(seen[0].full_url, f"http://cp.test{PLAN_PATH}/batches")
        self.assertEqual(seen[0].get_method(), "POST")
        self.assertEqual(seen[0].get_header("Authorization"), f"Bearer {FAKE_CRED}")


class ReminderTest(unittest.TestCase):
    """S-461 (T-59): the tool holds the task open until the plan is sent."""

    def test_reminds_until_the_final_batch_is_accepted(self):
        client = FakeClient(
            (200, {"entries": [{"id": "m-1", "content": "c"}]}),
            (200, {"status": "planning", "ops": 1, "max_ops": 500}),
            (200, {"status": "ready", "ops": 2, "max_ops": 500}),
        )
        tool = tool_with(client)
        self.assertIn('action "submit", seq 0', tool.pending_reminder())
        tool.invoke(call(action="read"), None)
        self.assertIn("seq 0", tool.pending_reminder())
        tool.invoke(call(action="submit", seq=0, drop=[{"id": "m-1", "reason": "r"}]), None)
        self.assertIn("seq 1", tool.pending_reminder())
        tool.invoke(call(action="submit", seq=1, final=True), None)
        self.assertEqual(tool.pending_reminder(), "")

    def test_a_ready_plan_or_a_closed_plan_settles_it(self):
        ready = tool_with(FakeClient((200, {"status": "ready", "ops": 0})))
        ready.invoke(call(action="submit", seq=3), None)
        self.assertEqual(ready.pending_reminder(), "")
        closed = tool_with(FakeClient((409, {"error": {"code": "compaction_closed", "message": "closed"}})))
        closed.invoke(call(action="read"), None)
        self.assertEqual(closed.pending_reminder(), "")

    def test_a_refused_batch_keeps_the_reminder(self):
        tool = tool_with(FakeClient((400, {"error": {"code": "invalid_plan", "message": "bad id"}})))
        tool.invoke(call(action="submit", seq=0, final=True, drop=[{"id": "x", "reason": "r"}]), None)
        self.assertIn("seq 0", tool.pending_reminder())


def _tool_call_reply(name, arguments):
    return {
        "choices": [
            {
                "message": {
                    "content": "",
                    "tool_calls": [
                        {"id": "c-1", "type": "function", "function": {"name": name, "arguments": json.dumps(arguments)}}
                    ],
                }
            }
        ]
    }


def _text_reply(text):
    return {"choices": [{"message": {"content": text}}]}


class TaskPathTest(unittest.TestCase):
    def setUp(self):
        original = _rt_module.PromptedRuntime._fetcher_instance
        _rt_module.PromptedRuntime._fetcher_instance = _stubbed_fetcher_instance
        self.addCleanup(setattr, _rt_module.PromptedRuntime, "_fetcher_instance", original)

    def _tool_names(self, block):
        captured: list = []
        with tempfile.TemporaryDirectory() as tmp:
            config = config_for(tmp)

            def completion(**kwargs):
                captured.append(kwargs)
                return {"choices": [{"message": {"content": "Proposed 0 changes."}}]}

            handler = LiteLLMTaskHandler(completion=completion)
            task = RuntimeTask(
                id="task-1",
                squad_id="squad-1",
                title="Tidy up memory",
                description="",
                status="in-progress",
                assignee_agent_id="agent-1",
            )
            handler.available_task_context = lambda _task, _config: RuntimeTaskContext(
                task=task, resources=[], memory=[], limits={}, memory_compaction=block
            )
            handler.handle_task(task, config)
        return [t["function"]["name"] for t in captured[0].get("tools") or []]

    def test_tidy_up_task_gets_memory_plan(self):
        self.assertEqual(self._tool_names(compaction()).count("memory_plan"), 1)

    def test_other_tasks_do_not(self):
        self.assertNotIn("memory_plan", self._tool_names(None))

    def _run(self, block, replies, client=None, env=None):
        """Run handle_task with scripted model replies; returns
        (result, the messages of each completion call, handler)."""
        seen: list = []
        script = list(replies)
        with tempfile.TemporaryDirectory() as tmp:
            config = config_for(tmp)

            def completion(**kwargs):
                seen.append([dict(m) for m in kwargs["messages"]])
                return script.pop(0) if script else _text_reply("Done.")

            handler = LiteLLMTaskHandler(completion=completion)
            task = RuntimeTask(
                id="task-1", squad_id="squad-1", title="Tidy up memory", description="",
                status="in-progress", assignee_agent_id="agent-1",
            )
            handler.available_task_context = lambda _task, _config: RuntimeTaskContext(
                task=task, resources=[], memory=[], limits={}, memory_compaction=block
            )
            import skquad_runtime.memory_plan as mp

            if client is not None:
                original = mp.build_memory_plan_tools
                mp.build_memory_plan_tools = lambda c: [MemoryPlanTool(c, client_factory=lambda _cfg: client)] if c else []
                self.addCleanup(setattr, mp, "build_memory_plan_tools", original)
            with unittest.mock.patch.dict(os.environ, env or {}):
                result = handler.handle_task(task, config)
        return result, seen, handler

    def test_a_plan_described_but_not_sent_gets_a_reminder_then_is_sent(self):
        client = FakeClient((200, {"status": "ready", "ops": 1, "max_ops": 500}))
        result, seen, _ = self._run(
            compaction(),
            [
                _text_reply("Now submitting the tidy-up plan: 1 drop."),
                _tool_call_reply("memory_plan", {"action": "submit", "seq": 0, "final": True, "drop": [{"id": "m-1", "reason": "noise"}]}),
                _text_reply("Proposed 1 removal."),
            ],
            client=client,
        )
        self.assertEqual(len(seen), 3)
        reminder = seen[1][-1]
        self.assertEqual(reminder["role"], "user")
        self.assertIn("You have not submitted the tidy-up plan yet", reminder["content"])
        self.assertEqual(client.calls[0][2]["final"], True)
        self.assertEqual(result.summary, "Proposed 1 removal.")

    def test_reminders_are_capped(self):
        result, seen, _ = self._run(compaction(), [_text_reply("I will submit."), _text_reply("Submitting."), _text_reply("Really.")], client=FakeClient())
        # The first reply, two reminders, then the task ends.
        self.assertEqual(len(seen), 3)
        self.assertEqual(sum(1 for m in seen[-1] if m["role"] == "user" and "not submitted" in str(m["content"])), 2)
        self.assertEqual(result.summary, "Really.")

    def test_other_tasks_end_on_their_first_text_reply(self):
        _, seen, _ = self._run(None, [_text_reply("All done.")])
        self.assertEqual(len(seen), 1)

    def test_a_tidy_up_gets_more_than_the_default_eight_steps(self):
        reads = [(200, {"entries": [{"id": f"m-{i}", "content": "c"}], "next_offset": i + 1}) for i in range(9)]
        client = FakeClient(*reads, (200, {"status": "ready", "ops": 0}))
        replies = [_tool_call_reply("memory_plan", {"action": "read", "offset": i}) for i in range(9)]
        replies += [_tool_call_reply("memory_plan", {"action": "submit", "seq": 0, "final": True}), _text_reply("Proposed 0 changes.")]
        result, seen, _ = self._run(compaction(), replies, client=client)
        self.assertEqual(len(seen), 11)
        self.assertEqual(result.summary, "Proposed 0 changes.")

    def test_a_tidy_up_skips_the_task_subagent(self):
        calls = []

        def fake_subagent(self_, **kwargs):
            calls.append(kwargs)
            return _rt_module.TaskResult(status="in-review", summary="via subagent")

        original = LiteLLMTaskHandler._handle_task_via_subagent
        LiteLLMTaskHandler._handle_task_via_subagent = fake_subagent
        self.addCleanup(setattr, LiteLLMTaskHandler, "_handle_task_via_subagent", original)
        env = {"SKQUAD_TASK_SUBAGENT_ENABLED": "true"}
        tidy, _, _ = self._run(compaction(), [_tool_call_reply("memory_plan", {"action": "submit", "seq": 0, "final": True}), _text_reply("Proposed 0 changes.")],
                               client=FakeClient((200, {"status": "ready", "ops": 0})), env=env)
        self.assertEqual(calls, [])
        self.assertEqual(tidy.summary, "Proposed 0 changes.")
        other, _, _ = self._run(None, [_text_reply("x")], env=env)
        self.assertEqual(other.summary, "via subagent")
        self.assertEqual(len(calls), 1)


if __name__ == "__main__":
    unittest.main()
