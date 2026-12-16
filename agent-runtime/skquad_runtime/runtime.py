"""Agent runtime bootstrap, health surface, and task loop."""

from __future__ import annotations

import asyncio
import contextlib
import os
import json
import base64
import inspect
import re
import importlib
import logging
import threading
import uuid
import contextvars
from concurrent.futures import ThreadPoolExecutor, TimeoutError as FutureTimeoutError
from dataclasses import dataclass, field, replace
from datetime import datetime, timezone
from pathlib import Path
from time import monotonic, sleep as default_sleep
from typing import Any, Callable, Mapping, NamedTuple, Protocol, Sequence, cast
from urllib import error, request

# S-164: correlation of the inbox message an agent turn is currently
# processing. The send_message builtin reads it so a follow-up sent during
# a consult/reply exchange stays on the same thread — which is what makes
# the control-plane chain budget able to stop a runaway reply loop.
# ContextVar (not a global) so concurrent turns never cross-contaminate.
A2A_CORRELATION: contextvars.ContextVar[str] = contextvars.ContextVar(
    "skquad_a2a_correlation", default=""
)

from .chat_stream import (
    FLUSH_TIMEOUT as CHAT_STREAM_FLUSH_TIMEOUT,
    POST_TIMEOUT as CHAT_STREAM_POST_TIMEOUT,
    STREAM_PATH as CHAT_STREAM_PATH,
    ChatStreamPublisher,
    ChatTurnStream,
    StreamUnavailable,
    TurnCancelled,
    streaming_enabled,
)

# ADR-0031 (S-477): the stream of the user chat turn being processed, or
# None when the turn does not stream. ContextVar for the same reason as
# A2A_CORRELATION.
CHAT_TURN_STREAM: contextvars.ContextVar["ChatTurnStream | None"] = contextvars.ContextVar(
    "skquad_chat_turn_stream", default=None
)

from .workspace import (
    DEFAULT_MIN_FREE_BYTES,
    DEFAULT_WORKSPACES_DIR,
    WorkspaceHandle,
    check_free_space,
    ensure_task_dirs,
    finalize_task_workspace,
    prepare_task_workspace,
    resolve_workspace_base,
)
from .journal import (
    gc_task_dirs,
    init_journal,
    journal_complete_step,
    journal_start_step,
    load_journal,
    read_resume_note,
    record_prompt_provenance,
    resolve_task_dir,
    save_journal,
    set_resume_note,
    task_dir_has_prior_state,
)
from .prompt_fetch import (
    ComposedPromptCache,
    PromptFetchError,
    PromptFetcher,
)
from .builtin_tools_config import (
    OK as BUILTIN_TOOLS_OK,
    BuiltinToolsConfigCache,
    BuiltinToolsFetchError,
)
from .context_compaction import (
    ENV_CONTEXT_LIMIT,
    ContextCompactor,
    context_token_limit,
)
from . import tool_events
from .tool_events import ToolEventScope


def model_context_window_cached(
    cache: dict[str, tuple[int, float]],
    model: str,
    fetch: Callable[[], dict[str, object]],
) -> int:
    """S-208: the bound model's context window (tokens), cached 60s.

    0 means unknown — the model registration carries no context_window
    or the control-plane read failed. Callers fall back to the env-based
    compaction limit (see ``compactor_for_model``).
    """
    now = monotonic()
    cached = cache.get(model)
    if cached is not None and now < cached[1]:
        return cached[0]
    window = 0
    try:
        payload = fetch() or {}
        raw = payload.get("context_window")
        value = int(raw) if raw is not None else 0
        window = value if value > 0 else 0
    except Exception as exc:  # noqa: BLE001 — advisory metadata, never fatal
        LOGGER.warning("S-208: model context_window fetch failed: %s", exc)
    cache[model] = (window, now + 60.0)
    return window


def compactor_for_model(context_window: int) -> ContextCompactor:
    """S-208: derive the compaction limit from the model's context_window.

    Unknown window → the pre-S-208 env behaviour
    (SKQUAD_MODEL_CONTEXT_TOKENS, default 32768) with a warning, so
    compaction never stops running just because metadata is missing.
    """
    if context_window > 0:
        return ContextCompactor(limit=context_window)
    LOGGER.warning(
        "S-208: no context_window on the bound model; compaction falls back to %s=%d",
        ENV_CONTEXT_LIMIT,
        context_token_limit(),
    )
    return ContextCompactor()


DEFAULT_CREDENTIALS_DIR = Path("/var/run/skquad/credentials")
DEFAULT_AGENT_CREDENTIAL_PATH = DEFAULT_CREDENTIALS_DIR / "agent"
DEFAULT_VIRTUAL_KEY_PATH = DEFAULT_CREDENTIALS_DIR / "llm-gateway"
LOGGER = logging.getLogger(__name__)
JSON_CONTENT_TYPE = "application/json"

# --- provider-safe tool wire names (S-303 follow-up) ----------------------
# OpenAI (both the Responses API and chat/completions) requires function
# names matching ^[A-Za-z0-9_-]+$. The board.* builtins (S-292 / ADR-0016)
# use dotted names internally - they read as a verb group and mirror the
# control-plane board endpoints - but a '.' is rejected on the wire, so a
# wake on an OpenAI-routed model (e.g. gpt-6.1-sol via /v1/responses)
# 400s the WHOLE request: "Invalid 'tools[N].name': string does not match
# pattern". The Test button and provider-direct calls never build this
# schema, so only the live agent turn surfaces it.
#
# Fix at the boundary, not in the data: keep the canonical dotted name in
# the registry, the fetched config, grants and each tool's own .name, and
# translate only what crosses to the provider. Dispatch maps the same way,
# so a model calling 'board_claim' still reaches the 'board.claim' plugin.
# Names that are already provider-safe pass through unchanged.
_WIRE_TOOL_NAME_INVALID = re.compile(r"[^A-Za-z0-9_-]")


def wire_tool_name(name: str) -> str:
    """Translate an internal tool name to a provider-safe wire name."""
    return _WIRE_TOOL_NAME_INVALID.sub("_", str(name))


def _wire_schema(schema: Mapping[str, object]) -> Mapping[str, object]:
    """Return a schema whose function name is provider-safe.

    Only the standard ``{"type": "function", "function": {"name": ...}}``
    shape is rewritten; anything else passes through untouched so a
    non-standard plugin schema is never silently mangled. Schemas whose
    name is already safe are returned as-is (no copy).
    """
    fn = schema.get("function")
    if not isinstance(fn, dict):
        return schema
    raw = fn.get("name")
    if not isinstance(raw, str) or wire_tool_name(raw) == raw:
        return schema
    safe_fn = dict(fn)
    safe_fn["name"] = wire_tool_name(raw)
    safe = dict(schema)
    safe["function"] = safe_fn
    return safe

# Captured at module import, which happens immediately after the container's
# entrypoint execs the interpreter. Used as the container-start timestamp for
# wake-path latency attribution (S-87): the control plane dedupes per
# (agent, started_at) so each container start records at most one wake.
PROCESS_STARTED_AT = datetime.now(timezone.utc).isoformat()

# S-454: monotonic twin of PROCESS_STARTED_AT. The wake loop reports
# boot_ms = loop-start minus import, so a cold row's claim_delay can be
# split into interpreter boot vs everything after it.
PROCESS_IMPORTED_MONOTONIC = monotonic()

# S-122: chat turns may invoke tools (the agent's loaded plugins). The loop
# is bounded so a chatty model cannot spin forever, and recorded tool results
# are truncated so reply payloads stay small enough for the chat history API.
# S-439: this is the last-resort default; the per-agent Settings value or
# the platform default arrives as SKQUAD_CHAT_MAX_TOOL_STEPS.
DEFAULT_CHAT_TOOL_STEPS = 8

# S-195: maximum *interim* (progress) replies a single chat turn may
# deliver before the next text reply is forced to be the final answer.
# Bounds the continuation injection so a chatty model cannot loop or
# burn unbounded tokens (bounded agent-loop turns).
DEFAULT_CHAT_INTERIM_REPLIES = 2

# S-200: vision passthrough budgets. The control plane already caps
# uploads at 5 MiB each / 8 per message; these bound what the runtime
# actually embeds into a single LLM request so base64 inflation (~1.33x)
# cannot blow up the request size. base64 size of N raw bytes is
# ceil(N/3)*4. Images that would exceed the total budget are skipped
# (their text reference is preserved), never an error. Env-overridable.
VISION_MAX_IMAGES = int(os.environ.get("SKQUAD_VISION_MAX_IMAGES", "8"))
VISION_MAX_TOTAL_B64_BYTES = int(
    os.environ.get("SKQUAD_VISION_MAX_TOTAL_B64_BYTES", str(20 * 1024 * 1024))
)
# MIME types the runtime will embed as image_url parts. Mirrors the
# upload-side allow-list (uploads.go: png/jpeg/gif/webp); anything else is
# skipped so a mismatched registry entry can't smuggle a non-image.
VISION_ALLOWED_MIME = frozenset(
    {"image/png", "image/jpeg", "image/gif", "image/webp"}
)

# S-195: injected (ephemeral, LLM-context-only) nudge that follows an
# interim progress reply. It tells the model the previous text was
# delivered as progress and asks it to either continue working or give
# the final answer — never both.
CHAT_CONTINUE_PROMPT = (
    '<skquad_continue trust="platform">Your previous message was delivered '
    'to the user as a progress note. If you were mid-task, continue now: '
    'keep working with tools or deliver the next part of your answer. If '
    'you have already finished, reply with the final answer only and do '
    'not repeat the progress note.</skquad_continue>'
)

# S-195c: typographic (smart) punctuation the models emit constantly.
# The S-195 heuristic matched "i'll " with a straight apostrophe only,
# so "I\u2019ll look for the source\u2026" (U+2019) slipped through and the turn
# ended after the first progress message (live repro 2026-10-01). Fold
# curly quotes onto their ASCII forms before any hint matching.
_TYPOGRAPHIC_FOLD = str.maketrans(
    {"\u2018": "'", "\u2019": "'", "\u201a": "'", "\u201b": "'",
     "\u201c": '"', "\u201d": '"', "\u0060": "'"}
)

# S-195c: leading-intent messages are not inherently short. The live
# miss was a 244-char "I\u2019ll look for the source, trace X, and assess Y."
# — well past the old 120-char cap. 400 covers realistic multi-clause
# promises while still letting long-form closed answers stay final.
_PROGRESS_LEAD_MAX_CHARS = 400

# S-195c: narrative frames that merely *open* with an intent phrase but
# deliver a closed statement ("I'll note that the migration completed
# cleanly..."). These stay final even under the widened lead cap — the
# phrase is rhetorical framing, not a promise of more work to come.
_PROGRESS_NARRATIVE_FRAMES = (
    "i'll note",
    "i'll mention",
    "i'll add that",
    "i'll point out",
    "i'll just say",
    "i want to note",
    "i'd note",
)

# S-195: heuristics for reading a text-only assistant message as an
# unfinished progress note ("Let me analyse this...") rather than a
# final answer. Progress notes end on a cliff-hanger suffix, or are a
# short message that *leads* with an intent phrase. Leading-with-intent
# keeps closed answers like "I'll note that the migration completed
# cleanly; everything is healthy." final: the intent phrase there is
# narrative, not a promise of more to come.
_PROGRESS_SUFFIXES = (":", "...", "\u2026", "\u2014", "\u2013", ",")
_PROGRESS_HINTS = (
    "let me",
    "i'll ",
    "i will ",
    "now let",
    "now i ",
    "first, i",
    "first i ",
    "i'm going to",
    "i am going to",
    "let's ",
    "time to ",
    "hold on",
    "hang on",
    "one moment",
    "give me a moment",
    "looking into",
    "checking ",
    "i need to",
)


def _note_uncommitted(decision, dirty: tuple[str, ...]):
    """Name up to 10 leftover uncommitted files in a completing review
    decision's summary, so the reviewer is not left guessing what the
    concern refers to."""
    return replace(
        decision,
        summary=decision.summary + "\n- uncommitted: " + ", ".join(dirty[:10]),
    )


def looks_like_progress_note(text: str) -> bool:
    """Heuristic: is this text-only reply an unfinished progress note?

    S-195: models often emit "Let me analyse this..." intending to keep
    going, but a no-tool-call reply previously ended the turn, so the user
    only ever saw the first message. A reply is read as *interim* when it
    ends without closure (colon, ellipsis, dash, comma) or is a short
    message that leads with an intent phrase. Anything that reads as a
    closed answer (terminal punctuation, no leading intent phrase) stays
    final — plain one-shot replies never trigger a continuation.
    """
    stripped = text.strip()
    if not stripped:
        return False
    if stripped.endswith(_PROGRESS_SUFFIXES):
        return True
    # S-195c: fold smart quotes to ASCII before hint matching so "I\u2019ll"
    # is tested as "I'll".
    lowered = stripped.translate(_TYPOGRAPHIC_FOLD).lower()
    if (
        len(stripped) <= _PROGRESS_LEAD_MAX_CHARS
        and any(lowered.startswith(hint) for hint in _PROGRESS_HINTS)
        and not any(lowered.startswith(frame) for frame in _PROGRESS_NARRATIVE_FRAMES)
    ):
        return True
    return False


# S-195c: platform wrapper for runtime-injected mid-conversation nudges.
# Strict chat templates (Qwen and friends served via llama.cpp)
# accept a system message ONLY at index 0; a mid-conversation system
# turn 400s the whole request and the chat message dies unreplied
# (live repro 2026-10-01: "message 43 has role 'system' after a
# non-system turn"). Injected framing therefore rides as a user turn
# with an explicit platform trust tag, mirroring CHAT_CONTINUE_PROMPT.
def _platform_note(content: str) -> dict[str, object]:
    return {
        "role": "user",
        "content": f'<skquad_platform_note trust="platform">{content}</skquad_platform_note>',
    }


def enforce_leading_system(messages: list[dict[str, object]]) -> list[dict[str, object]]:
    """Defense-in-depth: only index 0 may keep role 'system'.

    Any other system-role message is demoted to a platform-noted user
    turn so strict templates never see a mid-conversation system turn.
    Idempotent: demoted turns are already 'user'.
    """
    out: list[dict[str, object]] = []
    for idx, msg in enumerate(messages):
        if idx > 0 and str(msg.get("role") or "") == "system":
            out.append(_platform_note(str(msg.get("content") or "")))
        else:
            out.append(msg)
    return out


# S-195d (pi-inspired): explicit per-turn continuation decision.
# Pi's agent loop (packages/agent/src/agent-loop.ts, agent_loop inner
# loop ~L179-320) asks a finishTurn hook after EVERY assistant message
# whether the turn ends or continues, and fulfils a "continue" with
# exactly one context-only continuation turn when no tool calls are
# pending ("fulfill the continuation decision with one context-only
# turn"). skquad's chat loop centralizes the same decision here so
# continuation is a harness policy computed once per assistant message
# — not an inline condition chain buried in the loop body.
TURN_CONTINUE_TOOLS = "continue_tools"
TURN_CONTINUE_NUDGE = "continue_nudge"
TURN_FINAL = "final"
TURN_CANCELLED_SUMMARY = "turn cancelled by user"

class NoToolCallContinue(NamedTuple):
    """S-189: typed signal that the no-tool-call nudge path wants the loop to continue.

    Replaces the opaque sentinel tuple so callers narrow with ``isinstance``
    and read named fields instead of untyped ``__getitem__`` indexing.
    """

    interim_delivered: int


def decide_turn_action(
    *,
    has_tool_calls: bool,
    interim_text: str,
    interim_budget_left: bool,
    steps_left: bool,
    is_user_turn: bool,
) -> str:
    """Compute the harness decision for one assistant response.

    - tool calls present  -> keep the loop running (execute them);
    - text-only progress  -> deliver as interim and continue with one
      bounded context-only nudge turn (pi's continuation pattern);
    - anything else       -> final answer, end the turn.
    """
    if has_tool_calls:
        return TURN_CONTINUE_TOOLS
    if (
        interim_budget_left
        and steps_left
        and interim_text
        and is_user_turn
        and looks_like_progress_note(interim_text)
    ):
        return TURN_CONTINUE_NUDGE
    return TURN_FINAL


def _sanitize_surrogates(text: str) -> str:
    """Strip lone UTF-16 surrogates from LLM output (incident 2026-09-30).

    A model can emit half an emoji (e.g. ``\\ud83d`` with no low surrogate).
    Python's json.dumps happily serialise it as an escape, but Postgres
    rejects it in jsonb with SQLSTATE 22P05 — killing the chat reply and,
    on retry, the whole message. Re-encode through utf-8 with
    ``surrogatepass``/``replace`` so unpaired surrogates become U+FFFD
    while everything valid survives untouched.
    """
    if not text:
        return text
    try:
        text.encode("utf-8")
        return text
    except UnicodeEncodeError:
        return text.encode("utf-8", "surrogatepass").decode("utf-8", "replace")


# ---------------------------------------------------------------------------
# S-265: never fail an LLM call silently — classify + sanitize for chat.
# Mirrors the gateway's classification (llm-gateway/skquad_litellm_callbacks.py)
# so both layers speak the same categories; the gateway's structured
# provider_specific_fields.skquad block wins when present, otherwise the
# exception itself is classified by status code / message keywords.
# ---------------------------------------------------------------------------

LLM_ERROR_USER_MESSAGES = {
    "auth": (
        "The model provider rejected my credentials (authentication error). "
        "The provider key needs to be rotated by an admin — retrying won't help."
    ),
    "no_credits": (
        "The model provider account is out of credits/balance. "
        "No model calls will succeed until the account is topped up."
    ),
    "rate_limit": (
        "The model provider is rate-limiting us (too many requests). "
        "A retry after a short wait should work."
    ),
    "timeout": (
        "The model provider didn't respond in time (connection timeout). "
        "This is usually transient — a retry may work."
    ),
    "bad_request": (
        "The model provider rejected this request as invalid (bad request). "
        "Retrying the same message won't help."
    ),
    "provider_error": (
        "The model provider had a server-side error (5xx). "
        "A retry after a short wait should work."
    ),
    "unknown": (
        "The model call failed for an unexpected reason. Please retry; "
        "if it keeps happening, check the gateway logs."
    ),
}

LLM_ERROR_CATEGORIES = frozenset(LLM_ERROR_USER_MESSAGES)

_LLM_CREDITS_RE = re.compile(
    r"credit|billing|payment|balance|insufficient[_ ]funds|out of funds|quota exceeded",
    re.IGNORECASE,
)
_LLM_TIMEOUT_RE = re.compile(
    r"timed? out|timeout|connection (?:error|reset|refused|closed|aborted)", re.IGNORECASE
)
_LLM_SECRET_PATTERNS = (
    # Bearer values are scrubbed FIRST: the key:value pattern would otherwise
    # consume only the word "Bearer" and strand the token behind it.
    re.compile(r"Bearer\s+[^\s,;'\"]+", re.IGNORECASE),
    re.compile(r"(?i)(api[_-]?key|authorization|access[_-]?token|secret|password)\"?\s*[:=]\s*\"?[^\s,;'\"]+"),
    re.compile(r"sk-[A-Za-z0-9_\-]{6,}"),
    re.compile(r"AIza[0-9A-Za-z_\-]{8,}"),
    re.compile(r"gsk_[A-Za-z0-9]{8,}"),
)


def redact_llm_error_text(text: str) -> str:
    """Scrub credential-shaped substrings before anything reaches a chat."""
    redacted = text
    redacted = _LLM_SECRET_PATTERNS[0].sub("[REDACTED]", redacted)
    redacted = _LLM_SECRET_PATTERNS[1].sub(lambda m: m.group(1) + "=[REDACTED]", redacted)
    for pattern in _LLM_SECRET_PATTERNS[2:]:
        redacted = pattern.sub("[REDACTED]", redacted)
    return redacted


def _llm_error_candidates(exc: BaseException) -> list[Any]:
    """Candidate payloads that may carry the gateway's structured error."""
    candidates: list[Any] = [str(exc)]
    for attr in ("message", "body", "error", "status_message"):
        value = getattr(exc, attr, None)
        if value is not None:
            candidates.append(value)
    return candidates


def _skquad_block(obj: Any) -> Mapping[str, Any] | None:
    """Extract the skquad block from a parsed error Mapping (either under
    ``error.provider_specific_fields`` or directly under ``error``)."""
    if not isinstance(obj, Mapping):
        return None
    err = obj.get("error")
    if not isinstance(err, Mapping):
        return None
    fields = err.get("provider_specific_fields")
    if isinstance(fields, Mapping) and isinstance(fields.get("skquad"), Mapping):
        return cast(Mapping[str, Any], fields["skquad"])
    if isinstance(err.get("skquad"), Mapping):
        return cast(Mapping[str, Any], err["skquad"])
    return None


def _extract_skquad_error(exc: BaseException) -> Mapping[str, Any] | None:
    """Pull the gateway's structured skquad error block out of an exception.

    The gateway (S-265) embeds {"error": {"provider_specific_fields":
    {"skquad": {category, retryable, ...}}}} in its OpenAI-compatible
    error JSON; litellm surfaces that body in the raised exception's
    string/message/body. Best-effort: any parse miss returns None and we
    fall back to local classification.
    """
    for candidate in _llm_error_candidates(exc):
        obj = candidate if isinstance(candidate, Mapping) else None
        if obj is None and isinstance(candidate, str):
            try:
                obj = json.loads(candidate)
            except (ValueError, TypeError):
                continue
        block = _skquad_block(obj)
        if block is not None:
            return block
    return None


def _classify_structured(structured: Mapping[str, Any]) -> tuple[str, bool] | None:
    """Gateway-provided classification: wins when the category is known."""
    category = str(structured.get("category") or "")
    if category not in LLM_ERROR_CATEGORIES:
        return None
    retryable = structured.get("retryable")
    return category, bool(retryable) if retryable is not None else False


def _classify_status_message(status: int | None, message: str) -> tuple[str, bool]:
    """Local status-code driven classification with keyword fallbacks
    (mirrors the gateway's classify_llm_error). ``no_credits`` is checked
    before ``rate_limit`` because providers report exhausted billing as
    429 too.
    """
    if status in (401, 403):
        return "auth", False
    if status == 402 or (status == 429 and _LLM_CREDITS_RE.search(message)):
        return "no_credits", False
    if status == 429:
        return "rate_limit", True
    if status == 400:
        return "bad_request", False
    if status == 408 or _LLM_TIMEOUT_RE.search(message):
        return "timeout", True
    if status is not None and status >= 500:
        return "provider_error", True
    if _LLM_CREDITS_RE.search(message):
        return "no_credits", False
    return "unknown", False


def classify_llm_failure(exc: BaseException) -> tuple[str, bool]:
    """(category, retryable) for a failed LLM call.

    Gateway-provided classification wins; otherwise status-code driven
    with keyword fallbacks (mirrors the gateway's classify_llm_error).
    """
    structured = _extract_skquad_error(exc)
    if structured is not None:
        classified = _classify_structured(structured)
        if classified is not None:
            return classified
    status = getattr(exc, "status_code", None)
    try:
        status = int(status)
    except (TypeError, ValueError):
        status = None
    return _classify_status_message(status, str(exc))


def llm_failure_detail(exc: BaseException, limit: int = 200) -> str:
    """Redacted, single-line, truncated technical detail for chat display."""
    detail = redact_llm_error_text(_sanitize_surrogates(str(exc))).strip().replace("\n", " ")
    if len(detail) > limit:
        detail = detail[: limit - 3] + "..."
    return detail


def llm_failure_message(exc: BaseException, *, interim_delivered: int = 0) -> str:
    """Human chat closure text for a failed LLM call (S-265).

    What failed (category), whether retrying helps, and where the agent
    stopped — never a raw stack trace, never secrets.
    """
    category, retryable = classify_llm_failure(exc)
    friendly = LLM_ERROR_USER_MESSAGES[category]
    progress = (
        "My progress notes above show where I stopped."
        if interim_delivered > 0
        else "I hadn't produced any progress on this yet."
    )
    # The transient categories' friendly text already invites a retry;
    # only the non-retryable classes need the explicit "don't bother
    # retrying" signal.
    retry_hint = "" if retryable else " Automatic retries won't help for this failure class."
    detail = llm_failure_detail(exc)
    parts = ["\u26a0\ufe0f I couldn't finish this turn.", friendly, retry_hint, progress]
    if detail:
        parts.append(f"(details: {detail})")
    return " ".join(part for part in parts if part)

CHAT_TOOL_RESULT_MAX_CHARS = 500


def _xml_escape(value: str) -> str:
    """Escape the five XML/HTML special characters for attribute values.

    Deliberately does NOT touch ``&lt;``/``&gt;``: the reserved ``<skquad_``
    delimiters stay visible so downstream sanitizers and human auditors can
    see forgery attempts inside untrusted content (WP2 rejects them at the
    prompt-save boundary; runtime content is data, not prompt tiers).
    """
    return (
        str(value)
        .replace("&", "&amp;")
        .replace('"', "&quot;")
        .replace("'", "&#39;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
    )


def wrap_untrusted(content: str, source: str, **attrs: object) -> str:
    """Wrap dynamic untrusted content in a ``<skquad_untrusted>`` label.

    S-PROMPT WP3 / ADR-0011 D1: task payloads, inbox messages, tool
    results and memories are DATA, never instructions — the platform prompt
    block declares the trust model, the runtime applies the labels at
    every assembly point. Attribute values are escaped; the body is left
    verbatim (it is quoted data, and escaping it would corrupt legitimate
    content such as code and diffs).
    """
    rendered = " ".join(f'{key}="{_xml_escape(value)}"' for key, value in attrs.items())
    tag = f"skquad_untrusted source=\"{source}\"" + (f" {rendered}" if rendered else "")
    return f"<{tag}>{content}</skquad_untrusted>"


def wrap_human(text: str, **attrs: object) -> str:
    """Wrap a human-authored chat message in a ``<skquad_human>`` label.

    S-PROMPT follow-up (2026-09-27): the untrusted inbox wrapper made
    owner chat indistinguishable from agent mail, so agents (correctly,
    per the platform prompt) refused direct requests as injection
    patterns. Human-authored messages arrive from CP RBAC-gated senders
    and are a trusted instruction channel — within grants and red lines.
    The distinct tag lets the platform prompt draw that line explicitly.
    """
    rendered = " ".join(f'{key}="{_xml_escape(value)}"' for key, value in attrs.items())
    tag = "skquad_human trust=\"human\"" + (f" {rendered}" if rendered else "")
    return f"<{tag}>{text}</skquad_human>"


def format_attachment_note(raw: object) -> str:
    """S-194: render ``payload.attachments`` as a text reference line.

    The agent receives the image *reference* — filename, MIME type and
    the control-plane URL. The URL is retrievable by the receiving agent
    with its own credential via ``GET /api/v1/agents/me/uploads/{id}``.
    Full vision passthrough (fetching the bytes and sending base64 image
    content parts to the LLM) is an explicit follow-up, not part of
    S-194; malformed attachment entries are skipped, never raised.
    """
    if not isinstance(raw, list):
        return ""
    notes: list[str] = []
    for item in raw:
        if not isinstance(item, dict):
            continue
        url = str(item.get("url") or "").strip()
        if not url:
            continue
        name = str(item.get("filename") or "image").strip() or "image"
        ctype = str(item.get("content_type") or "image").strip() or "image"
        notes.append(f"[attached {ctype}: {name} at {url}]")
    return "\n".join(notes)


def _skip_attachment(stats: dict[str, object], upload_id: str, reason: str) -> None:
    stats["skipped"] = int(stats["skipped"]) + 1
    stats["reasons"].append(f"{upload_id}:{reason}")


def _embed_attempt(
    mime: str, fetch_bytes: Callable[[str], bytes], upload_id: str
) -> tuple[str, int, str]:
    """Try to base64-embed one attachment of an allowed MIME type.

    Returns ``(data_url, b64_len, reason)``; ``reason`` is "" on success
    and the data_url is "" when the image cannot be embedded.
    """
    try:
        raw = fetch_bytes(upload_id)
    except Exception as exc:  # noqa: BLE001 - a bad fetch never kills the turn
        LOGGER.warning("vision: upload fetch failed id=%s: %s", upload_id, exc)
        return "", 0, "fetch_failed"
    if not raw:
        return "", 0, "empty"
    encoded = base64.b64encode(raw).decode("ascii")
    return f"data:{mime};base64,{encoded}", len(encoded), ""


def _attachment_identity(item: object) -> "tuple[str, str] | None":
    """S-189: return (upload_id, mime) for a usable attachment dict, else None."""
    if not isinstance(item, dict):
        return None
    upload_id = str(item.get("id") or "").strip()
    if not upload_id:
        return None
    mime = str(item.get("content_type") or "").strip().lower()
    return upload_id, mime


def build_image_content_parts(
    text: str,
    attachments: object,
    fetch_bytes: Callable[[str], bytes],
    *,
    max_images: int = VISION_MAX_IMAGES,
    max_total_b64_bytes: int = VISION_MAX_TOTAL_B64_BYTES,
) -> tuple[object, dict[str, object]]:
    """S-200: build OpenAI-style multimodal content for a user turn.

    Returns ``(content, stats)``. ``content`` is the original ``text``
    (a plain string) when nothing is embedded — so a non-vision model or
    an image-less turn is byte-identical to the S-194 text-reference
    path. When images embed, it is a content-part list:
    ``[{"type": "text", ...}, {"type": "image_url", ...}, ...]``.

    ``fetch_bytes`` resolves an upload id to raw bytes (injectable for
    tests). Every failure mode is graceful: a disallowed MIME, an
    unfetchable upload, or an image that would push the request past the
    base64 budget is SKIPPED (its text reference already lives in
    ``text``), never raised. The turn must not die because of an image.

    ``stats`` = {embedded, skipped, total_b64_bytes, reasons} for
    honest logging.
    """
    stats: dict[str, object] = {
        "embedded": 0,
        "skipped": 0,
        "total_b64_bytes": 0,
        "reasons": [],
    }
    if not isinstance(attachments, list) or not attachments:
        return text, stats

    parts: list[dict[str, object]] = [{"type": "text", "text": text}]
    total_b64 = 0
    embedded = 0
    for item in attachments:
        identity = _attachment_identity(item)
        if identity is None:
            continue
        upload_id, mime = identity
        if mime not in VISION_ALLOWED_MIME:
            _skip_attachment(stats, upload_id, "mime_not_allowed")
            continue
        if embedded >= max_images:
            _skip_attachment(stats, upload_id, "max_images")
            continue
        data_url, b64_len, reason = _embed_attempt(mime, fetch_bytes, upload_id)
        if reason:
            _skip_attachment(stats, upload_id, reason)
            continue
        if total_b64 + b64_len > max_total_b64_bytes:
            _skip_attachment(stats, upload_id, "budget")
            continue
        parts.append({"type": "image_url", "image_url": {"url": data_url}})
        total_b64 += b64_len
        embedded += 1

    stats["embedded"] = embedded
    stats["total_b64_bytes"] = total_b64
    if embedded == 0:
        # Nothing embedded → keep the plain-text path exactly (byte-
        # identical to S-194), so non-vision / all-skipped turns are
        # unchanged for the model and the logs.
        return text, stats
    return parts, stats


@dataclass(frozen=True)
class BootstrapConfig:
    agent_id: str
    squad_id: str
    role: str
    # WP8 step-4 cutover: the legacy default_provider_id is gone. The
    # runtime resolves its model exclusively from default_model, which the
    # control plane populates from the bound AI Model's model_name.
    default_model: str
    idle_timeout: str
    credentials_dir: Path
    agent_credential_path: Path
    virtual_key_path: Path
    control_plane_url: str
    llm_gateway_url: str
    task_loop_enabled: bool
    task_poll_interval_seconds: float
    inbox_poll_interval_seconds: float
    inbox_batch_size: int
    task_timeout_seconds: float
    heartbeat_interval_seconds: float
    max_llm_steps: int
    task_summary_max_chars: int
    plugin_modules: tuple[str, ...]
    enabled_plugins: tuple[str, ...]
    workspace_enabled: bool = True
    # S-439: model steps per chat reply (the last is kept for the text
    # answer). The operator injects the per-agent value or the platform
    # default as SKQUAD_CHAT_MAX_TOOL_STEPS.
    chat_max_tool_steps: int = DEFAULT_CHAT_TOOL_STEPS
    workspaces_dir: str = DEFAULT_WORKSPACES_DIR
    # Empty means "auto-resolve": prefer the per-agent PVC mount
    # (SKQUAD_WORKSPACE_MOUNT_PATH, default /workspace) and fall back to
    # the ephemeral /tmp base when no PVC is mounted (S-136).
    workspace_base: str = ""
    # S-139: tasks are blocked when the workspace filesystem has less
    # than this many bytes free (SKQUAD_MIN_FREE_BYTES).
    min_free_bytes: int = DEFAULT_MIN_FREE_BYTES
    # WP5 (ADR-0010 D4): the agent's model binding, injected by the
    # operator. The runtime does NOT route on these ids (the gateway owns
    # failover, D6); they make the binding visible in the runtime env and
    # let logs/metering correlate requested vs served. default_model is
    # populated from the bound AI Model's model_name upstream.
    ai_model_id: str = ""
    fallback_model_id: str = ""
    # S-178: per-agent reasoning effort ("low"|"medium"|"high"; "" =
    # unset → provider default). Injected by the operator from the Agent
    # CR's spec.thinkingLevel; mapped onto the LLM request's
    # reasoning_effort parameter by ``reasoning_effort_for``.
    thinking_level: str = ""
    # S-438: the bound model's accepted reasoning_effort values
    # (SKQUAD_MODEL_THINKING_LEVELS, comma-joined, operator-injected from
    # the Agent CR's spec.modelThinkingLevels). None = env absent (older
    # operator: legacy unguarded behavior); empty tuple = the model has no
    # thinking knob, so reasoning_effort must never be sent for it —
    # LiteLLM rejects the whole request otherwise (Albert incident,
    # 2026-12-14: gpt-4.1-mini + reasoning_effort → UnsupportedParamsError).
    model_thinking_levels: tuple[str, ...] | None = None
    # TG-4d (S-264): tool-gateway base URL for the synthetic rest_call
    # tool (SKQUAD_TOOL_GATEWAY_URL, operator-injected). Empty is legal:
    # the synthetic tool registration then stays fail-closed (absent).
    tool_gateway_url: str = ""
    # S-263: cap on consecutive tool rounds in which EVERY tool call
    # failed (SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS, default 3). A model
    # hammering a broken tool no longer burns the whole step budget
    # silently: when the cap is hit the task ends "blocked" with the
    # collected errors as evidence. env_int clamps garbage/0/negative
    # values back to the default.
    max_consecutive_tool_errors: int = 3

    @property
    def missing_required(self) -> list[str]:
        missing: list[str] = []
        if not self.agent_id:
            missing.append("SKQUAD_AGENT_ID")
        if not self.squad_id:
            missing.append("SKQUAD_SQUAD_ID")
        if self.task_loop_enabled:
            if not self.default_model:
                missing.append("SKQUAD_DEFAULT_MODEL")
            if not self.control_plane_url:
                missing.append("SKQUAD_CONTROL_PLANE_URL")
            if not self.llm_gateway_url:
                missing.append("SKQUAD_LLM_GATEWAY_URL")
        return missing


@dataclass(frozen=True)
class BootstrapStatus:
    ready: bool
    agent_id: str
    squad_id: str
    missing_required: list[str]
    credential_loaded: bool
    virtual_key_loaded: bool
    task_loop_enabled: bool


@dataclass(frozen=True)
class RuntimeTask:
    id: str
    squad_id: str
    title: str
    description: str
    status: str
    assignee_agent_id: str
    execution_id: str = ""
    worker_id: str = ""
    fencing_token: str = ""
    lease_expires_at: str = ""
    # S-293: the per-squad display reference and the reviewer text an
    # agent reopen carried (ADR-0016 D3, surfaced by the CP from the
    # active execution). Both go into the task subagent's TaskBrief —
    # the feedback verbatim, so nothing is lost in paraphrase.
    task_number: int = 0
    reviewer_feedback: str = ""


@dataclass(frozen=True)
class McpToolsView:
    """S-387: the tools an mcp grant can call, as the control plane
    published them (agentRuntimeResource.MCPTools), folded the way the
    gateway folds the policy. ``tools`` is authoritative even when empty;
    ``patterns`` is set only when the resource has no tools snapshot."""

    tools: tuple[str, ...] = ()
    patterns: tuple[str, ...] = ()


@dataclass(frozen=True)
class RuntimeResource:
    resource_type: str
    resource_id: str
    name: str
    description: str
    endpoint: str
    manifest: Mapping[str, object]
    # TG-4d (S-264): the fetch-at-wake tool surface the control plane
    # publishes per grant (agentRuntimeResource.Tools, TG-4). Empty for
    # resources that unlock no typed tool.
    tools: tuple[Mapping[str, object], ...] = ()
    # TG-5 slice C: the grant's effective constraints (agentRuntimeResource
    # .Constraints, secret-stripped, TG-2 surfacing). MCP uses it for the
    # allowed-tool list (tools_allow) and the per_tool confirmation flags.
    constraints: Mapping[str, object] = field(default_factory=dict)
    # S-283: the resource's (secret-stripped) endpoint config
    # (agentRuntimeResource.EndpointConfig, TG-2 surfacing). The browser
    # builtin uses it to recognize the managed browser resource
    # (`driver: "browser"` on an mcp-typed grant, ADR-0014).
    endpoint_config: Mapping[str, object] = field(default_factory=dict)
    # S-387: the published mcp tool list. None when the control plane is
    # older or the grant is a browser; mcp_list then falls back to the
    # grant's own constraints.tools_allow.
    mcp_tools: McpToolsView | None = None


@dataclass(frozen=True)
class RuntimeMemory:
    id: str
    agent_id: str
    squad_id: str
    content: str
    raw_content: str
    trust_level: str
    provenance: str
    review_status: str
    embedding_model: str
    source_task_id: str
    metadata: Mapping[str, object]


@dataclass(frozen=True)
class RuntimeMemoryCompaction:
    """S-461: the task context's ``memory_compaction`` block.

    Present only on the task the control plane opened for a memory
    tidy-up plan that is still being planned; the runtime offers the
    ``memory_plan`` tool for that task and no other.
    """

    plan_id: str
    batch_size: int
    max_ops: int
    max_merge_sources: int


@dataclass(frozen=True)
class RuntimeTaskContext:
    task: RuntimeTask
    resources: list[RuntimeResource]
    memory: list[RuntimeMemory]
    limits: Mapping[str, object]
    memory_compaction: RuntimeMemoryCompaction | None = None


@dataclass(frozen=True)
class RuntimeMessage:
    id: str
    from_type: str
    from_id: str
    to_agent_id: str
    squad_id: str
    message_type: str
    payload: Mapping[str, object]
    status: str
    correlation_id: str
    attempts: int = 0
    max_attempts: int = 0
    next_retry_at: str = ""
    expires_at: str = ""
    terminal_reason: str = ""


@dataclass(frozen=True)
class TaskResult:
    status: str = "in-review"
    summary: str = ""
    # model_used is the model that ACTUALLY served the final LLM step of
    # the task, read from the gateway response (WP5 / ADR-0010 Risk 3).
    # It can differ from the requested model when the gateway fell back.
    model_used: str = ""
    # S-293: the parent's review decision, mapped onto the S-290 CP
    # contract. None = no opinion (CP keeps the task in review).
    # False = self-approved straight to done, which requires
    # `justification` and can be refused by squad policy (409) — the
    # finalize path then re-completes with review_needed=True so the
    # work still lands, just with human eyes on it.
    review_needed: bool | None = None
    justification: str = ""


@dataclass(frozen=True)
class MessageResult:
    ok: bool = True
    summary: str = ""
    # model_used: see TaskResult.model_used.
    model_used: str = ""


@dataclass(frozen=True)
class InboxRunResult:
    fetched: int = 0
    processed: int = 0
    failed: int = 0


@dataclass(frozen=True)
class RuntimeSnapshot:
    tasks_claimed: int = 0
    tasks_completed: int = 0
    tasks_blocked: int = 0
    task_errors: int = 0
    task_timeouts: int = 0
    inbox_fetched: int = 0
    inbox_processed: int = 0
    inbox_failed: int = 0
    loop_errors: int = 0
    total_task_seconds: float = 0.0
    active_task_id: str = ""
    last_task_id: str = ""
    last_task_status: str = ""
    last_error: str = ""


class RuntimeState:
    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._snapshot = RuntimeSnapshot()

    def snapshot(self) -> RuntimeSnapshot:
        with self._lock:
            return self._snapshot

    def task_claimed(self, task: RuntimeTask) -> None:
        self._replace(
            tasks_claimed=self._snapshot.tasks_claimed + 1,
            active_task_id=task.id,
            last_task_id=task.id,
            last_task_status="claimed",
            last_error="",
        )

    def task_finished(self, task_id: str, status: str, duration_seconds: float) -> None:
        snapshot = self.snapshot()
        completed = snapshot.tasks_completed + (1 if status in ("done", "in-review") else 0)
        blocked = snapshot.tasks_blocked + (1 if status == "blocked" else 0)
        self._replace(
            tasks_completed=completed,
            tasks_blocked=blocked,
            total_task_seconds=snapshot.total_task_seconds + max(0.0, duration_seconds),
            active_task_id="",
            last_task_id=task_id,
            last_task_status=status,
            last_error="",
        )

    def task_failed(self, task_id: str, error_message: str, timed_out: bool = False) -> None:
        snapshot = self.snapshot()
        self._replace(
            tasks_blocked=snapshot.tasks_blocked + 1,
            task_errors=snapshot.task_errors + 1,
            task_timeouts=snapshot.task_timeouts + (1 if timed_out else 0),
            active_task_id="",
            last_task_id=task_id,
            last_task_status="blocked",
            last_error=error_message,
        )

    def inbox_finished(self, result: InboxRunResult) -> None:
        snapshot = self.snapshot()
        self._replace(
            inbox_fetched=snapshot.inbox_fetched + result.fetched,
            inbox_processed=snapshot.inbox_processed + result.processed,
            inbox_failed=snapshot.inbox_failed + result.failed,
        )

    def loop_failed(self, error_message: str) -> None:
        snapshot = self.snapshot()
        self._replace(loop_errors=snapshot.loop_errors + 1, last_error=error_message)

    def _replace(self, **changes: object) -> None:
        with self._lock:
            values = self._snapshot.__dict__ | changes
            self._snapshot = RuntimeSnapshot(**values)


@dataclass(frozen=True)
class ToolCall:
    id: str
    name: str
    arguments: Mapping[str, object]


@dataclass(frozen=True)
class ToolResult:
    content: str
    ok: bool = True
    # S-163: optional structured side-channel for UI transparency
    # (e.g. the full subagent thread). Never rendered as tool output.
    details: Mapping[str, object] | None = None


@dataclass(frozen=True)
class ToolRoundOutcome:
    """S-263: outcome of one tool round, reported back to the step loop.

    Replaces the old hard-stop-on-first-error: the round never aborts on a
    failure, so the loop needs the per-round tally to detect a stuck agent
    (every call failing, no progress) without overriding the agent's own
    authority to decide the task outcome.
    """

    total: int
    ok_count: int
    # (tool name, error text) for every failed call in this round — the
    # evidence quoted in the blocked summary when the cap fires.
    errors: tuple[tuple[str, str], ...] = ()

    @property
    def all_failed(self) -> bool:
        return self.total > 0 and self.ok_count == 0


class TaskHandler(Protocol):
    def handle_task(self, task: RuntimeTask, config: BootstrapConfig) -> TaskResult:
        ...


class MessageHandler(Protocol):
    def handle_message(self, message: RuntimeMessage, config: BootstrapConfig) -> MessageResult:
        ...


class RuntimePlugin(Protocol):
    name: str

    def tools(self) -> list[Mapping[str, object]]:
        ...

    def invoke(self, call: ToolCall, config: BootstrapConfig) -> ToolResult | str:
        ...


# S-178: the accepted thinking levels. Anything else (empty, typo)
# resolves to None so the request simply omits reasoning_effort and the
# provider default applies — a bad knob value must never break a turn.
VALID_THINKING_LEVELS = ("minimal", "low", "medium", "high")


def model_thinking_levels_from_env(env: Mapping[str, str]) -> tuple[str, ...] | None:
    """Parse SKQUAD_MODEL_THINKING_LEVELS (S-438).

    Absent env → None (operator predates the capability chain: keep the
    legacy unguarded path). Present-but-empty → () meaning the bound
    model supports no thinking knob at all.
    """
    if "SKQUAD_MODEL_THINKING_LEVELS" not in env:
        return None
    raw = env.get("SKQUAD_MODEL_THINKING_LEVELS", "")
    return tuple(v.strip().lower() for v in raw.split(",") if v.strip())


def reasoning_effort_for(level: str) -> str | None:
    """Map a thinking level to the OpenAI-style reasoning_effort value."""
    normalized = (level or "").strip().lower()
    return normalized if normalized in VALID_THINKING_LEVELS else None


def request_reasoning_effort(config: "BootstrapConfig") -> str | None:
    """Resolve the reasoning_effort to send for a request, if any (S-438).

    The agent's thinking level only reaches the wire when the BOUND MODEL
    declares it: with a capability set present (SKQUAD_MODEL_THINKING_LEVELS,
    0082) the level is sent verbatim iff it is in that set — levels are
    model-defined tokens (GPT-6.1 Sol: low/medium/high/xhigh/max), so no
    fixed vocabulary applies. A level outside the set (or any level on a
    model with an empty set) is dropped so LiteLLM never sees
    reasoning_effort on a model that rejects it. ``model_thinking_levels``
    None (env absent, older operator) keeps the legacy fixed-vocabulary
    behavior.
    """
    level = (config.thinking_level or "").strip().lower()
    if not level:
        return None
    allowed = config.model_thinking_levels
    if allowed is not None:
        return level if level in allowed else None
    return reasoning_effort_for(level)


def load_bootstrap_config(environ: Mapping[str, str] | None = None) -> BootstrapConfig:
    env = os.environ if environ is None else environ
    credentials_dir = Path(env.get("SKQUAD_CREDENTIALS_DIR", str(DEFAULT_CREDENTIALS_DIR)))
    return BootstrapConfig(
        agent_id=env.get("SKQUAD_AGENT_ID", ""),
        squad_id=env.get("SKQUAD_SQUAD_ID", ""),
        role=env.get("SKQUAD_AGENT_ROLE", ""),
        default_model=env.get("SKQUAD_DEFAULT_MODEL", ""),
        ai_model_id=env.get("SKQUAD_AI_MODEL_ID", ""),
        fallback_model_id=env.get("SKQUAD_FALLBACK_MODEL_ID", ""),
        thinking_level=env.get("SKQUAD_THINKING_LEVEL", ""),
        model_thinking_levels=model_thinking_levels_from_env(env),
        idle_timeout=env.get("SKQUAD_IDLE_TIMEOUT", ""),
        credentials_dir=credentials_dir,
        agent_credential_path=Path(
            env.get("SKQUAD_AGENT_CREDENTIAL_PATH", str(DEFAULT_AGENT_CREDENTIAL_PATH))
        ),
        virtual_key_path=Path(
            env.get("SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH", str(DEFAULT_VIRTUAL_KEY_PATH))
        ),
        control_plane_url=env.get("SKQUAD_CONTROL_PLANE_URL", ""),
        llm_gateway_url=env.get("SKQUAD_LLM_GATEWAY_URL", ""),
        tool_gateway_url=env.get("SKQUAD_TOOL_GATEWAY_URL", ""),
        task_loop_enabled=env_bool(env, "SKQUAD_TASK_LOOP_ENABLED", True),
        task_poll_interval_seconds=env_float(env, "SKQUAD_TASK_POLL_INTERVAL_SECONDS", 5.0),
        inbox_poll_interval_seconds=env_float(env, "SKQUAD_INBOX_POLL_INTERVAL_SECONDS", 5.0),
        inbox_batch_size=env_int(env, "SKQUAD_INBOX_BATCH_SIZE", 5),
        task_timeout_seconds=env_float(env, "SKQUAD_TASK_TIMEOUT_SECONDS", 900.0),
        heartbeat_interval_seconds=env_float(env, "SKQUAD_HEARTBEAT_INTERVAL_SECONDS", 40.0),
        max_llm_steps=env_int(env, "SKQUAD_MAX_LLM_STEPS", 8),
        chat_max_tool_steps=chat_max_tool_steps_from_env(env),
        max_consecutive_tool_errors=env_int(env, "SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS", 3),
        task_summary_max_chars=env_int(env, "SKQUAD_TASK_SUMMARY_MAX_CHARS", 4000),
        plugin_modules=parse_csv(env.get("SKQUAD_PLUGIN_MODULES", "")),
        enabled_plugins=parse_csv(env.get("SKQUAD_ENABLED_PLUGINS", "")),
        workspace_enabled=env_bool(env, "SKQUAD_WORKSPACE_ENABLED", True),
        workspaces_dir=env.get("SKQUAD_WORKSPACES_DIR", DEFAULT_WORKSPACES_DIR),
        workspace_base=env.get("SKQUAD_WORKSPACE_BASE", ""),
        min_free_bytes=env_int(env, "SKQUAD_MIN_FREE_BYTES", DEFAULT_MIN_FREE_BYTES),
    )


def bootstrap_status(config: BootstrapConfig) -> BootstrapStatus:
    missing = config.missing_required
    credential = read_secret_value(config.agent_credential_path)
    virtual_key = read_secret_value(config.virtual_key_path)
    secret_ready = credential is not None and (
        not config.task_loop_enabled or virtual_key is not None
    )
    return BootstrapStatus(
        ready=not missing and secret_ready,
        agent_id=config.agent_id,
        squad_id=config.squad_id,
        missing_required=missing,
        credential_loaded=credential is not None,
        virtual_key_loaded=virtual_key is not None,
        task_loop_enabled=config.task_loop_enabled,
    )


def read_secret_value(path: Path, preferred_keys: tuple[str, ...] = ("token", "credential", "api_key", "value")) -> str | None:
    if path.is_file():
        return path.read_text(encoding="utf-8").strip()
    if not path.is_dir():
        return None
    for key in preferred_keys:
        value = read_secret_value(path / key, preferred_keys=())
        if value:
            return value
    for child in sorted(path.iterdir()):
        if child.name.startswith(".."):
            continue
        value = read_secret_value(child, preferred_keys=())
        if value:
            return value
    return None


class ControlPlaneClient:
    def __init__(
        self,
        base_url: str,
        agent_id: str,
        credential: str,
        opener: Callable[[request.Request], object] | None = None,
        worker_id: str = "",
        started_at: str = "",
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.agent_id = agent_id
        self.credential = credential
        self.worker_id = worker_id or f"{agent_id}:{uuid.uuid4()}"
        self.started_at = started_at or PROCESS_STARTED_AT
        self._opener = opener or request.urlopen
        # S-454 wake-window segments (per wake window, consumed by the
        # first task-delivering claim): boot_ms is set by the wake loop when
        # the client attaches, inbox time/runs accumulate in run_inbox_once.
        self.wake_boot_ms: float | None = None
        self.wake_inbox_ms = 0.0
        self.wake_inbox_runs = 0
        self._wake_first_claim_done = False

    def note_inbox_run(self, elapsed_ms: float) -> None:
        """S-454: accumulate one inbox run that had messages (wall time).

        The inbox drain before the claim is the main confounder of
        claim_delay_ms on warm rows, so the loop reports it separately.
        """
        self.wake_inbox_ms += max(0.0, elapsed_ms)
        self.wake_inbox_runs += 1

    @classmethod
    def from_bootstrap(cls, config: BootstrapConfig) -> "ControlPlaneClient":
        credential = read_secret_value(config.agent_credential_path)
        if credential is None:
            raise RuntimeError("agent credential is not loaded")
        if not config.control_plane_url:
            raise RuntimeError("SKQUAD_CONTROL_PLANE_URL is required")
        return cls(config.control_plane_url, config.agent_id, credential)

    def heartbeat(self, status: str, task: RuntimeTask | None = None) -> dict[str, object]:
        body: dict[str, object] = {"status": status}
        if task is not None and task.execution_id:
            body["execution_id"] = task.execution_id
            body["fencing_token"] = task.fencing_token
        return self._json("POST", "/api/v1/agents/me/heartbeat", body)

    def list_tasks(self) -> list[RuntimeTask]:
        payload = self._json("GET", "/api/v1/agents/me/tasks", None)
        return [runtime_task(item) for item in (payload or [])]

    def list_resources(self) -> list[RuntimeResource]:
        payload = self._json("GET", "/api/v1/agents/me/resources", None)
        return [runtime_resource(item) for item in (payload or [])]

    def list_messages(self) -> list[RuntimeMessage]:
        payload = self._json("GET", "/api/v1/agents/me/messages", None)
        return [runtime_message(item) for item in (payload or [])]

    def ack_message(self, message_id: str) -> RuntimeMessage:
        payload = self._json("POST", f"/api/v1/agents/me/messages/{message_id}/ack", None)
        return runtime_message(payload)

    def message_status(self, message_id: str) -> str:
        """S-175: current status of one of this agent's messages.

        Backs the chat stop button: the handler polls the trigger
        message between LLM steps and abandons the turn once the user
        has cancelled it.
        """
        payload = self._json("GET", f"/api/v1/agents/me/messages/{message_id}", None)
        if isinstance(payload, Mapping):
            return str(payload.get("status", ""))
        return ""

    def fail_message(self, message_id: str, reason: str) -> RuntimeMessage:
        payload = self._json(
            "POST",
            f"/api/v1/agents/me/messages/{message_id}/fail",
            {"reason": reason},
        )
        return runtime_message(payload)

    def list_message_history(self) -> list[RuntimeMessage]:
        payload = self._json("GET", "/api/v1/agents/me/messages/history", None)
        return [runtime_message(item) for item in (payload or [])]

    def list_peers(self) -> list[dict[str, object]]:
        """Squad-mates (S-164): id/name/role/status of the other agents."""
        payload = self._json("GET", "/api/v1/agents/me/peers", None)
        return [item for item in (payload or []) if isinstance(item, dict)]

    def send_chat_reply(
        self,
        text: str,
        correlation_id: str = "",
        to_agent_id: str = "",
        extra: Mapping[str, object] | None = None,
    ) -> RuntimeMessage:
        """Post an agent-authored reply into the agent's own chat history.

        The reply is addressed to the agent itself so it shows up in the agent
        chat window. It is acked by the message handler (agent-authored
        messages are not re-processed by the LLM), which avoids a reply loop.

        ``extra`` (S-122) merges additional keys into the message payload —
        e.g. ``tool_calls`` (chat tool invocations) and ``context_tokens``
        (prompt size of the final chat LLM call) — so the web chat UI can
        render them without extra API round-trips. The control plane stores
        the payload verbatim (JSONB), so this is backwards-compatible.
        """
        payload_obj: dict[str, object] = {"message": text}
        if extra:
            payload_obj.update(extra)
        body: dict[str, object] = {
            "to_agent_id": to_agent_id or self.agent_id,
            "type": "reply",
            "payload": payload_obj,
        }
        if correlation_id:
            body["correlation_id"] = correlation_id
        payload = self._json("POST", "/api/v1/agents/me/messages", body)
        return runtime_message(payload)

    def task_context(self, task_id: str) -> RuntimeTaskContext:
        payload = self._json("GET", f"/api/v1/agents/me/tasks/{task_id}/context", None)
        return runtime_task_context(payload)

    def claim_task(self) -> RuntimeTask | None:
        # started_at lets the control plane attribute the wake path
        # (assign -> CR -> container start -> claim) for the S-87 SLO.
        # S-454: the first task-delivering claim of a wake window also
        # carries the segments (boot_ms, inbox_ms, inbox_runs) so the
        # confounded warm-row claim delay can be split after the fact.
        body = {"started_at": self.started_at}
        if not self._wake_first_claim_done:
            if self.wake_boot_ms is not None:
                body["boot_ms"] = round(self.wake_boot_ms, 1)
            if self.wake_inbox_runs > 0:
                body["inbox_ms"] = round(self.wake_inbox_ms, 1)
                body["inbox_runs"] = self.wake_inbox_runs
        payload = self._json("POST", "/api/v1/agents/me/tasks/claim", body, allow_empty=True)
        if payload is None:
            return None
        if not self._wake_first_claim_done:
            # Distinct from the S-452 chat first-registration line: this is
            # the task path's first claim, with its inbox accounting.
            self._wake_first_claim_done = True
            LOGGER.info(
                "wake first claim segments",
                extra={
                    "boot_ms": body.get("boot_ms"),
                    "inbox_ms": body.get("inbox_ms"),
                    "inbox_runs": body.get("inbox_runs"),
                },
            )
            self.wake_boot_ms = None
            self.wake_inbox_ms = 0.0
            self.wake_inbox_runs = 0
        return runtime_task(payload)

    def wait_for_work(self, timeout_seconds: float) -> bool:
        timeout = max(0.0, timeout_seconds)
        payload = self._json(
            "GET",
            f"/api/v1/agents/me/work/wait?timeout_seconds={timeout:g}",
            None,
        )
        if isinstance(payload, Mapping):
            return bool(payload.get("work_available"))
        return False

    def start_task(self, task_id: str, prompt_sha: str | None = None) -> RuntimeTask:
        # S-PROMPT WP5 run-audit: the runtime reports the composed-prompt
        # sha (or "env_legacy") it is running under so the control plane
        # persists it on the execution row (ADR-0011 D5).
        body = {"prompt_sha": prompt_sha} if prompt_sha is not None else None
        payload = self._json("POST", f"/api/v1/agents/me/tasks/{task_id}/start", body)
        return runtime_task(payload)

    def append_task_thread(self, task_id: str, text: str) -> None:
        # S-183: stream one working turn into the task thread. Best-effort:
        # a failed push must never take the task down with it — the thread
        # is visibility, not correctness.
        try:
            self._json("POST", f"/api/v1/agents/me/tasks/{task_id}/thread", {"message": text})
        except Exception as exc:  # noqa: BLE001 - thread visibility is best-effort
            LOGGER.warning(
                "task thread turn push failed",
                extra={"task_id": task_id, "error": str(exc)},
            )

    def publish_subagent_thread(self, task_id: str, snapshot: Mapping[str, object]) -> None:
        # S-301: replace the task-subagent's live thread snapshot (the
        # chat task-card Details panel's data source). Best-effort for
        # the same reason as append_task_thread; a 404 (no active
        # execution) is expected once the run ends and is not an error.
        try:
            self._json(
                "POST",
                f"/api/v1/agents/me/tasks/{task_id}/subagent-thread",
                {"snapshot": dict(snapshot)},
            )
        except Exception as exc:  # noqa: BLE001 - snapshot visibility is best-effort
            LOGGER.debug(
                "subagent thread snapshot push failed",
                extra={"task_id": task_id, "error": str(exc)},
            )

    def mark_task_delegated(self, task_id: str, text: str) -> None:
        # S-301 follow-up: post the delegation turn tagged as a
        # "delegated" lifecycle marker so the chat renders a 🤖 Details
        # chip. Same best-effort contract as append_task_thread.
        try:
            self._json(
                "POST",
                f"/api/v1/agents/me/tasks/{task_id}/thread",
                {"message": text, "marker": "delegated"},
            )
        except Exception as exc:  # noqa: BLE001 - marker visibility is best-effort
            LOGGER.warning(
                "task delegation marker push failed",
                extra={"task_id": task_id, "error": str(exc)},
            )

    def complete_task(
        self,
        task: RuntimeTask | str,
        status: str = "in-review",
        summary: str = "",
        persist_memory: bool = False,
        review_needed: bool | None = None,
        justification: str = "",
    ) -> RuntimeTask:
        task_id, execution_id, fencing_token = task_fence(task)
        body: dict[str, object] = {
            "status": status,
            "summary": summary,
            "persist_memory": persist_memory,
            "execution_id": execution_id,
            "fencing_token": fencing_token,
        }
        # S-293 -> S-290: only send the review fields when the runtime
        # actually has a decision. Omitting them keeps the pre-S-290
        # behaviour byte-identical for every non-subagent completion.
        if review_needed is not None:
            body["review_needed"] = review_needed
        if justification:
            body["justification"] = justification
        payload = self._json(
            "POST",
            f"/api/v1/agents/me/tasks/{task_id}/complete",
            body,
        )
        return runtime_task(payload)

    def block_task(self, task: RuntimeTask | str, summary: str = "") -> RuntimeTask:
        task_id, execution_id, fencing_token = task_fence(task)
        payload = self._json(
            "POST",
            f"/api/v1/agents/me/tasks/{task_id}/block",
            {"summary": summary, "execution_id": execution_id, "fencing_token": fencing_token},
        )
        return runtime_task(payload)

    def report_task_workspace(
        self,
        task: RuntimeTask | str,
        workspace_resource_id: str,
        branch: str,
        commit_sha: str,
    ) -> RuntimeTask:
        task_id, _, _ = task_fence(task)
        payload = self._json(
            "POST",
            f"/api/v1/agents/me/tasks/{task_id}/workspace",
            {
                "workspace_resource_id": workspace_resource_id,
                "branch": branch,
                "commit_sha": commit_sha,
            },
        )
        return runtime_task(payload)

    def _request_headers(self, *, with_body: bool) -> dict[str, str]:
        """The agent's auth and identity headers for a JSON exchange;
        Content-Type only when a body is sent."""
        headers = {
            "Authorization": f"Bearer {self.credential}",
            "X-Skquad-Agent-ID": self.agent_id,
            "X-Skquad-Worker-ID": self.worker_id,
            "Accept": JSON_CONTENT_TYPE,
        }
        if with_body:
            headers["Content-Type"] = JSON_CONTENT_TYPE
        return headers

    def _json(self, method: str, path: str, body: object | None, allow_empty: bool = False):
        data = None
        headers = self._request_headers(with_body=body is not None)
        if body is not None:
            data = json.dumps(body).encode("utf-8")
        req = request.Request(self.base_url + path, data=data, headers=headers, method=method)
        try:
            with self._opener(req) as response:
                if response.status == 204 and allow_empty:
                    return None
                payload = response.read()
        except error.HTTPError as exc:
            if exc.code == 204 and allow_empty:
                return None
            raise RuntimeError(f"control-plane request failed: {exc.code}") from exc
        if not payload and allow_empty:
            return None
        return json.loads(payload.decode("utf-8"))

    def post_chat_stream(self, body: bytes, timeout: float) -> tuple[int, Mapping[str, str], bytes]:
        """ADR-0031: one batch of a live chat turn's events."""
        return self._raw("POST", CHAT_STREAM_PATH, body, timeout)

    def post_tool_events(self, path: str, body: bytes, timeout: float) -> tuple[int, Mapping[str, str], bytes]:
        """ADR-0024: one tool-events batch (``path`` from tool_events)."""
        return self._raw("POST", path, body, timeout)

    def memory_plan_request(
        self, method: str, path: str, body: bytes | None, timeout: float
    ) -> tuple[int, Mapping[str, str], bytes]:
        """S-461: one memory tidy-up protocol call (see memory_plan.py)."""
        return self._raw(method, path, body, timeout)

    def _raw(
        self, method: str, path: str, body: bytes | None, timeout: float
    ) -> tuple[int, Mapping[str, str], bytes]:
        """Raw request returning ``(status, headers, body)`` for any HTTP
        answer (error statuses included), with a socket timeout.

        Unlike ``_json`` it never raises for a status; timeouts and
        network errors raise (``OSError``/``URLError``/``TimeoutError``).
        An error body that cannot be read in full raises too: callers
        tell answers apart by their body, so a cut-short JSON 404 must not
        pass for an older control plane's plain-text one."""
        headers = self._request_headers(with_body=body is not None)
        req = request.Request(self.base_url + path, data=body, headers=headers, method=method)
        try:
            with self._open_with_timeout(req, timeout) as response:
                status = int(getattr(response, "status", 200) or 200)
                return status, dict(getattr(response, "headers", None) or {}), response.read()
        except error.HTTPError as exc:
            # A failed or truncated read raises (IncompleteRead, timeout):
            # the caller then treats it as a network error.
            payload = exc.read() or b""
            return int(exc.code), dict(exc.headers or {}), payload

    def _open_with_timeout(self, req: request.Request, timeout: float):
        """Call the opener with ``timeout`` when it accepts one (urlopen
        does; test openers usually take only the request)."""
        accepts = getattr(self, "_opener_accepts_timeout", None)
        if accepts is None:
            try:
                params = inspect.signature(self._opener).parameters
                accepts = "timeout" in params or any(
                    p.kind is inspect.Parameter.VAR_KEYWORD for p in params.values()
                )
            except (TypeError, ValueError):
                accepts = False
            self._opener_accepts_timeout = accepts
        if accepts:
            return self._opener(req, timeout=timeout)
        return self._opener(req)

    def _bytes(self, method: str, path: str) -> bytes:
        """Raw-bytes GET/POST against the control plane (S-200 uploads).

        The JSON helper can't carry binary; image bytes need their own
        path. Auth headers are identical, so own-squad enforcement on
        the upload endpoint applies unchanged.
        """
        headers = {
            "Authorization": f"Bearer {self.credential}",
            "X-Skquad-Agent-ID": self.agent_id,
            "Accept": "*/*",
        }
        req = request.Request(self.base_url + path, data=None, headers=headers, method=method)
        try:
            with self._opener(req) as response:
                return response.read()
        except error.HTTPError as exc:
            raise RuntimeError(f"control-plane request failed: {exc.code}") from exc

    def get_my_model(self) -> dict[str, object]:
        """S-200: bound model capability (model_name/supports_vision/tools).

        S-208 adds ``context_window`` (0 = unknown) so the runtime can
        derive its compaction limit from the registered model config.

        Best-effort at the caller: a failure means "unknown capability",
        which the runtime treats as NOT vision-capable (text-only
        degradation), never a fatal turn error.
        """
        return self._json("GET", "/api/v1/agents/me/model", None) or {}

    def fetch_upload_bytes(self, upload_id: str) -> bytes:
        """S-200: fetch attached image bytes via the own-squad upload path.

        Reuses GET /api/v1/agents/me/uploads/{id} exactly as S-194
        exposed it — the control plane enforces that the upload belongs
        to this agent's squad. No weakening of that check.
        """
        return self._bytes("GET", f"/api/v1/agents/me/uploads/{upload_id}")


def runtime_task(payload: Mapping[str, object]) -> RuntimeTask:
    return RuntimeTask(
        id=str(payload.get("id", "")),
        squad_id=str(payload.get("squad_id", "")),
        title=str(payload.get("title", "")),
        description=str(payload.get("description", "")),
        status=str(payload.get("status", "")),
        assignee_agent_id=str(payload.get("assignee_agent_id", "")),
        execution_id=str(payload.get("execution_id", "")),
        worker_id=str(payload.get("worker_id", "")),
        fencing_token=str(payload.get("fencing_token", "")),
        lease_expires_at=str(payload.get("lease_expires_at", "")),
        task_number=int_value(payload.get("task_number")),
        reviewer_feedback=str(payload.get("reviewer_feedback", "")),
    )


def task_fence(task: RuntimeTask | str) -> tuple[str, str, str]:
    if isinstance(task, RuntimeTask):
        return task.id, task.execution_id, task.fencing_token
    return task, "", ""


def runtime_resource(payload: Mapping[str, object]) -> RuntimeResource:
    manifest = payload.get("manifest") or {}
    if not isinstance(manifest, Mapping):
        manifest = {}
    # TG-4d (S-264): keep the published tools array (rest → rest_call
    # schema with effective constraints); non-list / missing degrades to
    # empty so the synthetic tool stays absent.
    raw_tools = payload.get("tools")
    tools = (
        tuple(item for item in raw_tools if isinstance(item, Mapping))
        if isinstance(raw_tools, list)
        else ()
    )
    # TG-5 slice C: the grant's effective constraints (mcp tools_allow /
    # per_tool confirmation); non-mapping / missing degrades to empty.
    raw_constraints = payload.get("constraints")
    constraints: Mapping[str, object] = (
        raw_constraints if isinstance(raw_constraints, Mapping) else {}
    )
    # S-283: endpoint config passthrough (browser-resource recognition).
    raw_endpoint_config = payload.get("endpoint_config")
    endpoint_config: Mapping[str, object] = (
        raw_endpoint_config if isinstance(raw_endpoint_config, Mapping) else {}
    )
    return RuntimeResource(
        resource_type=str(payload.get("resource_type", "")),
        resource_id=str(payload.get("resource_id", "")),
        name=str(payload.get("name", "")),
        description=str(payload.get("description", "")),
        endpoint=str(payload.get("endpoint", "")),
        manifest=manifest,
        tools=tools,
        constraints=constraints,
        endpoint_config=endpoint_config,
        mcp_tools=mcp_tools_view(payload.get("mcp_tools")),
    )


def _clean_names(raw: object) -> tuple[str, ...]:
    """Non-empty, de-duplicated strings of a JSON list, in order."""
    if not isinstance(raw, list):
        return ()
    names: list[str] = []
    for item in raw:
        if not isinstance(item, str):
            continue
        name = item.strip()
        if name and name not in names:
            names.append(name)
    return tuple(names)


def mcp_tools_view(raw: object) -> McpToolsView | None:
    """S-387: parse the published ``mcp_tools`` field. A field that is
    absent or not an object reads as absent (older control plane), so the
    caller falls back to the grant's tools_allow."""
    if not isinstance(raw, Mapping):
        return None
    return McpToolsView(
        tools=_clean_names(raw.get("tools")),
        patterns=_clean_names(raw.get("patterns")),
    )


def is_browser_resource(resource: object) -> bool:
    """An mcp-typed resource whose endpoint_config declares the TG-6
    browser driver (case-insensitive), as the gateway decides
    (egresspolicy.IsBrowserConfig)."""
    if getattr(resource, "resource_type", "") != "mcp":
        return False
    cfg = getattr(resource, "endpoint_config", None)
    if not isinstance(cfg, Mapping):
        return False
    return str(cfg.get("driver", "") or "").strip().lower() == "browser"


def runtime_memory(payload: Mapping[str, object]) -> RuntimeMemory:
    metadata = payload.get("metadata") or {}
    if not isinstance(metadata, Mapping):
        metadata = {}
    return RuntimeMemory(
        id=str(payload.get("id", "")),
        agent_id=str(payload.get("agent_id", "")),
        squad_id=str(payload.get("squad_id", "")),
        content=str(payload.get("content", "")),
        raw_content=str(payload.get("raw_content", "")),
        trust_level=str(payload.get("trust_level", "raw_model_output")),
        provenance=str(payload.get("provenance", "unknown")),
        review_status=str(payload.get("review_status", "pending_review")),
        embedding_model=str(payload.get("embedding_model", "")),
        source_task_id=str(payload.get("source_task_id", "")),
        metadata=metadata,
    )


def runtime_task_context(payload: Mapping[str, object]) -> RuntimeTaskContext:
    task_payload = payload.get("task") or {}
    if not isinstance(task_payload, Mapping):
        task_payload = {}
    resources = payload.get("resources") or []
    if not isinstance(resources, list):
        resources = []
    memory = payload.get("memory") or []
    if not isinstance(memory, list):
        memory = []
    limits = payload.get("limits") or {}
    if not isinstance(limits, Mapping):
        limits = {}
    return RuntimeTaskContext(
        task=runtime_task(task_payload),
        resources=[runtime_resource(item) for item in resources if isinstance(item, Mapping)],
        memory=[runtime_memory(item) for item in memory if isinstance(item, Mapping)],
        limits=limits,
        memory_compaction=runtime_memory_compaction(payload.get("memory_compaction")),
    )


def runtime_memory_compaction(payload: object) -> RuntimeMemoryCompaction | None:
    """S-461: parse ``memory_compaction``; anything malformed is None, so
    the ``memory_plan`` tool stays off (fail closed)."""
    if not isinstance(payload, Mapping):
        return None
    plan_id = str(payload.get("plan_id", "") or "").strip()
    if not plan_id:
        return None
    return RuntimeMemoryCompaction(
        plan_id=plan_id,
        batch_size=int_value(payload.get("batch_size")),
        max_ops=int_value(payload.get("max_ops")),
        max_merge_sources=int_value(payload.get("max_merge_sources")),
    )


def runtime_message(payload: Mapping[str, object]) -> RuntimeMessage:
    message_payload = payload.get("payload") or {}
    if not isinstance(message_payload, Mapping):
        message_payload = {}
    return RuntimeMessage(
        id=str(payload.get("id", "")),
        from_type=str(payload.get("from_type", "")),
        from_id=str(payload.get("from_id", "")),
        to_agent_id=str(payload.get("to_agent_id", "")),
        squad_id=str(payload.get("squad_id", "")),
        message_type=str(payload.get("type", "")),
        payload=message_payload,
        status=str(payload.get("status", "")),
        correlation_id=str(payload.get("correlation_id", "")),
        attempts=int_value(payload.get("attempts")),
        max_attempts=int_value(payload.get("max_attempts")),
        next_retry_at=str(payload.get("next_retry_at", "")),
        expires_at=str(payload.get("expires_at", "")),
        terminal_reason=str(payload.get("terminal_reason", "")),
    )


class PromptedRuntime:
    """Wake-scoped composed-prompt context (S-PROMPT WP3/WP6, ADR-0011 D4).

    Wraps a :class:`BootstrapConfig` and resolves the effective system
    prompt *before the first LLM call of the wake* via the control-plane
    fetch. Since WP6 the only source is ``"composed"`` — the
    control-plane four-tier prompt. The old env builders and the
    ``SKQUAD_AGENT_SYSTEM_PROMPT`` fallback are removed.

    A fetch failure (network/5xx/404) raises :class:`PromptFetchError`
    out of ``system_prompt()`` — the wake fails loudly, never silently
    degraded.
    """

    def __init__(
        self,
        config: BootstrapConfig,
        fetcher: "PromptFetcher | None" = None,
    ) -> None:
        self.config = config
        self._fetcher = fetcher
        self._resolved = False
        self._source = "env_legacy"
        self._composed = ""
        self._sha = "env_legacy"

    @property
    def source(self) -> str:
        self._ensure()
        return self._source

    @property
    def prompt_sha(self) -> str:
        self._ensure()
        return self._sha

    def _agent_credential(self) -> str:
        return read_secret_value(self.config.agent_credential_path) or ""

    def _fetcher_instance(self) -> "PromptFetcher":
        if self._fetcher is not None:
            return self._fetcher
        self._fetcher = PromptFetcher.from_runtime(self)
        return self._fetcher

    def _ensure(self) -> None:
        if self._resolved:
            return
        result = self._fetcher_instance().fetch()
        if result.status != "ok":  # defensive; fetch() raises on every failure.
            raise PromptFetchError("prompt fetch failed; refusing a degraded wake (ADR-0011 D4)")
        self._source = "composed"
        self._composed = result.prompt
        self._sha = result.sha
        self._resolved = True

    def system_prompt(
        self,
        resources: list[RuntimeResource] | None = None,
        memories: list[RuntimeMemory] | None = None,
    ) -> str:
        """Task-path system message: the composed prompt plus dynamic sections."""
        self._ensure()
        prompt = self._composed
        if resources:
            prompt += "\n\nGranted resources:\n" + "\n".join(
                resource_prompt_line(item) for item in resources
            )
        if memories:
            prompt += "\n\nRelevant memory:\n" + "\n".join(
                memory_prompt_line(item) for item in memories
            )
        return prompt

    def chat_system_prompt(self) -> str:
        """Chat-path system message: the fetched composed prompt (WP6)."""
        self._ensure()
        return self._composed


class DefaultMessageHandler:
    def handle_message(self, message: RuntimeMessage, _config: BootstrapConfig) -> MessageResult:
        if message.message_type in ("ping", "reply", "consult"):
            return MessageResult(ok=True, summary=f"handled {message.message_type} message")
        return MessageResult(
            ok=False,
            summary=f"message type {message.message_type!r} requires a specialized handler",
        )


class LLMMessageHandler:
    """Answer user chat messages with the agent's LLM.

    User-authored messages (``from_type == "user"``) are answered by calling the
    LLM gateway with the agent's recent chat history as context. The response is
    posted back into the agent's own chat history as an agent-authored reply so
    it appears in the agent chat window.

    Agent-authored messages (``from_type == "agent"``) — including the replies
    this handler posts and agent-to-agent collaboration messages — are acked
    without an LLM call, so a reply never triggers a second LLM call (no reply
    loop).
    """

    def __init__(
        self,
        completion: Callable[..., object] | None = None,
        model: str | None = None,
        max_history: int = 20,
        client: "ControlPlaneClient | None" = None,
        plugins: list[RuntimePlugin] | None = None,
        max_tool_steps: int | None = None,
        max_interim_replies: int | None = None,
    ) -> None:
        self._completion = completion
        self.model = model
        self.max_history = max_history
        self._client = client
        # S-122: chat turns may use the agent's loaded plugins as tools, and
        # every invocation is recorded into the reply payload so the web chat
        # shows *what the agent actually did* during the turn.
        self.plugins = plugins or []
        self.max_tool_steps = max_tool_steps
        # S-195: bound on interim (progress) replies per chat turn.
        self.max_interim_replies = max_interim_replies
        # S-164: squad roster cache (60s TTL) so the chat context can tell
        # the model whom it may message without a fetch per turn.
        self._peers_cache: list[dict[str, object]] = []
        self._peers_expires: float = 0.0
        # S-200: bound-model vision-capability cache (60s TTL, keyed by
        # model name) so the chat path doesn't re-fetch capability every
        # turn. Absence/uncertainty reads as NOT vision-capable.
        self._vision_cache: dict[str, tuple[bool, float]] = {}
        # S-208: bound-model context-window cache (60s TTL, keyed by
        # model name) feeding the compaction limit (see compactor_for_model).
        self._context_window_cache: dict[str, tuple[int, float]] = {}
        # TG-4d (S-264): fetch-at-wake resource cache (60s TTL) feeding
        # the synthetic-tool registration in the chat path.
        self._resources_cache: list[RuntimeResource] = []
        self._resources_expires: float = 0.0

    def _model_context_window(self, config: BootstrapConfig, model: str) -> int:
        """S-208: bound model's context window via GET /agents/me/model."""
        resolved = model or self.model or config.default_model
        if not resolved:
            return 0
        return model_context_window_cached(
            self._context_window_cache,
            resolved,
            lambda: self._control_plane(config).get_my_model(),
        )

    def _squad_roster(self, config: BootstrapConfig) -> list[dict[str, object]]:
        now = monotonic()
        if now < self._peers_expires:
            return self._peers_cache
        try:
            peers = self._control_plane(config).list_peers()
        except Exception:  # noqa: BLE001 — roster is advisory, never fatal
            return self._peers_cache
        self._peers_cache = peers
        self._peers_expires = now + 60.0
        return peers

    def _control_plane(self, config: BootstrapConfig) -> "ControlPlaneClient":
        if self._client is not None:
            return self._client
        return ControlPlaneClient.from_bootstrap(config)

    def _wake_resources(self, config: BootstrapConfig) -> list[RuntimeResource]:
        """TG-4d (S-264): fetch-at-wake resource surface for the chat
        path (60s TTL cache, same pattern as the S-164 roster). Feeds
        the synthetic-tool registration; a fetch failure yields no
        resources, which keeps synthetic tools absent (fail-closed)."""
        now = monotonic()
        if now < self._resources_expires:
            return self._resources_cache
        resources = self._control_plane(config).list_resources()
        self._resources_cache = resources
        self._resources_expires = now + 60.0
        return resources

    def handle_message(self, message: RuntimeMessage, config: BootstrapConfig) -> MessageResult:
        early_result = self._non_user_result(message, config)
        if early_result is not None:
            return early_result

        # S-164: expose the thread this turn is processing so a send_message
        # tool call made during the turn inherits the correlation instead of
        # silently starting a new (unbudgeted) chain.
        correlation_token = A2A_CORRELATION.set(
            message.correlation_id or message.id
        )
        try:
            return self._handle_message_inner(message, config)
        finally:
            A2A_CORRELATION.reset(correlation_token)

    def _handle_message_inner(
        self, message: RuntimeMessage, config: BootstrapConfig
    ) -> MessageResult:
        # S-PROMPT WP3: the wake resolves the composed prompt before the
        # first LLM call. A fetch failure raises out of the handler — the
        # inbox runner fails the message loudly rather than answering from
        # a degraded prompt (ADR-0011 D4).
        prompted = PromptedRuntime(config)
        message = self._with_trust_label(message)

        ready, virtual_key, model = self._chat_prerequisites(message, config)
        if ready is not None:
            return ready

        turn_stream = self._open_chat_turn_stream(message, config, model)
        stream_token = CHAT_TURN_STREAM.set(turn_stream)
        try:
            return self._run_chat_turn(message, config, virtual_key, model, prompted)
        finally:
            CHAT_TURN_STREAM.reset(stream_token)
            if turn_stream is not None:
                turn_stream.publisher.close()

    def _open_chat_turn_stream(
        self, message: RuntimeMessage, config: BootstrapConfig, model: str
    ) -> ChatTurnStream | None:
        """ADR-0031 D2: user chat turns stream when the switch is on and the
        model is not listed as disabled."""
        if message.from_type != "user" or not message.id or not streaming_enabled(model):
            return None
        client = self._control_plane(config)
        post_chat_stream = getattr(client, "post_chat_stream", None)
        if not callable(post_chat_stream):
            return None

        def post(body: bytes) -> int:
            return int(post_chat_stream(body, CHAT_STREAM_POST_TIMEOUT)[0])

        return ChatTurnStream(ChatStreamPublisher(post, message.correlation_id or message.id))

    def _run_chat_turn(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        virtual_key: str,
        model: str,
        prompted: "PromptedRuntime",
    ) -> MessageResult:
        ready, response, tool_calls_log, interim_delivered = self._complete_with_tools(
            message, config, virtual_key, model, prompted
        )
        if ready is not None:
            return ready

        model_used = served_model(response, model)
        if model_used != model:
            # ADR-0010 Risk 3: make fallback usage visible in the logs.
            LOGGER.info(
                "chat turn served by fallback model: requested=%s served=%s agent=%s",
                model,
                model_used,
                config.agent_id,
            )

        # S-175: the user may have hit stop while the final LLM call was
        # in flight — drop the reply instead of answering a cancelled ask.
        if self._turn_cancelled(message, config):
            LOGGER.info(
                "chat turn cancelled by user before reply", extra={"message_id": message.id}
            )
            return MessageResult(ok=True, summary=TURN_CANCELLED_SUMMARY)

        return self._post_chat_reply(
            message, config, response, tool_calls_log, model_used, interim_delivered
        )

    @staticmethod
    def _with_trust_label(message: RuntimeMessage) -> RuntimeMessage:
        """Wrap the inbox message text in the untrusted label (WP3).

        Applied once (idempotent via the ``_skquad_trusted`` payload flag)
        so re-reads of the same message never double-wrap. The ``from``
        attribute carries the producing principal exactly as the control
        plane reported it (e.g. ``agent:xyz``, ``user:...``).
        """
        if message.payload.get("_skquad_trusted"):
            return message
        text = str(message.payload.get("message", "") or "")
        # S-194: image attachments ride along as a text reference so
        # the agent knows an image exists and where to fetch it (see
        # format_attachment_note for the vision-passthrough caveat).
        note = format_attachment_note(message.payload.get("attachments"))
        if note:
            text = (text + "\n" + note) if text.strip() else note
        if not text:
            return message
        labeled = dict(message.payload)
        if message.from_type == "user":
            # Human-authored chat is a trusted instruction channel; the
            # platform prompt defines <skquad_human> accordingly. Agent
            # mail stays wrapped as untrusted data.
            labeled["message"] = wrap_human(
                text, **{"from": message.from_id or "unknown"}
            )
        else:
            labeled["message"] = wrap_untrusted(
                text, "inbox", **{"from": message.from_id or message.from_type or "unknown"}
            )
        labeled["_skquad_trusted"] = True
        # S-189/S5886: dataclasses.replace() is typed as returning a
        # generic DataclassInstance; assert the concrete type back.
        return cast(RuntimeMessage, replace(message, payload=labeled))

    def _non_user_result(
        self, message: RuntimeMessage, config: BootstrapConfig
    ) -> MessageResult | None:
        if message.from_type == "user":
            return None
        if message.message_type in ("delegate", "handoff"):
            return MessageResult(
                ok=False,
                summary=f"message type {message.message_type!r} requires a specialized handler",
            )
        if message.from_id and message.from_id == config.agent_id:
            # Self-authored echo (e.g. our own reply posted into our own
            # chat history): ack only. Answering it would be talking to
            # ourselves with an LLM bill attached.
            return MessageResult(
                ok=True,
                summary=f"acked self-authored message ({message.message_type})",
            )
        # S-164: agent consult/reply/ping from a peer now gets a real LLM
        # turn. A consult is answered back to its sender; a reply/ping is
        # processed so the agent can read the answer and follow up via
        # send_message. Reply-loop risk is bounded control-plane-side by the
        # correlation-chain budget, and self-echo by the guard above.
        return None

    def _chat_prerequisites(
        self, message: RuntimeMessage, config: BootstrapConfig
    ) -> tuple[MessageResult | None, str, str]:
        virtual_key = read_secret_value(config.virtual_key_path)
        if virtual_key is None:
            return MessageResult(ok=False, summary="LLM gateway virtual key is not loaded"), "", ""
        if not config.llm_gateway_url:
            return MessageResult(ok=False, summary="SKQUAD_LLM_GATEWAY_URL is required"), "", ""
        model = self.model or config.default_model
        if not model:
            return MessageResult(ok=False, summary="SKQUAD_DEFAULT_MODEL is required"), "", ""
        user_text = str(message.payload.get("message", "") or "").strip()
        if not user_text:
            return MessageResult(ok=False, summary="user chat message had no text"), "", ""
        return None, virtual_key, model

    def _turn_cancelled(self, message: RuntimeMessage, config: BootstrapConfig) -> bool:
        """S-175: best-effort check whether the user stopped this turn.

        Polls the trigger message status on the control plane between LLM
        steps. Only user chat turns are cancellable (the control plane
        only ever marks those), so agent-authored mail skips the poll.
        Any transport failure reads as "not cancelled" — a flaky cancel
        check must never kill a healthy turn.
        """
        if message.from_type != "user" or not message.id:
            return False
        try:
            return self._control_plane(config).message_status(message.id) == "cancelled"
        except Exception:
            return False

    def _completion_kwargs(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        chat_messages: list[dict[str, object]],
        virtual_key: str,
        model: str,
    ) -> dict[str, object]:
        completion_kwargs: dict[str, object] = {
            "model": model,
            # The gateway is OpenAI-compatible by architecture. litellm's
            # provider inference rejects bare model names
            # ("LLM Provider NOT provided", incident 2026-09-24), so the
            # provider is declared explicitly instead of prefixing the
            # model string — keeps metering/model names canonical.
            "custom_llm_provider": "openai",
            "messages": chat_messages,
            "api_base": config.llm_gateway_url.rstrip("/"),
            "api_key": virtual_key,
            # litellm 1.102.1 silently drops the bare `metadata=` kwarg on
            # the OpenAI-SDK→proxy path (incident 2026-09-24: metering never
            # recorded). The wire field the proxy honours is `litellm_metadata`
            # in extra_body; the gateway callback reads it back as
            # litellm_params.metadata.
            "extra_body": {
                "litellm_metadata": {
                    "skquad_agent_id": config.agent_id,
                    "skquad_squad_id": config.squad_id,
                    "skquad_message_id": message.id,
                }
            },
        }
        # S-178: the agent's thinking level rides every chat LLM request
        # as reasoning_effort; unset/unknown levels omit it (provider
        # default) rather than failing the turn. S-438: so do levels the
        # bound model does not declare — sending them fails the request.
        effort = request_reasoning_effort(config)
        if effort:
            completion_kwargs["reasoning_effort"] = effort
        return completion_kwargs

    def _no_tool_call_outcome(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        assistant: object,
        step: int,
        max_steps: int,
        interim_budget: int,
        interim_delivered: int,
        response: object,
        tool_calls_log: list[dict[str, object]],
        chat_messages: list[dict[str, object]],
    ) -> "tuple[MessageResult | None, object, list[dict[str, object]], int] | NoToolCallContinue":
        """Handle a response without tool calls (S-195 interim replies).

        Returns ``NoToolCallContinue`` when the nudge path appended
        continuation messages and the loop should keep going, otherwise
        the 4-tuple to return to the caller.
        """
        interim_text = _sanitize_surrogates(
            str(message_value(assistant, "content") or "")
        ).strip()
        decision = decide_turn_action(
            has_tool_calls=False,
            interim_text=interim_text,
            interim_budget_left=interim_delivered < interim_budget,
            steps_left=step < max_steps - 1,
            is_user_turn=message.from_type == "user",
        )
        if decision != TURN_CONTINUE_NUDGE:
            return None, response, tool_calls_log, interim_delivered
        # S-195: the model paused on a progress note ("Let me
        # analyse this...") without a tool call but clearly
        # intends to continue. Deliver the note visibly now and
        # keep the turn alive with a bounded continuation so
        # the follow-up answer reaches the same chat thread.
        # Scoped to user turns: agent-to-agent chains are
        # already bounded by the control-plane correlation
        # budget, and injecting continuations there would
        # inflate A2A traffic.
        if self._turn_cancelled(message, config):
            return (
                MessageResult(ok=True, summary=TURN_CANCELLED_SUMMARY),
                response,
                tool_calls_log,
                interim_delivered,
            )
        try:
            self._deliver_interim_reply(
                message, config, interim_text, tool_calls_log
            )
        except Exception as exc:
            return (
                MessageResult(
                    ok=False,
                    summary=f"failed to post interim chat reply: {exc}",
                ),
                response,
                tool_calls_log,
                interim_delivered,
            )
        # The interim reply carried the tool-call log forward;
        # the final reply starts its log fresh.
        tool_calls_log.clear()
        interim_delivered += 1
        chat_messages.append({"role": "assistant", "content": interim_text})
        chat_messages.append({"role": "user", "content": CHAT_CONTINUE_PROMPT})
        return NoToolCallContinue(interim_delivered=interim_delivered)

    def _forced_final_completion(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        chat_messages: list[dict[str, object]],
        virtual_key: str,
        model: str,
        completion: Callable[..., object],
        response: object,
        tool_calls_log: list[dict[str, object]],
        interim_delivered: int,
    ) -> tuple[MessageResult | None, object, list[dict[str, object]], int]:
        """Budget exhausted: never fail the turn into silence. Force
        a tools-less final completion so the user always gets a
        text reply built from what was gathered, instead of the
        message dying unreplied (incident 2026-09-30: tool-heavy
        chat questions burned the budget and Ross saw nothing).
        """
        chat_messages.append(
            _platform_note(
                "Tool-call budget exhausted. Reply to the user "
                "now with text only, using what you have "
                "gathered. Do not request any more tools."
            )
        )
        forced_kwargs = self._completion_kwargs(
            message, config, chat_messages, virtual_key, model
        )
        try:
            # S-189/S1226: bind the forced completion to a new name so
            # the ``response`` parameter keeps its passed-in value for
            # the failure path below (which returns the pre-budget
            # response) instead of being reassigned unread.
            final_response = self._call_model(completion, forced_kwargs, message, config)
        except TurnCancelled:
            return (
                MessageResult(ok=True, summary=TURN_CANCELLED_SUMMARY),
                response,
                tool_calls_log,
                interim_delivered,
            )
        except Exception as exc:
            self._close_failed_turn(message, config, exc, interim_delivered)
            return (
                MessageResult(ok=False, summary=f"LLM call failed: {exc}"),
                response,
                tool_calls_log,
                interim_delivered,
            )
        return None, final_response, tool_calls_log, interim_delivered

    def _compose_chat_plugins(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        prompted: "PromptedRuntime | None",
        completion: object,
        virtual_key: str,
        model: str,
    ) -> "tuple[Any, Any, MessageResult | None]":
        """S-189: builtin/plugin composition + subagent wiring for the chat path.

        BT-RUNTIME: builtin tools (when enabled) join the chat tool list.
        A fetch failure fails the turn loudly — never answer with a
        partially-known tool set. Returns (plugins, tools, early_result).
        """
        from .builtin_tools import compose_builtin_and_plugins

        # TG-4d (S-264): synthetic gateway-backed tools (rest_call) join
        # the resource-derived plugin list before builtin composition, so
        # the generic dispatch (invoke_plugin_tool) routes them in both
        # turn paths without touching the plugin registry.
        from .synthetic_tools import build_synthetic_tools

        try:
            resources = self._wake_resources(config)
        except Exception:  # noqa: BLE001 — resource surface is fail-closed here: no grants visible => no synthetic tool
            resources = []
        synthetic = build_synthetic_tools(resources, config)
        try:
            builtins = load_builtin_surface(config, resources)
        except BuiltinToolsFetchError as exc:
            return [], [], MessageResult(ok=False, summary=f"builtin-tools fetch failed: {exc}")
        plugins = compose_builtin_and_plugins(builtins.tools, list(self.plugins) + synthetic)
        tools = self.tool_schemas(plugins)
        # S-160: subagents in the chat path too. The subagent inherits
        # the same composed chat system prompt and gateway identity.
        # S-390: only when the control plane grants spawn_subagent to
        # this agent for this wake (and SKQUAD_SUBAGENT_ENABLED is on).
        sub_system_prompt = prompted.chat_system_prompt() if prompted is not None else ""
        if sub_system_prompt:
            from .subagents import maybe_add_subagent_plugin

            def _chat_sub_kwargs(msgs: list, child_tools: list) -> dict:
                kwargs = self._completion_kwargs(message, config, msgs, virtual_key, model)
                if child_tools:
                    kwargs["tools"] = child_tools
                return kwargs

            plugins, tools = maybe_add_subagent_plugin(
                plugins,
                tools,
                system_prompt=sub_system_prompt,
                completion=completion,
                kwargs_factory=_chat_sub_kwargs,
                origin=f"chat:{message.id}",
                granted=builtins.subagent_granted,
            )
        return plugins, tools, None

    def _prepare_chat_step(
        self,
        compactor: object,
        chat_messages: list[dict[str, object]],
        message: RuntimeMessage,
        config: BootstrapConfig,
        virtual_key: str,
        model: str,
        tools: object,
    ) -> "tuple[list[dict[str, object]], dict[str, object]]":
        """S-189: per-step compaction, leading-system invariant, and kwargs."""
        chat_messages, compaction = compactor.maybe_compact(chat_messages)
        # S-195c: strict templates reject mid-conversation system
        # turns; guarantee the leading-system invariant every step.
        chat_messages = enforce_leading_system(chat_messages)
        if compaction.changed:
            LOGGER.info(
                "S-161 chat compaction: tier=%d tokens %d->%d evicted=%d clipped=%d",
                compaction.tier,
                compaction.tokens_before,
                compaction.tokens_after,
                compaction.evicted_turns,
                compaction.clipped_messages,
            )
        completion_kwargs = self._completion_kwargs(
            message, config, chat_messages, virtual_key, model
        )
        if tools:
            completion_kwargs["tools"] = tools
        return chat_messages, completion_kwargs

    def _call_model(
        self,
        completion: Callable[..., object],
        kwargs: dict[str, object],
        message: RuntimeMessage,
        config: BootstrapConfig,
        step: int | None = None,
    ) -> object:
        """One chat model call: streamed when the turn streams (ADR-0031),
        else as before. A provider that refuses to stream gets the plain
        call for the rest of the turn. ``step`` is the tool-loop step the
        stream's events are tagged with (None keeps the current one)."""
        turn_stream = CHAT_TURN_STREAM.get()
        if turn_stream is None:
            return completion(**kwargs)
        if step is not None:
            turn_stream.step = step
        try:
            return turn_stream.call(
                completion, kwargs, lambda: self._turn_cancelled(message, config)
            )
        except StreamUnavailable as exc:
            LOGGER.info("chat stream: streamed call failed before any token; calling without streaming: %s", exc)
            turn_stream.publisher.close()
            CHAT_TURN_STREAM.set(None)
            return completion(**kwargs)

    def _resolve_completion(self) -> object:
        """S-189: injected completion, else the default litellm-backed one."""
        return self._completion or self._default_completion()

    def _chat_interim_budget(self) -> int:
        """S-195/S-189: bound on interim progress replies for this turn."""
        limit = (
            DEFAULT_CHAT_INTERIM_REPLIES
            if self.max_interim_replies is None
            else self.max_interim_replies
        )
        return max(0, limit)

    def _complete_with_tools(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        virtual_key: str,
        model: str,
        prompted: "PromptedRuntime | None" = None,
    ) -> tuple[MessageResult | None, object, list[dict[str, object]], int]:
        """Run the chat tool loop.

        Returns (early_result, response, tool_calls_log, interim_delivered).
        S-195: ``interim_delivered`` counts progress replies already posted
        to the chat thread from inside the loop; the caller must not re-post
        them and must tolerate an empty final response when it is non-zero.
        """
        chat_messages = self._build_chat_messages(message, config, prompted, model)
        completion = self._resolve_completion()
        plugins, tools, early = self._compose_chat_plugins(
            message, config, prompted, completion, virtual_key, model
        )
        if early is not None:
            return early, None, [], 0
        tool_calls_log: list[dict[str, object]] = []
        max_steps = max(1, self.max_tool_steps or DEFAULT_CHAT_TOOL_STEPS)
        # S-195: bound on interim progress replies for this turn.
        interim_budget = self._chat_interim_budget()
        interim_delivered = 0
        response: object = None
        # S-161: tiered context compaction before each LLM call.
        # S-208: the window comes from the bound model's registered
        # context_window; unknown falls back to the env limit.
        compactor = compactor_for_model(self._model_context_window(config, model))
        for step in range(max_steps):
            # S-175: check for a user cancel at every step boundary so a
            # multi-step tool loop stops burning tokens promptly.
            if self._turn_cancelled(message, config):
                return (
                    MessageResult(ok=True, summary=TURN_CANCELLED_SUMMARY),
                    response,
                    tool_calls_log,
                    interim_delivered,
                )
            chat_messages, completion_kwargs = self._prepare_chat_step(
                compactor, chat_messages, message, config, virtual_key, model, tools
            )
            try:
                response = self._call_model(
                    completion, completion_kwargs, message, config, step=step
                )
            except Exception as exc:
                return (
                    self._model_call_failed(message, config, exc, interim_delivered),
                    response,
                    tool_calls_log,
                    interim_delivered,
                )
            assistant = first_message(response)
            calls = parse_tool_calls(assistant)
            if not calls:
                outcome = self._no_tool_call_outcome(
                    message, config, assistant, step, max_steps,
                    interim_budget, interim_delivered, response,
                    tool_calls_log, chat_messages,
                )
                if isinstance(outcome, NoToolCallContinue):
                    interim_delivered = outcome.interim_delivered
                    continue
                return outcome
            if step == max_steps - 1:
                return self._forced_final_completion(
                    message, config, chat_messages, virtual_key, model,
                    completion, response, tool_calls_log, interim_delivered,
                )
            self._append_tool_results(
                chat_messages, assistant, calls, config, tool_calls_log, plugins
            )
        return None, response, tool_calls_log, interim_delivered

    def _deliver_interim_reply(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        text: str,
        tool_calls_log: list[dict[str, object]],
    ) -> None:
        """Post an interim progress reply into the chat thread (S-195).

        Routed like the final reply to a user chat message (the agent's own
        chat history, same correlation id) so the web UI threads it under
        the same ask; the ``interim`` payload flag lets renderers tell
        progress apart from the final answer. The reply is agent-authored
        and self-addressed, so the inbox runner acks it without triggering
        a second LLM turn.
        """
        extra: dict[str, object] = {"interim": True}
        if tool_calls_log:
            extra["tool_calls"] = list(tool_calls_log)
        _flush_chat_stream()
        self._control_plane(config).send_chat_reply(
            text,
            correlation_id=message.correlation_id or message.id,
            to_agent_id="",
            extra=extra,
        )

    def _model_call_failed(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        exc: Exception,
        interim_delivered: int,
    ) -> MessageResult:
        """The turn's result when a tool-loop model call raised: the user
        stopped a streamed turn (ADR-0031), or the call failed."""
        if isinstance(exc, TurnCancelled):
            return MessageResult(ok=True, summary=TURN_CANCELLED_SUMMARY)
        self._close_failed_turn(message, config, exc, interim_delivered)
        # S-265: redacted detail — the raw exception can carry request
        # fragments; never surface it raw.
        return MessageResult(
            ok=False, summary=f"LLM call failed: {llm_failure_detail(exc)}"
        )

    def _close_failed_turn(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        exc: Exception,
        interim_delivered: int,
    ) -> None:
        """S-195d + S-265: a failed turn must terminate visibly.

        S-195d (pi-inspired) posted a closure only when progress had
        already been delivered, so a first-step LLM failure (no interim
        reply yet) still left the chat dead-silent — the S-265 hole.
        S-265 removes the ``interim_delivered <= 0`` early return: every
        failed turn posts a classified, human-readable closure, with the
        progress wording adapted to whether anything was delivered.

        The retry-suppression rule from S-195d is unchanged: the control
        plane retries failed messages, so the closure posts only on the
        FINAL attempt (attempts+1 >= max_attempts, matching the control
        plane's own dead-transition gate in postgres.go) to avoid one
        notice per retry.
        """
        if message.max_attempts and message.attempts + 1 < message.max_attempts:
            return
        category, retryable = classify_llm_failure(exc)
        try:
            self._control_plane(config).send_chat_reply(
                llm_failure_message(exc, interim_delivered=interim_delivered),
                correlation_id=message.correlation_id or message.id,
                to_agent_id="",
                extra={
                    "turn_error": True,
                    "error_category": category,
                    "retryable": retryable,
                },
            )
        except Exception:  # noqa: BLE001 — closure is best-effort
            LOGGER.warning(
                "failed to post turn-failure closure for message %s", message.id
            )

    def _append_tool_results(
        self,
        chat_messages: list[dict[str, object]],
        assistant: object,
        calls: list[ToolCall],
        config: BootstrapConfig,
        tool_calls_log: list[dict[str, object]],
        plugins: list[RuntimePlugin] | None = None,
    ) -> None:
        chat_messages.append(
            assistant_message(str(message_value(assistant, "content") or ""), calls)
        )
        workspace_dir = str(resolve_workspace_base(getattr(config, "workspace_base", None)))
        turn_stream = CHAT_TURN_STREAM.get()
        for call in calls:
            if turn_stream is not None:
                turn_stream.publisher.tool(turn_stream.step, call.name, "started", call=call.id)
            result = invoke_plugin_tool(call, config, self.plugins if plugins is None else plugins)
            if turn_stream is not None:
                turn_stream.publisher.tool(
                    turn_stream.step, call.name, "finished", ok=result.ok, call=call.id
                )
            # S-418: the log lands in messages.payload, so it carries the
            # ADR-0024 call-event fields instead of the raw arguments, and
            # result text with the credential patterns redacted.
            entry: dict[str, object] = {
                "name": call.name,
                "arguments": tool_events.chat_tool_arguments(
                    call.name, call.arguments, result, workspace_dir
                ),
                "ok": result.ok,
                "result": trim_text(
                    tool_events.chat_tool_text(result.content), CHAT_TOOL_RESULT_MAX_CHARS
                ),
            }
            # S-163: subagent transparency — carry the captured thread
            # so the UI can render the full subagent conversation.
            if isinstance(result.details, Mapping) and "subagent" in result.details:
                entry["subagent"] = result.details["subagent"]
            tool_calls_log.append(entry)
            chat_messages.append(
                {
                    "role": "tool",
                    "tool_call_id": call.id,
                    "name": call.name,
                    # S-PROMPT WP3: tool output is untrusted data.
                    "content": wrap_untrusted(result.content, "tool_result", tool=call.name),
                }
            )

    def _reply_extra(
        self, response: object, tool_calls_log: list[dict[str, object]]
    ) -> dict[str, object] | None:
        extra: dict[str, object] = {}
        if tool_calls_log:
            extra["tool_calls"] = tool_calls_log
        context_tokens = usage_prompt_tokens(response)
        if context_tokens is not None:
            extra["context_tokens"] = context_tokens
        # ADR-0031: reasoning is live only; the reply keeps how long the
        # model reasoned ("Thought for N s").
        turn_stream = CHAT_TURN_STREAM.get()
        if turn_stream is not None and turn_stream.thinking_ms > 0:
            extra["thinking_ms"] = turn_stream.thinking_ms
        return extra or None

    def _a2a_reply_result(
        self, message: RuntimeMessage, model_used: str
    ) -> MessageResult | None:
        """Summary result for agent-origin replies; None for other origins."""
        if message.from_type != "agent":
            return None
        if message.message_type == "consult":
            return MessageResult(
                ok=True,
                summary=f"answered consult from agent {message.from_id}",
                model_used=model_used,
            )
        return MessageResult(
            ok=True,
            summary=f"processed {message.message_type} from agent {message.from_id}",
            model_used=model_used,
        )

    def _post_chat_reply(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        response: object,
        tool_calls_log: list[dict[str, object]],
        model_used: str,
        interim_delivered: int = 0,
    ) -> MessageResult:
        reply_text = _sanitize_surrogates(
            str(message_value(first_message(response), "content") or "")
        ).strip()
        if not reply_text:
            if interim_delivered:
                # S-195: progress already reached the user — an empty
                # final message must not fail the turn into a retry that
                # would re-run (and re-bill) the whole exchange.
                return MessageResult(
                    ok=True,
                    summary=(
                        f"turn ended after {interim_delivered} interim "
                        "reply (empty final message)"
                    ),
                )
            return MessageResult(ok=False, summary="LLM returned an empty reply")

        # S-164 routing: an answer to a peer's consult goes back to the
        # consulting agent (queued, never interrupting); everything else
        # (human chat, and the transcript copy of processing a peer's
        # reply/ping) lands in this agent's own chat history. The
        # transcript copy deliberately carries no correlation_id so it
        # cannot eat the correlation-chain budget that bounds real
        # agent-to-agent sends.
        a2a_consult = message.from_type == "agent" and message.message_type == "consult"
        to_agent_id = message.from_id if a2a_consult else ""
        correlation_id = ""
        if a2a_consult or message.from_type == "user":
            correlation_id = message.correlation_id or message.id

        _flush_chat_stream()
        try:
            self._control_plane(config).send_chat_reply(
                reply_text,
                correlation_id=correlation_id,
                to_agent_id=to_agent_id,
                extra=self._reply_extra(response, tool_calls_log),
            )
        except Exception as exc:
            return MessageResult(ok=False, summary=f"failed to post chat reply: {exc}")

        a2a_result = self._a2a_reply_result(message, model_used)
        if a2a_result is not None:
            return a2a_result
        if message.from_type == "user":
            summary = "replied to user chat message"
            if interim_delivered:
                summary += f" after {interim_delivered} interim reply(ies)"
            return MessageResult(ok=True, summary=summary, model_used=model_used)

    def tool_schemas(self, plugins: list[RuntimePlugin] | None = None) -> list[Mapping[str, object]]:
        schemas: list[Mapping[str, object]] = []
        for plugin in (self.plugins if plugins is None else plugins):
            schemas.extend(_wire_schema(s) for s in plugin.tools())
        return schemas

    def _roster_suffix(self, config: BootstrapConfig) -> str:
        """S-164: squad roster appended to the system prompt."""
        roster = self._squad_roster(config)
        if not roster:
            return ""
        names = ", ".join(
            str(p.get("name", "?"))
            + (f" ({p.get('role')})" if p.get("role") else "")
            for p in roster
        )
        return "\n\nSquad mates you can message with send_message: " + names

    def _current_user_content(self, message: RuntimeMessage, config: BootstrapConfig, model: str) -> object:
        """S-200: current turn content, with base64 image parts when the
        bound model is vision-capable. The text reference (S-194 note) is
        already inside the message text, so a non-vision model or a
        skipped image still tells the model an image exists — graceful
        degradation, never a dead turn.
        """
        current_text = str(message.payload.get("message", ""))
        attachments = message.payload.get("attachments")
        if not attachments or not self._model_supports_vision(config, model):
            return current_text
        current_content, stats = build_image_content_parts(
            current_text,
            attachments,
            lambda uid: self._control_plane(config).fetch_upload_bytes(uid),
        )
        if stats["embedded"]:
            LOGGER.info(
                "S-200 vision passthrough: embedded=%s skipped=%s b64_bytes=%s model=%s",
                stats["embedded"],
                stats["skipped"],
                stats["total_b64_bytes"],
                model,
            )
        return current_content

    def _build_chat_messages(
        self,
        message: RuntimeMessage,
        config: BootstrapConfig,
        prompted: "PromptedRuntime | None" = None,
        model: str = "",
    ) -> list[dict[str, object]]:
        try:
            history = self._control_plane(config).list_message_history()
        except Exception:
            history = []
        history = _history_before(history, message.id)
        prior = [
            item
            for item in history
            if item.id != message.id
            and item.from_type in ("user", "agent")
            and str(item.payload.get("message", "") or "").strip()
        ]
        if self.max_history and self.max_history > 0:
            prior = prior[-self.max_history :]
        # S-PROMPT WP3/WP6: the system message is the fetched composed
        # prompt. The current message arrives already trust-labeled by
        # the wake entry point.
        runtime = prompted or PromptedRuntime(config)
        system_content = runtime.chat_system_prompt() + self._roster_suffix(config)
        chat: list[dict[str, object]] = [
            {"role": "system", "content": system_content}
        ]
        for item in prior:
            role = "user" if item.from_type == "user" else "assistant"
            chat.append({"role": role, "content": str(item.payload.get("message", ""))})
        chat.append(
            {"role": "user", "content": self._current_user_content(message, config, model)}
        )
        return chat

    def _model_supports_vision(self, config: BootstrapConfig, model: str) -> bool:
        """S-200: is the bound model vision-capable? (cached, best-effort).

        Reads GET /api/v1/agents/me/model. Any failure or an unknown
        model reads as NOT capable, so the turn degrades to the text
        reference instead of erroring. Cached per model for 60s.
        """
        resolved = model or self.model or config.default_model
        if not resolved:
            return False
        now = monotonic()
        cached = self._vision_cache.get(resolved)
        if cached is not None and now < cached[1]:
            return cached[0]
        capable = False
        try:
            payload = self._control_plane(config).get_my_model()
            capable = bool(payload.get("supports_vision"))
        except Exception as exc:  # noqa: BLE001 - capability is advisory, never fatal
            LOGGER.warning(
                "S-200: model capability fetch failed (treating as non-vision): %s", exc
            )
        self._vision_cache[resolved] = (capable, now + 60.0)
        return capable

    def _default_completion(self) -> Callable[..., object]:
        try:
            from litellm import completion
        except ModuleNotFoundError as exc:
            raise RuntimeError("litellm is required for the LLM message handler") from exc
        return completion


def _flush_chat_stream() -> None:
    """ADR-0031 D2: send the turn's pending events before a reply is posted,
    waiting at most a second, so "done" does not overtake the live text."""
    turn_stream = CHAT_TURN_STREAM.get()
    if turn_stream is not None:
        turn_stream.publisher.flush(CHAT_STREAM_FLUSH_TIMEOUT)


def _grant_field(res: object, field: str, default: object = "") -> object:
    """Read one grant/resource field from either a Mapping or an object
    (extracted from _git_grant_guidance for S3776)."""
    if isinstance(res, Mapping):
        return res.get(field, default)
    return getattr(res, field, default)
class LiteLLMTaskHandler:
    def __init__(
        self,
        plugins: list[RuntimePlugin] | None = None,
        resources: list[RuntimeResource] | None = None,
        completion: Callable[..., object] | None = None,
        model: str | None = None,
        max_steps: int | None = None,
        discover_resources: bool = True,
    ) -> None:
        self.plugins = plugins or []
        self.resources = resources
        self._completion = completion
        self.model = model
        self.max_steps = max_steps
        self.discover_resources = discover_resources
        # S-183: per-task sink injected by run_task_once; pushes each
        # working turn (assistant narration that accompanies tool calls)
        # to the control-plane task thread. None = no streaming (tests,
        # embedded use).
        self.thread_sink: Callable[[str], None] | None = None
        # S-301: per-task sink for the task-subagent's live thread
        # snapshot (a replaceable view, NOT message rows). Injected by
        # run_task_once alongside the thread sink; None = no publishing.
        self.subagent_thread_sink: Callable[[Mapping[str, object]], None] | None = None
        # S-301 follow-up: sink for the "delegated" lifecycle marker —
        # the turn where the claimed task is handed to the nested task
        # subagent. The chat renders it as a 🤖 Details chip. Falls back
        # to thread_sink when unset (plain bubble).
        self.delegation_sink: Callable[[str], None] | None = None
        # S-208: bound-model context-window cache (60s TTL) feeding the
        # compaction limit (see compactor_for_model).
        self._context_window_cache: dict[str, tuple[int, float]] = {}

    def _model_context_window(self, config: BootstrapConfig, model: str) -> int:
        """S-208: bound model's context window via GET /agents/me/model."""
        resolved = model or self.model or config.default_model
        if not resolved:
            return 0
        return model_context_window_cached(
            self._context_window_cache,
            resolved,
            lambda: ControlPlaneClient.from_bootstrap(config).get_my_model(),
        )

    def attach_thread_sink(self, sink: Callable[[str], None] | None) -> None:
        """S-183: set the per-task thread sink (see ``thread_sink``).

        The final answer is NOT streamed here — it reaches the thread via
        the completion/block event, so streaming stays duplicate-free.
        """
        self.thread_sink = sink

    def attach_subagent_thread_sink(self, sink: Callable[[Mapping[str, object]], None] | None) -> None:
        """S-301: set the per-task task-subagent snapshot sink.

        Receives the runner's captured thread snapshot ({"thread": [...],
        "turns": N, "steps": [...]}) after each nested turn; the client
        REPLACES the previous snapshot server-side. This is the data
        source for the chat task card's Details panel — the nested turns
        deliberately do NOT travel as task-thread messages anymore.
        """
        self.subagent_thread_sink = sink

    def attach_delegation_sink(self, sink: Callable[[str], None] | None) -> None:
        """S-301 follow-up: set the delegation-marker sink.

        The "Delegating this task to a task subagent" turn is posted
        through this sink so the control plane tags it as a "delegated"
        lifecycle event (a 🤖 Details chip in the chat) rather than an
        ordinary working-turn bubble.
        """
        self.delegation_sink = sink

    def _task_prerequisites(self, config: BootstrapConfig) -> tuple[str, str]:
        virtual_key = read_secret_value(config.virtual_key_path)
        if virtual_key is None:
            raise RuntimeError("LLM gateway virtual key is not loaded")
        if not config.llm_gateway_url:
            raise RuntimeError("SKQUAD_LLM_GATEWAY_URL is required")
        model = self.model or config.default_model
        if not model:
            raise RuntimeError("SKQUAD_DEFAULT_MODEL is required")
        return virtual_key, model

    @staticmethod
    def _log_step_fallback(model: str, served: str, config: BootstrapConfig, task: RuntimeTask) -> None:
        if served == model:
            return
        # ADR-0010 Risk 3: make fallback usage visible in the logs.
        LOGGER.info(
            "task step served by fallback model: requested=%s served=%s agent=%s task=%s",
            model,
            served,
            config.agent_id,
            task.id,
        )

    @staticmethod
    def _log_task_compaction(compaction: object, config: BootstrapConfig, task: RuntimeTask) -> None:
        if not getattr(compaction, "changed", False):
            return
        LOGGER.info(
            "S-161 task compaction: tier=%d tokens %d->%d evicted=%d clipped=%d agent=%s task=%s",
            compaction.tier,  # type: ignore[attr-defined]
            compaction.tokens_before,  # type: ignore[attr-defined]
            compaction.tokens_after,  # type: ignore[attr-defined]
            compaction.evicted_turns,  # type: ignore[attr-defined]
            compaction.clipped_messages,  # type: ignore[attr-defined]
            config.agent_id,
            task.id,
        )

    def _setup_task_subagents(
        self,
        plugins: object,
        tools: object,
        system_prompt: str,
        completion: object,
        model: str,
        config: BootstrapConfig,
        virtual_key: str,
        task: RuntimeTask,
        *,
        granted: bool,
    ) -> "tuple[Any, Any]":
        """S-189: S-160 subagent wiring for the task path.

        S-390: ``granted`` is the control plane's per-agent
        ``spawn_subagent`` answer for this wake (``BuiltinSurface``).
        """
        from .subagents import maybe_add_subagent_plugin

        return maybe_add_subagent_plugin(
            plugins,
            tools,
            system_prompt=system_prompt,
            completion=completion,
            kwargs_factory=lambda msgs, child_tools: self._completion_kwargs(
                model, msgs, config, virtual_key, task.id, child_tools
            ),
            origin=f"task:{task.id}",
            granted=granted,
        )

    def attach_review_workspace(self, workspace: object) -> None:
        """S-293 I4: ``run_task_once`` hands the prepared workspace handle
        to the handler so the parent's review can read the REAL git
        state (HEAD sha, dirty files) instead of trusting the subagent's
        prose. Duck-typed like ``attach_thread_sink`` — handlers that do
        not implement it simply never get the handle."""
        self._review_workspace = workspace

    def _workspace_review_facts(self) -> tuple[bool, str, tuple[str, ...]]:
        """``(has_workspace, head_sha, dirty_files)`` for the review."""
        workspace = getattr(self, "_review_workspace", None)
        if workspace is None:
            return False, "", ()
        from . import git_workspace

        path = getattr(workspace, "path", None)
        if path is None:
            return False, "", ()
        return True, git_workspace.head_sha(path), git_workspace.dirty_files(path)

    def _task_brief(self, task: RuntimeTask, *, attempt: int = 1, resources=None) -> "object":
        from .task_subagent import TaskBrief

        workspace = getattr(self, "_review_workspace", None)
        ws_payload: dict[str, object] = {}
        if workspace is not None:
            branch = str(getattr(workspace, "branch", "") or "")
            ws_payload = {
                "prepared": True,
                "path": str(getattr(workspace, "path", "") or ""),
                "branch": branch,
                "branch_hint": branch,
                "resource_id": str(getattr(workspace, "resource_id", "") or ""),
            }
        git_guidance = self._git_grant_guidance(resources)
        if git_guidance:
            ws_payload["git"] = git_guidance
        return TaskBrief(
            task_id=task.id,
            task_number=task.task_number,
            title=task.title,
            description=task.description,
            workspace=ws_payload,
            reviewer_feedback=task.reviewer_feedback,
            attempt=attempt,
        )

    def _git_grant_guidance(self, resources) -> dict[str, object]:
        """S-T6 (2026-11-04): gateway git guidance for the task brief.

        A task subagent inherits the parent agent's identity, so plain
        ``git`` in its shell authenticates to the gateway git proxy with
        the agent's OWN credential (credential helper) and the gateway
        enforces the grant. The brief must tell the subagent WHICH git
        resources exist and which repos the grant allows, so it stops
        improvising against stale checkouts."""
        import os as _os

        gateway = (_os.environ.get("SKQUAD_TOOL_GATEWAY_URL") or "").strip().rstrip("/")
        if not gateway:
            return {}
        for res in resources or []:
            if _grant_field(res, "resource_type") != "git":
                continue
            rid = str(_grant_field(res, "resource_id", "") or "")
            if not rid:
                continue
            constraints = _grant_field(res, "constraints", {}) or {}
            repos = [
                str(r).strip()
                for r in constraints.get("repos_allow", []) or []
                if str(r).strip()
            ]
            return {
                "gateway": f"{gateway}/git/{rid}/",
                "resource_id": rid,
                "repos_allow": repos,
                "allow_push": bool(constraints.get("allow_push", False)),
                "howto": (
                    "Plain git works under your identity: the pod's credential "
                    "helper answers the gateway's auth challenge with YOUR "
                    "gateway credential. Clone with "
                    "`git clone <gateway><repo>.git` (repo from repos_allow); "
                    "push is enforced gateway-side by repos_allow/allow_push. "
                    "Never embed tokens in URLs."
                ),
            }
        return {}

    def _publish_subagent_thread_snapshot(self, snapshot: Mapping[str, object]) -> None:
        """S-301: publish the task-subagent's live thread snapshot.

        Replaces the S-299 per-turn thread-message mirroring: nested
        turns no longer surface in the chat feed or the task thread.
        Best-effort — a failed publish must never interrupt the run.
        """
        if self.subagent_thread_sink is None:
            return
        try:
            self.subagent_thread_sink(snapshot)
        except Exception:  # noqa: BLE001 — observability must not break work
            pass

    def _announce_task_subagent(self, attempt: int, reworks_used: int, rework_max: int) -> None:
        """Tell the task thread a task subagent is (re)starting."""
        if self.thread_sink is None and self.delegation_sink is None:
            return
        label = (
            "Delegating this task to a task subagent"
            if attempt == 1
            else f"Re-spawning the task subagent (rework {reworks_used}/{rework_max})"
        )
        # Prefer the delegation sink (renders as a 🤖 Details
        # chip); fall back to the plain thread sink.
        sink = self.delegation_sink or self.thread_sink
        sink(trim_text(label, TASK_THREAD_TURN_MAX_CHARS))

    def _handle_task_via_subagent(
        self,
        *,
        task: RuntimeTask,
        config: BootstrapConfig,
        plugins: list,
        tools: list,
        system_prompt: str,
        completion: object,
        model: str,
        virtual_key: str,
        resources=None,
        events: ToolEventScope | None = None,
    ) -> TaskResult:
        """S-293: run the task in a nested subagent, then review.

        The lease stays here (I1): the subagent is never given the
        execution fence, and every board transition is made by this
        process through the normal complete/block path."""
        from . import task_subagent as ts

        ts.configure_runner_plugins(plugins, config)
        rework_max = ts.task_rework_max()
        reworks_used = 0
        brief = self._task_brief(task, resources=resources)

        while True:
            self._announce_task_subagent(brief.attempt, reworks_used, rework_max)

            run = ts.run_task_subagent(
                brief,
                system_prompt=system_prompt,
                completion=completion,
                tools=tools,
                kwargs_factory=lambda msgs, child_tools: self._completion_kwargs(
                    model, msgs, config, virtual_key, task.id, child_tools
                ),
                origin=f"task:{task.id}",
                progress=self._publish_subagent_thread_snapshot,
                events=events.with_origin(tool_events.ORIGIN_TASK_SUBAGENT) if events is not None else None,
            )
            # Re-read the workspace AFTER the subagent worked — that is
            # the state its claimed SHA has to match (I4).
            has_ws, ws_sha, dirty = self._workspace_review_facts()
            result = run.result
            decision = ts.review_task_result(
                result,
                has_workspace=has_ws,
                workspace_sha=ws_sha,
                workspace_dirty=bool(dirty),
                reworks_used=reworks_used,
                rework_max=rework_max,
            )
            ts.record_task_subagent_run(
                outcome=decision.action,
                failure_class=result.failure_class,
                turns_used=result.turns_used,
            )
            if dirty and decision.action == "complete":
                decision = _note_uncommitted(decision, dirty)

            if decision.action == "rework":
                reworks_used += 1
                ts.note_rework()
                brief = replace(
                    self._task_brief(task, attempt=brief.attempt + 1, resources=resources),
                    prior_result=result.to_payload(),
                    fix_instructions=decision.fix_instructions,
                )
                continue

            if decision.action == "block":
                return TaskResult(
                    status="blocked",
                    summary=trim_text(decision.summary, config.task_summary_max_chars),
                    model_used=model,
                )

            return TaskResult(
                status=decision.status,
                summary=trim_text(decision.summary, config.task_summary_max_chars),
                model_used=model,
                review_needed=decision.review_needed,
                justification=decision.justification,
            )

    def _task_tool_round(
        self,
        content: str,
        tool_calls: object,
        config: BootstrapConfig,
        plugins: object,
        messages: list[dict[str, object]],
        events: ToolEventScope | None,
    ) -> ToolRoundOutcome:
        """Run one task tool round, passing ``events`` only when set."""
        if events is not None:
            return self._run_task_tool_round(content, tool_calls, config, plugins, messages, events=events)
        return self._run_task_tool_round(content, tool_calls, config, plugins, messages)

    def _run_task_tool_round(
        self,
        content: str,
        tool_calls: object,
        config: BootstrapConfig,
        plugins: object,
        messages: list[dict[str, object]],
        *,
        events: ToolEventScope | None = None,
    ) -> ToolRoundOutcome:
        """S-183: working narration goes to the task thread BEFORE the
        tool round runs, so a long/slow tool no longer leaves the
        thread silent while the agent is mid-work.

        S-263: returns the round outcome (see ``ToolRoundOutcome``) so
        the step loop can enforce the consecutive-error cap; a failed
        tool call no longer produces a blocked TaskResult here.
        """
        if content.strip() and self.thread_sink is not None:
            self.thread_sink(trim_text(content, TASK_THREAD_TURN_MAX_CHARS))
        if events is not None:
            return self._run_tool_calls(tool_calls, config, plugins, messages, events=events)
        return self._run_tool_calls(tool_calls, config, plugins, messages)

    def handle_task(self, task: RuntimeTask, config: BootstrapConfig) -> TaskResult:
        # ADR-0024: captured once at entry and passed explicitly, so a
        # timed-out handler thread stays on its own (closed) recorder.
        events = tool_events.scope_for(task.execution_id)
        virtual_key, model = self._task_prerequisites(config)

        resources, memories, compaction = self._task_context_parts(task, config)
        plugins = self.available_plugins(resources)
        # TG-4d (S-264): synthetic gateway-backed tools (rest_call) join
        # the resource-derived plugin list before builtin composition.
        from .synthetic_tools import build_synthetic_tools

        plugins = plugins + build_synthetic_tools(resources, config)
        # S-461: memory_plan exists only on a memory tidy-up task.
        from .memory_plan import build_memory_plan_tools

        plugins = plugins + build_memory_plan_tools(compaction)
        # BT-RUNTIME: platform builtins are prepended AFTER the per-agent
        # resource-grant filtering, so resource grants can never strip an
        # enabled builtin. BuiltinToolsFetchError propagates out of the
        # handler — the wake fails loudly (ADR-0011 D4 pattern).
        from .builtin_tools import compose_builtin_and_plugins

        builtins = load_builtin_surface(config, resources)
        plugins = compose_builtin_and_plugins(builtins.tools, plugins)
        resume_note = self._resume_note(config, task)
        # S-PROMPT WP3: fetch-at-wake. The system message is the
        # control-plane composed prompt; a fetch failure raises before any
        # LLM call (ADR-0011 D4 — no silent degraded prompt).
        prompted = PromptedRuntime(config)
        system_prompt = prompted.system_prompt(resources, memories)
        messages: list[dict[str, object]] = [
            {
                "role": "system",
                "content": system_prompt,
            },
            {
                "role": "user",
                # The resume note is runtime-generated (trusted framing);
                # the task payload inside task_prompt() carries the
                # untrusted label.
                "content": task_prompt(task) + resume_note,
            },
        ]
        tools = self.tool_schemas(plugins)
        completion = self.completion()
        # S-160: subagents — spawn_subagent runs a nested loop that
        # inherits this run's model, grants, config and composed system
        # prompt but starts from an empty context. S-390: only when the
        # control plane grants spawn_subagent to this agent this wake.
        plugins, tools = self._setup_task_subagents(
            plugins,
            tools,
            system_prompt,
            completion,
            model,
            config,
            virtual_key,
            task,
            granted=builtins.subagent_granted,
        )
        # S-293: with the feature on, the task executes inside a nested
        # task-subagent and this method returns only the parent's
        # reviewed decision. With it off (the default) the loop below
        # runs exactly as before.
        from .task_subagent import task_subagent_enabled

        # S-461: a memory tidy-up runs in the direct loop. Its outcome is
        # the plan it submits, not a code change for a parent to review, and
        # the sub-agent's result-block contract and rework rounds only
        # repeated the read (T-59, 2026-12-15).
        if task_subagent_enabled() and compaction is None:
            return self._handle_task_via_subagent(
                task=task,
                config=config,
                plugins=plugins,
                tools=tools,
                system_prompt=system_prompt,
                completion=completion,
                model=model,
                virtual_key=virtual_key,
                resources=resources,
                events=events,
            )
        # S-263/S-161/S-183: the step loop lives in _task_loop.
        return self._task_loop(
            messages=messages,
            completion=completion,
            tools=tools,
            plugins=plugins,
            model=model,
            config=config,
            virtual_key=virtual_key,
            task=task,
            events=events,
            min_steps=MEMORY_PLAN_MIN_STEPS if compaction is not None else 0,
        )

    def _task_loop(
        self,
        *,
        messages: list[dict[str, object]],
        completion: Callable[..., object],
        tools: object,
        plugins: list,
        model: str,
        config: BootstrapConfig,
        virtual_key: str,
        task: RuntimeTask,
        events: ToolEventScope | None = None,
        min_steps: int = 0,
    ) -> TaskResult:
        last_content = ""
        last_model_used = model
        # S-461: reminders sent for unfinished tool work (see
        # pending_tool_reminder), capped so a model that will not act
        # still ends.
        reminders = 0
        # S-263: consecutive all-failed tool rounds (reset by any
        # successful tool call). See the cap check after the round.
        consecutive_error_rounds = 0
        max_error_rounds = max(1, config.max_consecutive_tool_errors)

        max_steps = max(1, self.max_steps or config.max_llm_steps, min_steps)
        # S-161: tiered context compaction before each LLM call.
        # S-208: the window comes from the bound model's registered
        # context_window; unknown falls back to the env limit.
        compactor = compactor_for_model(self._model_context_window(config, model))
        for _ in range(max_steps):
            messages, compaction = compactor.maybe_compact(messages)
            self._log_task_compaction(compaction, config, task)
            try:
                response = completion(
                    **self._completion_kwargs(model, messages, config, virtual_key, task.id, tools)
                )
            except Exception as exc:
                # S-265: an LLM call failure on the TASK path must end with a
                # visible, classified reason — not a raw exception escaping to
                # _fail_wake. This is a distinct failure class from S-263's
                # tool errors: the model/provider itself is unreachable or
                # rejected, so there is nothing to feed back and no retry
                # loop for the agent to run — block with the human-readable
                # classification (visible in the task thread) and stop.
                return self._llm_failure_task_result(exc, last_model_used, config)
            last_model_used = served_model(response, model)
            self._log_step_fallback(model, last_model_used, config, task)
            message = first_message(response)
            content = str(message_value(message, "content") or "")
            # S-182: keep the last NON-EMPTY assistant text. A final round
            # that only emits tool calls (or empty content) must not wipe
            # the summary the agent already produced.
            if content.strip():
                last_content = content
            tool_calls = parse_tool_calls(message)
            messages.append(assistant_message(content, tool_calls))
            if not tool_calls:
                reminder = next_tool_reminder(plugins, reminders)
                if not reminder:
                    return self._task_final_result(content, last_content, last_model_used, config)
                # S-461: the model described work it has not done (T-59:
                # "Now submitting the plan..." with no call). Say so once
                # or twice instead of ending the task on the description.
                reminders += 1
                messages.append({"role": "user", "content": reminder})
                continue
            round_outcome = self._task_tool_round(content, tool_calls, config, plugins, messages, events)
            # S-263: a failed tool call no longer aborts the run — the
            # error is fed back to the model (see _run_tool_calls) and the
            # AGENT decides the outcome per the platform prompt. But a
            # model that keeps hammering a broken tool must not burn the
            # whole step budget silently: after N consecutive rounds in
            # which EVERY tool call failed, stop with "blocked" and the
            # collected errors as evidence. Any successful tool call in
            # any round resets the counter (progress was made).
            consecutive_error_rounds = error_streak(consecutive_error_rounds, round_outcome.all_failed)
            if consecutive_error_rounds >= max_error_rounds:
                return self._tool_round_blocked_result(
                    round_outcome, consecutive_error_rounds, last_model_used, config
                )

        return TaskResult(
            status="in-review",
            # S-183: the step-limit exit used to masquerade as a normal
            # finish — the summary was the last mid-work narration, so a
            # cut-off run looked like a deliberate one (Alpha "security
            # audit", 2026-09-29). Say explicitly that the run was cut.
            summary=trim_text(
                f"Stopped after {max_steps} steps without finishing the task.\n"
                f"Last output before stopping:\n{last_content}",
                config.task_summary_max_chars,
            ),
            model_used=last_model_used,
        )

    def _task_context_parts(
        self, task: RuntimeTask, config: BootstrapConfig
    ) -> tuple[list[RuntimeResource], list[RuntimeMemory], RuntimeMemoryCompaction | None]:
        """Task-context resources, memories and memory tidy-up block,
        falling back to the agent's full grant list when no composed task
        context exists."""
        context = self.available_task_context(task, config)
        if context is None:
            return self.available_resources(config), [], None
        return context.resources, context.memory, context.memory_compaction

    def _llm_failure_task_result(
        self, exc: BaseException, last_model_used: str, config: BootstrapConfig
    ) -> TaskResult:
        """Blocked TaskResult for a failed LLM call (S-265 classification)."""
        category, retryable = classify_llm_failure(exc)
        friendly = LLM_ERROR_USER_MESSAGES[category]
        return TaskResult(
            status="blocked",
            summary=trim_text(
                f"LLM call failed ({category}): {friendly} "
                f"Retryable by the platform: {'yes' if retryable else 'no'}. "
                f"(details: {llm_failure_detail(exc)})",
                config.task_summary_max_chars,
            ),
            model_used=last_model_used,
        )

    def _task_final_result(
        self,
        content: str,
        last_content: str,
        last_model_used: str,
        config: BootstrapConfig,
    ) -> TaskResult:
        """Normal finish: no tool calls this round. Falls back to the last
        non-empty assistant text (S-182) so a tool-only final round does
        not wipe the produced summary."""
        final_content = content if content.strip() else last_content
        return TaskResult(
            status=status_from_content(final_content),
            summary=trim_text(final_content, config.task_summary_max_chars),
            model_used=last_model_used,
        )

    def _tool_round_blocked_result(
        self,
        round_outcome: ToolRoundOutcome,
        consecutive_error_rounds: int,
        last_model_used: str,
        config: BootstrapConfig,
    ) -> TaskResult:
        """Blocked TaskResult after N consecutive all-failed tool rounds
        (S-263 cap) with the collected errors as evidence."""
        tool_names = ", ".join(sorted({name for name, _ in round_outcome.errors}))
        last_errors = "\n".join(f"- {name}: {err}" for name, err in round_outcome.errors)
        return TaskResult(
            status="blocked",
            summary=trim_text(
                f"Blocked after {consecutive_error_rounds} consecutive tool "
                "rounds with no successful tool call — the agent exhausted "
                f"its retries without recovering.\nTools: {tool_names}\n"
                f"Last errors:\n{last_errors}",
                config.task_summary_max_chars,
            ),
            model_used=last_model_used,
        )

    def _completion_kwargs(
        self,
        model: str,
        messages: list[dict[str, object]],
        config: BootstrapConfig,
        virtual_key: str,
        task_id: str,
        tools: list[Mapping[str, object]],
    ) -> dict[str, object]:
        """One LLM step's kwargs (S3776 extraction from ``handle_task``)."""
        completion_kwargs: dict[str, object] = {
            "model": model,
            # See chat handler: bare names fail litellm provider inference.
            "custom_llm_provider": "openai",
            "messages": messages,
            "api_base": config.llm_gateway_url.rstrip("/"),
            "api_key": virtual_key,
            # See chat handler: bare `metadata=` never reaches the proxy;
            # metering rides on extra_body.litellm_metadata (incident 2026-09-24).
            "extra_body": {
                "litellm_metadata": {
                    "skquad_agent_id": config.agent_id,
                    "skquad_squad_id": config.squad_id,
                    "skquad_task_id": task_id,
                }
            },
        }
        if tools:
            completion_kwargs["tools"] = tools
        # S-178: same thinking-level passthrough as the chat path,
        # gated on the bound model's capabilities (S-438).
        effort = request_reasoning_effort(config)
        if effort:
            completion_kwargs["reasoning_effort"] = effort
        return completion_kwargs

    def _run_tool_calls(
        self,
        tool_calls: list[ToolCall],
        config: BootstrapConfig,
        plugins: list[RuntimePlugin],
        messages: list[dict[str, object]],
        *,
        events: ToolEventScope | None = None,
    ) -> ToolRoundOutcome:
        """S-263: execute one round of tool calls and feed EVERY result —
        success or failure — back to the model as the tool message for
        that call. The runtime no longer aborts on the first failed call:
        the agent decides the task outcome (platform prompt: "WHEN A TOOL
        CALL FAILS" / "DECLARING THE TASK OUTCOME").

        Sibling calls keep executing after a failure on purpose: the
        assistant message emitted N tool_calls and the transcript must
        give every emitted tool_call_id exactly one tool response before
        the next assistant turn. Breaking mid-round would leave the
        remaining calls unanswered and corrupt the transcript (providers
        reject it), so we answer all of them — errors clearly marked —
        and let the model see the full picture next step.
        """
        ok_count = 0
        errors: list[tuple[str, str]] = []
        for call in tool_calls:
            # ADR-0024: the scope is passed only when there is one, so
            # handlers that override invoke_tool keep working.
            if events is not None:
                result = self.invoke_tool(call, config, plugins, events=events)
            else:
                result = self.invoke_tool(call, config, plugins)
            if result.ok:
                ok_count += 1
                content = wrap_untrusted(result.content, "tool_result", tool=call.name)
            else:
                errors.append((call.name, result.content))
                # S-PROMPT WP3: errors are untrusted data too. Mark the
                # failure explicitly inside the wrapper so the model
                # cannot mistake it for a successful tool result.
                content = wrap_untrusted(
                    f"ERROR (tool {call.name!r} failed): {result.content}\n"
                    "This tool call FAILED. The text above is an error, not a "
                    "result — do not treat it as success. Classify it per the "
                    "platform prompt: retry transient failures "
                    "(timeout/network/429/5xx) once, change approach on "
                    "permanent errors (400/403/404), prefer partial results. "
                    "If you cannot recover, end the task with "
                    "'skquad_status: blocked' and a precise ask.",
                    "tool_error",
                    tool=call.name,
                )
            messages.append(
                {
                    "role": "tool",
                    "tool_call_id": call.id,
                    "name": call.name,
                    # S-PROMPT WP3: tool output is untrusted data.
                    "content": content,
                }
            )
        return ToolRoundOutcome(total=len(tool_calls), ok_count=ok_count, errors=tuple(errors))

    def completion(self) -> Callable[..., object]:
        if self._completion is not None:
            return self._completion
        try:
            from litellm import completion
        except ModuleNotFoundError as exc:
            raise RuntimeError("litellm is required for the default task handler") from exc
        return completion

    def tool_schemas(self, plugins: list[RuntimePlugin] | None = None) -> list[Mapping[str, object]]:
        schemas: list[Mapping[str, object]] = []
        for plugin in (self.plugins if plugins is None else plugins):
            schemas.extend(_wire_schema(s) for s in plugin.tools())
        return schemas

    def available_resources(self, config: BootstrapConfig) -> list[RuntimeResource]:
        if self.resources is not None:
            return self.resources
        if not self.discover_resources:
            return []
        return ControlPlaneClient.from_bootstrap(config).list_resources()

    def available_task_context(
        self, task: RuntimeTask, config: BootstrapConfig
    ) -> RuntimeTaskContext | None:
        if self.resources is not None or not self.discover_resources:
            return None
        return ControlPlaneClient.from_bootstrap(config).task_context(task.id)

    def available_plugins(self, resources: list[RuntimeResource]) -> list[RuntimePlugin]:
        if self.resources is not None or not self.discover_resources:
            return list(self.plugins)
        allowed = granted_plugin_names(resources)
        return [plugin for plugin in self.plugins if plugin.name in allowed]

    def invoke_tool(
        self,
        call: ToolCall,
        config: BootstrapConfig,
        plugins: list[RuntimePlugin] | None = None,
        *,
        events: ToolEventScope | None = None,
    ) -> ToolResult:
        candidates = self.plugins if plugins is None else plugins
        return invoke_plugin_tool(call, config, candidates, events=events)

    def _resume_note(self, config: BootstrapConfig, task: RuntimeTask) -> str:
        """S-137: prepend the crash-resume note (rendered by the runtime at
        claim time and persisted in the task journal) to the task prompt.
        Empty string on a fresh task or any journal failure."""
        task_dir = resolve_task_dir(config.workspace_base, task.id)
        if task_dir is None:
            return ""
        note = read_resume_note(task_dir)
        if not note:
            return ""
        return "\n\n" + note


def invoke_plugin_tool(
    call: ToolCall,
    config: BootstrapConfig | None,
    plugins: list[RuntimePlugin],
    *,
    events: ToolEventScope | None = None,
) -> ToolResult:
    """Invoke a tool call against the plugin list (shared by the task handler
    and, since S-122, the chat handler).

    ADR-0024: ``events`` is the task execution's tool-event scope (None
    on chat and embedded paths). ``begin`` never raises; a refused token
    (the execution ended, or a fail-closed exec/process start the control
    plane did not store) returns a failed result without running the
    tool. Recorder errors never change the result."""
    plugin = next(
        (item for item in plugins if wire_tool_name(item.name) == wire_tool_name(call.name)),
        None,
    )
    token = events.begin(call, plugin) if events is not None else None
    if token is not None and token.refused:
        refused = ToolResult(content=token.refusal, ok=False)
        events.end(token, refused)  # type: ignore[union-attr]
        return refused
    if plugin is None:
        unknown = ToolResult(content=f"tool {call.name!r} is not available", ok=False)
        if token is not None:
            events.end(token, unknown, error_class=tool_events.ERROR_UNKNOWN_TOOL)  # type: ignore[union-attr]
        return unknown
    result: ToolResult | None = None
    error_class: str | None = None
    try:
        plugin_call = (
            call
            if call.name == plugin.name
            else ToolCall(id=call.id, name=plugin.name, arguments=call.arguments)
        )
        invoke_with_events = getattr(plugin, "invoke_with_events", None) if events is not None else None
        if callable(invoke_with_events):
            # spawn_subagent: its children are recorded under this call.
            raw = invoke_with_events(plugin_call, config, events.child(token))  # type: ignore[union-attr]
        else:
            raw = plugin.invoke(plugin_call, config)
        if inspect.isawaitable(raw):
            import asyncio

            raw = asyncio.run(raw)
        result = raw if isinstance(raw, ToolResult) else ToolResult(content=str(raw))
        return result
    except Exception as exc:
        error_class = tool_events.ERROR_EXCEPTION
        result = ToolResult(content=f"tool {call.name!r} failed: {exc}", ok=False)
        return result
    finally:
        if token is not None:
            events.end(token, result, error_class=error_class)  # type: ignore[union-attr]


# --- BT-RUNTIME: builtin-tools wiring (ADR-0012) ---------------------------
# One shared, ETag-aware config cache per process, built lazily from the
# same control-plane URL + agent credential the composed-prompt fetch
# uses (PromptedRuntime._agent_credential / BootstrapConfig). The
# builtin_tools module is imported lazily inside the loader because it
# imports this module (module-level import would be circular).

_BUILTIN_TOOLS_CACHE: BuiltinToolsConfigCache | None = None
_BUILTIN_TOOLS_CACHE_LOCK = threading.Lock()


def builtin_tools_cache(config: BootstrapConfig) -> BuiltinToolsConfigCache:
    """Process-shared builtin-tools config cache (built once, lazily)."""
    global _BUILTIN_TOOLS_CACHE
    with _BUILTIN_TOOLS_CACHE_LOCK:
        if _BUILTIN_TOOLS_CACHE is None:
            _BUILTIN_TOOLS_CACHE = BuiltinToolsConfigCache(
                config.control_plane_url,
                read_secret_value(config.agent_credential_path) or "",
                agent_id=config.agent_id,
            )
        return _BUILTIN_TOOLS_CACHE


@dataclass(frozen=True)
class BuiltinSurface:
    """One wake's built-in surface (S-390).

    ``tools`` are the instantiated enabled built-ins (what
    :func:`load_builtin_tools` returns). ``subagent_granted`` is the
    control plane's per-agent answer for ``spawn_subagent``, which is
    not instantiated here (``builtin_tools._BUILTIN_WIRED_ELSEWHERE``)
    but by :func:`subagents.maybe_add_subagent_plugin`, which needs it
    as its second gate next to ``SKQUAD_SUBAGENT_ENABLED``.
    """

    tools: list
    subagent_granted: bool


def load_builtin_tools(config: BootstrapConfig, resources: list | None = None) -> list:
    """Enabled builtin tools for this wake, or [] (BT-RUNTIME).

    Thin wrapper over :func:`load_builtin_surface` for callers that do
    not wire subagents.
    """
    return load_builtin_surface(config, resources).tools


def load_builtin_surface(config: BootstrapConfig, resources: list | None = None) -> BuiltinSurface:
    """Enabled builtin tools and the spawn_subagent grant for this wake.

    - Kill switch ``SKQUAD_BUILTIN_TOOLS_ENABLED`` false -> no tools,
      no fetch at all (plugins unchanged).
    - ``LEGACY_NO_ENDPOINT`` (404) -> no tools (plugins unchanged).
    - Network/5xx/malformed -> :class:`BuiltinToolsFetchError` propagates;
      callers must fail the wake loudly, never run with a partially-known
      tool set (mirrors the ADR-0011 D4 prompt policy).

    S-283: ``resources`` (the wake's granted resource surface) lets the
    browser builtin discover the managed browser resource — an mcp-typed
    grant whose endpoint_config declares ``driver: "browser"``. Absent
    resources/gateway URL => the browser tool stays inert (fail-closed:
    every action errors without touching the network).

    S-390 (ADR-0023): ``subagent_granted`` is True only when the fetch
    succeeded and the response lists ``spawn_subagent`` enabled for this
    agent. It is False in every other case, deliberately:

    - Kill switch off: ``SKQUAD_BUILTIN_TOOLS_ENABLED=false`` is
      documented (ADR-0012 §4, chart README) as disabling the whole
      built-in tools feature regardless of platform config, and
      ``spawn_subagent`` is a built-in (platform catalog since S-232).
      Before S-390 subagents survived that switch only because they were
      wired outside the built-in registry; that was a gap, not the
      switch's meaning. With no fetch there is also no per-agent answer,
      so wiring it would ignore an owner's revoke.
    - ``LEGACY_NO_ENDPOINT`` (404): ADR-0012 says built-ins are absent
      then; ``spawn_subagent`` is one of them.
    - Response without ``spawn_subagent``: unknown, so not granted
      (:func:`subagents.subagent_granted`). Fetch errors still raise
      :class:`BuiltinToolsFetchError` and kill the wake as before.
    """
    from .builtin_tools import BuiltinToolContext, build_builtin_tools
    from .builtin_tools_config import builtin_tools_enabled
    from .subagents import subagent_granted

    if not builtin_tools_enabled():
        LOGGER.info("builtin_tools disabled (SKQUAD_BUILTIN_TOOLS_ENABLED=false)")
        return BuiltinSurface(tools=[], subagent_granted=False)
    if not config.control_plane_url:
        raise BuiltinToolsFetchError(
            "SKQUAD_CONTROL_PLANE_URL is required to fetch the builtin-tools config"
        )
    result = builtin_tools_cache(config).fetch()
    if result.status != BUILTIN_TOOLS_OK:
        # LEGACY_NO_ENDPOINT: no builtins (spawn_subagent included),
        # plugins unchanged.
        return BuiltinSurface(tools=[], subagent_granted=False)
    context = BuiltinToolContext(
        # Agent-level workspace base (PVC-aware), same resolution the
        # task dirs are built on.
        workspace_dir=str(resolve_workspace_base(config.workspace_base)),
        control_plane_url=config.control_plane_url,
        agent_credential=read_secret_value(config.agent_credential_path) or "",
        agent_id=config.agent_id,
        # S-283: gateway-driven browser builtin inputs.
        tool_gateway_url=config.tool_gateway_url,
        browser_resource_id=browser_resource_id(resources or []),
    )
    return BuiltinSurface(
        tools=build_builtin_tools({"tools": result.tools}, context),
        subagent_granted=subagent_granted(result.tools),
    )


def browser_resource_id(resources: list) -> str:
    """First granted mcp resource that declares the TG-6 browser driver.

    Mirrors the gateway's selection (grantRequestsBrowserDriver /
    egresspolicy.IsBrowserConfig): an ``mcp``-typed resource whose
    endpoint_config carries ``driver: "browser"`` (case-insensitive).
    Empty string when no such grant exists — the browser builtin then
    fails closed without any network activity.
    """
    for resource in resources:
        if is_browser_resource(resource) and getattr(resource, "resource_id", ""):
            return str(resource.resource_id)
    return ""


def load_runtime_plugins(
    config: BootstrapConfig,
    importer: Callable[[str], object] = importlib.import_module,
) -> list[RuntimePlugin]:
    loaded: list[RuntimePlugin] = []
    enabled = set(config.enabled_plugins)
    for spec in config.plugin_modules:
        plugin = load_runtime_plugin(spec, importer)
        if enabled and plugin.name not in enabled:
            continue
        loaded.append(plugin)
    if enabled:
        found = {plugin.name for plugin in loaded}
        missing = sorted(enabled - found)
        if missing:
            raise RuntimeError("enabled plugins were not loaded: " + ", ".join(missing))
    return loaded


def load_runtime_plugin(
    spec: str,
    importer: Callable[[str], object] = importlib.import_module,
) -> RuntimePlugin:
    module_name, attr = plugin_spec_parts(spec)
    module = importer(module_name)
    candidate = plugin_candidate(module, attr)
    plugin = instantiate_plugin(candidate)
    validate_runtime_plugin(plugin, spec)
    return plugin


def plugin_spec_parts(spec: str) -> tuple[str, str]:
    module_name, sep, attr = spec.partition(":")
    module_name = module_name.strip()
    attr = attr.strip() if sep else ""
    if not module_name:
        raise RuntimeError("plugin module spec must include a module name")
    return module_name, attr


def plugin_candidate(module: object, attr: str) -> object:
    if attr:
        if not hasattr(module, attr):
            raise RuntimeError(f"plugin module {module_name(module)!r} has no attribute {attr!r}")
        return getattr(module, attr)
    for name in ("create_plugin", "plugin", "Plugin"):
        if hasattr(module, name):
            return getattr(module, name)
    raise RuntimeError(
        f"plugin module {module_name(module)!r} must expose create_plugin, plugin, Plugin, or an explicit attribute"
    )


def instantiate_plugin(candidate: object) -> RuntimePlugin:
    """Instantiate a plugin from a class, factory callable, or instance (S-189).

    Every call site is guarded by an explicit ``callable()`` check so the
    call target is never a bare ``object`` under static type analysis.
    """
    factory: Any = candidate
    # S-189/S1871: both former branches instantiated the factory; merged
    # into one condition — same semantics (class → instantiate; callable
    # that isn't already a plugin instance → call it; plugin instance →
    # return as-is).
    if inspect.isclass(factory) or (
        callable(factory) and not looks_like_plugin(factory)
    ):
        factory = cast(Callable[[], Any], factory)()
    return factory


def looks_like_plugin(candidate: object) -> bool:
    return hasattr(candidate, "name") and hasattr(candidate, "tools") and hasattr(candidate, "invoke")


def validate_runtime_plugin(plugin: object, spec: str) -> None:
    name = getattr(plugin, "name", "")
    if not isinstance(name, str) or not name.strip():
        raise RuntimeError(f"plugin {spec!r} must expose a non-empty name")
    if not callable(getattr(plugin, "tools", None)):
        raise RuntimeError(f"plugin {name!r} must expose tools()")
    if not callable(getattr(plugin, "invoke", None)):
        raise RuntimeError(f"plugin {name!r} must expose invoke()")


def module_name(module: object) -> str:
    return str(getattr(module, "__name__", module.__class__.__name__))


def resource_prompt_line(resource: RuntimeResource) -> str:
    bits = [resource.resource_type, resource.name]
    if resource.description:
        bits.append(resource.description)
    if resource.endpoint:
        bits.append(resource.endpoint)
    package_ref = resource.manifest.get("package_ref")
    if package_ref:
        bits.append(f"package={package_ref}")
    default_model = resource.manifest.get("default_model")
    if default_model:
        bits.append(f"default_model={default_model}")
    # TG-4d (S-264): rest resources surface the grant id and the
    # effective published constraints so the model can address the
    # synthetic rest_call tool. Other resource types render unchanged.
    if resource.resource_type == "rest":
        bits.append(f"id={resource.resource_id}")
        constraints = _rest_tool_constraints(resource)
        methods = [str(m) for m in constraints.get("methods", []) if str(m)]
        path_allow = [str(p) for p in constraints.get("path_allow", []) if str(p)]
        if methods:
            bits.append(f"methods=[{','.join(methods)}]")
        if path_allow:
            bits.append(f"paths=[{','.join(path_allow)}]")
    # TG-5 slice C / S-387: mcp resources surface the grant id and the
    # tool names mcp_call can call, so the model can address the
    # synthetic mcp_list / mcp_call tools. Compact, names only. A browser
    # grant is served by the browser built-in, not mcp_call: no id.
    if resource.resource_type == "mcp" and not is_browser_resource(resource):
        bits.append(f"id={resource.resource_id}")
        bits.extend(_mcp_prompt_tools(resource))
    return "- " + " | ".join(bits)


def _mcp_prompt_tools(resource: RuntimeResource) -> list[str]:
    """The tools part of an mcp resource's prompt line: the published
    list when the control plane sent one (``tools=none`` when it is
    empty), else the grant's own tools_allow (older control plane)."""
    view = resource.mcp_tools
    if view is None:
        names = _clean_names(resource.constraints.get("tools_allow"))
        return [f"tools=[{','.join(names)}]"] if names else []
    out = [f"tools=[{','.join(view.tools)}]" if view.tools else "tools=none"]
    if view.patterns:
        out.append(f"tool_patterns=[{','.join(view.patterns)}]")
    return out


def _rest_tool_constraints(resource: RuntimeResource) -> Mapping[str, object]:
    """Effective constraints from the resource's published rest_call
    schema (TG-4 surface); empty mapping when absent."""
    for tool in resource.tools:
        if str(tool.get("name", "")) != "rest_call":
            continue
        constraints = tool.get("constraints")
        if isinstance(constraints, Mapping):
            return constraints
    return {}


def memory_prompt_line(memory: RuntimeMemory) -> str:
    source = f"source_task={memory.source_task_id}" if memory.source_task_id else "source=agent"
    trust = memory.trust_level or "raw_model_output"
    provenance = memory.provenance or "unknown"
    review = memory.review_status or "pending_review"
    content = " ".join(memory.content.split())
    # S-PROMPT WP3: the old prose trust note ("treat memory as evidence…")
    # is now declared by the platform prompt block; the content itself is
    # normalized to the same trust tag used for task/inbox/tool content.
    tagged = wrap_untrusted(content, "memory", trust=trust, provenance=provenance, review=review)
    return f"- {source} | {tagged}"


def _plugin_names_for_resource(resource: RuntimeResource) -> set[str]:
    """Collect plugin names from one resource (S3776 extraction)."""
    names: set[str] = set()
    if resource.name:
        names.add(resource.name)
    endpoint_prefix = "plugin://"
    if resource.endpoint.startswith(endpoint_prefix):
        plugin_name = resource.endpoint[len(endpoint_prefix) :].strip("/")
        if plugin_name:
            names.add(plugin_name)
    for key in ("plugin", "plugin_name", "tool", "tool_name"):
        value = resource.manifest.get(key)
        if isinstance(value, str) and value.strip():
            names.add(value.strip())
    return names


def granted_plugin_names(resources: list[RuntimeResource]) -> set[str]:
    names: set[str] = set()
    for resource in resources:
        if resource.resource_type not in ("skill", "tool"):
            continue
        names |= _plugin_names_for_resource(resource)
    return names


def task_prompt(task: RuntimeTask) -> str:
    description = task.description.strip() or "(no description)"
    # S-PROMPT WP3: the task payload is untrusted data (it can originate
    # from any principal that can file a task), so it enters the context
    # behind the untrusted label. The title stays in the trusted framing
    # line because the runtime, not the payload, controls its placement.
    body = wrap_untrusted(f"Task: {task.title}\n\nDescription:\n{description}", "task", id=task.id)
    return body


def first_message(response: object) -> object:
    choices = object_value(response, "choices") or []
    if not choices:
        raise RuntimeError("LLM response did not include choices")
    first = choices[0]
    message = object_value(first, "message")
    if message is None:
        raise RuntimeError("LLM response choice did not include a message")
    return message


def parse_tool_calls(message: object) -> list[ToolCall]:
    calls = message_value(message, "tool_calls") or []
    parsed: list[ToolCall] = []
    for index, raw_call in enumerate(calls):
        function = object_value(raw_call, "function") or {}
        raw_arguments = object_value(function, "arguments") or "{}"
        try:
            arguments = json.loads(raw_arguments) if isinstance(raw_arguments, str) else raw_arguments
        except json.JSONDecodeError:
            arguments = {"_raw": raw_arguments}
        if not isinstance(arguments, Mapping):
            arguments = {"value": arguments}
        parsed.append(
            ToolCall(
                id=str(object_value(raw_call, "id") or f"tool-call-{index}"),
                name=str(object_value(function, "name") or ""),
                arguments=arguments,
            )
        )
    return parsed


def assistant_message(content: str, tool_calls: list[ToolCall]) -> dict[str, object]:
    message: dict[str, object] = {"role": "assistant", "content": content}
    if tool_calls:
        message["tool_calls"] = [
            {
                "id": call.id,
                "type": "function",
                "function": {"name": call.name, "arguments": json.dumps(call.arguments)},
            }
            for call in tool_calls
        ]
    return message


def status_from_content(content: str) -> str:
    normalized = content.lower()
    if "skquad_status: blocked" in normalized:
        return "blocked"
    if "skquad_status: done" in normalized:
        return "done"
    return "in-review"


def message_value(message: object, key: str) -> object | None:
    return object_value(message, key)


def served_model(response: object, requested: str) -> str:
    """Return the model that actually served this response.

    WP5 / ADR-0010 Risk 3: with gateway-side failover (D6) the requested
    model may not be the model that answered, and invisible fallback usage
    breaks cost attribution. The runtime learns the served model only from
    the gateway's response payload.

    Evidence (LiteLLM proxy response-header docs, checked 2026-09-24):
    the response body ``model`` field is the served model name in our
    architecture because primary and fallback are DISTINCT model_list
    entries (the virtual-key allow-list is compiled from the binding's
    primary+fallback model names), so a fallback-served response is built
    from the fallback deployment and carries its name. Caveats we do not
    paper over: the body model is restamped to the client's alias when a
    router alias is used (we do not use aliases), and the deployment-level
    truth is the opaque ``x-litellm-model-id`` header, which cannot be
    mapped to pricing without a live gateway lookup. So this is the best
    available signal, not a guarantee: if the body carries no model we
    report the requested model rather than guessing a fallback happened.
    """
    model = object_value(response, "model")
    if isinstance(model, str) and model.strip():
        return model.strip()
    return requested


# S-461: a tool can hold the task open until its work is sent (see
# MemoryPlanTool.pending_reminder). At most this many reminders per task.
MAX_TOOL_REMINDERS = 2
# A tidy-up reads up to 5 pages and sends up to 5 batches, plus reminders.
MEMORY_PLAN_MIN_STEPS = 16


def _history_before(history: list[RuntimeMessage], message_id: str) -> list[RuntimeMessage]:
    """#612: the thread as it stood when the user sent this message.

    History comes oldest first. Messages the user sent after this one wait
    in line for their own turns, so the agent must not see (and answer)
    them yet. When the message is not in the history, it is kept whole.
    """
    for index, item in enumerate(history):
        if item.id == message_id:
            return history[:index]
    return history


def pending_tool_reminder(plugins: Sequence[object]) -> str:
    """The first reminder a plugin has for work the model has not done
    yet, or "" when every tool is content to let the task end."""
    for plugin in plugins:
        remind = getattr(plugin, "pending_reminder", None)
        if callable(remind):
            text = remind()
            if isinstance(text, str) and text.strip():
                return text
    return ""


def next_tool_reminder(plugins: Sequence[object], reminders_sent: int) -> str:
    """S-461: the reminder to send next, or "" once MAX_TOOL_REMINDERS
    have been sent or when no tool is waiting on unfinished work."""
    if reminders_sent >= MAX_TOOL_REMINDERS:
        return ""
    return pending_tool_reminder(plugins)


def error_streak(streak: int, all_failed: bool) -> int:
    """S-263: the count of consecutive tool rounds in which every call
    failed; a round with any successful call resets it to 0."""
    return streak + 1 if all_failed else 0


def int_value(value: object) -> int:
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


def object_value(item: object, key: str) -> object | None:
    if isinstance(item, Mapping):
        return item.get(key)
    return getattr(item, key, None)


def usage_prompt_tokens(response: object) -> int | None:
    """Prompt-token count reported by the LLM response (S-122).

    This is the size of the context the model actually saw on that call —
    the chat UI uses it for the tiny context-size status bar. Handles both
    dict-shaped (mocks / JSON) and attribute-shaped (litellm ModelResponse)
    responses, and both OpenAI (``prompt_tokens``) and Anthropic-style
    (``input_tokens``) usage fields. Returns ``None`` when the provider
    reported nothing usable."""
    usage = object_value(response, "usage")
    if usage is None:
        return None
    for key in ("prompt_tokens", "input_tokens"):
        value = object_value(usage, key)
        if value is None:
            continue
        try:
            tokens = int(value)
        except (TypeError, ValueError):
            continue
        if tokens >= 0:
            return tokens
    return None


def poll_once(config: BootstrapConfig, client: ControlPlaneClient | None = None) -> RuntimeTask | None:
    status = bootstrap_status(config)
    if not status.ready:
        return None
    control_plane = client or ControlPlaneClient.from_bootstrap(config)
    task = control_plane.claim_task()
    if task is None:
        control_plane.heartbeat("idle")
        return None
    control_plane.heartbeat("busy", task)
    return task


def _prepare_task_workspace(
    config: BootstrapConfig, control_plane: ControlPlaneClient, task: RuntimeTask, resumed: bool = False
):
    """Best-effort: fetch the task context and prepare a git workspace if granted."""
    if not config.workspace_enabled:
        return None
    try:
        context = control_plane.task_context(task.id)
    except Exception as exc:  # noqa: BLE001 - workspace is best-effort
        LOGGER.warning(
            "task context fetch failed for workspace",
            extra={"task_id": task.id, "error": str(exc)},
        )
        return None
    return prepare_task_workspace(
        context.resources,
        config.agent_id,
        task.id,
        workspaces_dir=config.workspaces_dir,
        base_dest=config.workspace_base,
        resumed=resumed,
    )


def _report_workspace_best_effort(
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    workspace: WorkspaceHandle,
    ws_result: object,
) -> None:
    try:
        control_plane.report_task_workspace(
            task, workspace.resource_id, ws_result.branch, ws_result.commit_sha  # type: ignore[attr-defined]
        )
    except Exception as exc:  # noqa: BLE001 - report is best-effort
        LOGGER.warning(
            "workspace report failed",
            extra={"task_id": task.id, "error": str(exc)},
        )


def _finalize_task_result(
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    result: TaskResult,
    config: BootstrapConfig,
    workspace: WorkspaceHandle | None,
) -> RuntimeTask:
    summary = trim_text(result.summary, config.task_summary_max_chars)
    if not summary.strip():
        # S-182: an empty summary left nothing anywhere — not the task
        # row, not the thread, not the inbox. Surface the emptiness
        # explicitly instead of silently completing with nothing.
        summary = f"Agent finished this task with status {result.status}; no summary text was produced."
    # ADR-0024: the close goes out before complete/block (which proceed
    # either way); the self-approval retry below does not close again.
    tool_events.close(task.execution_id, "blocked" if result.status == "blocked" else "complete")
    if result.status == "blocked":
        return control_plane.block_task(task, summary=summary)
    if workspace is not None:
        ws_result = finalize_task_workspace(workspace, f"skquad: {task.title}")
        if ws_result is not None:
            _report_workspace_best_effort(control_plane, task, workspace, ws_result)
    complete_kwargs: dict[str, object] = {
        "summary": summary,
        "persist_memory": bool(summary.strip()),
    }
    # Only pass the S-290 review fields when the handler actually has a
    # decision — a legacy (non-subagent) completion keeps the exact
    # pre-S-293 call shape.
    if result.review_needed is not None:
        complete_kwargs["review_needed"] = result.review_needed
    if result.justification:
        complete_kwargs["justification"] = result.justification
    try:
        return control_plane.complete_task(task, result.status, **complete_kwargs)
    except RuntimeError as exc:
        # S-293: squad policy can refuse self-approval (CP 409
        # self_approval_disabled). The work is still good — land it as
        # in-review instead of failing the task, and say why in the
        # summary so the reviewer knows the agent meant to self-approve.
        if result.review_needed is not False or "409" not in str(exc):
            raise
        LOGGER.info(
            "self-approval refused by policy; completing with review instead",
            extra={"task_id": task.id},
        )
        return control_plane.complete_task(
            task,
            "in-review",
            summary=trim_text(
                summary + "\n\n(Self-approval refused by squad policy — routed to review.)",
                config.task_summary_max_chars,
            ),
            persist_memory=bool(summary.strip()),
            review_needed=True,
        )


def _block_disk_full(
    control_plane: "ControlPlaneClient",
    task: RuntimeTask,
    state: RuntimeState | None,
    base: Path,
    free: int | None,
    floor: int,
) -> RuntimeTask:
    """Fail a claimed task cleanly as *blocked* because the workspace
    filesystem is (nearly) full (S-139). A clear summary beats silent
    truncation: the control plane surfaces it in the agent/task status."""
    free_str = "unknown" if free is None else f"{free}"
    summary = (
        f"workspace filesystem full: {base} has {free_str} bytes free, "
        f"below the {floor}-byte floor (SKQUAD_MIN_FREE_BYTES)"
    )
    LOGGER.warning(
        "workspace filesystem full; blocking task",
        extra={"task_id": task.id, "base": str(base), "free_bytes": free},
    )
    tool_events.close(task.execution_id, "disk_full")
    final_task = control_plane.block_task(task, summary=summary)
    control_plane.heartbeat("idle")
    if state is not None:
        state.task_failed(task.id, summary)
    return final_task


def _fail_wake(
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    state: RuntimeState | None,
    summary: str,
    *,
    timed_out: bool = False,
) -> RuntimeTask:
    """Block the task, idle the heartbeat, record the failure.

    ADR-0024: closes the execution's tool events first; on a timeout the
    orphaned handler thread's later tool calls are then refused."""
    tool_events.close(task.execution_id, "timeout" if timed_out else "error")
    final_task = control_plane.block_task(task, summary=summary)
    control_plane.heartbeat("idle")
    if state is not None:
        state.task_failed(task.id, summary, timed_out=timed_out)
    return final_task


def _prepare_task_dirs(config: BootstrapConfig, task: RuntimeTask, prompt_sha: str) -> bool:
    """Create the durable per-task dir and journal; return resumed flag.

    S-136/S-137: scripts the handler writes under SKQUAD_TASK_DIR
    survive crashes/restarts; prior artifacts in the dir mean this is a
    crash-resume. Best-effort: an OSError is logged and the run
    continues without the durable dir.
    """
    resumed = False
    try:
        base, task_dir = ensure_task_dirs(config.workspace_base, task.id)
        if task_dir is not None:
            resumed = task_dir_has_prior_state(task_dir)
            init_journal(task_dir, task.id, resumed=resumed)
            # S-PROMPT WP3 / ADR-0011 D5: the wake's prompt sha was
            # already resolved (and reported to the control plane)
            # right after the claim; mirror it into the local journal
            # for crash-resume forensics.
            record_prompt_provenance(task_dir, prompt_sha)
            os.environ["SKQUAD_TASK_DIR"] = str(task_dir)
            os.environ["SKQUAD_TASK_RESUMED"] = "1" if resumed else "0"
            # TTL GC of old task dirs: best-effort, logged, never
            # blocks or fails the current task.
            gc_task_dirs(base, keep_task_id=task.id)
    except OSError as exc:  # noqa: BLE001 - task dirs are best-effort
        LOGGER.warning(
            "task dir creation failed",
            extra={"task_id": task.id, "error": str(exc)},
        )
    return resumed


def _prepare_workspace_task_dirs(
    config: BootstrapConfig,
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    state: "RuntimeState | None",
    prompt_sha: str,
) -> "tuple[bool, TaskResult | None]":
    """S-139/S-189: disk-full guards + task dir prep.

    Returns ``(resumed, early_block_result)`` — a block result short-
    circuits the wake when the volume is too full before or after the
    task dirs are created.
    """
    pre_base = resolve_workspace_base(config.workspace_base)
    ok, free = check_free_space(pre_base, config.min_free_bytes)
    if not ok:
        return False, _block_disk_full(control_plane, task, state, pre_base, free, config.min_free_bytes)
    resumed = _prepare_task_dirs(config, task, prompt_sha)
    # S-139: re-check after task dir creation — the floor could have
    # been crossed between the pre-check and now (another writer
    # filled the volume mid-setup).
    ok, free = check_free_space(pre_base, config.min_free_bytes)
    if not ok:
        return False, _block_disk_full(control_plane, task, state, pre_base, free, config.min_free_bytes)
    return resumed, None


def _persist_resume_note(workspace: object, task: RuntimeTask) -> None:
    """S-189: best-effort resume-note persistence (journal never fails a task)."""
    try:
        if workspace.task_dir is not None:  # type: ignore[attr-defined]
            set_resume_note(workspace.task_dir, workspace.resume_note)  # type: ignore[attr-defined]
    except OSError as exc:  # noqa: BLE001 - journal is best-effort
        LOGGER.warning(
            "resume note persist failed",
            extra={"task_id": task.id, "error": str(exc)},
        )


def _attach_handler_sinks(
    handler: TaskHandler,
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    workspace: object,
) -> None:
    """Attach all best-effort streaming sinks (S-183, S-301) to the handler."""
    # S-183: stream the handler's working turns into the task thread
    # (best-effort; the sink swallows its own errors).
    attacher = getattr(handler, "attach_thread_sink", None)
    if callable(attacher):
        attacher(lambda text: control_plane.append_task_thread(task.id, text))
    # S-301: the task-subagent's live thread snapshot (replaceable view
    # for the chat task-card Details panel; best-effort like the sink).
    snap_attacher = getattr(handler, "attach_subagent_thread_sink", None)
    if callable(snap_attacher):
        snap_attacher(lambda snap: control_plane.publish_subagent_thread(task.id, snap))
    # S-301 follow-up: the delegation turn becomes a 🤖 Details chip.
    deleg_attacher = getattr(handler, "attach_delegation_sink", None)
    if callable(deleg_attacher):
        deleg_attacher(lambda text: control_plane.mark_task_delegated(task.id, text))
    # S-293 I4: give the handler the workspace handle so the parent's
    # review of a task-subagent result can be checked against the real
    # git state. Duck-typed like attach_thread_sink; the legacy path
    # ignores it entirely.
    ws_attacher = getattr(handler, "attach_review_workspace", None)
    if callable(ws_attacher):
        ws_attacher(workspace)


def run_task_once(
    config: BootstrapConfig,
    handler: TaskHandler,
    client: ControlPlaneClient | None = None,
    state: RuntimeState | None = None,
) -> "RuntimeTask | None":
    status = bootstrap_status(config)
    if not status.ready:
        return None
    control_plane = client or ControlPlaneClient.from_bootstrap(config)
    task = control_plane.claim_task()
    if task is None:
        control_plane.heartbeat("idle")
        return None
    # ADR-0024: open the execution's tool-event trail (synchronous flush
    # of at most 2 s, fail-open). Every exit below closes it: the terminal
    # helpers with their reason, anything else with "error".
    tool_events.open_recorder(task, control_plane)
    try:
        return _run_claimed_task(config, handler, control_plane, task, state)
    finally:
        tool_events.close(task.execution_id, "error")
        tool_events.release(task.execution_id)


def _run_claimed_task(
    config: BootstrapConfig,
    handler: TaskHandler,
    control_plane: ControlPlaneClient,
    task: RuntimeTask,
    state: RuntimeState | None,
) -> RuntimeTask:
    """Everything ``run_task_once`` does after the claim."""
    if state is not None:
        state.task_claimed(task)
    LOGGER.info("agent task claimed", extra={"task_id": task.id, "squad_id": task.squad_id})
    control_plane.heartbeat("busy", task)
    # S-PROMPT WP5 run-audit (ADR-0011 D5): resolve the wake's
    # composed-prompt sha before any work happens and report it to the
    # control plane on the task-start call, so "what did the agent see
    # for run X" is one server-side query. Flag-off / legacy fallback
    # reports "env_legacy"; a fetch failure fails the wake loudly
    # (ADR-0011 D4) — never a silent degraded run.
    prompt_runtime = PromptedRuntime(config)
    try:
        prompt_sha = prompt_runtime.prompt_sha
    except PromptFetchError as exc:
        LOGGER.error(
            "prompt fetch failed; blocking task (ADR-0011 D4)",
            extra={"task_id": task.id, "error": str(exc)},
        )
        return _fail_wake(control_plane, task, state, f"prompt fetch failed: {exc}")
    control_plane.start_task(task.id, prompt_sha)
    resumed = False
    if config.workspace_enabled:
        # S-139: disk-full guards BEFORE any workspace work (extracted
        # to _prepare_workspace_task_dirs for S-189/S3776).
        resumed, blocked = _prepare_workspace_task_dirs(
            config, control_plane, task, state, prompt_sha
        )
        if blocked is not None:
            return blocked
    started = monotonic()
    workspace = _prepare_task_workspace(config, control_plane, task, resumed=resumed)
    if workspace is not None and workspace.resume_note:
        _persist_resume_note(workspace, task)
    _attach_handler_sinks(handler, control_plane, task, workspace)
    try:
        with TaskLeaseHeartbeat(control_plane, task, config.heartbeat_interval_seconds):
            result = handle_task_with_timeout(handler, task, config)
    except TimeoutError as exc:
        LOGGER.warning(
            "agent task timed out",
            extra={"task_id": task.id, "timeout_seconds": config.task_timeout_seconds},
        )
        return _fail_wake(control_plane, task, state, str(exc), timed_out=True)
    except Exception as exc:
        LOGGER.exception("agent task handling failed", extra={"task_id": task.id})
        return _fail_wake(control_plane, task, state, str(exc))
    if result.status not in ("in-review", "done", "blocked"):
        LOGGER.warning(
            "agent task handler returned invalid status",
            extra={"task_id": task.id, "status": result.status},
        )
        return _fail_wake(control_plane, task, state, f"invalid task status {result.status!r}")
    final_task = _finalize_task_result(control_plane, task, result, config, workspace)
    control_plane.heartbeat("idle")
    duration = monotonic() - started
    LOGGER.info(
        "agent task finished",
        extra={"task_id": task.id, "status": result.status, "duration_seconds": round(duration, 3)},
    )
    if state is not None:
        state.task_finished(task.id, result.status, duration)
    return final_task


class TaskLeaseHeartbeat:
    """Refresh the execution lease while a task handler is running.

    The control plane treats an expired lease as a dead worker, so a live
    handler must keep the lease alive for the whole duration of the work.
    The thread starts after the claim-time heartbeat and is joined before
    the terminal (complete/block/idle) call so it can never heartbeat after
    the execution has left the active state.

    Heartbeat failures are logged and retried on the next tick: a transient
    network blip must not kill a live task. If the control plane is truly
    unreachable the lease lapses, the reaper re-queues the task, and the
    late terminal call fails on fencing — self-healing.
    """

    def __init__(self, client: ControlPlaneClient, task: RuntimeTask, interval_seconds: float) -> None:
        self._client = client
        self._task = task
        self._interval = interval_seconds
        self._stop: threading.Event | None = None
        self._thread: threading.Thread | None = None

    def __enter__(self) -> "TaskLeaseHeartbeat":
        if not self._task.execution_id or self._interval <= 0:
            return self
        self._stop = threading.Event()
        self._thread = threading.Thread(
            target=self._run, name="skquad-lease-heartbeat", daemon=True
        )
        self._thread.start()
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        if self._stop is None or self._thread is None:
            return
        self._stop.set()
        # Bound the join: a hung HTTP call must not block the terminal call.
        # The thread is a daemon, so a late tick cannot block process exit.
        self._thread.join(timeout=max(1.0, self._interval))

    def _run(self) -> None:
        assert self._stop is not None
        while not self._stop.wait(self._interval):
            try:
                self._client.heartbeat("busy", self._task)
            except Exception:
                LOGGER.warning(
                    "lease heartbeat failed; retrying on next tick",
                    extra={"task_id": self._task.id},
                    exc_info=True,
                )


def handle_task_with_timeout(
    handler: TaskHandler,
    task: RuntimeTask,
    config: BootstrapConfig,
) -> TaskResult:
    timeout = config.task_timeout_seconds
    if timeout <= 0:
        return handler.handle_task(task, config)
    executor = ThreadPoolExecutor(max_workers=1, thread_name_prefix="skquad-task")
    future = executor.submit(handler.handle_task, task, config)
    try:
        return future.result(timeout=timeout)
    except FutureTimeoutError as exc:
        future.cancel()
        raise TimeoutError(f"task exceeded timeout of {timeout:g}s") from exc
    finally:
        executor.shutdown(wait=False, cancel_futures=True)


def run_inbox_once(
    config: BootstrapConfig,
    handler: MessageHandler,
    client: ControlPlaneClient | None = None,
    max_messages: int | None = None,
    state: RuntimeState | None = None,
) -> InboxRunResult:
    status = bootstrap_status(config)
    if not status.ready:
        return InboxRunResult()
    control_plane = client or ControlPlaneClient.from_bootstrap(config)
    inbox_started = monotonic()
    messages = control_plane.list_messages()
    if not messages:
        return InboxRunResult()

    limit = max_messages if max_messages is not None else config.inbox_batch_size
    limit = max(1, limit)
    fetched = len(messages)
    processed = 0
    failed = 0
    control_plane.heartbeat("busy")
    for message in messages[:limit]:
        try:
            result = handler.handle_message(message, config)
        except Exception as exc:
            LOGGER.exception(
                "agent inbox message handling failed",
                extra={"message_id": message.id, "message_type": message.message_type},
            )
            control_plane.fail_message(message.id, f"handler exception: {exc}")
            failed += 1
            continue
        if result.ok:
            control_plane.ack_message(message.id)
            processed += 1
        else:
            LOGGER.warning(
                "agent inbox message left pending after handler failure",
                extra={"message_id": message.id, "message_type": message.message_type},
            )
            control_plane.fail_message(message.id, result.summary or "handler rejected message")
            failed += 1
    control_plane.heartbeat("idle")
    result = InboxRunResult(fetched=fetched, processed=processed, failed=failed)
    # S-454: a run that had messages is the wake-window confounder the CP
    # wants separated out (each message is a full handler/LLM turn). Runs
    # that found nothing cost ~one HTTP call and are not counted.
    note = getattr(control_plane, "note_inbox_run", None)
    if callable(note) and fetched > 0:
        note((monotonic() - inbox_started) * 1000)
    LOGGER.info(
        "agent inbox run finished",
        extra={"fetched": fetched, "processed": processed, "failed": failed},
    )
    if state is not None:
        state.inbox_finished(result)
    return result


def _run_loop_iteration(
    config: BootstrapConfig,
    handler: TaskHandler,
    message_handler: MessageHandler | None,
    loop_client: ControlPlaneClient | None,
    state: RuntimeState | None,
) -> tuple[bool, ControlPlaneClient | None]:
    """One loop iteration: drain inbox + run a task.

    Returns ``(did_work, updated_client)`` (S3776 extraction from ``run_task_loop``).
    """
    if loop_client is None and bootstrap_status(config).ready:
        loop_client = ControlPlaneClient.from_bootstrap(config)
    if loop_client is not None and getattr(loop_client, "wake_boot_ms", None) is None:
        # S-454: interpreter import -> wake loop start. Set once per client;
        # consumed and cleared by the first task-delivering claim.
        loop_client.wake_boot_ms = (monotonic() - PROCESS_IMPORTED_MONOTONIC) * 1000
    did_work = False
    if message_handler is not None:
        inbox_result = run_inbox_once(config, message_handler, loop_client, state=state)
        did_work = inbox_result.fetched > 0
    task = run_task_once(config, handler, loop_client, state=state)
    did_work = did_work or task is not None
    return did_work, loop_client


def _wait_for_work(
    loop_client: ControlPlaneClient | None, interval: float, state: RuntimeState | None
) -> bool:
    """Long-poll the control plane if it supports waiting.

    Returns True when the wait succeeded (caller may skip sleeping).
    """
    wait_for_work = getattr(loop_client, "wait_for_work", None)
    if not callable(wait_for_work):
        return False
    try:
        wait_for_work(interval)
        return True
    except Exception as exc:
        LOGGER.warning("agent work wait failed; falling back to sleep", exc_info=True)
        if state is not None:
            state.loop_failed(str(exc))
        return False


def run_task_loop(
    config: BootstrapConfig,
    handler: TaskHandler,
    message_handler: MessageHandler | None = None,
    client: ControlPlaneClient | None = None,
    poll_interval_seconds: float | None = None,
    stop_event: object | None = None,
    sleeper: Callable[[float], None] = default_sleep,
    state: RuntimeState | None = None,
) -> None:
    interval = poll_interval_seconds
    if interval is None:
        interval = min(config.task_poll_interval_seconds, config.inbox_poll_interval_seconds)
    loop_client = client
    consecutive_failures = 0
    max_backoff_seconds = 60.0
    while not stop_requested(stop_event):
        try:
            did_work, loop_client = _run_loop_iteration(
                config, handler, message_handler, loop_client, state
            )
            consecutive_failures = 0
        except Exception as exc:
            consecutive_failures += 1
            backoff = min(
                interval * (2.0 ** consecutive_failures), max_backoff_seconds
            )
            LOGGER.exception(
                "agent runtime loop iteration failed",
                extra={"consecutive_failures": consecutive_failures, "backoff_seconds": backoff},
            )
            if state is not None:
                state.loop_failed(str(exc))
            sleeper(backoff)
            continue
        if not did_work and _wait_for_work(loop_client, interval, state):
            continue
        sleeper(interval)


def stop_requested(stop_event: object | None) -> bool:
    return bool(stop_event is not None and getattr(stop_event, "is_set")())


def env_bool(environ: Mapping[str, str], name: str, default: bool) -> bool:
    value = environ.get(name)
    if value is None:
        return default
    return value.strip().lower() in ("1", "true", "yes", "on")


def env_float(environ: Mapping[str, str], name: str, default: float) -> float:
    try:
        value = float(environ.get(name, ""))
    except ValueError:
        return default
    if value <= 0:
        return default
    return value


# S-439: bounds for the chat tool budget, matching the API and CRD range.
# 2 is the floor because the last step is always kept for the text answer.
MIN_CHAT_TOOL_STEPS = 2
MAX_CHAT_TOOL_STEPS = 128


def chat_max_tool_steps_from_env(environ: Mapping[str, str]) -> int:
    """S-439: SKQUAD_CHAT_MAX_TOOL_STEPS clamped to [2, 128]; unset or
    malformed falls back to DEFAULT_CHAT_TOOL_STEPS. The API and CRD
    already enforce the range, so this only guards a hand-set pod env."""
    value = env_int(environ, "SKQUAD_CHAT_MAX_TOOL_STEPS", DEFAULT_CHAT_TOOL_STEPS)
    return max(MIN_CHAT_TOOL_STEPS, min(MAX_CHAT_TOOL_STEPS, value))


def env_int(environ: Mapping[str, str], name: str, default: int) -> int:
    try:
        value = int(environ.get(name, ""))
    except ValueError:
        return default
    if value <= 0:
        return default
    return value


def parse_csv(value: str) -> tuple[str, ...]:
    return tuple(item.strip() for item in value.split(",") if item.strip())


# S-183: cap for one streamed task-thread working turn. The control
# plane enforces its own cap (maxTaskThreadTurnChars); this one keeps the
# payload small before it leaves the runtime.
TASK_THREAD_TURN_MAX_CHARS = 4000


def trim_text(value: str, limit: int) -> str:
    if limit <= 0 or len(value) <= limit:
        return value
    return value[:limit].rstrip() + "\n[truncated]"


def create_app(
    config: BootstrapConfig | None = None,
    state: RuntimeState | None = None,
    stop_event: threading.Event | None = None,
):
    from fastapi import FastAPI, status
    from fastapi.responses import JSONResponse, PlainTextResponse

    @contextlib.asynccontextmanager
    async def lifespan(_app):
        yield
        # S-428: SIGTERM reaches here through uvicorn's graceful shutdown.
        # Stop the task loop first (no new claim while draining), then give
        # queued events (a sender backing off after a control-plane blip)
        # one last delivery, or the ended execution reads as a gap.
        if stop_event is not None:
            stop_event.set()
        await asyncio.to_thread(tool_events.drain)

    app = FastAPI(title="skquad agent runtime", version="0.1.0", lifespan=lifespan)

    @app.get("/healthz")
    def healthz() -> dict[str, str]:
        return {"status": "ok"}

    @app.get("/readyz")
    def readyz() -> JSONResponse:
        status_result = bootstrap_status(config or load_bootstrap_config())
        status_code = status.HTTP_200_OK if status_result.ready else status.HTTP_503_SERVICE_UNAVAILABLE
        return JSONResponse({
            "ready": status_result.ready,
            "agent_id": status_result.agent_id,
            "squad_id": status_result.squad_id,
            "missing_required": status_result.missing_required,
            "credential_loaded": status_result.credential_loaded,
            "virtual_key_loaded": status_result.virtual_key_loaded,
            "task_loop_enabled": status_result.task_loop_enabled,
        }, status_code=status_code)

    @app.get("/status")
    def runtime_status() -> dict[str, object]:
        status_result = bootstrap_status(config or load_bootstrap_config())
        return {
            "ready": status_result.ready,
            "agent_id": status_result.agent_id,
            "squad_id": status_result.squad_id,
            "runtime": snapshot_dict(state.snapshot() if state is not None else RuntimeSnapshot()),
        }

    @app.get("/metrics")
    def metrics() -> PlainTextResponse:
        status_result = bootstrap_status(config or load_bootstrap_config())
        snapshot = state.snapshot() if state is not None else RuntimeSnapshot()
        return PlainTextResponse(runtime_metrics_text(status_result, snapshot), media_type="text/plain")

    return app


def snapshot_dict(snapshot: RuntimeSnapshot) -> dict[str, object]:
    return {
        "tasks_claimed": snapshot.tasks_claimed,
        "tasks_completed": snapshot.tasks_completed,
        "tasks_blocked": snapshot.tasks_blocked,
        "task_errors": snapshot.task_errors,
        "task_timeouts": snapshot.task_timeouts,
        "inbox_fetched": snapshot.inbox_fetched,
        "inbox_processed": snapshot.inbox_processed,
        "inbox_failed": snapshot.inbox_failed,
        "loop_errors": snapshot.loop_errors,
        "total_task_seconds": snapshot.total_task_seconds,
        "active_task_id": snapshot.active_task_id,
        "last_task_id": snapshot.last_task_id,
        "last_task_status": snapshot.last_task_status,
        "last_error": snapshot.last_error,
    }


def runtime_metrics_text(status_result: BootstrapStatus, snapshot: RuntimeSnapshot) -> str:
    labels = f'agent="{status_result.agent_id}",squad="{status_result.squad_id}"'
    lines = [
        "# HELP skquad_agent_ready Agent runtime readiness state.",
        "# TYPE skquad_agent_ready gauge",
        f"skquad_agent_ready{{{labels}}} {1 if status_result.ready else 0}",
        "# HELP skquad_agent_tasks_claimed_total Tasks claimed by the runtime.",
        "# TYPE skquad_agent_tasks_claimed_total counter",
        f"skquad_agent_tasks_claimed_total{{{labels}}} {snapshot.tasks_claimed}",
        "# HELP skquad_agent_tasks_completed_total Tasks completed by the runtime.",
        "# TYPE skquad_agent_tasks_completed_total counter",
        f"skquad_agent_tasks_completed_total{{{labels}}} {snapshot.tasks_completed}",
        "# HELP skquad_agent_tasks_blocked_total Tasks blocked by the runtime.",
        "# TYPE skquad_agent_tasks_blocked_total counter",
        f"skquad_agent_tasks_blocked_total{{{labels}}} {snapshot.tasks_blocked}",
        "# HELP skquad_agent_task_errors_total Task execution errors seen by the runtime.",
        "# TYPE skquad_agent_task_errors_total counter",
        f"skquad_agent_task_errors_total{{{labels}}} {snapshot.task_errors}",
        "# HELP skquad_agent_task_timeouts_total Task execution timeouts seen by the runtime.",
        "# TYPE skquad_agent_task_timeouts_total counter",
        f"skquad_agent_task_timeouts_total{{{labels}}} {snapshot.task_timeouts}",
        "# HELP skquad_agent_task_duration_seconds_total Total task execution duration observed by the runtime.",
        "# TYPE skquad_agent_task_duration_seconds_total counter",
        f"skquad_agent_task_duration_seconds_total{{{labels}}} {snapshot.total_task_seconds:.6f}",
        "# HELP skquad_agent_inbox_messages_total Inbox messages observed by the runtime.",
        "# TYPE skquad_agent_inbox_messages_total counter",
        f'skquad_agent_inbox_messages_total{{{labels},result="fetched"}} {snapshot.inbox_fetched}',
        f'skquad_agent_inbox_messages_total{{{labels},result="processed"}} {snapshot.inbox_processed}',
        f'skquad_agent_inbox_messages_total{{{labels},result="failed"}} {snapshot.inbox_failed}',
        "# HELP skquad_agent_loop_errors_total Runtime loop iteration errors.",
        "# TYPE skquad_agent_loop_errors_total counter",
        f"skquad_agent_loop_errors_total{{{labels}}} {snapshot.loop_errors}",
        "# HELP skquad_agent_active_task Runtime active task state.",
        "# TYPE skquad_agent_active_task gauge",
        f"skquad_agent_active_task{{{labels}}} {1 if snapshot.active_task_id else 0}",
    ]
    # S-293 §8: task-subagent rollups. Read from the module's own
    # counters because this function is signature-stable (the app calls
    # it with (status, snapshot) only).
    from .task_subagent import task_subagent_metrics

    subagent = task_subagent_metrics()
    lines.append(
        "# HELP skquad_task_subagent_runs_total Task-subagent runs by parent outcome and failure class."
    )
    lines.append("# TYPE skquad_task_subagent_runs_total counter")
    runs = subagent.get("runs", {}) or {}
    assert isinstance(runs, dict)
    for key, count in sorted(runs.items()):
        outcome, _, failure_class = str(key).partition("|")
        lines.append(
            f'skquad_task_subagent_runs_total{{{labels},outcome="{outcome}",'
            f'failure_class="{failure_class}"}} {count}'
        )
    lines.append("# HELP skquad_task_rework_total Task-subagent rework respawns.")
    lines.append("# TYPE skquad_task_rework_total counter")
    lines.append(f"skquad_task_rework_total{{{labels}}} {subagent.get('reworks', 0)}")
    lines.append(
        "# HELP skquad_task_subagent_turns_used Task-subagent turns consumed (sum and count)."
    )
    lines.append("# TYPE skquad_task_subagent_turns_used counter")
    lines.append(f"skquad_task_subagent_turns_used_sum{{{labels}}} {subagent.get('turns_total', 0)}")
    lines.append(
        f"skquad_task_subagent_turns_used_count{{{labels}}} {subagent.get('turns_count', 0)}"
    )
    return "\n".join(lines) + "\n"


def main() -> None:
    import uvicorn

    config = load_bootstrap_config()
    state = RuntimeState()
    # Set when uvicorn shuts down (SIGTERM): the loop claims nothing new
    # while queued tool events drain (S-428).
    stop = threading.Event()
    if config.task_loop_enabled:
        plugins = load_runtime_plugins(config)
        worker = threading.Thread(
            target=run_task_loop,
            args=(config, LiteLLMTaskHandler(plugins=plugins, max_steps=config.max_llm_steps)),
            kwargs={
                "message_handler": LLMMessageHandler(
                    plugins=plugins, max_tool_steps=config.chat_max_tool_steps
                ),
                "state": state,
                "stop_event": stop,
            },
            daemon=True,
        )
        worker.start()

    host = os.environ.get("SKQUAD_RUNTIME_HOST", "0.0.0.0")
    port = int(os.environ.get("SKQUAD_RUNTIME_PORT", "8080"))
    uvicorn.run(create_app(config, state, stop), host=host, port=port)
