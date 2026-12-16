"""ADR-0031 D2 (S-477): stream a chat turn to the control plane as it runs.

The chat loop calls the model with ``stream=True``, hands each token to a
per-turn publisher, and rebuilds the full response from the chunks with
``litellm.stream_chunk_builder`` so the rest of the loop (tool calls, usage,
the stored reply) is unchanged.

The publisher is best effort: a background thread posts batches to
``POST /api/v1/agents/me/chat/stream`` and never fails or slows the turn.
Every event carries its own ``seq``, contiguous per turn; a batch that does
not land leaves a gap the control plane shows as "gap", so after any failed
post the publisher stops for the rest of the turn. The stored reply is
always the record.

Off unless ``SKQUAD_CHAT_STREAMING`` is true; models listed in
``SKQUAD_CHAT_STREAMING_DISABLED_MODELS`` (comma-separated) keep
non-streamed calls.
"""

from __future__ import annotations

import json
import logging
import os
import threading
from dataclasses import dataclass
from time import monotonic
from typing import Any, Callable, Iterable, Mapping

LOGGER = logging.getLogger(__name__)

ENV_ENABLED = "SKQUAD_CHAT_STREAMING"
ENV_DISABLED_MODELS = "SKQUAD_CHAT_STREAMING_DISABLED_MODELS"

# ADR-0031 D2: at most 2,000 characters of text per event. The byte cap on
# the JSON-encoded text keeps every event well inside one NOTIFY payload
# even when the text is full of escaped characters.
MAX_EVENT_CHARS = 2000
MAX_EVENT_BYTES = 3500
# A batch goes out after ~150 ms or ~400 characters, whichever is first.
BATCH_INTERVAL = 0.15
BATCH_CHARS = 400
MAX_BATCH_EVENTS = 64
# Before a reply is posted the pending events are flushed, waiting at most
# this long, so "done" does not overtake the tail of the live text.
FLUSH_TIMEOUT = 1.0
# While tokens arrive, the S-175 cancel check runs about once a second.
CANCEL_CHECK_INTERVAL = 1.0
POST_TIMEOUT = 3.0
STREAM_PATH = "/api/v1/agents/me/chat/stream"

_TRUE = {"1", "true", "yes", "on"}


def streaming_enabled(model: str, env: Mapping[str, str] | None = None) -> bool:
    """Whether chat turns on ``model`` stream (D6 switches)."""
    env = os.environ if env is None else env
    if str(env.get(ENV_ENABLED, "")).strip().lower() not in _TRUE:
        return False
    disabled = {
        m.strip() for m in str(env.get(ENV_DISABLED_MODELS, "")).split(",") if m.strip()
    }
    return model not in disabled


class TurnCancelled(Exception):
    """The user stopped the turn while the model was streaming."""


class StreamUnavailable(Exception):
    """The streamed call failed before any chunk arrived; call again without
    streaming."""


def _json_len(text: str) -> int:
    return len(json.dumps(text, ensure_ascii=False).encode("utf-8"))


def split_text(text: str) -> list[str]:
    """Split text into pieces of at most MAX_EVENT_CHARS characters and
    MAX_EVENT_BYTES encoded bytes."""
    pieces: list[str] = []
    start = 0
    while start < len(text):
        end = min(len(text), start + MAX_EVENT_CHARS)
        while end > start + 1 and _json_len(text[start:end]) > MAX_EVENT_BYTES:
            end = start + max(1, (end - start) // 2)
        pieces.append(text[start:end])
        start = end
    return pieces


class ChatStreamPublisher:
    """Batches one turn's events and posts them from a background thread.

    ``post`` sends one request body and returns the HTTP status; it may
    raise on transport errors. Anything but 202 stops the publisher for the
    rest of the turn (the gap is already visible to the page)."""

    def __init__(
        self,
        post: Callable[[bytes], int],
        turn: str,
        *,
        interval: float = BATCH_INTERVAL,
        batch_chars: int = BATCH_CHARS,
        clock: Callable[[], float] = monotonic,
        start: bool = True,
    ) -> None:
        self._post = post
        self.turn = turn
        self._interval = interval
        self._batch_chars = batch_chars
        self._clock = clock
        self._cond = threading.Condition()
        # Raw entries not yet turned into events: (kind, payload).
        self._pending: list[tuple[str, Any]] = []
        self._pending_chars = 0
        self._first_pending_at = 0.0
        # Events with a seq, waiting to be posted.
        self._ready: list[dict[str, object]] = []
        self._seq = 0
        self._in_flight = False
        self._flush_wanted = False
        self._stopped = False
        self.disabled = False
        self.posted = 0
        self._thread: threading.Thread | None = None
        if start:
            self._thread = threading.Thread(
                target=self._run, name=f"chat-stream-{turn[:8]}", daemon=True
            )
            self._thread.start()

    # -- producer side (the chat loop) ------------------------------------

    def delta(self, text: str = "", reasoning: str = "") -> None:
        if reasoning:
            self._add("reasoning", reasoning, len(reasoning))
        if text:
            self._add("text", text, len(text))

    def tool(self, step: int, name: str, state: str, ok: bool | None = None, call: str = "") -> None:
        event: dict[str, object] = {"type": "tool", "step": step, "name": name[:128], "state": state}
        if call:
            event["call"] = call[:128]
        if ok is not None and state == "finished":
            event["ok"] = bool(ok)
        self._add("tool", event, 0)

    def _add(self, kind: str, payload: Any, chars: int) -> None:
        with self._cond:
            if self.disabled or self._stopped:
                return
            first = not self._pending and not self._ready
            if first:
                self._first_pending_at = self._clock()
            self._pending.append((kind, payload))
            self._pending_chars += chars
            # The sender sleeps until there is something to time; wake it
            # on the first entry, and at once for a tool line or a full batch.
            if first or kind == "tool" or self._pending_chars >= self._batch_chars:
                self._cond.notify_all()

    def flush(self, timeout: float = FLUSH_TIMEOUT) -> bool:
        """Send everything pending now; wait at most ``timeout`` seconds.
        True when nothing is left to send."""
        deadline = self._clock() + timeout
        with self._cond:
            self._flush_wanted = True
            self._cond.notify_all()
            while not self._idle_locked():
                left = deadline - self._clock()
                if left <= 0 or self._thread is None:
                    break
                self._cond.wait(left)
            self._flush_wanted = False
            return self._idle_locked()

    def close(self) -> None:
        """Stop the thread; anything unsent is dropped."""
        with self._cond:
            self._stopped = True
            self._cond.notify_all()

    def _idle_locked(self) -> bool:
        return self.disabled or (not self._pending and not self._ready and not self._in_flight)

    # -- sender side --------------------------------------------------------

    def _due_locked(self) -> bool:
        if self._ready:
            return True
        if not self._pending:
            return False
        if self._flush_wanted or self._pending_chars >= self._batch_chars:
            return True
        if any(kind == "tool" for kind, _ in self._pending):
            return True
        return self._clock() - self._first_pending_at >= self._interval

    def _run(self) -> None:
        while True:
            with self._cond:
                while not self._stopped and not self.disabled and not self._due_locked():
                    wait = None
                    if self._pending:
                        wait = max(0.0, self._interval - (self._clock() - self._first_pending_at))
                    self._cond.wait(wait)
                if self._stopped or self.disabled:
                    self._cond.notify_all()
                    return
                batch = self.take_batch_locked()
                self._in_flight = True
            ok = self._send(batch)
            with self._cond:
                self._in_flight = False
                if not ok:
                    self.disabled = True
                    self._pending.clear()
                    self._ready.clear()
                elif self._ready or self._pending:
                    self._first_pending_at = self._clock()
                self._cond.notify_all()

    def take_batch_locked(self) -> list[dict[str, object]]:
        """Turn pending entries into events (adjacent text of one kind is
        merged, then split by the caps) and take up to MAX_BATCH_EVENTS."""
        events: list[dict[str, object]] = []
        buf_kind, buf = "", []

        def emit_text() -> None:
            if buf:
                for piece in split_text("".join(buf)):
                    events.append({"type": "delta", buf_kind: piece})
                buf.clear()

        for kind, payload in self._pending:
            if kind == "tool":
                emit_text()
                events.append(dict(payload))
                continue
            if kind != buf_kind:
                emit_text()
                buf_kind = kind
            buf.append(payload)
        emit_text()
        self._pending.clear()
        self._pending_chars = 0
        for event in events:
            self._seq += 1
            self._ready.append({"seq": self._seq, **event})
        batch, self._ready = self._ready[:MAX_BATCH_EVENTS], self._ready[MAX_BATCH_EVENTS:]
        return batch

    def _send(self, batch: list[dict[str, object]]) -> bool:
        body = json.dumps({"turn": self.turn, "events": batch}, ensure_ascii=False).encode("utf-8")
        try:
            status = self._post(body)
        except Exception as exc:  # noqa: BLE001 — best effort, never into the turn
            LOGGER.info("chat stream: publish failed; streaming stops for this turn: %s", exc)
            return False
        if status != 202:
            LOGGER.info("chat stream: publish answered %s; streaming stops for this turn", status)
            return False
        self.posted += len(batch)
        return True


def _field(obj: object, name: str) -> object:
    if isinstance(obj, Mapping):
        return obj.get(name)
    return getattr(obj, name, None)


def chunk_delta(chunk: object) -> tuple[str, str]:
    """(text, reasoning) carried by one streamed chunk."""
    choices = _field(chunk, "choices") or []
    if not choices:
        return "", ""
    delta = _field(choices[0], "delta")
    if delta is None:
        return "", ""
    text = _field(delta, "content") or ""
    reasoning = _field(delta, "reasoning_content") or ""
    return str(text), str(reasoning)


def close_stream(stream: object) -> None:
    """Close the stream's HTTP response. Breaking out of the iterator alone
    leaves the upstream generating (and billing) tokens."""
    close = getattr(stream, "close", None)
    if callable(close):
        try:
            close()
        except Exception as exc:  # noqa: BLE001 — best-effort cleanup
            LOGGER.debug("chat stream: closing the model stream failed: %s", exc)


@dataclass
class ChatTurnStream:
    """One chat turn's stream state, shared by the loop's steps."""

    publisher: ChatStreamPublisher
    step: int = 0
    thinking_ms: int = 0

    def call(
        self,
        completion: Callable[..., object],
        kwargs: Mapping[str, object],
        should_cancel: Callable[[], bool],
        *,
        builder: Callable[..., object] | None = None,
        clock: Callable[[], float] | None = None,
        cancel_every: float = CANCEL_CHECK_INTERVAL,
    ) -> object:
        """One streamed model call. Raises StreamUnavailable when nothing
        streamed (call again without streaming) and TurnCancelled when the
        user stopped the turn."""
        clock = clock or monotonic
        stream_kwargs = dict(kwargs)
        stream_kwargs["stream"] = True
        stream_kwargs["stream_options"] = {"include_usage": True}
        try:
            stream = completion(**stream_kwargs)
        except Exception as exc:
            raise StreamUnavailable(str(exc)) from exc
        chunks: list[object] = []
        try:
            thinking_from = self._consume(
                _iterate(stream, chunks), should_cancel, clock, cancel_every
            )
        finally:
            close_stream(stream)
        if thinking_from is not None:
            self.thinking_ms += int((clock() - thinking_from) * 1000)
        if builder is None:
            from litellm import stream_chunk_builder as builder  # noqa: PLC0415
        response = builder(chunks, messages=kwargs.get("messages"))
        if response is None:
            raise RuntimeError("the model stream carried no response")
        return response


    def _consume(
        self,
        chunks: Iterable[object],
        should_cancel: Callable[[], bool],
        clock: Callable[[], float],
        cancel_every: float,
    ) -> float | None:
        """Publish each chunk's deltas and check for a cancel every
        ``cancel_every`` seconds. Returns when thinking started if it is
        still running at the end of the stream."""
        last_check = clock()
        thinking_from: float | None = None
        for chunk in chunks:
            thinking_from = self._publish_chunk(chunk, thinking_from, clock)
            now = clock()
            if now - last_check >= cancel_every:
                last_check = now
                if should_cancel():
                    raise TurnCancelled()
        return thinking_from

    def _publish_chunk(
        self,
        chunk: object,
        thinking_from: float | None,
        clock: Callable[[], float],
    ) -> float | None:
        """Publish one chunk's text and reasoning, timing the thinking: it
        starts at the first reasoning and ends at the first text after it."""
        text, reasoning = chunk_delta(chunk)
        if reasoning and thinking_from is None:
            thinking_from = clock()
        if text and thinking_from is not None:
            self.thinking_ms += int((clock() - thinking_from) * 1000)
            thinking_from = None
        if text or reasoning:
            self.publisher.delta(text=text, reasoning=reasoning)
        return thinking_from

def _iterate(stream: Iterable[object], chunks: list[object]) -> Iterable[object]:
    """Yield chunks, keeping them. A failure before the first chunk means
    nothing streamed, so the caller may retry without streaming; a failure
    after it is a failed call."""
    iterator = iter(stream)
    while True:
        try:
            chunk = next(iterator)
        except StopIteration:
            return
        except Exception as exc:
            if not chunks:
                raise StreamUnavailable(str(exc)) from exc
            raise
        chunks.append(chunk)
        yield chunk
