"""Unit tests for scripts/chat_stream_parity.py (ADR-0031, S-477).

The model calls are faked: run_model gets a completion function and a chunk
builder, so no gateway and no litellm are needed.
"""

import sys
import types
from types import SimpleNamespace as NS

from helpers import load_script

parity = load_script("chat_stream_parity", "chat_stream_parity.py")


def call(name, args):
    return NS(function=NS(name=name, arguments=args))


def response(text="pong", calls=None, prompt=10, completion=3):
    usage = NS(prompt_tokens=prompt, completion_tokens=completion) if prompt is not None else None
    return NS(choices=[NS(message=NS(content=text, tool_calls=calls))], usage=usage)


def fake_model(plain, streamed, usage_chunk=True, fail=False):
    """completion() and builder() answering every prompt the same way."""

    def completion(**kwargs):
        if fail:
            raise RuntimeError("gateway down")
        if kwargs.get("stream"):
            assert kwargs["stream_options"] == {"include_usage": True}
            last = NS(usage=NS(prompt_tokens=1)) if usage_chunk else NS(usage=None)
            return iter([NS(usage=None), last])
        return plain

    def builder(chunks, messages):
        assert messages
        assert len(chunks) == 2
        return streamed

    return completion, builder


def run(capsys, plain, streamed, **kw):
    completion, builder = fake_model(plain, streamed, **kw)
    ok = parity.run_model(completion, builder, "m", "http://gw", "key")
    return ok, capsys.readouterr().out


def test_tool_calls_parse_arguments_and_keep_unparsable_ones():
    r = response(calls=[call("get_weather", '{"city": "Paris"}'), call("x", "{bad"), call("y", None)])
    assert parity.tool_calls(r) == [
        ("get_weather", {"city": "Paris"}),
        ("x", {"<unparsable>": "{bad"}),
        ("y", {}),
    ]
    assert parity.tool_calls(response()) == []


def test_usage_reads_tokens_or_none():
    assert parity.usage(response(prompt=5, completion=2)) == (5, 2)
    assert parity.usage(response(prompt=None)) == (None, None)


def test_matching_calls_pass(capsys):
    ok, out = run(capsys, response(), response())
    assert ok
    assert out.count("PASS") == len(parity.PROMPTS)
    assert "usage 10/3" in out


def test_different_tool_calls_fail(capsys):
    ok, out = run(capsys, response(calls=[call("a", "{}")]), response(calls=[call("b", "{}")]))
    assert not ok
    assert "tool calls differ" in out


def test_missing_usage_chunk_fails(capsys):
    ok, out = run(capsys, response(), response(), usage_chunk=False)
    assert not ok
    assert "no real usage" in out


def test_missing_streamed_usage_fails(capsys):
    ok, out = run(capsys, response(), response(prompt=None))
    assert not ok
    assert "no real usage" in out


def test_prompt_token_mismatch_fails(capsys):
    ok, out = run(capsys, response(prompt=10), response(prompt=12))
    assert not ok
    assert "prompt tokens differ" in out


def test_text_difference_only_warns(capsys):
    ok, out = run(capsys, response(text="pong"), response(text="pong!"))
    assert ok
    assert "WARN" in out and "text differs" in out


def test_a_failing_call_fails_the_model(capsys):
    ok, out = run(capsys, response(), response(), fail=True)
    assert not ok
    assert "call failed: gateway down" in out


def test_reasoning_model_runs_at_default_temperature(capsys):
    # Reasoning models reject temperature 0 (litellm UnsupportedParamsError):
    # both calls run again without it, and the run says so.
    seen = []
    completion, builder = fake_model(response(), response())

    def picky(**kwargs):
        seen.append(dict(kwargs))
        if "temperature" in kwargs:
            raise RuntimeError("UnsupportedParamsError: doesn't support temperature=0 while reasoning is active")
        return completion(**kwargs)

    ok = parity.run_model(picky, builder, "m", "http://gw", "key")
    out = capsys.readouterr().out
    assert ok
    assert "PASS" in out and "rejects temperature 0" in out
    assert all("temperature" not in k for k in seen if k.get("stream"))


def test_other_errors_are_not_retried(capsys):
    calls = []

    def broken(**kwargs):
        calls.append(kwargs)
        raise RuntimeError("401 invalid x-api-key")

    ok = parity.run_model(broken, lambda chunks, messages: None, "m", "http://gw", "key")
    assert not ok
    assert "invalid x-api-key" in capsys.readouterr().out
    assert len(calls) == len(parity.PROMPTS)


def test_main_needs_models_and_gateway(monkeypatch, capsys):
    monkeypatch.delenv("SKQUAD_PARITY_API_BASE", raising=False)
    monkeypatch.delenv("SKQUAD_PARITY_API_KEY", raising=False)
    assert parity.main(["parity", "m"]) == 2
    assert "Usage" in capsys.readouterr().err


def test_main_reports_pass_and_fail(monkeypatch, capsys):
    monkeypatch.setenv("SKQUAD_PARITY_API_BASE", "http://gw/")
    monkeypatch.setenv("SKQUAD_PARITY_API_KEY", "key")
    fake = types.ModuleType("litellm")
    fake.completion, fake.stream_chunk_builder = object(), object()
    monkeypatch.setitem(sys.modules, "litellm", fake)
    seen = []

    def run_model(completion, builder, model, base, key):
        seen.append((model, base))
        assert completion is fake.completion and builder is fake.stream_chunk_builder
        return model != "bad"

    monkeypatch.setattr(parity, "run_model", run_model)
    assert parity.main(["parity", "good"]) == 0
    assert "ALL PASS" in capsys.readouterr().out
    assert parity.main(["parity", "good", "bad"]) == 1
    assert "FAILED (add to chatStreaming.disabledModels): bad" in capsys.readouterr().out
    assert seen[0] == ("good", "http://gw")
