"""S-T6 (2026-11-04): git credential helper for gateway-backed git.

Emits the *agent's own gateway credential* as HTTP Basic material
(``username = agent id``, ``password = <agent credential>``) for git
credential requests aimed at the tool-gateway's git proxy host — and for
NO other host. This is what lets a plain ``git clone/fetch/push`` inside
an agent pod (including inside a task subagent's shell tools) run under
the agent's identity: the gateway authenticates the credential against
the CP-delivered hash, enforces the grant's ``repos_allow``/``allow_push``,
and injects the real upstream PAT server-side. The upstream credential
never exists in the pod.

Wiring (all env, injected by the operator today for the synthetic
gateway tools — no new mounts):

- ``SKQUAD_AGENT_ID``            — the agent identity presented as the
  Basic username.
- ``SKQUAD_AGENT_CREDENTIAL_PATH`` — the agent's gateway credential as
  mounted by the operator: a directory whose files are the Secret keys
  (``token`` et al.), or a plain file in dev setups. Same material
  ``rest_call`` sends as ``Bearer``.
- ``SKQUAD_TOOL_GATEWAY_URL``    — the gateway base URL; the helper only
  answers for this host.

Configured as the runtime image's global ``credential.helper`` (see
``Dockerfile``). Nothing secret is ever written to disk by this helper:
the credential is read from its mount at call time and written only to
the stdout pipe git reads from. ``store``/``erase`` are deliberately
no-ops so git never persists anything.
"""

from __future__ import annotations

import os
import sys
from pathlib import Path
from typing import Mapping
from urllib.parse import urlsplit

# Mirrors skquad_runtime.runtime.DEFAULT_AGENT_CREDENTIAL_PATH. Duplicated
# deliberately: this helper must stay importable without pulling the full
# runtime module graph (fastapi/litellm) into every git invocation.
DEFAULT_AGENT_CREDENTIAL_PATH = "/var/run/skquad/credentials/agent"

# Secret keys the operator's credential Secret may carry the value under
# (mirrors runtime.read_secret_value; kept local for the same import
# isolation reason as DEFAULT_AGENT_CREDENTIAL_PATH).
_PREFERRED_KEYS = ("token", "credential", "api_key", "value")

# Default ports git omits from its credential request lines.
_DEFAULT_PORTS = {"http": "80", "https": "443", "ssh": "22", "git": "9418"}


def _norm_netloc(host: str, port: str, protocol: str = "") -> str:
    """lowercase ``host[:port]`` with the protocol default made explicit.

    Defensive: git sends host and port as separate fields, but callers
    (and some git versions' ``host`` field) may carry ``host:port`` in
    one string; split it so both shapes normalize identically.
    """
    host = (host or "").strip().lower()
    port = str(port or "").strip()
    if not port and host and not host.startswith("[") and ":" in host:
        head, _, maybe = host.rpartition(":")
        if maybe.isdigit():
            host, port = head, maybe
    if not port and protocol:
        port = _DEFAULT_PORTS.get(protocol.strip().lower(), "")
    return f"{host}:{port}" if host and port else host


def _bare(netloc: str) -> str:
    """``host[:port]`` with an explicit default port stripped."""
    for dport in (":80", ":443"):
        if netloc.endswith(dport):
            return netloc[: -len(dport)]
    return netloc


def gateway_host(environ: Mapping[str, str]) -> str:
    """Host[:port] of the tool gateway, lowercased. Empty when unset."""
    raw = (environ.get("SKQUAD_TOOL_GATEWAY_URL") or "").strip()
    if not raw:
        return ""
    parsed = urlsplit(raw if "://" in raw else f"//{raw}")
    host = (parsed.hostname or "").lower()
    # A netloc containing whitespace is not a host (e.g. "not a url").
    if not host or any(ch.isspace() for ch in host):
        return ""
    try:
        port = parsed.port
    except ValueError:
        return host
    return f"{host}:{port}" if port else host


def read_credential(path: str) -> str | None:
    """Read the agent credential from ``path``.

    The operator mounts the credential Secret at this path, which makes it
    a DIRECTORY whose files are the Secret keys (e.g. ``token``); a plain
    file is also accepted (dev setups). Returns None when unreadable or
    empty.
    """
    try:
        p = Path(path)
        if p.is_dir():
            for key in _PREFERRED_KEYS:
                candidate = p / key
                if candidate.is_file():
                    value = candidate.read_text(encoding="utf-8").strip()
                    if value:
                        return value
            return None
        value = p.read_text(encoding="utf-8").strip()
    except OSError:
        return None
    return value or None


def credential_for(
    request: Mapping[str, str], environ: Mapping[str, str]
) -> tuple[str, str] | None:
    """Return ``(username, password)`` for a git credential request, or
    ``None`` when the helper must stay silent (never answer for a host
    other than the gateway, or when identity material is missing)."""
    gw = gateway_host(environ)
    if not gw:
        return None
    # git sends host and port as SEPARATE fields (port omitted for the
    # protocol default); a gateway on a non-default port (e.g. :8080)
    # only ever matches when the request's port field is honoured.
    # Default ports are normalized away on both sides before comparing.
    requested = _norm_netloc(
        request.get("host", ""), request.get("port", ""), request.get("protocol", "")
    )
    if requested != gw and _bare(requested) != _bare(gw):
        return None
    agent_id = (environ.get("SKQUAD_AGENT_ID") or "").strip()
    if not agent_id:
        return None
    cred_path = (
        environ.get("SKQUAD_AGENT_CREDENTIAL_PATH") or DEFAULT_AGENT_CREDENTIAL_PATH
    )
    credential = read_credential(cred_path)
    if not credential:
        return None
    return agent_id, credential


def parse_request(stdin_lines) -> dict[str, str]:
    """Parse git's ``key=value`` credential request lines."""
    request: dict[str, str] = {}
    for line in stdin_lines:
        line = line.strip()
        if not line or "=" not in line:
            continue
        key, _, value = line.partition("=")
        request[key.strip()] = value.strip()
    return request


def main(
    argv: list[str] | None = None,
    stdin=None,
    environ: Mapping[str, str] | None = None,
    stdout=None,
) -> None:
    argv = list(sys.argv[1:]) if argv is None else argv
    environ = os.environ if environ is None else environ
    stdin = sys.stdin if stdin is None else stdin
    stdout = sys.stdout if stdout is None else stdout
    # Only `get` answers. `store`/`erase` are no-ops: nothing is persisted.
    # S3516: the helper contract is "print credentials or print nothing" —
    # every path succeeds (a non-zero exit would abort the git operation),
    # so main returns None and the process exit code is a constant 0.
    if not argv or argv[0] != "get":
        return
    request = parse_request(stdin.read().splitlines())
    pair = credential_for(request, environ)
    if pair is None:
        return
    username, password = pair
    stdout.write(f"username={username}\npassword={password}\n")


if __name__ == "__main__":  # pragma: no cover
    main()
    raise SystemExit(0)
