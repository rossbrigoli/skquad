"""ADR-0028: exec risk tiers, enforced in the runtime.

The control plane sends the agent's effective tier and allowlist in the
``exec`` policy (``tier``, ``allowedCommands``; GET /agents/me/tools):

- ``low`` (or no ``tier``: an older control plane) keeps today's
  behaviour: ``/bin/sh -c`` and the denylist.
- ``medium`` runs only commands that match ``allowedCommands`` and refuses
  the rest.
- ``high`` runs matching commands; anything else runs only with the
  owner's approval (ADR-0028 D3, ``exec_approval.py``), also as an argv
  without a shell, its program resolved the same way.

With an allowlist in force the command is parsed with POSIX shell-word
rules and run as an argv without a shell, so what was matched is what
runs (D2). Shell control syntax and variable expansion are refused
outright. The program is resolved on a fixed, trusted PATH (never the
agent's environment) and compared by real path with the allowlisted
program, so ``./git`` or ``/tmp/git`` never stands in for ``git``.

The matcher mirrors ``domain.ExecCommandMatches`` in the control plane;
tests/test_exec_tiers.py runs the same cases.
"""

from __future__ import annotations

import os
import shlex
import shutil
from collections.abc import Callable, Mapping
from dataclasses import dataclass

TIER_LOW = "low"
TIER_MEDIUM = "medium"
TIER_HIGH = "high"
TIERS = (TIER_LOW, TIER_MEDIUM, TIER_HIGH)

# The runtime's own PATH for resolving an allowlisted program. Fixed here:
# the agent's environment and the command never change it. The agent
# images keep toolchains on it (agent-full links go into /usr/local/bin),
# and every directory on it is root-owned in the image.
TRUSTED_PATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# Shell control syntax and expansion (D2). Checked on the raw command, so
# a quoted ";" is refused too: an allowlisted command is plain words.
CONTROL_CHARS = frozenset(";&|`$<>\n\r")


@dataclass(frozen=True)
class ExecDecision:
    """What exec may do with one command.

    ``argv`` is None for the ``low`` tier (run through the shell, as
    before). With an allowlist in force, ``argv`` and ``executable`` say
    what to run without a shell, or ``error`` says why it is refused.
    """

    tier: str
    argv: list[str] | None = None
    executable: str | None = None
    error: str | None = None
    # ``high`` only: the command is off the allowed list and runs only
    # once the owner approves ``argv`` run as ``executable``.
    needs_approval: bool = False


def policy_tier(policy: Mapping[str, object]) -> str | None:
    """The tier the policy asks for; None when it names an unknown one."""
    raw = policy.get("tier")
    if raw is None or raw == "":
        return TIER_LOW
    return raw if isinstance(raw, str) and raw in TIERS else None


def policy_allowed(policy: Mapping[str, object]) -> list[str]:
    raw = policy.get("allowedCommands")
    if not isinstance(raw, list):
        return []
    return [c for c in raw if isinstance(c, str) and c.strip()]


def resolve_program(word: str, cwd: str, path: str | None = None) -> str | None:
    """The real path of the program ``word`` names, or None.

    A bare name is looked up on ``path`` only. A name with a slash is taken
    as written (relative to ``cwd``). Either way the result goes through
    realpath, so symlinks compare by their target.
    """
    if not word:
        return None
    if "/" in word:
        candidate = word if os.path.isabs(word) else os.path.join(cwd, word)
        if not (os.path.isfile(candidate) and os.access(candidate, os.X_OK)):
            return None
        return os.path.realpath(candidate)
    found = shutil.which(word, path=path or TRUSTED_PATH)
    return os.path.realpath(found) if found else None


def entry_matches(entry: str, argv: list[str], same_program: Callable[[str, str], bool]) -> bool:
    """Whether allowlist ``entry`` matches ``argv`` (domain.ExecCommandMatches).

    Without a trailing ``*`` the argv must equal the entry's words; with
    one, the words before it must be the argv's first words. The first
    word is compared with ``same_program`` (real paths), the rest exactly.
    """
    words = entry.split()
    if not words:
        return False
    if words[-1] == "*":
        prefix = words[:-1]
        if not prefix or len(argv) < len(prefix):
            return False
    else:
        prefix = words
        if len(argv) != len(prefix):
            return False
    if argv[1 : len(prefix)] != prefix[1:]:
        return False
    return same_program(argv[0], prefix[0])


def decide(command: str, policy: Mapping[str, object], cwd: str, path: str | None = None) -> ExecDecision:
    """Apply the agent's tier to ``command``. ``path`` replaces
    TRUSTED_PATH in tests only."""
    tier = policy_tier(policy)
    if tier is None:
        return ExecDecision(
            tier="unknown",
            error="exec: refused: the exec policy names an unknown tier; ask the squad owner to check the agent's exec settings",
        )
    if tier == TIER_LOW:
        return ExecDecision(tier=tier)

    if any(ch in CONTROL_CHARS for ch in command):
        return ExecDecision(
            tier=tier,
            error=(
                f"exec: refused: this agent's exec tier is {tier}, which runs one listed "
                "command at a time without a shell: no ; & | ` $ < > or newlines"
            ),
        )
    try:
        argv = shlex.split(command, posix=True)
    except ValueError as exc:
        return ExecDecision(tier=tier, error=f"exec: refused: cannot parse the command ({exc})")
    if not argv:
        return ExecDecision(tier=tier, error="exec: empty command")

    resolved: dict[str, str | None] = {}

    def real(word: str) -> str | None:
        if word not in resolved:
            resolved[word] = resolve_program(word, cwd, path)
        return resolved[word]

    def same_program(command_word: str, entry_word: str) -> bool:
        got = real(command_word)
        return got is not None and got == real(entry_word)

    for entry in policy_allowed(policy):
        if entry_matches(entry, argv, same_program):
            return ExecDecision(tier=tier, argv=argv, executable=real(argv[0]))

    if tier == TIER_HIGH:
        # The owner approves a program path, not its bytes: the path is
        # resolved again just before the approved command runs.
        executable = real(argv[0])
        if executable is None:
            return ExecDecision(
                tier=tier,
                error=(
                    f"exec: refused: {argv[0]!r} is not an executable program "
                    "(a bare name is looked up on the system PATH only)"
                ),
            )
        return ExecDecision(tier=tier, argv=argv, executable=executable, needs_approval=True)
    return ExecDecision(
        tier=tier,
        error=(
            "exec: refused: this command is not on the agent's allowed list "
            f"(exec tier {tier}); ask the squad owner to add it, or use a listed command"
        ),
    )
