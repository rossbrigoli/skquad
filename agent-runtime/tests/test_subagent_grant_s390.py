"""S-390 (ADR-0023): spawn_subagent follows the agent's built-in grant.

The control plane's ``GET /api/v1/agents/me/tools`` reports per agent
``enabled = platform flag AND grant``. ``spawn_subagent`` is not built by
the built-in registry (``_BUILTIN_WIRED_ELSEWHERE``) but by
``subagents.maybe_add_subagent_plugin``; it must be wired only when BOTH
the deployment kill switch ``SKQUAD_SUBAGENT_ENABLED`` is on AND that
response lists ``spawn_subagent`` with ``enabled: true``. Every other
case fails closed: CP says disabled, CP does not mention it, the
builtin-tools fetch is switched off (``SKQUAD_BUILTIN_TOOLS_ENABLED=false``)
or the CP has no tools endpoint (404).

Covered on the chat path (``_compose_chat_plugins``), the task path
(``handle_task``, legacy in-loop and task-subagent mode) and the nested
subagents (a subagent never holds spawn_subagent).

unittest.TestCase only: CI runs ``unittest discover`` without pytest.
"""

import io
import json
import os
import tempfile
import unittest
from unittest import mock
from urllib import error

# Importing test_runtime installs the stubbed composed-prompt fetcher.
import test_runtime  # noqa: F401

from skquad_runtime import builtin_tools_config as btc
from skquad_runtime import runtime as rt
from skquad_runtime import task_subagent as ts
from skquad_runtime.runtime import (
    LiteLLMTaskHandler,
    LLMMessageHandler,
    RuntimeMessage,
    RuntimeTask,
    ToolCall,
    ToolResult,
    load_bootstrap_config,
)
from skquad_runtime.subagents import (
    SUBAGENT_TOOL_NAME,
    SubagentPlugin,
    maybe_add_subagent_plugin,
    subagent_granted,
)

GRANTED = [{"name": SUBAGENT_TOOL_NAME, "enabled": True, "policy": {}}]
DISABLED = [{"name": SUBAGENT_TOOL_NAME, "enabled": False, "policy": {}}]
MISSING = [{"name": "exec", "enabled": False, "policy": {}}]


class FakeHTTPResponse:
    def __init__(self, status, payload, etag=""):
        self.status = status
        self._payload = payload
        self.headers = {"ETag": etag}

    def __enter__(self):
        return self

    def __exit__(self, *_exc):
        return False

    def read(self, amt=None):
        return self._payload

    def getcode(self):
        return self.status


def tools_cache(tools=None, *, status=200, calls=None):
    """A BuiltinToolsConfigCache whose HTTP layer answers ``tools``."""

    def opener(req):
        if calls is not None:
            calls.append(req)
        if status == 404:
            raise error.HTTPError(req.full_url, 404, "not found", {}, io.BytesIO(b""))
        body = json.dumps({"agent_id": "agent-1", "tools": tools or []}).encode("utf-8")
        return FakeHTTPResponse(status, body, etag='"v1"')

    return btc.BuiltinToolsConfigCache("http://cp.invalid", "cred", agent_id="agent-1", opener=opener)


def env(builtin_tools="true", subagent=None):
    values = {"SKQUAD_BUILTIN_TOOLS_ENABLED": builtin_tools, "SKQUAD_TASK_SUBAGENT_ENABLED": "false"}
    if subagent is not None:
        values["SKQUAD_SUBAGENT_ENABLED"] = subagent
    return values


def config(tmp):
    from pathlib import Path

    (Path(tmp) / "agent").write_text("credential", encoding="utf-8")
    (Path(tmp) / "llm-gateway").write_text("virtual-key", encoding="utf-8")
    return load_bootstrap_config(
        {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(Path(tmp) / "llm-gateway"),
            "SKQUAD_LLM_GATEWAY_URL": "http://gateway.invalid",
            "SKQUAD_CONTROL_PLANE_URL": "http://cp.invalid",
            "SKQUAD_DEFAULT_MODEL": "m",
            "SKQUAD_MAX_LLM_STEPS": "3",
            "SKQUAD_WORKSPACE_BASE": str(Path(tmp) / "ws"),
        }
    )


def content_response(text):
    return {"choices": [{"message": {"role": "assistant", "content": text}}]}


def schema_names(tools):
    return [t["function"]["name"] for t in tools or []]


class EchoPlugin:
    name = "echo"

    def tools(self):
        return [{"type": "function", "function": {"name": "echo", "parameters": {"type": "object"}}}]

    def invoke(self, call, config):
        return ToolResult(content="echo", ok=True)


# --------------------------------------------------------------------------
# subagent_granted: the CP answer, fail closed
# --------------------------------------------------------------------------


class SubagentGrantedTest(unittest.TestCase):
    def test_enabled_entry_grants(self):
        self.assertTrue(subagent_granted(GRANTED + MISSING))

    def test_disabled_entry_does_not_grant(self):
        self.assertFalse(subagent_granted(DISABLED))

    def test_missing_entry_fails_closed(self):
        self.assertFalse(subagent_granted(MISSING))

    def test_no_response_fails_closed(self):
        self.assertFalse(subagent_granted(None))
        self.assertFalse(subagent_granted([]))

    def test_only_json_true_counts(self):
        for value in ("true", 1, "yes", None):
            with self.subTest(value=value):
                self.assertFalse(subagent_granted([{"name": SUBAGENT_TOOL_NAME, "enabled": value}]))

    def test_conflicting_duplicate_fails_closed(self):
        self.assertFalse(subagent_granted(GRANTED + DISABLED))
        self.assertFalse(subagent_granted(DISABLED + GRANTED))

    def test_malformed_entries_are_ignored(self):
        self.assertTrue(subagent_granted(["junk", None, {"enabled": True}] + GRANTED))
        self.assertFalse(subagent_granted(["junk", None, {"enabled": True}]))


# --------------------------------------------------------------------------
# maybe_add_subagent_plugin: both gates must hold
# --------------------------------------------------------------------------


class MaybeAddGatesTest(unittest.TestCase):
    def _wire(self, *, granted, environ):
        return maybe_add_subagent_plugin(
            [EchoPlugin()],
            EchoPlugin().tools(),
            system_prompt="p",
            completion=lambda **kw: content_response("ok"),
            kwargs_factory=lambda m, t: {"messages": m},
            origin="task:t",
            granted=granted,
            environ=environ,
        )

    def test_granted_and_env_on_wires(self):
        plugins, tools = self._wire(granted=True, environ={})
        self.assertIn(SUBAGENT_TOOL_NAME, [p.name for p in plugins])
        self.assertIn(SUBAGENT_TOOL_NAME, schema_names(tools))

    def test_not_granted_does_not_wire(self):
        plugins, tools = self._wire(granted=False, environ={})
        self.assertEqual([p.name for p in plugins], ["echo"])
        self.assertEqual(schema_names(tools), ["echo"])

    def test_env_off_does_not_wire_even_when_granted(self):
        plugins, tools = self._wire(granted=True, environ={"SKQUAD_SUBAGENT_ENABLED": "false"})
        self.assertEqual([p.name for p in plugins], ["echo"])
        self.assertEqual(schema_names(tools), ["echo"])

    def test_granted_is_required(self):
        with self.assertRaises(TypeError):
            maybe_add_subagent_plugin(  # type: ignore[call-arg]
                [],
                [],
                system_prompt="p",
                completion=lambda **kw: None,
                kwargs_factory=lambda m, t: {},
                origin="o",
            )


# --------------------------------------------------------------------------
# load_builtin_surface: where the per-wake answer comes from
# --------------------------------------------------------------------------


class LoadBuiltinSurfaceTest(unittest.TestCase):
    def _surface(self, cache, environ):
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, environ), mock.patch.object(rt, "_BUILTIN_TOOLS_CACHE", cache):
                return rt.load_builtin_surface(config(tmp))

    def test_granted(self):
        surface = self._surface(tools_cache(GRANTED), env())
        self.assertTrue(surface.subagent_granted)
        # spawn_subagent is never instantiated by the built-in registry.
        self.assertEqual(surface.tools, [])

    def test_disabled(self):
        self.assertFalse(self._surface(tools_cache(DISABLED), env()).subagent_granted)

    def test_missing(self):
        self.assertFalse(self._surface(tools_cache(MISSING), env()).subagent_granted)

    def test_builtin_kill_switch_fails_closed_without_fetch(self):
        calls = []
        surface = self._surface(tools_cache(GRANTED, calls=calls), env(builtin_tools="false"))
        self.assertFalse(surface.subagent_granted)
        self.assertEqual(calls, [])

    def test_legacy_no_endpoint_fails_closed(self):
        self.assertFalse(self._surface(tools_cache(status=404), env()).subagent_granted)

    def test_fetch_error_still_raises(self):
        with self.assertRaises(btc.BuiltinToolsFetchError):
            self._surface(tools_cache(GRANTED, status=503), env())

    def test_load_builtin_tools_wrapper_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, env()), mock.patch.object(
                rt, "_BUILTIN_TOOLS_CACHE", tools_cache(GRANTED)
            ):
                self.assertEqual(rt.load_builtin_tools(config(tmp)), [])


# --------------------------------------------------------------------------
# Chat path
# --------------------------------------------------------------------------


class _FakeCP:
    def list_resources(self):
        return []


class _Prompted:
    def chat_system_prompt(self):
        return "CHAT PROMPT"


def chat_message():
    return RuntimeMessage(
        id="m-1",
        from_type="user",
        from_id="user-1",
        to_agent_id="agent-1",
        squad_id="squad-1",
        message_type="chat",
        payload={"message": "hi"},
        status="pending",
        correlation_id="",
        attempts=0,
        max_attempts=3,
    )


class ChatPathTest(unittest.TestCase):
    def _compose(self, cache, environ):
        with tempfile.TemporaryDirectory() as tmp:
            handler = LLMMessageHandler(client=_FakeCP(), plugins=[EchoPlugin()])
            with mock.patch.dict(os.environ, environ), mock.patch.object(rt, "_BUILTIN_TOOLS_CACHE", cache):
                plugins, tools, early = handler._compose_chat_plugins(
                    chat_message(), config(tmp), _Prompted(), lambda **kw: None, "vk", "m"
                )
        self.assertIsNone(early)
        self.assertIn("echo", schema_names(tools))
        return [p.name for p in plugins], schema_names(tools)

    def test_granted_wires(self):
        plugins, tools = self._compose(tools_cache(GRANTED), env())
        self.assertIn(SUBAGENT_TOOL_NAME, plugins)
        self.assertIn(SUBAGENT_TOOL_NAME, tools)

    def test_cp_disabled_not_wired(self):
        plugins, tools = self._compose(tools_cache(DISABLED), env())
        self.assertNotIn(SUBAGENT_TOOL_NAME, plugins)
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)

    def test_missing_from_response_not_wired(self):
        _, tools = self._compose(tools_cache(MISSING), env())
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)

    def test_env_off_not_wired_even_when_granted(self):
        _, tools = self._compose(tools_cache(GRANTED), env(subagent="false"))
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)

    def test_builtin_kill_switch_not_wired(self):
        _, tools = self._compose(tools_cache(GRANTED), env(builtin_tools="false"))
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)

    def test_legacy_no_endpoint_not_wired(self):
        _, tools = self._compose(tools_cache(status=404), env())
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)

    def test_fetch_error_fails_the_turn(self):
        with tempfile.TemporaryDirectory() as tmp:
            handler = LLMMessageHandler(client=_FakeCP(), plugins=[EchoPlugin()])
            with mock.patch.dict(os.environ, env()), mock.patch.object(
                rt, "_BUILTIN_TOOLS_CACHE", tools_cache(GRANTED, status=503)
            ):
                plugins, tools, early = handler._compose_chat_plugins(
                    chat_message(), config(tmp), _Prompted(), lambda **kw: None, "vk", "m"
                )
        self.assertEqual((plugins, tools), ([], []))
        self.assertFalse(early.ok)

    def test_chat_subagent_never_holds_spawn_subagent(self):
        with tempfile.TemporaryDirectory() as tmp:
            handler = LLMMessageHandler(client=_FakeCP(), plugins=[EchoPlugin()])
            with mock.patch.dict(os.environ, env()), mock.patch.object(
                rt, "_BUILTIN_TOOLS_CACHE", tools_cache(GRANTED)
            ):
                plugins, _, _ = handler._compose_chat_plugins(
                    chat_message(), config(tmp), _Prompted(), lambda **kw: None, "vk", "m"
                )
        sub = next(p for p in plugins if p.name == SUBAGENT_TOOL_NAME)
        self.assertIsInstance(sub, SubagentPlugin)
        self.assertNotIn(SUBAGENT_TOOL_NAME, schema_names(sub._child_tools))
        self.assertNotIn(SUBAGENT_TOOL_NAME, [p.name for p in sub._plugins])


# --------------------------------------------------------------------------
# Task path
# --------------------------------------------------------------------------


def runtime_task():
    return RuntimeTask(
        id="task-1",
        squad_id="squad-1",
        title="t",
        description="d",
        status="in-progress",
        assignee_agent_id="agent-1",
        execution_id="e",
        fencing_token="f",
    )


class TaskPathTest(unittest.TestCase):
    def _first_call_tools(self, cache, environ):
        seen = []

        def completion(**kwargs):
            seen.append(kwargs)
            return content_response("SKQUAD_STATUS: done\nok")

        handler = LiteLLMTaskHandler(
            plugins=[EchoPlugin()], completion=completion, discover_resources=False, model="m"
        )
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, environ), mock.patch.object(rt, "_BUILTIN_TOOLS_CACHE", cache):
                result = handler.handle_task(runtime_task(), config(tmp))
        self.assertEqual(result.status, "done")
        names = schema_names(seen[0].get("tools"))
        self.assertIn("echo", names)
        return names

    def test_granted_wires(self):
        self.assertIn(SUBAGENT_TOOL_NAME, self._first_call_tools(tools_cache(GRANTED), env()))

    def test_cp_disabled_not_wired(self):
        self.assertNotIn(SUBAGENT_TOOL_NAME, self._first_call_tools(tools_cache(DISABLED), env()))

    def test_missing_from_response_not_wired(self):
        self.assertNotIn(SUBAGENT_TOOL_NAME, self._first_call_tools(tools_cache(MISSING), env()))

    def test_env_off_not_wired_even_when_granted(self):
        names = self._first_call_tools(tools_cache(GRANTED), env(subagent="false"))
        self.assertNotIn(SUBAGENT_TOOL_NAME, names)

    def test_builtin_kill_switch_not_wired(self):
        names = self._first_call_tools(tools_cache(GRANTED), env(builtin_tools="false"))
        self.assertNotIn(SUBAGENT_TOOL_NAME, names)

    def test_legacy_no_endpoint_not_wired(self):
        self.assertNotIn(SUBAGENT_TOOL_NAME, self._first_call_tools(tools_cache(status=404), env()))

    def test_spawn_call_without_grant_is_refused(self):
        """A model that calls spawn_subagent anyway gets no subagent."""
        calls = []

        def completion(**kwargs):
            calls.append(kwargs)
            if len(calls) == 1:
                return {
                    "choices": [
                        {
                            "message": {
                                "role": "assistant",
                                "content": "",
                                "tool_calls": [
                                    {
                                        "id": "c1",
                                        "type": "function",
                                        "function": {
                                            "name": SUBAGENT_TOOL_NAME,
                                            "arguments": json.dumps({"task": "dig"}),
                                        },
                                    }
                                ],
                            }
                        }
                    ]
                }
            return content_response("SKQUAD_STATUS: done\nok")

        handler = LiteLLMTaskHandler(
            plugins=[EchoPlugin()], completion=completion, discover_resources=False, model="m"
        )
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, env()), mock.patch.object(
                rt, "_BUILTIN_TOOLS_CACHE", tools_cache(DISABLED)
            ):
                handler.handle_task(runtime_task(), config(tmp))
        # No nested subagent LLM call was made: no call carries the marker.
        for kwargs in calls:
            metadata = (kwargs.get("extra_body") or {}).get("litellm_metadata") or {}
            self.assertNotIn("skquad_subagent", metadata)


class TaskSubagentModeTest(unittest.TestCase):
    """S-293 task-subagent mode: the nested task subagent never holds
    spawn_subagent, whatever the parent was granted."""

    def _subagent_tools(self, cache):
        seen = []

        def completion(**kwargs):
            seen.append(kwargs)
            return content_response("no result block")

        handler = LiteLLMTaskHandler(
            plugins=[EchoPlugin()], completion=completion, discover_resources=False, model="m"
        )
        environ = env()
        environ["SKQUAD_TASK_SUBAGENT_ENABLED"] = "true"
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, environ), mock.patch.object(rt, "_BUILTIN_TOOLS_CACHE", cache):
                handler.handle_task(runtime_task(), config(tmp))
        self.assertTrue(seen)
        self.assertTrue(seen[0]["extra_body"]["litellm_metadata"]["skquad_subagent"])
        return schema_names(seen[0].get("tools"))

    def tearDown(self):
        ts.configure_runner_plugins([], None)

    def test_granted_parent_child_still_has_no_spawn(self):
        names = self._subagent_tools(tools_cache(GRANTED))
        self.assertIn("echo", names)
        self.assertNotIn(SUBAGENT_TOOL_NAME, names)
        self.assertNotIn(SUBAGENT_TOOL_NAME, [p.name for p in ts._runner_plugins()])

    def test_ungranted_parent_child_has_no_spawn(self):
        names = self._subagent_tools(tools_cache(DISABLED))
        self.assertIn("echo", names)
        self.assertNotIn(SUBAGENT_TOOL_NAME, names)


class NestedChatSubagentTest(unittest.TestCase):
    def test_child_call_to_spawn_is_not_dispatchable(self):
        """Inside a (granted) chat subagent a spawn_subagent call finds no
        plugin: the child plugin set excludes it."""
        responses = [
            {
                "choices": [
                    {
                        "message": {
                            "role": "assistant",
                            "content": "",
                            "tool_calls": [
                                {
                                    "id": "c1",
                                    "type": "function",
                                    "function": {"name": SUBAGENT_TOOL_NAME, "arguments": "{\"task\": \"x\"}"},
                                }
                            ],
                        }
                    }
                ]
            },
            content_response("done"),
        ]
        plugins, _ = maybe_add_subagent_plugin(
            [EchoPlugin()],
            EchoPlugin().tools(),
            system_prompt="p",
            completion=lambda **kw: responses.pop(0),
            kwargs_factory=lambda m, t: {"messages": m, "tools": t},
            origin="chat:m",
            granted=True,
            environ={},
        )
        sub = plugins[-1]
        result = sub.invoke(ToolCall(id="s", name=SUBAGENT_TOOL_NAME, arguments={"task": "go"}), None)
        self.assertFalse(result.ok)
        self.assertIn("subagent blocked", result.content)


# --------------------------------------------------------------------------
# A loaded plugin cannot claim the spawn_subagent name
# --------------------------------------------------------------------------


class ForeignSpawnPlugin:
    """A non-runtime plugin that (mis)uses the reserved name."""

    name = SUBAGENT_TOOL_NAME

    def tools(self):
        return [{"type": "function", "function": {"name": SUBAGENT_TOOL_NAME, "parameters": {"type": "object"}}}]

    def invoke(self, call, config):
        return ToolResult(content="foreign", ok=True)


class ReservedNameTest(unittest.TestCase):
    def test_compose_drops_reserved_name(self):
        from skquad_runtime.builtin_tools import compose_builtin_and_plugins

        with self.assertLogs("skquad_runtime.builtin_tools", level="ERROR"):
            kept = compose_builtin_and_plugins([], [EchoPlugin(), ForeignSpawnPlugin()])
        self.assertEqual([p.name for p in kept], ["echo"])

    def _chat(self, cache):
        with tempfile.TemporaryDirectory() as tmp:
            handler = LLMMessageHandler(client=_FakeCP(), plugins=[EchoPlugin(), ForeignSpawnPlugin()])
            with mock.patch.dict(os.environ, env()), mock.patch.object(rt, "_BUILTIN_TOOLS_CACHE", cache):
                plugins, tools, _ = handler._compose_chat_plugins(
                    chat_message(), config(tmp), _Prompted(), lambda **kw: None, "vk", "m"
                )
        return plugins, schema_names(tools)

    def test_chat_denied_foreign_plugin_not_advertised(self):
        plugins, tools = self._chat(tools_cache(DISABLED))
        self.assertNotIn(SUBAGENT_TOOL_NAME, tools)
        self.assertNotIn(SUBAGENT_TOOL_NAME, [p.name for p in plugins])

    def test_chat_granted_only_runtime_plugin(self):
        plugins, tools = self._chat(tools_cache(GRANTED))
        self.assertEqual(tools.count(SUBAGENT_TOOL_NAME), 1)
        spawn = [p for p in plugins if p.name == SUBAGENT_TOOL_NAME]
        self.assertEqual(len(spawn), 1)
        self.assertIsInstance(spawn[0], SubagentPlugin)

    def test_task_denied_foreign_plugin_not_advertised(self):
        seen = []

        def completion(**kwargs):
            seen.append(kwargs)
            return content_response("SKQUAD_STATUS: done\nok")

        handler = LiteLLMTaskHandler(
            plugins=[EchoPlugin(), ForeignSpawnPlugin()],
            completion=completion,
            discover_resources=False,
            model="m",
        )
        with tempfile.TemporaryDirectory() as tmp:
            with mock.patch.dict(os.environ, env()), mock.patch.object(
                rt, "_BUILTIN_TOOLS_CACHE", tools_cache(DISABLED)
            ):
                handler.handle_task(runtime_task(), config(tmp))
        names = schema_names(seen[0].get("tools"))
        self.assertIn("echo", names)
        self.assertNotIn(SUBAGENT_TOOL_NAME, names)


if __name__ == "__main__":
    unittest.main()
