"""S-461: the ``memory_plan`` tool for a memory tidy-up task.

The owner asks for a tidy-up; the control plane opens a plan and gives
the agent a task whose context carries a ``memory_compaction`` block
(``plan_id`` and limits). Only then does the runtime offer this tool, and
only for that task: it is not a grantable built-in (ADR-0023 addendum,
"task-protocol tools"). The plan id comes from the task context, never
from the model, so the model can only read and write the plan it was
given.

Two actions:

* ``read`` pages through the agent's memories
  (``GET /api/v1/agents/me/memory/compactions/{plan}/entries``).
* ``submit`` sends one numbered batch of drops and merges
  (``POST .../batches``). Batches are idempotent by ``seq``: resending
  the same batch is harmless, and a different body under a used ``seq``
  is refused.

Nothing changes in memory until the owner applies the plan; the
control plane checks every op again then. Errors come back as tool
results, never exceptions, built from status codes and the control
plane's own error messages; the credential is never logged.
"""

from __future__ import annotations

import json
from typing import Callable, Mapping
from urllib import error
from urllib.parse import quote

from .runtime import BootstrapConfig, ControlPlaneClient, RuntimeMemoryCompaction, ToolCall, ToolResult

MEMORY_PLAN_TOOL_NAME = "memory_plan"

# One protocol call; the control plane answers fast (no embedding here).
MEMORY_PLAN_TIMEOUT_SECONDS = 30.0

# Error codes after which another call cannot succeed: the model should
# stop and finish the task.
_TERMINAL_CODES = frozenset({"compaction_closed", "compaction_task_not_running"})

ClientFactory = Callable[[BootstrapConfig], ControlPlaneClient]


class MemoryPlanTool:
    """Read memories and submit a tidy-up plan, for one plan only."""

    name = MEMORY_PLAN_TOOL_NAME

    def __init__(
        self,
        compaction: RuntimeMemoryCompaction,
        client_factory: ClientFactory = ControlPlaneClient.from_bootstrap,
    ) -> None:
        self.compaction = compaction
        self._client_factory = client_factory
        # S-461: the plan is settled once the final batch is accepted, or
        # once the control plane says the plan is closed; until then the
        # task loop reminds the model to submit (pending_reminder).
        self._settled = False
        self._next_seq = 0

    def pending_reminder(self) -> str:
        """What the model still owes before the task may end, or ""."""
        if self._settled:
            return ""
        return (
            "You have not submitted the tidy-up plan yet, so nothing has been saved. "
            f'Call memory_plan now with action "submit", seq {self._next_seq}, your drop and '
            "merge lists, and final set to true. If nothing is worth changing, submit "
            "empty lists with final true. Do not describe the plan in text: send it "
            "with the tool."
        )

    def tools(self) -> list[Mapping[str, object]]:
        limits = []
        if self.compaction.max_ops > 0:
            limits.append(f"A plan holds at most {self.compaction.max_ops} changes in all.")
        if self.compaction.max_merge_sources > 0:
            limits.append(f"A merge joins 2 to {self.compaction.max_merge_sources} memories.")
        return [
            {
                "type": "function",
                "function": {
                    "name": MEMORY_PLAN_TOOL_NAME,
                    "description": (
                        "Tidy up your long-term memory for this task. "
                        'action "read" returns your memories a page at a time, '
                        'from offset (start at 0, then use the next offset it gives). '
                        'action "submit" sends one batch of the plan: drop lists '
                        "memories to remove, merge lists groups of memories to "
                        "replace with one shorter entry. seq starts at 0 and goes "
                        "up by one; exactly one batch, the last, has final true. "
                        "If you are running short of context or steps, submit what "
                        "you have now with final true: a partial plan is better "
                        "than none. Nothing changes until the owner reviews and "
                        "applies the plan. " + " ".join(limits)
                    ).strip(),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "action": {"type": "string", "enum": ["read", "submit"]},
                            "offset": {
                                "type": "integer",
                                "description": 'read: where to start (default 0).',
                            },
                            "seq": {
                                "type": "integer",
                                "description": "submit: batch number, from 0.",
                            },
                            "final": {
                                "type": "boolean",
                                "description": "submit: true on the last batch.",
                            },
                            "drop": {
                                "type": "array",
                                "description": "submit: memories to remove.",
                                "items": {
                                    "type": "object",
                                    "properties": {
                                        "id": {"type": "string"},
                                        "reason": {"type": "string"},
                                    },
                                    "required": ["id", "reason"],
                                    "additionalProperties": False,
                                },
                            },
                            "merge": {
                                "type": "array",
                                "description": "submit: groups to join into one entry.",
                                "items": {
                                    "type": "object",
                                    "properties": {
                                        "ids": {"type": "array", "items": {"type": "string"}},
                                        "content": {
                                            "type": "string",
                                            "description": "The merged text. Keep every fact worth keeping; add nothing new.",
                                        },
                                        "reason": {"type": "string"},
                                    },
                                    "required": ["ids", "content", "reason"],
                                    "additionalProperties": False,
                                },
                            },
                        },
                        "required": ["action"],
                        "additionalProperties": False,
                    },
                },
            }
        ]

    def invoke(self, call: ToolCall, config: BootstrapConfig) -> ToolResult:
        action = str(call.arguments.get("action", "") or "").strip()
        if action == "read":
            return self._read(call.arguments, config)
        if action == "submit":
            return self._submit(call.arguments, config)
        return _fail('action must be "read" or "submit"')

    # --- read -----------------------------------------------------------

    def _read(self, args: Mapping[str, object], config: BootstrapConfig) -> ToolResult:
        offset = _non_negative_int(args.get("offset", 0))
        if offset is None:
            return _fail("offset must be a whole number, 0 or more")
        path = f"{self._plan_path()}/entries?offset={offset}"
        if self.compaction.batch_size > 0:
            path += f"&limit={self.compaction.batch_size}"
        outcome = self._call(config, "GET", path, None)
        if isinstance(outcome, ToolResult):
            return outcome
        return ToolResult(content=_render_entries(outcome, offset), ok=True)

    # --- submit ---------------------------------------------------------

    def _submit(self, args: Mapping[str, object], config: BootstrapConfig) -> ToolResult:
        seq = _non_negative_int(args.get("seq"))
        if seq is None:
            return _fail("seq is required: the batch number, from 0")
        drop = args.get("drop") or []
        merge = args.get("merge") or []
        if not isinstance(drop, list) or not all(isinstance(item, Mapping) for item in drop):
            return _fail("drop must be a list of {id, reason}")
        if not isinstance(merge, list) or not all(isinstance(item, Mapping) for item in merge):
            return _fail("merge must be a list of {ids, content, reason}")
        body = {
            "seq": seq,
            "final": args.get("final") is True,
            "drop": [{"id": str(d.get("id", "")), "reason": str(d.get("reason", ""))} for d in drop],
            "merge": [
                {
                    "ids": [str(i) for i in (m.get("ids") or []) if isinstance(i, str)],
                    "content": str(m.get("content", "")),
                    "reason": str(m.get("reason", "")),
                }
                for m in merge
            ],
        }
        outcome = self._call(config, "POST", f"{self._plan_path()}/batches", json.dumps(body).encode("utf-8"))
        if isinstance(outcome, ToolResult):
            return outcome
        self._next_seq = max(self._next_seq, seq + 1)
        if body["final"] or outcome.get("status") == "ready":
            self._settled = True
        return ToolResult(content=_render_batch(outcome, seq, body["final"]), ok=True)

    # --- transport ------------------------------------------------------

    def _plan_path(self) -> str:
        return "/api/v1/agents/me/memory/compactions/" + quote(self.compaction.plan_id, safe="")

    def _call(
        self, config: BootstrapConfig, method: str, path: str, body: bytes | None
    ) -> Mapping[str, object] | ToolResult:
        try:
            client = self._client_factory(config)
            status, _headers, payload = client.memory_plan_request(method, path, body, MEMORY_PLAN_TIMEOUT_SECONDS)
        except (error.URLError, OSError, RuntimeError) as exc:
            return _fail(f"request failed: {type(exc).__name__}")
        data = _json_object(payload)
        if 200 <= status < 300 and data is not None:
            return data
        if _error_code(data) in _TERMINAL_CODES:
            # The plan is closed: nothing more to send, let the task end.
            self._settled = True
        return _fail(_error_text(status, data))


def build_memory_plan_tools(compaction: RuntimeMemoryCompaction | None) -> list[MemoryPlanTool]:
    """The tool list for this task: one ``memory_plan`` on a tidy-up
    task, none otherwise."""
    if compaction is None or not compaction.plan_id:
        return []
    return [MemoryPlanTool(compaction)]


# --- helpers -------------------------------------------------------------


def _fail(message: str) -> ToolResult:
    return ToolResult(content=f"{MEMORY_PLAN_TOOL_NAME}: {message}", ok=False)


def _non_negative_int(value: object) -> int | None:
    if isinstance(value, bool) or not isinstance(value, (int, float, str)):
        return None
    try:
        number = int(value)
    except ValueError:
        return None
    return number if number >= 0 else None


def _json_object(payload: bytes) -> Mapping[str, object] | None:
    try:
        data = json.loads(payload.decode("utf-8")) if payload else None
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None
    return data if isinstance(data, Mapping) else None


def _error_code(data: Mapping[str, object] | None) -> str:
    err = data.get("error") if data is not None else None
    return str(err.get("code", "")) if isinstance(err, Mapping) else ""


def _error_text(status: int, data: Mapping[str, object] | None) -> str:
    err = data.get("error") if data is not None else None
    code = str(err.get("code", "")) if isinstance(err, Mapping) else ""
    message = str(err.get("message", "")) if isinstance(err, Mapping) else ""
    text = f"HTTP {status}"
    if message:
        text += f": {message}"
    if code:
        text += f" ({code})"
    if code in _TERMINAL_CODES:
        text += ". The plan is closed; stop and complete the task with a short summary."
    return text


def _render_entries(data: Mapping[str, object], offset: int) -> str:
    entries = data.get("entries")
    entries = entries if isinstance(entries, list) else []
    blocks: list[str] = []
    for item in entries:
        if not isinstance(item, Mapping):
            continue
        header = f"[memory {item.get('id', '')} | {item.get('created_at', '')} | {item.get('provenance', '')}"
        tags = item.get("tags")
        if isinstance(tags, list) and tags:
            header += " | tags: " + ", ".join(str(t) for t in tags)
        blocks.append(header + "]\n" + str(item.get("content", "")).strip())
    if not blocks:
        if offset > 0:
            return 'No more memories. Next, call memory_plan with action "submit" to send your plan (final true on the last batch).'
        return 'You have no memories to tidy. Call memory_plan with action "submit", seq 0, empty lists and final true.'
    next_offset = data.get("next_offset")
    tail = (
        f"More memories: read again with offset {next_offset}."
        if isinstance(next_offset, int) and not isinstance(next_offset, bool)
        else 'That was the last page. Next, call memory_plan with action "submit" to send your plan (final true on the last batch).'
    )
    return "\n\n".join(blocks) + "\n\n" + tail


def _render_batch(data: Mapping[str, object], seq: int, final: bool) -> str:
    lines = [
        f"Batch {seq} saved. The plan holds {data.get('ops', 0)} of at most {data.get('max_ops', '?')} changes.",
        f"Estimated size: {data.get('tokens_before', '?')} tokens before, {data.get('tokens_after', '?')} after.",
    ]
    if final or data.get("status") == "ready":
        lines.append("The plan is ready for the owner to review. Complete the task now with a one-line summary.")
    else:
        lines.append(
            f"Send the next batch as seq {seq + 1}, and set final on the last one. "
            "Running short of context or steps? Send final now with what you have."
        )
    return "\n".join(lines)
