"""ADR-0028 D3: the owner's approval for an exec command at tier ``high``.

A command off the agent's allowed list is run only once the owner of the
agent's squad approves it. The runtime asks the control plane
(``POST /api/v1/agents/me/exec/confirmations``) and polls the consume
route until the owner answers or the wait runs out:

- ``auto``: a standing grant covers the command; it runs.
- ``approved``: the owner approved this exact command earlier (an agent
  that stopped waiting and runs it again); it runs.
- ``pending``: the owner is asked. The runtime polls every few seconds for
  up to ``approvalWaitSeconds`` (exec policy, default 300). The wait does
  not count against the exec timeout, which starts when the command does.
  If the owner has not answered, nothing runs and the agent is told to run
  the same command again later, when the answer is used.

Asks for the same argv are serialised in this process, so concurrent calls
share one confirmation. A single-use approval consumed by another call
("denied_replayed") sends this call back to ask again instead of failing.

The control plane is authoritative for what may be asked (printable
characters, size caps, tier ``high``); this module only reports its
answer.
"""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Callable, Mapping
from dataclasses import dataclass
from urllib import error, request

CONFIRMATIONS_PATH = "/api/v1/agents/me/exec/confirmations"
DEFAULT_WAIT_SECONDS = 300
MAX_WAIT_SECONDS = 3600
POLL_SECONDS = 3.0
REQUEST_TIMEOUT_SECONDS = 15
# How often one call may go back to ask after its approval was used or
# lapsed before it gives up (each ask is also bounded by the wait).
MAX_ASKS = 3

# Consume answers that send the call back to ask again.
_REASK_REASONS = frozenset({"denied_replayed", "approval_expired", "confirmation_expired", "standing_grant_not_live"})

_locks_guard = threading.Lock()
# argv -> [lock, users]; an entry is dropped when its last user leaves,
# so the map holds only the commands being asked about now.
_locks: dict[tuple[str, ...], list] = {}


@dataclass(frozen=True)
class Approval:
    """The outcome of asking. ``mode`` is the tool-event ``approval``
    value: auto, once, standing, denied, timeout or error."""

    mode: str
    confirmation_id: str = ""
    error: str = ""

    @property
    def allowed(self) -> bool:
        return self.mode in ("auto", "once", "standing")


def wait_seconds(policy: Mapping[str, object]) -> int:
    raw = policy.get("approvalWaitSeconds", DEFAULT_WAIT_SECONDS)
    if isinstance(raw, bool) or not isinstance(raw, (int, float)):
        return DEFAULT_WAIT_SECONDS
    return max(0, min(int(raw), MAX_WAIT_SECONDS))


def unprintable_word(argv: list[str]) -> bool:
    """Whether any word holds a character the owner could not be shown
    (the control plane refuses these; str.isprintable matches Go's
    unicode.IsPrint)."""
    return any(not word.isprintable() for word in argv)


class _ArgvLock:
    """Serialises asks for one argv within this process."""

    def __init__(self, argv: list[str]) -> None:
        self.key = tuple(argv)

    def __enter__(self) -> None:
        with _locks_guard:
            entry = _locks.setdefault(self.key, [threading.Lock(), 0])
            entry[1] += 1
        entry[0].acquire()

    def __exit__(self, *_exc: object) -> None:
        with _locks_guard:
            entry = _locks[self.key]
            entry[0].release()
            entry[1] -= 1
            if entry[1] == 0:
                del _locks[self.key]


class _AskRefused(Exception):
    """The control plane refused the ask; ``message`` is for the agent."""


class ExecApprover:
    """Asks the control plane, and waits, for one command's approval."""

    def __init__(
        self,
        control_plane_url: str,
        agent_id: str,
        credential: str,
        policy: Mapping[str, object],
        *,
        sleep: Callable[[float], None] = time.sleep,
        clock: Callable[[], float] = time.monotonic,
        poll_seconds: float = POLL_SECONDS,
    ) -> None:
        self.base = control_plane_url.rstrip("/")
        self.agent_id = agent_id
        self.credential = credential
        self.wait = wait_seconds(policy)
        self.sleep = sleep
        self.clock = clock
        self.poll_seconds = poll_seconds

    def obtain(self, argv: list[str], program: str) -> Approval:
        """Ask for ``argv`` (run as ``program``) and wait for the answer."""
        if unprintable_word(argv) or not program.isprintable():
            return Approval(
                mode="error",
                error=(
                    "exec: refused: the command holds characters the squad owner cannot be shown "
                    "(control, format or separator characters), so it cannot be sent for approval"
                ),
            )
        with _ArgvLock(argv):
            try:
                return self._obtain(argv, program, self.clock() + self.wait)
            except _AskRefused as exc:
                return Approval(mode="error", error=str(exc))

    def _obtain(self, argv: list[str], program: str, deadline: float) -> Approval:
        last_id = ""
        for _ in range(MAX_ASKS):
            asked = self._ask(argv, program)
            mode = str(asked.get("mode", ""))
            last_id = str(asked.get("confirmation_id", "")) or last_id
            if mode == "auto":
                return Approval(mode="auto")
            if not last_id:
                return Approval(mode="error", error="exec: the control plane's answer to the approval request had no confirmation id")
            outcome = self._wait(last_id, argv, deadline)
            if outcome is not None:
                return outcome
            if self.clock() >= deadline:
                break
        return _timed_out(last_id)

    def _wait(self, conf_id: str, argv: list[str], deadline: float) -> Approval | None:
        """Poll consume until an answer. None: ask again."""
        while True:
            res = self._consume(conf_id, argv)
            if res.get("allowed") is True:
                mode = str(res.get("mode") or "once")
                if mode not in ("once", "standing"):
                    # A release this runtime does not understand: fail closed.
                    return Approval(
                        mode="error",
                        confirmation_id=conf_id,
                        error=f"exec: refused: the control plane released the command in an unknown mode ({mode!r}); nothing ran",
                    )
                return Approval(mode=mode, confirmation_id=conf_id)
            reason = str(res.get("reason", ""))
            if reason in _REASK_REASONS:
                return None
            if reason != "confirmation_pending":
                return _refused(conf_id, reason)
            if self.clock() >= deadline:
                return _timed_out(conf_id)
            self.sleep(min(self.poll_seconds, max(0.0, deadline - self.clock())))

    # -- control-plane round trips -------------------------------------------

    def _ask(self, argv: list[str], program: str) -> Mapping[str, object]:
        return self._post(CONFIRMATIONS_PATH, {"argv": argv, "program": program}, "ask the squad owner")

    def _consume(self, conf_id: str, argv: list[str]) -> Mapping[str, object]:
        return self._post(f"{CONFIRMATIONS_PATH}/{conf_id}/consume", {"argv": argv}, "check the squad owner's answer")

    def _post(self, path: str, body: dict, what: str) -> Mapping[str, object]:
        req = request.Request(
            self.base + path,
            data=json.dumps(body).encode("utf-8"),
            method="POST",
            headers={
                "Authorization": f"Bearer {self.credential}",
                "X-Skquad-Agent-ID": self.agent_id,
                "Content-Type": "application/json",
                "Accept": "application/json",
            },
        )
        try:
            with request.urlopen(req, timeout=REQUEST_TIMEOUT_SECONDS) as response:  # nosec B310 - control-plane URL from the operator
                raw = response.read()
        except error.HTTPError as exc:
            raise _AskRefused(_http_refusal(exc, what)) from exc
        except (error.URLError, OSError) as exc:
            raise _AskRefused(f"exec: could not {what}: {exc}; nothing ran") from exc
        try:
            data = json.loads(raw.decode("utf-8")) if raw else {}
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise _AskRefused(f"exec: could not {what}: unreadable answer; nothing ran") from exc
        if not isinstance(data, dict):
            raise _AskRefused(f"exec: could not {what}: unexpected answer; nothing ran")
        return data


_HTTP_REFUSALS = {
    "exec_tier_not_high": (
        "exec: refused: this command is not on the agent's allowed list, and the agent's exec "
        "tier is no longer high, so it cannot be sent for approval"
    ),
    "no_decider": "exec: refused: the agent's squad has no owner who can approve commands",
    "too_many_pending": (
        "exec: refused: too many commands are already waiting for the squad owner's approval; "
        "wait for answers before asking for more"
    ),
    "invalid_exec_argv": "exec: refused: the control plane will not show this command to the squad owner",
    "tool_disabled": "exec: refused: exec is disabled by platform policy",
    "tool_not_granted": "exec: refused: this agent no longer holds the exec tool",
}


def _http_refusal(exc: error.HTTPError, what: str) -> str:
    code = ""
    message = ""
    try:
        body = json.loads(exc.read().decode("utf-8"))
        err = body.get("error", {}) if isinstance(body, dict) else {}
        if isinstance(err, dict):
            code = str(err.get("code", ""))
            message = str(err.get("message", ""))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError, AttributeError):
        pass
    if code in _HTTP_REFUSALS:
        return _HTTP_REFUSALS[code]
    if exc.code == 404:
        return f"exec: could not {what}: this control plane does not offer exec approvals yet; nothing ran"
    detail = f" ({message})" if message else ""
    return f"exec: could not {what}: HTTP {exc.code}{detail}; nothing ran"


def _timed_out(conf_id: str) -> Approval:
    return Approval(
        mode="timeout",
        confirmation_id=conf_id,
        error=(
            f"exec: waiting for the squad owner's approval (confirmation {conf_id}); nothing ran. "
            "If it is still needed, run the same command again later: an approval given meanwhile "
            "is used once; otherwise the squad owner is asked again."
        ),
    )


def _refused(conf_id: str, reason: str) -> Approval:
    if reason.startswith("denied_by_owner"):
        why = reason.partition(":")[2].strip()
        text = "exec: the squad owner denied this command" + (f": {why}" if why else "")
    elif reason == "exec_tier_changed":
        text = "exec: refused: the agent's exec tier changed while it waited; the approval was not used"
    else:
        text = f"exec: refused by the control plane ({reason or 'no reason'})"
    return Approval(mode="denied", confirmation_id=conf_id, error=text + "; nothing ran")
