#!/usr/bin/env python3
"""ADR-0031 D2/D7 (S-477): streaming parity and usage check, per model.

Before chat streaming is turned on, every model the gateway routes must show
that a streamed call, rebuilt with litellm.stream_chunk_builder exactly as
the agent runtime rebuilds it, gives the same result as a plain call, and
that the provider reports real usage on streamed calls.

For each model it runs a small prompt set twice, plain and streamed, at
temperature 0, and compares:

  FAIL  tool calls: count, names, order and parsed arguments
  FAIL  usage: the streamed call must carry prompt and completion tokens
        (include_usage); estimated usage is not accepted
  FAIL  prompt tokens (the runtime's context_tokens) must match
  WARN  text content differs (two generations can differ even at
        temperature 0; read the diff)

A model that FAILs goes in chatStreaming.disabledModels.

Usage (from a machine that can reach the gateway; costs a few short calls
per model):

  SKQUAD_PARITY_API_BASE=http://<gateway>:4000 \\
  SKQUAD_PARITY_API_KEY=<virtual key> \\
  python3 scripts/chat_stream_parity.py model-a model-b

Needs the agent runtime's pinned litellm (pip install -e agent-runtime).
Exit code: 0 all pass, 1 a model failed, 2 usage error.
"""

from __future__ import annotations

import json
import os
import sys

TOOLS = [
    {
        "type": "function",
        "function": {
            "name": "get_weather",
            "description": "Current weather for one city.",
            "parameters": {
                "type": "object",
                "properties": {"city": {"type": "string"}, "unit": {"type": "string", "enum": ["c", "f"]}},
                "required": ["city", "unit"],
            },
        },
    }
]

PROMPTS = [
    ("plain text", [{"role": "user", "content": "Reply with exactly the word: pong"}], False),
    (
        "one tool call",
        [{"role": "user", "content": "Call get_weather for city Paris with unit c. Do not answer in text."}],
        True,
    ),
    (
        "parallel tool calls",
        [{"role": "user", "content": "Call get_weather twice, in this order: Paris with unit c, then Tokyo with unit f. Do not answer in text."}],
        True,
    ),
    (
        "long text",
        [{"role": "user", "content": "List the numbers from 1 to 40, one per line, nothing else."}],
        False,
    ),
]


def tool_calls(response):
    msg = response.choices[0].message
    out = []
    for call in getattr(msg, "tool_calls", None) or []:
        try:
            args = json.loads(call.function.arguments or "{}")
        except json.JSONDecodeError:
            args = {"<unparsable>": call.function.arguments}
        out.append((call.function.name, args))
    return out


def usage(response):
    u = getattr(response, "usage", None)
    return (getattr(u, "prompt_tokens", None), getattr(u, "completion_tokens", None))


def run_model(completion, builder, model, base, key):
    common = {
        "model": model,
        "custom_llm_provider": "openai",
        "api_base": base,
        "api_key": key,
        "temperature": 0,
        "seed": 7,
    }
    failed = False
    for label, messages, with_tools in PROMPTS:
        kwargs = dict(common, messages=messages)
        if with_tools:
            kwargs["tools"] = TOOLS
        try:
            plain = completion(**kwargs)
            stream = completion(**kwargs, stream=True, stream_options={"include_usage": True})
            chunks = list(stream)
            streamed = builder(chunks, messages=messages)
        except Exception as exc:  # noqa: BLE001 — report and continue
            print(f"  FAIL {label}: call failed: {exc}")
            failed = True
            continue
        problems, warnings = [], []
        if tool_calls(plain) != tool_calls(streamed):
            problems.append(f"tool calls differ: plain={tool_calls(plain)} streamed={tool_calls(streamed)}")
        p_prompt, _ = usage(plain)
        s_prompt, s_completion = usage(streamed)
        has_usage_chunk = any(getattr(c, "usage", None) for c in chunks)
        if not has_usage_chunk or not s_prompt or not s_completion:
            problems.append(f"no real usage on the streamed call (usage chunk: {has_usage_chunk}, usage: {s_prompt}/{s_completion})")
        elif p_prompt != s_prompt:
            problems.append(f"prompt tokens differ: plain={p_prompt} streamed={s_prompt}")
        p_text = (plain.choices[0].message.content or "").strip()
        s_text = (streamed.choices[0].message.content or "").strip()
        if p_text != s_text:
            warnings.append(f"text differs: plain={p_text[:80]!r} streamed={s_text[:80]!r}")
        for w in warnings:
            print(f"  WARN {label}: {w}")
        if problems:
            failed = True
            for p in problems:
                print(f"  FAIL {label}: {p}")
        else:
            print(f"  PASS {label} ({len(chunks)} chunks, usage {s_prompt}/{s_completion})")
    return not failed


def main(argv):
    models = argv[1:]
    base = os.environ.get("SKQUAD_PARITY_API_BASE", "").rstrip("/")
    key = os.environ.get("SKQUAD_PARITY_API_KEY", "")
    if not models or not base or not key:
        print(__doc__, file=sys.stderr)
        return 2
    from litellm import completion, stream_chunk_builder

    bad = []
    for model in models:
        print(f"{model}:")
        if not run_model(completion, stream_chunk_builder, model, base, key):
            bad.append(model)
    if bad:
        print("\nFAILED (add to chatStreaming.disabledModels): " + ", ".join(bad))
        return 1
    print("\nALL PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
