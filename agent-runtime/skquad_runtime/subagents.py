"""S-160: subagents.

``spawn_subagent`` runs a nested agent loop that INHERITS the parent's
model, grants (tool/plugin set), configuration and composed system
prompt, but starts from an EMPTY context. Only the subagent's final
answer is returned into the parent's context as the tool result, so
long exploration, big tool outputs, and multi-step digging do not burn
the parent's context window.

Guarantees:
- Same model / gateway / virtual key / metering identity as the parent
  (calls carry ``skquad_subagent: true`` in the gateway metadata).
- Same grants: the subagent can only call tools the parent could call.
- Same system prompt: the composed four-tier prompt, byte-identical.
- No recursion: the subagent's tool list excludes ``spawn_subagent``.
- Bounded: ``SKQUAD_SUBAGENT_MAX_TURNS`` (default 12) LLM turns.
- Kill switch: ``SKQUAD_SUBAGENT_ENABLED=false`` removes the tool.
- S-390 (ADR-0023): the tool is wired only when the kill switch is on
  AND the wake's ``GET /api/v1/agents/me/tools`` response lists
  ``spawn_subagent`` with ``enabled: true`` (platform flag AND the
  agent's Subagents grant). Anything else fails closed — see
  :func:`subagent_granted`.
"""

from __future__ import annotations

import os
from typing import Callable, Mapping, Sequence

SUBAGENT_TOOL_NAME = "spawn_subagent"
DEFAULT_SUBAGENT_MAX_TURNS = 12
ENV_SUBAGENT_ENABLED = "SKQUAD_SUBAGENT_ENABLED"
ENV_SUBAGENT_MAX_TURNS = "SKQUAD_SUBAGENT_MAX_TURNS"

# S-163 transparency caps: keep the captured thread small enough to
# ride the chat message payload without unbounded growth.
SUBAGENT_THREAD_ITEM_MAX_CHARS = 2000
SUBAGENT_THREAD_TOTAL_MAX_CHARS = 24000

# kwargs_factory(messages, child_tools) -> completion kwargs. The parent
# supplies this so the subagent's LLM calls carry exactly the parent's
# gateway/auth/metering shape; the runtime adds the subagent marker.
KwargsFactory = Callable[[list, list], dict]


def subagents_enabled(environ: Mapping[str, str] | None = None) -> bool:
    env = os.environ if environ is None else environ
    raw = env.get(ENV_SUBAGENT_ENABLED, "true").strip().lower()
    return raw not in {"0", "false", "no", "off"}


def subagent_granted(fetched_tools: Sequence[object] | None) -> bool:
    """S-390: does the control plane grant ``spawn_subagent`` this wake?

    ``fetched_tools`` is the ``tools`` list of a successful
    ``GET /api/v1/agents/me/tools`` fetch, or ``None`` when there is no
    such response (builtin-tools kill switch off, or a control plane
    without the endpoint).

    Fail closed: True only when at least one entry is named
    ``spawn_subagent`` and every such entry says ``enabled: true`` (a JSON
    boolean, not a truthy string). No response, a response that does not
    mention the tool, a malformed entry or a conflicting duplicate all
    mean "not granted". Every control plane since S-232 (migration 0042)
    lists ``spawn_subagent`` — enabled by default — so a pre-S-390 control
    plane keeps today's behaviour; only one that does not know the tool
    at all loses it, and the runtime then must not guess.
    """
    if not fetched_tools:
        return False
    seen = False
    for entry in fetched_tools:
        if not isinstance(entry, Mapping) or entry.get("name") != SUBAGENT_TOOL_NAME:
            continue
        if entry.get("enabled") is not True:
            return False
        seen = True
    return seen


def subagent_max_turns(environ: Mapping[str, str] | None = None) -> int:
    env = os.environ if environ is None else environ
    raw = env.get(ENV_SUBAGENT_MAX_TURNS, "").strip()
    if not raw:
        return DEFAULT_SUBAGENT_MAX_TURNS
    try:
        return max(1, int(raw))
    except ValueError:
        return DEFAULT_SUBAGENT_MAX_TURNS


def _tool_schema_name(schema: object) -> str:
    if isinstance(schema, Mapping):
        fn = schema.get("function")
        if isinstance(fn, Mapping):
            return str(fn.get("name") or "")
        return str(schema.get("name") or "")
    return ""


class SubagentPlugin:
    """The parent-side machinery for one spawn_subagent capability.

    All parent context (system prompt, completion callable, sibling tool
    list, kwargs factory) is captured at wake time so the subagent
    inherits it exactly.
    """

    name = SUBAGENT_TOOL_NAME

    def __init__(
        self,
        *,
        system_prompt: str,
        completion: Callable[..., object],
        plugins: Sequence[object],
        kwargs_factory: KwargsFactory,
        origin: str,
        max_turns: int | None = None,
    ) -> None:
        self._system_prompt = system_prompt
        self._completion = completion
        self._plugins = list(plugins)
        self._kwargs_factory = kwargs_factory
        self._origin = origin
        self._max_turns = max_turns if max_turns is not None else subagent_max_turns()
        # Child toolset: the parent's tools minus spawn_subagent itself —
        # subagents must not recurse.
        self._child_tools = [
            schema
            for schema in _all_tool_schemas(self._plugins)
            if _tool_schema_name(schema) != SUBAGENT_TOOL_NAME
        ]

    def tools(self) -> list[Mapping[str, object]]:
        return [
            {
                "type": "function",
                "function": {
                    "name": SUBAGENT_TOOL_NAME,
                    "description": (
                        "Delegate a self-contained sub-task to a fresh subagent. The subagent "
                        "inherits your model, grants, configuration and system prompt but starts "
                        "with an EMPTY context, so heavy exploration does not fill your context "
                        "window. Give it complete, standalone instructions; only its final "
                        "answer returns to you."
                    ),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "task": {
                                "type": "string",
                                "description": (
                                    "Self-contained instructions for the subagent, including "
                                    "everything it needs (no access to this conversation)."
                                ),
                            }
                        },
                        "required": ["task"],
                    },
                },
            }
        ]

    def invoke(self, call: object, config: object) -> object:
        return self._run(call, config, None)

    def invoke_with_events(self, call: object, config: object, events: object) -> object:
        """ADR-0024: the task path's entry; ``events`` is the scope for
        this spawn_subagent call's children (origin ``spawn_subagent``,
        ``parent_seq`` = this call's seq). Chat uses ``invoke``."""
        return self._run(call, config, events)

    def _run(self, call: object, config: object, events: object) -> object:
        # Late import: runtime.py owns the loop helpers and imports this
        # module lazily; a module-level cycle would break package import.
        from .runtime import (
            ToolResult,
            assistant_message,
            first_message,
            invoke_plugin_tool,
            message_value,
            parse_tool_calls,
            wrap_untrusted,
        )
        from .tool_events import chat_tool_arguments, chat_tool_text
        from .workspace import resolve_workspace_base

        arguments = getattr(call, "arguments", None)
        task_text = str((arguments or {}).get("task") or "").strip()
        if not task_text:
            return ToolResult(content="spawn_subagent requires a non-empty 'task' argument", ok=False)

        # S-163: capture the subagent thread for UI transparency. The
        # thread stores display-friendly entries (no trust wrappers) —
        # the loop's own `messages` remain the authoritative context.
        # S-418: it rides in the chat reply's tool_calls log, so text is
        # credential-redacted and tool arguments are the ADR-0024
        # call-event fields, never the raw arguments.
        workspace_dir = str(resolve_workspace_base(getattr(config, "workspace_base", None)))
        thread: list[dict[str, object]] = [
            {"role": "user", "content": _trim(chat_tool_text(task_text), SUBAGENT_THREAD_ITEM_MAX_CHARS)}
        ]
        steps: list[str] = []
        turns = 0

        def details() -> dict[str, object]:
            return {"subagent": {"thread": _cap_thread(thread), "turns": turns, "steps": steps}}

        messages: list[dict[str, object]] = [
            {"role": "system", "content": self._system_prompt},
            {
                "role": "user",
                "content": wrap_untrusted(task_text, "subagent_task", origin=self._origin),
            },
        ]
        last_content = ""
        for _ in range(self._max_turns):
            turns += 1
            kwargs = self._kwargs_factory(messages, self._child_tools)
            _mark_subagent_metadata(kwargs)
            try:
                response = self._completion(**kwargs)
            except Exception as exc:  # noqa: BLE001 — surfaced as a failed tool result
                return ToolResult(
                    content=f"subagent LLM call failed: {exc}", ok=False, details=details()
                )
            message = first_message(response)
            content = str(message_value(message, "content") or "")
            calls = parse_tool_calls(message)
            if not calls:
                return ToolResult(
                    content=content or "(subagent finished without a final answer)",
                    ok=True,
                    details=details(),
                )
            messages.append(assistant_message(content, calls))
            thread.append(
                {
                    "role": "assistant",
                    "content": _trim(chat_tool_text(content), SUBAGENT_THREAD_ITEM_MAX_CHARS),
                    "tool_calls": [
                        {"name": c.name, "arguments": chat_tool_arguments(c.name, c.arguments, None, workspace_dir)}
                        for c in calls
                    ],
                }
            )
            for child_call in calls:
                child_result = invoke_plugin_tool(child_call, config, self._plugins, events=events)
                thread.append(
                    {
                        "role": "tool",
                        "name": child_call.name,
                        "ok": child_result.ok,
                        "content": _trim(chat_tool_text(child_result.content), SUBAGENT_THREAD_ITEM_MAX_CHARS),
                    }
                )
                steps.append(child_call.name)
                if not child_result.ok:
                    return ToolResult(
                        content=f"subagent blocked: {child_result.content}", ok=False, details=details()
                    )
                messages.append(
                    {
                        "role": "tool",
                        "tool_call_id": child_call.id,
                        "name": child_call.name,
                        "content": wrap_untrusted(
                            child_result.content, "tool_result", tool=child_call.name, subagent="true"
                        ),
                    }
                )
            last_content = content
        return ToolResult(
            content=(last_content + "\n[subagent stopped: max turns reached]").strip(),
            ok=True,
            details=details(),
        )


def _trim(value: str, limit: int) -> str:
    if len(value) <= limit:
        return value
    return value[: limit - 1] + "…"


def _cap_thread(thread: list[dict[str, object]]) -> list[dict[str, object]]:
    """Bound total thread size: keep the task entry (index 0) plus as
    many of the NEWEST entries as fit, with a drop-marker for the rest."""
    if sum(len(str(e)) for e in thread) <= SUBAGENT_THREAD_TOTAL_MAX_CHARS:
        return thread
    budget = SUBAGENT_THREAD_TOTAL_MAX_CHARS - len(str(thread[0]))
    kept_reversed: list[dict[str, object]] = []
    for entry in reversed(thread[1:]):
        size = len(str(entry))
        if kept_reversed and budget - size < 0:
            break
        kept_reversed.append(entry)
        budget -= size
    dropped = (len(thread) - 1) - len(kept_reversed)
    out: list[dict[str, object]] = [thread[0]]
    if dropped:
        out.append({"role": "notice", "content": f"[{dropped} earlier thread entries dropped]"})
    out.extend(reversed(kept_reversed))
    return out


def _all_tool_schemas(plugins: Sequence[object]) -> list[Mapping[str, object]]:
    schemas: list[Mapping[str, object]] = []
    for plugin in plugins:
        try:
            schemas.extend(plugin.tools())  # type: ignore[attr-defined]
        except Exception:  # noqa: BLE001 — a broken plugin must not crash the picker
            continue
    return schemas


def _mark_subagent_metadata(kwargs: dict) -> None:
    """Tag gateway metadata so subagent spend is attributable (S-160)."""
    extra_body = kwargs.get("extra_body")
    if not isinstance(extra_body, dict):
        extra_body = {}
        kwargs["extra_body"] = extra_body
    metadata = extra_body.get("litellm_metadata")
    if not isinstance(metadata, dict):
        metadata = {}
        extra_body["litellm_metadata"] = metadata
    metadata["skquad_subagent"] = True


def maybe_add_subagent_plugin(
    plugins: list,
    tools: list,
    *,
    system_prompt: str,
    completion: Callable[..., object],
    kwargs_factory: KwargsFactory,
    origin: str,
    granted: bool,
    environ: Mapping[str, str] | None = None,
) -> tuple[list, list]:
    """Return (plugins, tools) with the spawn_subagent capability added
    when enabled. The plugin is appended LAST so it never displaces a
    granted tool of the same iteration order.

    S-390: two gates, both must hold — the deployment kill switch
    (``SKQUAD_SUBAGENT_ENABLED``, unchanged semantics) and ``granted``,
    the control plane's per-agent answer for this wake (see
    :func:`subagent_granted`). ``granted`` is keyword-only and has no
    default on purpose: a new call site must decide, never inherit a
    fail-open default."""
    if not granted or not subagents_enabled(environ):
        return plugins, tools
    plugin = SubagentPlugin(
        system_prompt=system_prompt,
        completion=completion,
        plugins=[p for p in plugins if getattr(p, "name", None) != SUBAGENT_TOOL_NAME],
        kwargs_factory=kwargs_factory,
        origin=origin,
    )
    return [*plugins, plugin], [*tools, *plugin.tools()]
