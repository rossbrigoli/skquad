"""In-pod tool calls reach the audit trail (ADR-0024 D3, D4, D4a).

Every tool call a claimed task execution makes through
``invoke_plugin_tool`` becomes an event the control plane stores in
``task_tool_events``:

- ``open`` at seq 0, sent right after the claim;
- one ``call`` per call, queued when the call returns;
- a ``start`` before each ``exec``/``process`` call, which the control
  plane must have stored before the tool runs (D4a, fail-closed);
- ``close`` at ``last_seq + 1``, sent before the task is completed or
  blocked. Calls still running then are reported as ``abandoned``.

The scope travels explicitly (``ToolEventScope``), never through a
contextvar or a thread-local: a timed-out handler thread keeps the scope
it captured, so its later calls hit its own closed recorder and are
refused instead of landing on the next task.

Delivery is fail-open apart from D4a: recorder errors are logged and
never change a ``ToolResult``. Redaction is authoritative on the control
plane; the runtime only applies its existing credential patterns and the
per-tool field allowlist before sending. No command text, file content,
URL path or argument digest ever leaves the pod.
"""

from __future__ import annotations

import json
import logging
import posixpath
import random
import re
import shlex
import threading
import time
import uuid
from dataclasses import dataclass
from datetime import datetime, timezone
from typing import Any, Callable, Mapping

LOGGER = logging.getLogger(__name__)

# --- contract constants (ADR-0024 D3/D4/D5) --------------------------------

EVENTS_VERSION = 1
MAX_BATCH_EVENTS = 200
MAX_BATCH_BYTES = 256 * 1024
SEND_AT_EVENTS = 50
SEND_EVERY_SECONDS = 2.0
POST_TIMEOUT_SECONDS = 5.0
OPEN_FLUSH_SECONDS = 2.0
CLOSE_FLUSH_SECONDS = 5.0
QUEUE_CAP = 5000
BACKOFF_MIN_SECONDS = 1.0
BACKOFF_MAX_SECONDS = 30.0
AFTER_TERMINAL_SECONDS = 90.0
# S-428: on shutdown (SIGTERM) every queued event gets one last delivery
# attempt, backoff ignored, within this budget (kubelet's default grace is
# 30 s).
SHUTDOWN_DRAIN_SECONDS = 5.0
FLUSHER_TICK_SECONDS = 0.25

KIND_OPEN = "open"
KIND_START = "start"
KIND_CALL = "call"
KIND_CLOSE = "close"

ORIGIN_TASK = "task"
ORIGIN_TASK_SUBAGENT = "task_subagent"
ORIGIN_SPAWN_SUBAGENT = "spawn_subagent"
ORIGINS = frozenset({ORIGIN_TASK, ORIGIN_TASK_SUBAGENT, ORIGIN_SPAWN_SUBAGENT})

ERROR_TOOL = "tool_error"
ERROR_EXCEPTION = "exception"
ERROR_UNKNOWN_TOOL = "unknown_tool"
ERROR_DENIED = "denied"
ERROR_ABANDONED = "abandoned"
ERROR_AUDIT_UNAVAILABLE = "audit_unavailable"
ERROR_CLASSES = frozenset(
    {"", ERROR_TOOL, ERROR_EXCEPTION, ERROR_UNKNOWN_TOOL, ERROR_DENIED, ERROR_ABANDONED, ERROR_AUDIT_UNAVAILABLE}
)

CLOSE_REASONS = frozenset({"complete", "blocked", "error", "timeout", "disk_full"})

EXEC_FAIL_CLOSED = "fail_closed"
EXEC_FAIL_OPEN = "fail_open"

# Tools that run only after the control plane stored their start (D4a).
GATED_TOOLS = frozenset({"exec", "process"})

PROCESS_ACTIONS = frozenset({"list", "poll", "log", "write", "kill", "clear"})
EXEC_TIERS = frozenset({"low", "medium", "high"})
# ADR-0028 D3: how a call at tier high got (or did not get) the owner's approval.
EXEC_APPROVALS = frozenset({"auto", "once", "standing", "denied", "timeout", "error"})
BROWSER_ACTIONS = frozenset({"open", "snapshot", "screenshot", "click", "type", "close"})

# Per-kind, per-tool field allowlist (D3). ``normalised`` rides along on
# any event whose values the runtime replaced.
START_FIELDS: Mapping[str, frozenset[str]] = {
    "exec": frozenset({"argv0", "background", "cmd_bytes"}),
    "process": frozenset({"action", "data_bytes"}),
}
CALL_FIELDS: Mapping[str, frozenset[str]] = {
    "exec": frozenset({"argv0", "background", "cmd_bytes", "exit_code", "timed_out", "denied", "tier", "approval"}),
    "process": frozenset({"action", "data_bytes"}),
    "read": frozenset({"path", "bytes"}),
    "write": frozenset({"path", "bytes"}),
    "edit": frozenset({"path", "bytes"}),
    "apply_patch": frozenset({"files"}),
    "web_fetch": frozenset({"url_host"}),
    "wait_for": frozenset({"url_host"}),
    "browser": frozenset({"action", "url_host"}),
}

PLACEHOLDER = "?"
OUTSIDE_WORKSPACE = "<outside-workspace>"
MAX_PATH_BYTES = 256
MAX_HOST_BYTES = 253
# The control plane replaces every string of a larger event with "?".
MAX_EVENT_BYTES = 2048
MAX_INT32 = 2**31 - 1
MAX_EXIT_CODE = 255
MAX_DURATION_MS = 24 * 60 * 60 * 1000

TOOL_EVENTS_PATH = "/api/v1/agents/me/tasks/{task_id}/tool-events"

REFUSED_ENDED = "tool refused: this task execution has ended"


def refused_unavailable(tool: str) -> str:
    """The D4a refusal text the model sees."""
    return f"{tool} refused: the audit trail is unreachable (fail-closed); retry later"


# --- normalisation (D3) -----------------------------------------------------

_NAME_RE = re.compile(r"[A-Za-z0-9_.:+-]{1,64}")
_HOST_LABEL_RE = re.compile(r"[a-z0-9_-]{1,31}")
_PORT_RE = re.compile(r"\d{1,5}", re.ASCII)
_DIFF_FILE_PREFIXES = ("*** Add File: ", "*** Update File: ", "*** Delete File: ")


def _secret_patterns() -> tuple[re.Pattern[str], ...]:
    # Late import: builtin_tools imports runtime, which imports this module.
    from .builtin_tools import _SECRET_VALUE_RES

    return _SECRET_VALUE_RES


def redact_credentials(text: str) -> str:
    """The runtime's existing credential patterns (builtin_tools), as is."""
    out = text
    for rx in _secret_patterns():
        out = rx.sub("[REDACTED]", out)
    return out


def utf8_len(text: str) -> int:
    return len(text.encode("utf-8", "surrogatepass"))


def normalise_name(raw: object) -> tuple[str, bool]:
    """``tool``/``argv0``: credential patterns, then the name pattern, or "?"."""
    text = raw if isinstance(raw, str) else ""
    if redact_credentials(text) != text or not _NAME_RE.fullmatch(text):
        return PLACEHOLDER, True
    return text, False


def _truncate_utf8(text: str, limit: int) -> str:
    data = text.encode("utf-8", "surrogatepass")
    if len(data) <= limit:
        return text
    return data[:limit].decode("utf-8", "ignore")


def normalise_path(raw: object, workspace_dir: str = "") -> tuple[str, bool]:
    """Workspace-relative path with credentials redacted, ≤ 256 bytes.

    Absolute paths under the workspace become relative; anything else
    absolute, home-relative or escaping with ``..`` is
    ``<outside-workspace>``. The control plane applies the full rule
    (invisible characters, long runs) on ingest.
    """
    text = raw if isinstance(raw, str) else ""
    if not text:
        return "", False
    candidate = text
    if candidate.startswith("/") and workspace_dir:
        base = posixpath.normpath(workspace_dir)
        target = posixpath.normpath(candidate)
        if target == base:
            candidate = "."
        elif target.startswith(base.rstrip("/") + "/"):
            candidate = target[len(base.rstrip("/")) + 1 :]
    if candidate.startswith(("/", "\\", "~")) or re.match(r"^[A-Za-z]:", candidate):
        return OUTSIDE_WORKSPACE, True
    cleaned = posixpath.normpath(candidate.replace("\\", "/"))
    if cleaned == ".." or cleaned.startswith("../"):
        return OUTSIDE_WORKSPACE, True
    redacted = redact_credentials(cleaned)
    out = _truncate_utf8(redacted, MAX_PATH_BYTES)
    return out, out != cleaned


def _plain_ipv6(text: str) -> bool:
    """An IPv6 literal without a zone (a zone is free text)."""
    import ipaddress

    if "%" in text:
        return False
    try:
        ipaddress.IPv6Address(text)
    except ValueError:
        return False
    return True


def _is_ip(text: str) -> bool:
    import ipaddress

    try:
        ipaddress.ip_address(text)
    except ValueError:
        return False
    return True


def normalise_host(netloc: str) -> str:
    """The control plane's host rule (``normaliseURLHost``), or "?".

    ``host[:port]`` only: a name of ``[a-z0-9_-]{1,31}`` labels (≤ 253
    bytes), an IP literal or a bracketed IPv6 literal, and a port of
    1-65535. Userinfo, path-like characters, credentials and odd bytes
    give "?", so no URL path or secret text leaves the pod.
    """
    if not _host_input_ok(netloc):
        return PLACEHOLDER
    s = netloc.lower()
    if not s.startswith("[") and s.count(":") > 1:
        # A bare IPv6 literal; the control plane stores its canonical form.
        return s if _plain_ipv6(s) else PLACEHOLDER
    split = _split_host(s)
    if split is None:
        return PLACEHOLDER
    host, port, ipv6 = split
    if not _port_ok(s, port):
        return PLACEHOLDER
    if ipv6 or _is_ip(host):
        return s
    return s if _host_labels_ok(host) else PLACEHOLDER


def _host_input_ok(s: str) -> bool:
    """Not empty or overlong, no credential, no control, space or
    non-ASCII byte, and no userinfo, path, query, fragment or backslash."""
    if not s or len(s) > MAX_HOST_BYTES + 6 or redact_credentials(s) != s:
        return False
    if any(ord(ch) <= 0x20 or ord(ch) >= 0x7F for ch in s):
        return False
    return not any(ch in s for ch in "@/?#\\")


def _split_host(s: str) -> tuple[str, str, bool] | None:
    """``(host, port, is_bracketed_ipv6)`` of a lowercased value that is
    not a bare IPv6 literal, or None for an unclosed bracket, text after
    it that is not a port, or a bracketed value that is not plain IPv6."""
    if s.startswith("["):
        end = s.find("]")
        if end < 0:
            return None
        rest = s[end + 1 :]
        if rest and not rest.startswith(":"):
            return None
        host = s[1:end]
        return (host, rest[1:], True) if _plain_ipv6(host) else None
    if s.count(":") == 1:
        host, port = s.split(":", 1)
        return host, port, False
    return s, "", False


def _port_ok(s: str, port: str) -> bool:
    """No port, or 1-65535; a trailing ':' alone is not a port."""
    if not port and not s.endswith(":"):
        return True
    return bool(_PORT_RE.fullmatch(port)) and 1 <= int(port) <= 65535


def _host_labels_ok(host: str) -> bool:
    """A name of at most MAX_HOST_BYTES whose labels (a trailing dot
    aside) all match ``_HOST_LABEL_RE``."""
    if not host or len(host) > MAX_HOST_BYTES:
        return False
    labels = (host[:-1] if host.endswith(".") else host).split(".")
    return all(_HOST_LABEL_RE.fullmatch(label) for label in labels)


def url_host(raw: object) -> tuple[str, bool]:
    """``host[:port]`` of a URL under the control plane's host rule, or "?".

    The path, query and fragment are never kept.
    """
    from urllib.parse import urlsplit

    text = raw.strip() if isinstance(raw, str) else ""
    try:
        netloc = urlsplit(text).netloc
    except ValueError:
        return PLACEHOLDER, True
    host = normalise_host(netloc)
    return host, host == PLACEHOLDER


def _clamp(value: int, low: int, high: int) -> int:
    return max(low, min(high, value))


def _int_or_none(value: object) -> int | None:
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    return value


def _argv0(command: str) -> str:
    try:
        words = shlex.split(command, posix=True)
    except ValueError:
        words = command.split()
    if not words:
        return ""
    word = words[0].rstrip("/")
    return word.rsplit("/", 1)[-1] if word else words[0]


def _mapping(arguments: object) -> Mapping[str, object]:
    return arguments if isinstance(arguments, Mapping) else {}


def _exec_audit(args: Mapping[str, object]) -> tuple[dict[str, object], bool]:
    command = str(args.get("command", "") or "")
    first = _argv0(command)
    argv0, replaced = normalise_name(first)
    fields: dict[str, object] = {
        "argv0": argv0,
        # Mirrors ExecTool: bool() of the raw argument.
        "background": bool(args.get("background", False)),
        "cmd_bytes": _clamp(utf8_len(command), 0, MAX_INT32),
    }
    return fields, replaced and bool(first)


def exec_audit(arguments: object) -> dict[str, object]:
    """Pre-call ``exec`` audit fields (D3): no command text, only its shape."""
    return _exec_audit(_mapping(arguments))[0]


def _process_audit(args: Mapping[str, object]) -> tuple[dict[str, object], bool]:
    action = str(args.get("action", "") or "").strip().lower()
    data = args.get("data")
    fields: dict[str, object] = {
        "action": action if action in PROCESS_ACTIONS else PLACEHOLDER,
        "data_bytes": _clamp(utf8_len(str(data)), 0, MAX_INT32) if data is not None else 0,
    }
    return fields, action not in PROCESS_ACTIONS


def process_audit(arguments: object) -> dict[str, object]:
    """``process`` audit fields (D3): the action and how much stdin."""
    return _process_audit(_mapping(arguments))[0]


def _audit_details(result: object) -> Mapping[str, object]:
    details = getattr(result, "details", None)
    if not isinstance(details, Mapping):
        return {}
    audit = details.get("audit")
    return audit if isinstance(audit, Mapping) else {}


def _exec_fields(args: Mapping[str, object], result: object, call: bool) -> tuple[dict[str, object], bool]:
    fields, normalised = _exec_audit(args)
    if not call:
        return fields, normalised
    audit = _audit_details(result)
    exit_code = _int_or_none(audit.get("exit_code"))
    if exit_code is not None:
        fields["exit_code"] = _clamp(exit_code, -MAX_EXIT_CODE, MAX_EXIT_CODE)
    for key in ("timed_out", "denied"):
        if isinstance(audit.get(key), bool):
            fields[key] = audit[key]
    # ADR-0028 D4: the tier the call ran under ("unknown" for a policy
    # naming a tier this runtime does not know).
    tier = audit.get("tier")
    if isinstance(tier, str) and tier:
        fields["tier"] = tier if tier in EXEC_TIERS else PLACEHOLDER
    approval = audit.get("approval")
    if isinstance(approval, str) and approval:
        fields["approval"] = approval if approval in EXEC_APPROVALS else PLACEHOLDER
    return fields, normalised


def _file_bytes(tool: str, args: Mapping[str, object], result: object) -> int | None:
    if tool == "write":
        return utf8_len(str(args.get("content", "") or ""))
    if tool == "edit":
        edits = args.get("edits")
        if not isinstance(edits, list):
            return None
        return sum(utf8_len(str(e.get("newText", ""))) for e in edits if isinstance(e, Mapping))
    content = getattr(result, "content", None)
    if tool == "read" and isinstance(content, str) and getattr(result, "ok", False):
        return utf8_len(content)
    return None


def _call_only_fields(tool: str, args: Mapping[str, object], result: object, workspace_dir: str) -> tuple[dict[str, object], bool]:
    fields: dict[str, object] = {}
    normalised = False
    if tool in ("read", "write", "edit"):
        fields["path"], normalised = normalise_path(args.get("path", ""), workspace_dir)
        size = _file_bytes(tool, args, result)
        if size is not None:
            fields["bytes"] = _clamp(size, 0, MAX_INT32)
    elif tool == "apply_patch":
        patch = str(args.get("patch", "") or "")
        fields["files"] = sum(1 for line in patch.splitlines() if line.startswith(_DIFF_FILE_PREFIXES))
    elif tool in ("web_fetch", "wait_for"):
        if "url" in args:
            fields["url_host"], normalised = url_host(args.get("url"))
    elif tool == "browser":
        action = str(args.get("action", "") or "").strip().lower()
        normalised = action not in BROWSER_ACTIONS
        fields["action"] = PLACEHOLDER if normalised else action
        if action == "open":
            fields["url_host"], replaced = url_host(args.get("url"))
            normalised = normalised or replaced
    return fields, normalised


def fields_for(
    kind: str,
    tool: str,
    arguments: object,
    result: object = None,
    workspace_dir: str = "",
) -> dict[str, object]:
    """The allowlisted ``fields`` of a ``start`` or ``call`` event (D3).

    ``tool`` is the normalised tool name. Values are computed from the
    arguments and, for ``exec``, from ``ToolResult.details["audit"]``
    (exit code, timeout, deny hit); nothing else is ever copied.
    """
    args = _mapping(arguments)
    call = kind == KIND_CALL
    if tool == "exec":
        fields, normalised = _exec_fields(args, result, call)
    elif tool == "process":
        fields, normalised = _process_audit(args)
    elif call:
        fields, normalised = _call_only_fields(tool, args, result, workspace_dir)
    else:
        fields, normalised = {}, False
    allowed = (CALL_FIELDS if call else START_FIELDS).get(tool, frozenset())
    out = {key: value for key, value in fields.items() if key in allowed}
    if normalised:
        out["normalised"] = True
    return out


# --- chat tool-call log (S-418) ----------------------------------------------


def chat_tool_arguments(
    tool: object,
    arguments: object,
    result: object = None,
    workspace_dir: str = "",
) -> dict[str, object]:
    """The ``arguments`` a chat reply's ``tool_calls`` entry may carry.

    S-418: the same per-tool allowlist and normalisation as a ``call``
    event (D3), so a chat message payload holds no more than the audit
    trail does: ``exec`` gives its shape (``argv0``, ``cmd_bytes``, exit
    details), ``write`` its path and byte count, and a tool without an
    allowlist gives ``{}``. Command text, file content, URL paths and
    free-form arguments never reach ``messages.payload``.
    """
    name, _ = normalise_name(tool)
    return fields_for(KIND_CALL, name, arguments, result, workspace_dir)


def chat_tool_text(text: object) -> str:
    """Free text of the chat tool log (results, subagent thread entries)
    with the credential patterns redacted. Callers trim afterwards, so a
    cut never leaves half a token the patterns no longer match."""
    return redact_credentials(text if isinstance(text, str) else str(text or ""))


def _args_bytes(arguments: object) -> int:
    try:
        return _clamp(utf8_len(json.dumps(arguments, default=str, separators=(",", ":"))), 0, MAX_INT32)
    except (TypeError, ValueError):
        return 0


def _now_rfc3339() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def _runtime_version() -> str:
    try:
        from importlib.metadata import version

        raw = version("skquad-agent-runtime")
    except Exception:  # noqa: BLE001 - not installed as a distribution
        return PLACEHOLDER
    if len(raw) > 32 or not re.fullmatch(r"[0-9A-Za-z.+-]+", raw):
        return PLACEHOLDER
    return raw


# --- tokens and scope --------------------------------------------------------


@dataclass
class ToolEventToken:
    """One call between ``begin`` and ``end``.

    ``seq`` is None when nothing is recorded (recording off, or a refusal
    after the close). ``refused`` tokens must not run the tool.
    """

    seq: int | None
    tool: str = ""
    call_id: str = ""
    origin: str = ORIGIN_TASK
    parent_seq: int | None = None
    start_seq: int | None = None
    started_at: str = ""
    t0: float = 0.0
    args_bytes: int = 0
    arguments: object = None
    workspace_dir: str = ""
    tool_normalised: bool = False
    refused: bool = False
    refusal: str = ""
    start_item: "_Queued | None" = None


class ToolEventScope:
    """The explicit context a tool call is recorded under (D4)."""

    def __init__(
        self,
        recorder: "ToolEventRecorder",
        origin: str = ORIGIN_TASK,
        parent_seq: int | None = None,
    ) -> None:
        self.recorder = recorder
        self.origin = origin if origin in ORIGINS else ORIGIN_TASK
        self.parent_seq = parent_seq

    def with_origin(self, origin: str) -> "ToolEventScope":
        return ToolEventScope(self.recorder, origin, self.parent_seq)

    def child(self, token: ToolEventToken | None) -> "ToolEventScope":
        """Scope for the calls a ``spawn_subagent`` call makes."""
        parent = token.seq if token is not None else None
        return ToolEventScope(self.recorder, ORIGIN_SPAWN_SUBAGENT, parent)

    def begin(self, call: object, plugin: object = None) -> ToolEventToken | None:
        """Start recording ``call``. Never raises."""
        return self.recorder.begin(call, plugin, origin=self.origin, parent_seq=self.parent_seq)

    def end(self, token: ToolEventToken | None, result: object, error_class: str | None = None) -> None:
        """Queue the ``call`` event. Never raises."""
        self.recorder.end(token, result, error_class=error_class)


# --- transport response handling --------------------------------------------

Transport = Callable[[str, bytes, float], "tuple[int, Mapping[str, str], bytes]"]

_SEND_OK = "ok"
_SEND_RETRY = "retry"
_SEND_FINAL = "final"
_SEND_OFF = "off"
_SEND_SPLIT = "split"


def _error_code(body: bytes) -> str:
    try:
        payload = json.loads(body.decode("utf-8"))
    except ValueError:  # UnicodeDecodeError is a ValueError
        return ""
    if isinstance(payload, Mapping):
        err = payload.get("error")
        if isinstance(err, Mapping) and isinstance(err.get("code"), str):
            return err["code"]
    return ""


def _ok_payload(body: bytes) -> Mapping[str, object] | None:
    try:
        payload = json.loads(body.decode("utf-8"))
    except ValueError:  # UnicodeDecodeError is a ValueError
        return None
    return payload if isinstance(payload, Mapping) else None


def _seq_list(value: object) -> set[int]:
    if not isinstance(value, list):
        return set()
    return {item for item in value if isinstance(item, int) and not isinstance(item, bool)}


def _plain_text_body(body: bytes) -> bool:
    """A non-empty body that is not JSON (an older CP's router 404).

    An empty body or any JSON value (``{}``, ``{"error":"x"}``) is not:
    those are answers of this route or a body that was not read in full.
    """
    if not body.strip():
        return False
    try:
        json.loads(body.decode("utf-8"))
    except ValueError:  # UnicodeDecodeError is a ValueError
        return True
    return False


def _kill_switch_answer(status: int, body: bytes) -> bool:
    return status == 404 and _error_code(body) == "tool_events_disabled"


def _recording_off_answer(status: int, body: bytes) -> bool:
    """A plain-text 404 or the kill switch: recording is (or may be) off."""
    return _kill_switch_answer(status, body) or (status == 404 and _plain_text_body(body))


@dataclass
class _Queued:
    seq: int
    kind: str
    data: bytes
    abandoned: bool = False


# --- recorder ----------------------------------------------------------------


class ToolEventRecorder:
    """Events of one task execution (D4).

    One lock covers ``next_seq``, the in-flight set, ``closed`` and the
    queue, so ``begin`` either gets a seq below the close's or is refused.
    Sending happens outside that lock; ``_send_lock`` keeps one batch of
    the background delivery in flight. The D4a synchronous POST does not
    take it: overlapping seqs come back as ``duplicates``.
    """

    def __init__(
        self,
        *,
        task_id: str,
        execution_id: str,
        fencing_token: str,
        transport: Transport,
        flusher: "ToolEventFlusher | None" = None,
        clock: Callable[[], float] = time.monotonic,
        rand: Callable[[], float] = random.random,
    ) -> None:
        self.task_id = task_id
        self.execution_id = execution_id
        self._fencing_token = fencing_token
        self._transport = transport
        self._flusher = flusher
        self._clock = clock
        self._rand = rand
        self._lock = threading.Lock()
        self._send_lock = threading.Lock()
        self._next_seq = 0
        self._in_flight: dict[int, ToolEventToken] = {}
        self._closed = False
        self._off = False
        self._acked = False
        self._mode: str | None = None
        self._queue: list[_Queued] = []
        self._dropped_calls = 0
        self._backoff_until = 0.0
        self._backoff_delay = 0.0
        self._terminal_at: float | None = None
        self._last_send = clock()
        self._batch_limit = MAX_BATCH_EVENTS
        # Prefix/suffix of every request body; events go in between.
        envelope = json.dumps(
            {"v": EVENTS_VERSION, "execution_id": execution_id, "fencing_token": fencing_token},
            separators=(",", ":"),
        )
        self._body_prefix = (envelope[:-1] + ',"events":[').encode("utf-8")
        self._body_suffix = b"]}"
        self._path = TOOL_EVENTS_PATH.format(task_id=task_id)

    # -- state, for terminal helpers and tests --

    @property
    def closed(self) -> bool:
        with self._lock:
            return self._closed

    @property
    def off(self) -> bool:
        with self._lock:
            return self._off

    @property
    def exec_mode(self) -> str | None:
        with self._lock:
            return self._mode

    @property
    def pending(self) -> int:
        with self._lock:
            return len(self._queue)

    @property
    def dropped_calls(self) -> int:
        with self._lock:
            return self._dropped_calls

    # -- emission --

    def open(self) -> None:
        """Queue ``open`` (seq 0) and flush it for up to 2 s, fail-open."""
        try:
            with self._lock:
                if self._next_seq != 0 or self._closed:
                    return
                self._next_seq = 1
                self._enqueue_locked(0, KIND_OPEN, {"seq": 0, "kind": KIND_OPEN, "fields": {"runtime_version": _runtime_version()}})
            self.flush(OPEN_FLUSH_SECONDS)
        except Exception:  # noqa: BLE001 - recording never fails the task
            LOGGER.warning("tool events: open failed", extra={"execution_id": self.execution_id}, exc_info=True)

    def begin(
        self,
        call: object,
        plugin: object = None,
        *,
        origin: str = ORIGIN_TASK,
        parent_seq: int | None = None,
    ) -> ToolEventToken | None:
        """Assign the call its seq (and, for exec/process, run the D4a gate).

        Never raises. Returns a refused token after the close, or when the
        control plane did not store an exec/process start under
        ``fail_closed``.
        """
        gated = False
        try:
            tool_raw = str(getattr(plugin, "name", "") or getattr(call, "name", "") or "")
            gated = plugin is not None and tool_raw in GATED_TOOLS
            token = self._begin(call, plugin, tool_raw, gated, origin, parent_seq)
            if token is not None and gated and token.seq is not None and not token.refused:
                self._gate(token)
            return token
        except Exception:  # noqa: BLE001 - recorder errors are logged only
            LOGGER.warning("tool events: begin failed", extra={"execution_id": self.execution_id}, exc_info=True)
            if gated and not self.off and self.exec_mode != EXEC_FAIL_OPEN:
                # D4a: an exec/process start that was not stored never runs.
                return ToolEventToken(seq=None, refused=True, refusal=refused_unavailable(str(getattr(plugin, "name", "exec"))))
            return None

    def _begin(
        self,
        call: object,
        plugin: object,
        tool_raw: str,
        gated: bool,
        origin: str,
        parent_seq: int | None,
    ) -> ToolEventToken | None:
        tool, tool_normalised = normalise_name(tool_raw)
        arguments = getattr(call, "arguments", None)
        context = getattr(plugin, "context", None)
        workspace_dir = str(getattr(context, "workspace_dir", "") or "")
        # Built outside the lock: sizing the arguments can take a while.
        token = ToolEventToken(
            seq=None,
            tool=tool,
            call_id=uuid.uuid4().hex,
            origin=origin if origin in ORIGINS else ORIGIN_TASK,
            parent_seq=parent_seq,
            started_at=_now_rfc3339(),
            t0=self._clock(),
            args_bytes=_args_bytes(arguments),
            arguments=arguments,
            workspace_dir=workspace_dir,
            tool_normalised=tool_normalised,
        )
        start_fields = fields_for(KIND_START, tool, arguments, None, workspace_dir) if gated else {}
        with self._lock:
            if self._closed:
                LOGGER.info(
                    "tool events: call refused after the execution ended",
                    extra={"execution_id": self.execution_id, "tool": tool},
                )
                return ToolEventToken(seq=None, tool=tool, refused=True, refusal=REFUSED_ENDED)
            if self._off:
                return ToolEventToken(seq=None, tool=tool)
            if gated:
                token.start_seq = self._next_seq
                self._next_seq += 1
            token.seq = self._next_seq
            self._next_seq += 1
            self._in_flight[token.seq] = token
            if gated:
                start = self._call_columns(token)
                start["kind"] = KIND_START
                start["seq"] = token.start_seq
                start["fields"] = start_fields
                token.start_item = self._enqueue_locked(token.start_seq, KIND_START, start)
        LOGGER.debug(
            "tool event begin",
            extra={
                "execution_id": self.execution_id,
                "seq": token.seq,
                "tool_event_call_id": token.call_id,
                "model_call_id": str(getattr(call, "id", ""))[:128],
                "tool": tool,
            },
        )
        return token

    def end(self, token: ToolEventToken | None, result: object, error_class: str | None = None) -> None:
        """Queue the call's ``call`` event; a late end after the close is dropped."""
        if token is None or token.seq is None:
            return
        try:
            event = self._call_event(token, result, error_class)
            with self._lock:
                if self._in_flight.pop(token.seq, None) is None or self._off:
                    # Already reported as abandoned by close(), or off.
                    return
                self._enqueue_locked(token.seq, KIND_CALL, event)
        except Exception:  # noqa: BLE001 - recorder errors are logged only
            LOGGER.warning("tool events: end failed", extra={"execution_id": self.execution_id}, exc_info=True)

    def close(self, reason: str) -> None:
        """Idempotent: abandon in-flight calls, queue ``close``, flush ≤ 5 s."""
        try:
            with self._lock:
                if self._closed:
                    return
                self._closed = True
                self._terminal_at = self._clock()
                if self._off:
                    return
                for seq in sorted(self._in_flight):
                    try:
                        event = self._call_event(self._in_flight[seq], None, ERROR_ABANDONED)
                    except Exception:  # noqa: BLE001 - the seq then reads as missing
                        LOGGER.warning("tool events: abandoned event failed", exc_info=True)
                        continue
                    self._enqueue_locked(seq, KIND_CALL, event, abandoned=True)
                self._in_flight.clear()
                close_seq = self._next_seq
                self._next_seq += 1
                self._enqueue_locked(
                    close_seq,
                    KIND_CLOSE,
                    {
                        "seq": close_seq,
                        "kind": KIND_CLOSE,
                        "fields": {"last_seq": close_seq - 1, "reason": reason if reason in CLOSE_REASONS else "error"},
                    },
                )
                backing_off = self._clock() < self._backoff_until
            if not backing_off:
                self.flush(CLOSE_FLUSH_SECONDS)
        except Exception:  # noqa: BLE001 - complete/block proceed either way
            LOGGER.warning("tool events: close failed", extra={"execution_id": self.execution_id}, exc_info=True)

    # -- event building --

    def _call_columns(self, token: ToolEventToken) -> dict[str, Any]:
        event: dict[str, Any] = {
            "tool": token.tool,
            "call_id": token.call_id,
            "origin": token.origin,
            "started_at": token.started_at,
            "args_bytes": token.args_bytes,
        }
        if token.parent_seq is not None:
            event["parent_seq"] = token.parent_seq
        return event

    def _call_event(self, token: ToolEventToken, result: object, error_class: str | None) -> dict[str, Any]:
        event = self._call_columns(token)
        event["seq"] = token.seq
        event["kind"] = KIND_CALL
        if token.start_seq is not None:
            event["start_seq"] = token.start_seq
        event["duration_ms"] = _clamp(int((self._clock() - token.t0) * 1000), 0, MAX_DURATION_MS)
        cls = _error_class(token, result, error_class)
        event["ok"] = cls == "" and bool(getattr(result, "ok", False))
        event["error_class"] = cls
        content = getattr(result, "content", None)
        if isinstance(content, str):
            event["result_bytes"] = _clamp(utf8_len(content), 0, MAX_INT32)
        fields = fields_for(KIND_CALL, token.tool, token.arguments, result, token.workspace_dir)
        if token.tool_normalised:
            fields["normalised"] = True
        event["fields"] = fields
        return event

    def _enqueue_locked(
        self, seq: int, kind: str, event: Mapping[str, Any], *, abandoned: bool = False
    ) -> "_Queued | None":
        if kind == KIND_CALL and not abandoned and len(self._queue) >= QUEUE_CAP:
            # Only calls are dropped; the close's last_seq exposes the hole.
            self._dropped_calls += 1
            if self._dropped_calls == 1 or self._dropped_calls % 100 == 0:
                LOGGER.warning(
                    "tool events: queue full, call event dropped",
                    extra={"execution_id": self.execution_id, "dropped": self._dropped_calls},
                )
            return None
        data = json.dumps(event, separators=(",", ":"), ensure_ascii=True).encode("ascii")
        if len(data) > MAX_EVENT_BYTES:
            data = json.dumps(_blank_strings(event), separators=(",", ":"), ensure_ascii=True).encode("ascii")
        item = _Queued(seq=seq, kind=kind, data=data, abandoned=abandoned)
        self._queue.append(item)
        if self._flusher is not None and (len(self._queue) >= SEND_AT_EVENTS or kind == KIND_CLOSE):
            self._flusher.wake()
        return item

    # -- D4a --

    def _gate(self, token: ToolEventToken) -> None:
        """Send every queued event plus the start; refuse unless it is stored.

        The execution may close while the POST is in flight (a task
        timeout on another thread): the close then reported this call as
        abandoned, so the tool is refused whatever the answer.
        """
        with self._lock:
            if self._closed:
                self._refuse_ended_locked(token)
                return
            if self._off or self._mode == EXEC_FAIL_OPEN:
                return
            snapshot = list(self._queue)
            # The flusher may already have sent the start; send it again
            # anyway (a duplicate counts as stored).
            if token.start_item is not None and all(item is not token.start_item for item in snapshot):
                snapshot.append(token.start_item)
        refuse = True
        try:
            status, _headers, body = self._post(snapshot, POST_TIMEOUT_SECONDS)
        except Exception as exc:  # noqa: BLE001 - timeout or network error
            LOGGER.warning(
                "tool events: start not delivered; refusing %s",
                token.tool,
                extra={"execution_id": self.execution_id, "error": type(exc).__name__},
            )
        else:
            refuse = not self._gate_answer(token, snapshot, status, body)
        with self._lock:
            if self._closed:
                self._refuse_ended_locked(token)
                return
        if refuse:
            token.refused = True
            token.refusal = refused_unavailable(token.tool)

    def _refuse_ended_locked(self, token: ToolEventToken) -> None:
        LOGGER.info(
            "tool events: call refused after the execution ended",
            extra={"execution_id": self.execution_id, "tool": token.tool},
        )
        token.refused = True
        token.refusal = REFUSED_ENDED

    def _gate_answer(self, token: ToolEventToken, snapshot: list[_Queued], status: int, body: bytes) -> bool:
        """True when the tool may run."""
        if status == 200:
            payload = _ok_payload(body)
            if payload is None:
                return False
            mode = self._acknowledge(payload, snapshot)
            if mode == EXEC_FAIL_OPEN:
                return True
            acked = _seq_list(payload.get("stored")) | _seq_list(payload.get("duplicates"))
            return token.start_seq in acked
        if _kill_switch_answer(status, body):
            # The kill switch lets the tool run even after an ack (D4a
            # escape hatch); before any ack it also turns recording off.
            self._maybe_turn_off()
            return True
        if _recording_off_answer(status, body) and self._maybe_turn_off():
            # A plain-text 404 means a CP without the route only while
            # nothing was acknowledged: recording is then off (D4). After
            # an ack it is transient and the tool is refused.
            return True
        LOGGER.warning(
            "tool events: start refused by the control plane (status %d); refusing %s",
            status,
            token.tool,
            extra={"execution_id": self.execution_id},
        )
        return False

    # -- delivery --

    def _post(self, events: list[_Queued], timeout: float) -> tuple[int, Mapping[str, str], bytes]:
        body = self._body_prefix + b",".join(item.data for item in events) + self._body_suffix
        status, headers, payload = self._transport(self._path, body, timeout)
        if not isinstance(status, int):
            raise TypeError("transport returned a non-integer status")
        return status, headers, payload if isinstance(payload, (bytes, bytearray)) else b""

    def _acknowledge(self, payload: Mapping[str, object], sent: list[_Queued]) -> str:
        """Record a 200: pin the mode on the first one, drop what was sent."""
        sent_ids = {id(item) for item in sent}
        with self._lock:
            if self._mode is None:
                raw = payload.get("exec_mode")
                self._mode = EXEC_FAIL_CLOSED if raw == EXEC_FAIL_CLOSED else EXEC_FAIL_OPEN
            self._acked = True
            self._queue = [item for item in self._queue if id(item) not in sent_ids]
            return self._mode

    def _maybe_turn_off(self) -> bool:
        """Turn recording off unless a batch was acknowledged; True if off."""
        with self._lock:
            if self._off:
                return True
            if self._acked:
                return False
            self._off = True
            self._queue.clear()
            self._in_flight.clear()
        LOGGER.info(
            "tool events: endpoint absent or disabled; recording off for this execution",
            extra={"execution_id": self.execution_id},
        )
        return True

    def _take_batch(self) -> list[_Queued]:
        budget = MAX_BATCH_BYTES - len(self._body_prefix) - len(self._body_suffix) - 64
        batch: list[_Queued] = []
        size = 0
        for item in self._queue[: self._batch_limit]:
            extra = len(item.data) + (1 if batch else 0)
            if batch and size + extra > budget:
                break
            batch.append(item)
            size += extra
        return batch

    def send_once(
        self, lock_wait: float = 0.0, timeout: float = POST_TIMEOUT_SECONDS, *, ignore_backoff: bool = False
    ) -> str | None:
        """Send one batch (one in flight). None when there was nothing to do.

        ``lock_wait`` bounds the wait for a batch already in flight;
        ``timeout`` bounds that wait plus the POST (which is at most 5 s),
        so a caller's flush budget is not spent twice.
        """
        started = self._clock()
        if lock_wait > 0:
            acquired = self._send_lock.acquire(timeout=lock_wait)
        else:
            acquired = self._send_lock.acquire(blocking=False)
        if not acquired:
            return None
        try:
            timeout -= self._clock() - started
            if timeout <= 0:
                return None
            with self._lock:
                if self._off or not self._queue:
                    return None
                if not ignore_backoff and self._clock() < self._backoff_until:
                    return None
                if self._expired_locked():
                    return None
                batch = self._take_batch()
                self._last_send = self._clock()
            return self._deliver(batch, min(POST_TIMEOUT_SECONDS, max(0.05, timeout)))
        finally:
            self._send_lock.release()

    def _deliver(self, batch: list[_Queued], timeout: float) -> str:
        try:
            status, _headers, body = self._post(batch, timeout)
        except Exception as exc:  # noqa: BLE001 - timeout or network error
            return self._retry(f"transport error {type(exc).__name__}")
        outcome = self._classify(status, body)
        if outcome == _SEND_OK:
            payload = _ok_payload(body) or {}
            self._acknowledge(payload, batch)
            with self._lock:
                self._backoff_delay = 0.0
                self._backoff_until = 0.0
                self._batch_limit = min(MAX_BATCH_EVENTS, self._batch_limit * 2)
            return outcome
        if outcome == _SEND_OFF:
            self._maybe_turn_off()
            return outcome
        if outcome == _SEND_SPLIT:
            with self._lock:
                if len(batch) > 1:
                    self._batch_limit = max(1, len(batch) // 2)
                    return outcome
            outcome = _SEND_FINAL
        if outcome == _SEND_FINAL:
            self._drop(batch, f"status {status}")
            return outcome
        return self._retry(f"status {status}")

    def _classify(self, status: int, body: bytes) -> str:
        if status == 200:
            return _SEND_OK if _ok_payload(body) is not None else _SEND_RETRY
        if status == 404:
            if _recording_off_answer(status, body):
                with self._lock:
                    # After an acknowledgement it is transient (rolling update).
                    return _SEND_RETRY if self._acked else _SEND_OFF
            if _error_code(body) == "execution_not_found":
                return _SEND_FINAL
            return _SEND_RETRY
        if status == 413:
            return _SEND_SPLIT
        if status in (401, 408, 429) or status >= 500:
            return _SEND_RETRY
        return _SEND_FINAL

    def _drop(self, batch: list[_Queued], why: str) -> None:
        ids = {id(item) for item in batch}
        with self._lock:
            self._queue = [item for item in self._queue if id(item) not in ids]
        LOGGER.warning(
            "tool events: batch dropped (%s)",
            why,
            extra={"execution_id": self.execution_id, "events": len(batch), "first_seq": batch[0].seq if batch else None},
        )

    def _retry(self, why: str) -> str:
        with self._lock:
            delay = BACKOFF_MIN_SECONDS if self._backoff_delay <= 0 else min(BACKOFF_MAX_SECONDS, self._backoff_delay * 2)
            self._backoff_delay = delay
            self._backoff_until = self._clock() + delay * (0.5 + 0.5 * self._rand())
            expired = self._expired_locked()
        LOGGER.info(
            "tool events: delivery failed (%s); retrying",
            why,
            extra={"execution_id": self.execution_id, "backoff_seconds": round(delay, 1)},
        )
        return _SEND_RETRY if not expired else _SEND_FINAL

    def _expired_locked(self) -> bool:
        """Past the 90 s window after the terminal call: drop and log."""
        if self._terminal_at is None or self._clock() - self._terminal_at <= AFTER_TERMINAL_SECONDS:
            return False
        if self._queue:
            LOGGER.warning(
                "tool events: retry window after the terminal call expired; events dropped",
                extra={"execution_id": self.execution_id, "events": len(self._queue)},
            )
            self._queue.clear()
        return True

    def flush(self, timeout: float) -> None:
        """Send queued events for up to ``timeout`` seconds (stops on backoff)."""
        deadline = self._clock() + timeout
        while True:
            remaining = deadline - self._clock()
            if remaining <= 0:
                return
            outcome = self.send_once(remaining, remaining)
            if outcome is None or outcome in (_SEND_RETRY, _SEND_OFF):
                return

    def drain(self, deadline: float) -> None:
        """Last delivery before the process exits (S-428).

        Like ``flush`` but the backoff is ignored: a sender backing off
        after a control-plane blip would otherwise lose the tail when the
        pod stops, and the execution would read as a gap. The check is
        skipped under the send lock, so a send in flight that fails (and
        backs off again) while this waits for the lock cannot cancel the
        attempt. Stops at ``deadline`` (a ``_clock`` time) or at the first
        failure. Only queued events are sent: an execution still running
        at shutdown has queued no close and still reads ``missing_close``.
        """
        while True:
            remaining = deadline - self._clock()
            if remaining <= 0:
                return
            outcome = self.send_once(remaining, remaining, ignore_backoff=True)
            if outcome is None or outcome in (_SEND_RETRY, _SEND_OFF):
                return

    def due(self) -> bool:
        """Should the flusher send now (50 queued, 2 s passed or closed)?"""
        with self._lock:
            if self._off or not self._queue:
                return False
            if self._clock() < self._backoff_until:
                return False
            return (
                len(self._queue) >= SEND_AT_EVENTS
                or self._closed
                or self._clock() - self._last_send >= SEND_EVERY_SECONDS
            )

    def finished(self) -> bool:
        """Nothing more will ever be sent."""
        with self._lock:
            if self._off:
                return True
            if not self._closed:
                return False
            return not self._queue or self._expired_locked()


def _blank_strings(event: Mapping[str, Any]) -> dict[str, Any]:
    """The control plane's 2 KiB rule, applied before queuing.

    Every string value (``kind`` aside) of the event and of its fields
    becomes "?", so no single model-influenced event can push a batch or
    the D4a POST past the body cap.
    """
    out: dict[str, Any] = {}
    for key, value in event.items():
        out[key] = PLACEHOLDER if isinstance(value, str) and key != "kind" else value
    fields = event.get("fields")
    if isinstance(fields, Mapping):
        out["fields"] = {k: PLACEHOLDER if isinstance(v, str) else v for k, v in fields.items()}
        out["fields"]["normalised"] = True
    return out


def _error_class(token: ToolEventToken, result: object, explicit: str | None) -> str:
    if explicit is not None:
        return explicit if explicit in ERROR_CLASSES else "other"
    if token.refused:
        return ERROR_AUDIT_UNAVAILABLE
    if result is None:
        return ERROR_EXCEPTION
    if getattr(result, "ok", False):
        return ""
    if _audit_details(result).get("denied") is True:
        return ERROR_DENIED
    return ERROR_TOOL


# --- flusher -------------------------------------------------------------------


class ToolEventFlusher:
    """One daemon thread per process; one batch in flight per execution."""

    def __init__(self, *, start: bool = True, tick: float = FLUSHER_TICK_SECONDS) -> None:
        self._lock = threading.Lock()
        self._recorders: list[ToolEventRecorder] = []
        self._wake = threading.Event()
        self._tick = tick
        self._start = start
        self._stopped = False
        self._thread: threading.Thread | None = None

    def add(self, recorder: ToolEventRecorder) -> None:
        with self._lock:
            self._recorders.append(recorder)
            if self._start and (self._thread is None or not self._thread.is_alive()):
                self._thread = threading.Thread(target=self._run, name="skquad-tool-events", daemon=True)
                self._thread.start()

    def wake(self) -> None:
        self._wake.set()

    def stop(self) -> None:
        """Stop the thread after its current pass (tests)."""
        self._stopped = True
        self._wake.set()

    def recorders(self) -> list[ToolEventRecorder]:
        with self._lock:
            return list(self._recorders)

    def run_once(self) -> None:
        """One pass over every execution (the thread's loop body)."""
        for recorder in self.recorders():
            try:
                if recorder.due():
                    recorder.send_once(0.0, POST_TIMEOUT_SECONDS)
                if recorder.finished():
                    with self._lock:
                        if recorder in self._recorders:
                            self._recorders.remove(recorder)
            except Exception:  # noqa: BLE001 - the flusher never dies
                LOGGER.warning("tool events: flusher pass failed", exc_info=True)

    def _run(self) -> None:
        while not self._stopped:
            self._wake.wait(self._tick)
            self._wake.clear()
            self.run_once()


_FLUSHER: ToolEventFlusher | None = None
_FLUSHER_LOCK = threading.Lock()


def drain(timeout: float = SHUTDOWN_DRAIN_SECONDS, *, clock: Callable[[], float] = time.monotonic) -> None:
    """Give every queued event one last delivery attempt (S-428).

    Called when the runtime shuts down (SIGTERM). Shares one ``timeout``
    across every execution, in registration order. Never raises.
    """
    try:
        with _FLUSHER_LOCK:
            owner = _FLUSHER
        if owner is None:
            return
        pending = [r for r in owner.recorders() if r.pending]
        if not pending:
            return
        LOGGER.info("tool events: draining on shutdown", extra={"executions": len(pending)})
        deadline_at = clock() + timeout
        for recorder in pending:
            left = deadline_at - clock()
            if left <= 0:
                break
            try:
                recorder.drain(recorder._clock() + left)
            except Exception:  # noqa: BLE001 - shutdown goes on
                LOGGER.warning("tool events: drain failed", exc_info=True)
        left_over = sum(r.pending for r in pending)
        if left_over:
            LOGGER.warning("tool events: events undelivered at shutdown", extra={"events": left_over})
    except Exception:  # noqa: BLE001 - shutdown goes on
        LOGGER.warning("tool events: drain failed", exc_info=True)


def flusher() -> ToolEventFlusher:
    global _FLUSHER
    with _FLUSHER_LOCK:
        if _FLUSHER is None:
            _FLUSHER = ToolEventFlusher()
        return _FLUSHER


# --- registry (terminal helpers get only the task) ----------------------------

_REGISTRY: dict[str, ToolEventRecorder] = {}
_REGISTRY_LOCK = threading.Lock()


def open_recorder(task: object, client: object) -> ToolEventRecorder | None:
    """Create, register and open the recorder of a claimed execution.

    None when the task has no execution (chat path) or the client has no
    ``post_tool_events`` (test doubles). Never raises.
    """
    try:
        execution_id = str(getattr(task, "execution_id", "") or "")
        post = getattr(client, "post_tool_events", None)
        if not execution_id or not callable(post):
            return None
        flush_owner = flusher()
        recorder = ToolEventRecorder(
            task_id=str(getattr(task, "id", "")),
            execution_id=execution_id,
            fencing_token=str(getattr(task, "fencing_token", "") or ""),
            transport=lambda path, body, timeout: post(path, body, timeout),
            flusher=flush_owner,
        )
        with _REGISTRY_LOCK:
            _REGISTRY[execution_id] = recorder
        flush_owner.add(recorder)
        recorder.open()
        return recorder
    except Exception:  # noqa: BLE001 - recording never fails the task
        LOGGER.warning("tool events: recorder setup failed", exc_info=True)
        return None


def register(recorder: ToolEventRecorder) -> None:
    """Register a recorder built by the caller (tests, embedded use)."""
    with _REGISTRY_LOCK:
        _REGISTRY[recorder.execution_id] = recorder


def recorder_for(execution_id: str) -> ToolEventRecorder | None:
    if not execution_id:
        return None
    with _REGISTRY_LOCK:
        return _REGISTRY.get(execution_id)


def scope_for(execution_id: str) -> ToolEventScope | None:
    """The task-origin scope of an execution, or None when not recorded."""
    recorder = recorder_for(execution_id)
    return ToolEventScope(recorder) if recorder is not None else None


def close(execution_id: str, reason: str) -> None:
    """Close the execution's recorder (idempotent, never raises)."""
    recorder = recorder_for(execution_id)
    if recorder is not None:
        recorder.close(reason)


def release(execution_id: str) -> None:
    """Forget the execution; the flusher keeps it until it has drained."""
    with _REGISTRY_LOCK:
        _REGISTRY.pop(execution_id, None)
