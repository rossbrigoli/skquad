"""ADR-0031 (S-477): streaming chat turns.

The publisher batches events with contiguous seqs and stops after any
failed post; a streamed model call rebuilds the same response as a plain
one; the chat loop publishes text, reasoning and tool lines, flushes before
each reply, honours cancel mid-stream, and falls back to a plain call when
a provider will not stream.
"""

from __future__ import annotations

import json
import os
import tempfile
import threading
import time
import unittest
from unittest import mock

from litellm.types.utils import (
    ChatCompletionDeltaToolCall,
    Delta,
    Function,
    ModelResponseStream,
    StreamingChoices,
    Usage,
)

from skquad_runtime import chat_stream
from skquad_runtime.chat_stream import (
    ChatStreamPublisher,
    ChatTurnStream,
    StreamUnavailable,
    TurnCancelled,
    chunk_delta,
    split_text,
    streaming_enabled,
)
from skquad_runtime.runtime import LLMMessageHandler, load_bootstrap_config

# Importing test_runtime installs the stubbed composed-prompt fetcher.
from test_runtime import EchoPlugin, FakeChatClient, user_msg

MODEL = "gpt-4o"


def chunk(**delta):
    return ModelResponseStream(
        id="c1", model=MODEL, choices=[StreamingChoices(index=0, delta=Delta(**delta))]
    )


def finish(reason):
    return ModelResponseStream(
        id="c1", model=MODEL, choices=[StreamingChoices(index=0, delta=Delta(), finish_reason=reason)]
    )


def usage_chunk(prompt, completion):
    c = ModelResponseStream(id="c1", model=MODEL, choices=[])
    c.usage = Usage(prompt_tokens=prompt, completion_tokens=completion, total_tokens=prompt + completion)
    return c


def text_stream(*pieces, reasoning=(), prompt=100, completion=7):
    out = [chunk(reasoning_content=r) for r in reasoning]
    out += [chunk(content=p) for p in pieces]
    return out + [finish("stop"), usage_chunk(prompt, completion)]


def tool_stream(call_id, name, arg_pieces):
    out = [chunk(tool_calls=[ChatCompletionDeltaToolCall(
        index=0, id=call_id, type="function", function=Function(name=name, arguments=""))])]
    out += [chunk(tool_calls=[ChatCompletionDeltaToolCall(index=0, function=Function(arguments=p))])
            for p in arg_pieces]
    return out + [finish("tool_calls"), usage_chunk(50, 5)]


class FakeStream:
    """A model stream: iterates chunks, records close()."""

    def __init__(self, chunks, fail_at=None):
        self.chunks = list(chunks)
        self.fail_at = fail_at
        self.closed = False

    def __iter__(self):
        for i, c in enumerate(self.chunks):
            if i == self.fail_at:
                raise ConnectionError("stream broke")
            yield c
        if self.fail_at is not None and self.fail_at >= len(self.chunks):
            raise ConnectionError("stream broke")

    def close(self):
        self.closed = True


class RecordingPost:
    def __init__(self, statuses=None):
        self.bodies = []
        self.statuses = list(statuses or [])
        self.lock = threading.Lock()

    def __call__(self, body):
        with self.lock:
            self.bodies.append(json.loads(body))
            return self.statuses.pop(0) if self.statuses else 202

    def events(self):
        with self.lock:
            return [e for b in self.bodies for e in b["events"]]


class StreamingEnabledTest(unittest.TestCase):
    def test_switch_and_disabled_models(self):
        self.assertFalse(streaming_enabled(MODEL, {}))
        self.assertFalse(streaming_enabled(MODEL, {"SKQUAD_CHAT_STREAMING": "false"}))
        for on in ("1", "true", "TRUE", "yes", "on"):
            self.assertTrue(streaming_enabled(MODEL, {"SKQUAD_CHAT_STREAMING": on}), on)
        env = {"SKQUAD_CHAT_STREAMING": "true", "SKQUAD_CHAT_STREAMING_DISABLED_MODELS": " a , gpt-4o,"}
        self.assertFalse(streaming_enabled(MODEL, env))
        self.assertTrue(streaming_enabled("other", env))


class SplitTextTest(unittest.TestCase):
    def test_character_cap(self):
        pieces = split_text("x" * 4500)
        self.assertEqual([len(p) for p in pieces], [2000, 2000, 500])
        self.assertEqual(split_text(""), [])

    def test_byte_cap_for_escaped_text(self):
        text = "\u0001" * 2000  # six bytes each once JSON-escaped
        pieces = split_text(text)
        self.assertEqual("".join(pieces), text)
        for p in pieces:
            self.assertLessEqual(len(json.dumps(p, ensure_ascii=False).encode()), chat_stream.MAX_EVENT_BYTES)


class PublisherBatchTest(unittest.TestCase):
    def test_merges_text_keeps_order_and_numbers_events(self):
        pub = ChatStreamPublisher(RecordingPost(), "turn-1", start=False)
        pub.delta(text="Hel")
        pub.delta(text="lo")
        pub.delta(reasoning="hmm")
        pub.tool(1, "web_search", "started", call="c1")
        pub.tool(1, "web_search", "finished", ok=False, call="c1")
        pub.tool(1, "exec", "started", ok=True)  # ok only on finished
        pub.delta(text=" there", reasoning="")
        batch = pub.take_batch_locked()
        self.assertEqual([e["seq"] for e in batch], list(range(1, 7)))
        self.assertEqual(batch[0], {"seq": 1, "type": "delta", "text": "Hello"})
        self.assertEqual(batch[1], {"seq": 2, "type": "delta", "reasoning": "hmm"})
        self.assertEqual(batch[2]["state"], "started")
        self.assertEqual(batch[3]["ok"], False)
        self.assertNotIn("ok", batch[4])
        self.assertNotIn("call", batch[4])
        self.assertEqual(batch[5]["text"], " there")
        # Seqs continue across batches.
        pub.delta(text="!")
        self.assertEqual(pub.take_batch_locked()[0]["seq"], 7)

    def test_long_text_splits_and_batches_are_capped(self):
        pub = ChatStreamPublisher(RecordingPost(), "turn-1", start=False)
        pub.delta(text="y" * (2000 * (chat_stream.MAX_BATCH_EVENTS + 3)))
        first = pub.take_batch_locked()
        self.assertEqual(len(first), chat_stream.MAX_BATCH_EVENTS)
        second = pub.take_batch_locked()
        self.assertEqual([e["seq"] for e in second], [65, 66, 67])


class PublisherThreadTest(unittest.TestCase):
    def test_batches_flush_and_close(self):
        post = RecordingPost()
        pub = ChatStreamPublisher(post, "turn-1", interval=0.05)
        try:
            pub.delta(text="a")
            pub.delta(text="b")
            deadline = time.time() + 2
            while not post.bodies and time.time() < deadline:
                time.sleep(0.01)
            self.assertEqual(post.events(), [{"seq": 1, "type": "delta", "text": "ab"}])
            self.assertEqual(post.bodies[0]["turn"], "turn-1")
            pub.delta(text="c")
            self.assertTrue(pub.flush(1.0))
            self.assertEqual(post.events()[-1]["text"], "c")
            self.assertEqual(pub.posted, 2)
        finally:
            pub.close()
        pub.delta(text="after close")
        self.assertTrue(pub.flush(0.1))
        self.assertEqual(len(post.events()), 2)

    def test_a_tool_event_goes_out_at_once(self):
        post = RecordingPost()
        pub = ChatStreamPublisher(post, "turn-1", interval=60)
        try:
            pub.tool(0, "exec", "started")
            deadline = time.time() + 2
            while not post.bodies and time.time() < deadline:
                time.sleep(0.01)
            self.assertEqual(post.events()[0]["type"], "tool")
        finally:
            pub.close()

    def test_any_failed_post_stops_the_turn(self):
        for failure in (409, 404, 429, 500, ConnectionError("down")):
            post = RecordingPost()
            if isinstance(failure, int):
                post.statuses = [failure]
            else:
                def raising(_body, exc=failure):
                    raise exc
                post = raising
            pub = ChatStreamPublisher(post, "turn-1", interval=0.01)
            try:
                pub.delta(text="a")
                self.assertTrue(pub.flush(1.0))
                self.assertTrue(pub.disabled, failure)
                pub.delta(text="b")
                self.assertTrue(pub.flush(0.1))
            finally:
                pub.close()

    def test_flush_without_a_thread_does_not_wait(self):
        pub = ChatStreamPublisher(RecordingPost(), "turn-1", start=False)
        pub.delta(text="x")
        self.assertFalse(pub.flush(5.0))


class ChunkDeltaTest(unittest.TestCase):
    def test_shapes(self):
        self.assertEqual(chunk_delta(chunk(content="a", reasoning_content="b")), ("a", "b"))
        self.assertEqual(chunk_delta(usage_chunk(1, 1)), ("", ""))
        self.assertEqual(chunk_delta({"choices": [{"delta": {"content": "x"}}]}), ("x", ""))
        self.assertEqual(chunk_delta({"choices": [{}]}), ("", ""))


class TurnStreamCallTest(unittest.TestCase):
    def _turn(self):
        pub = ChatStreamPublisher(RecordingPost(), "turn-1", start=False)
        return ChatTurnStream(pub), pub

    def test_rebuilds_the_response_and_publishes_tokens(self):
        turn, pub = self._turn()
        stream = FakeStream(text_stream("Hel", "lo", reasoning=["think"], prompt=321, completion=9))
        seen = {}

        def completion(**kwargs):
            seen.update(kwargs)
            return stream

        response = turn.call(completion, {"model": MODEL, "messages": [{"role": "user", "content": "x"}]}, lambda: False)
        self.assertTrue(seen["stream"])
        self.assertEqual(seen["stream_options"], {"include_usage": True})
        self.assertEqual(response.choices[0].message.content, "Hello")
        self.assertEqual(response.usage.prompt_tokens, 321)
        self.assertEqual(response.usage.completion_tokens, 9)
        self.assertTrue(stream.closed)
        events = pub.take_batch_locked()
        self.assertEqual(events[0]["reasoning"], "think")
        self.assertEqual(events[1]["text"], "Hello")

    def test_tool_call_arguments_split_across_chunks(self):
        turn, _ = self._turn()
        stream = FakeStream(tool_stream("call-1", "echo", ['{"mess', 'age": ', '"hi"}']))
        response = turn.call(lambda **_: stream, {"model": MODEL, "messages": []}, lambda: False)
        calls = response.choices[0].message.tool_calls
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0].id, "call-1")
        self.assertEqual(calls[0].function.name, "echo")
        self.assertEqual(json.loads(calls[0].function.arguments), {"message": "hi"})

    def test_thinking_time(self):
        turn, _ = self._turn()
        ticks = iter([0.0, 0.0, 2.0, 2.0, 2.5, 2.5, 2.5, 2.5, 2.5, 2.5])
        stream = FakeStream(text_stream("answer", reasoning=["a", "b"]))
        turn.call(lambda **_: stream, {"messages": []}, lambda: False,
                  clock=lambda: next(ticks, 2.5), cancel_every=999)
        self.assertEqual(turn.thinking_ms, 2500)

    def test_cancel_mid_stream_closes_the_stream(self):
        turn, _ = self._turn()
        stream = FakeStream(text_stream("a", "b", "c"))
        clock = iter(range(100))
        with self.assertRaises(TurnCancelled):
            turn.call(lambda **_: stream, {"messages": []}, lambda: True,
                      clock=lambda: float(next(clock)), cancel_every=1.0)
        self.assertTrue(stream.closed)

    def test_nothing_streamed_means_unavailable(self):
        turn, _ = self._turn()

        def refuses(**_):
            raise ValueError("stream not supported")

        with self.assertRaises(StreamUnavailable):
            turn.call(refuses, {"messages": []}, lambda: False)
        stream = FakeStream(text_stream("a"), fail_at=0)
        with self.assertRaises(StreamUnavailable):
            turn.call(lambda **_: stream, {"messages": []}, lambda: False)
        self.assertTrue(stream.closed)

    def test_a_break_after_tokens_fails_the_call(self):
        turn, _ = self._turn()
        stream = FakeStream(text_stream("a", "b"), fail_at=1)
        with self.assertRaises(ConnectionError):
            turn.call(lambda **_: stream, {"messages": []}, lambda: False)
        self.assertTrue(stream.closed)

    def test_an_empty_rebuild_fails(self):
        turn, _ = self._turn()
        with self.assertRaises(RuntimeError):
            turn.call(lambda **_: FakeStream([]), {"messages": []}, lambda: False, builder=lambda *a, **k: None)


class StreamingClient(FakeChatClient):
    """FakeChatClient that also takes stream posts and records the order of
    posts and replies."""

    def __init__(self, statuses=None, cancel_after=None):
        super().__init__(claimed_task=None, messages=[])
        self.status_checks = 0
        self.cancel_after = cancel_after
        self.order = []
        self.posts = []
        self.statuses = list(statuses or [])
        self.lock = threading.Lock()

    def post_chat_stream(self, body, timeout):
        with self.lock:
            self.posts.append(json.loads(body))
            self.order.append("post")
            status = self.statuses.pop(0) if self.statuses else 202
        return status, {}, b"{}"

    def send_chat_reply(self, text, correlation_id="", to_agent_id="", extra=None):
        with self.lock:
            self.order.append("reply")
        return super().send_chat_reply(text, correlation_id, to_agent_id, extra)

    def message_status(self, message_id):
        # Cancelled from the (cancel_after+1)th check on.
        self.status_checks += 1
        if self.cancel_after is not None and self.status_checks > self.cancel_after:
            return "cancelled"
        return "delivered"

    def events(self):
        return [e for p in self.posts for e in p["events"]]


class HandlerStreamingTest(unittest.TestCase):
    def _config(self, tmp):
        from pathlib import Path

        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        return load_bootstrap_config({
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": MODEL,
            "SKQUAD_AGENT_ROLE": "helper",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        })

    def _run(self, completion, client, plugins=None, env=None):
        env = {"SKQUAD_CHAT_STREAMING": "true", **(env or {})}
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, env):
            handler = LLMMessageHandler(completion=completion, client=client, plugins=plugins or [])
            return handler.handle_message(user_msg("m-1", "hi"), self._config(tmp))

    def test_tokens_tools_and_reply_stream_in_order(self):
        plugin = EchoPlugin()
        streams = [
            FakeStream(tool_stream("call-1", "echo", ['{"message": ', '"hi"}'])),
            FakeStream(text_stream("Echo said ", "hi.", reasoning=["ponder"])),
        ]
        calls = []

        def completion(**kwargs):
            calls.append(kwargs)
            return streams[len(calls) - 1]

        client = StreamingClient()
        result = self._run(completion, client, plugins=[plugin])
        self.assertTrue(result.ok, result.summary)
        self.assertEqual(plugin.calls, [{"message": "hi"}])
        self.assertTrue(all(c["stream"] for c in calls))
        events = client.events()
        self.assertEqual([e["seq"] for e in events], list(range(1, len(events) + 1)))
        self.assertTrue(all(p["turn"] == "m-1" for p in client.posts))
        tools = [e for e in events if e["type"] == "tool"]
        self.assertEqual(
            [(t["step"], t["name"], t["state"], t.get("ok"), t.get("call")) for t in tools],
            [(0, "echo", "started", None, "call-1"), (0, "echo", "finished", True, "call-1")],
        )
        text = "".join(e.get("text", "") for e in events)
        self.assertEqual(text, "Echo said hi.")
        self.assertIn("ponder", "".join(e.get("reasoning", "") for e in events))
        # Flush before reply: every post lands before the reply.
        self.assertEqual(client.order[-1], "reply")
        reply_text, correlation, _, extra = client.replies[-1]
        self.assertEqual(reply_text, "Echo said hi.")
        self.assertEqual(correlation, "m-1")
        self.assertEqual(extra["context_tokens"], 100)
        self.assertIn("tool_calls", extra)

    def test_off_by_default_and_for_disabled_models(self):
        for env in ({"SKQUAD_CHAT_STREAMING": "false"},
                    {"SKQUAD_CHAT_STREAMING_DISABLED_MODELS": MODEL}):
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return {"choices": [{"message": {"content": "plain"}}]}

            client = StreamingClient()
            result = self._run(completion, client, env=env)
            self.assertTrue(result.ok)
            self.assertNotIn("stream", calls[0])
            self.assertEqual(client.posts, [])
            self.assertEqual(client.replies[-1][0], "plain")

    def test_a_provider_that_will_not_stream_gets_a_plain_call(self):
        calls = []

        def completion(**kwargs):
            calls.append(kwargs)
            if kwargs.get("stream"):
                raise ValueError("streaming unsupported")
            return {"choices": [{"message": {"content": "plain answer"}}]}

        client = StreamingClient()
        result = self._run(completion, client)
        self.assertTrue(result.ok)
        self.assertEqual([bool(c.get("stream")) for c in calls], [True, False])
        self.assertEqual(client.replies[-1][0], "plain answer")
        self.assertEqual(client.posts, [])

    def test_cancel_while_streaming_posts_no_reply(self):
        stream = FakeStream(text_stream(*["tok"] * 5))
        # The step-boundary check passes; the mid-stream check cancels.
        client = StreamingClient(cancel_after=1)
        ticks = iter(range(1000))
        with mock.patch.object(chat_stream, "monotonic", lambda: float(next(ticks))):
            result = self._run(lambda **_: stream, client)
        self.assertTrue(result.ok)
        self.assertIn("cancel", result.summary.lower())
        self.assertEqual(client.replies, [])
        self.assertTrue(stream.closed)

    def test_a_refused_publish_does_not_touch_the_turn(self):
        stream = FakeStream(text_stream("fine"))
        client = StreamingClient(statuses=[409])
        result = self._run(lambda **_: stream, client)
        self.assertTrue(result.ok)
        self.assertEqual(client.replies[-1][0], "fine")

    def test_thinking_ms_rides_the_reply(self):
        stream = FakeStream(text_stream("done", reasoning=["a"]))
        ticks = iter([0.0, 0.0, 0.0, 3.0] + [3.0] * 100)
        client = StreamingClient()
        with mock.patch.object(chat_stream, "monotonic", lambda: next(ticks)):
            result = self._run(lambda **_: stream, client)
        self.assertTrue(result.ok)
        self.assertGreater(client.replies[-1][3].get("thinking_ms", 0), 0)

    def test_agent_turns_never_stream(self):
        calls = []
        from test_runtime import agent_msg

        def completion(**kwargs):
            calls.append(kwargs)
            return {"choices": [{"message": {"content": "x"}}]}

        client = StreamingClient()
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, {"SKQUAD_CHAT_STREAMING": "true"}):
            handler = LLMMessageHandler(completion=completion, client=client)
            handler.handle_message(agent_msg("m-2", "ping"), self._config(tmp))
        self.assertTrue(all("stream" not in c for c in calls))
        self.assertEqual(client.posts, [])


if __name__ == "__main__":
    unittest.main()
