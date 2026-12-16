"""ADR-0028 PR 2: exec tiers in the runtime (medium enforced, high fails closed)."""

from __future__ import annotations

import os
import pathlib
import shutil
import stat
import subprocess
import tempfile
import unittest
from unittest import mock

from skquad_runtime import builtin_tools as bt
from skquad_runtime import exec_tiers as et
from skquad_runtime import tool_events as te
from skquad_runtime.runtime import ToolCall

# The control plane's domain.ExecCommandMatches table
# (control-plane/internal/domain/exec_tiers_test.go), program words compared
# by name here.
PARITY_CASES = [
    ("go test", ["go", "test"], True),
    ("go test", ["go", "test", "./..."], False),
    ("go test", ["go"], False),
    ("go test *", ["go", "test"], True),
    ("go test *", ["go", "test", "./...", "-run", "X"], True),
    ("go test *", ["go", "vet"], False),
    ("go test *", ["go"], False),
    ("git *", ["git"], True),
    ("git *", ["git", "-c", "core.pager=sh", "log"], True),
    ("git status", ["git", "status", "--porcelain"], False),
    ("", [], False),
    ("npm test", [], False),
]


def _same_name(a: str, b: str) -> bool:
    return a == b


def _make_program(directory: pathlib.Path, name: str) -> pathlib.Path:
    directory.mkdir(parents=True, exist_ok=True)
    prog = directory / name
    prog.write_text("#!/bin/sh\necho \"$0 $*\"\n")
    prog.chmod(prog.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return prog


class MatcherTests(unittest.TestCase):
    def test_parity_with_control_plane(self):
        for entry, argv, want in PARITY_CASES:
            with self.subTest(entry=entry, argv=argv):
                self.assertEqual(et.entry_matches(entry, argv, _same_name), want)

    def test_bare_star_never_matches(self):
        # The control plane refuses "*" as an entry; the runtime never
        # treats it as "anything" either.
        self.assertFalse(et.entry_matches("*", ["rm", "-rf", "x"], _same_name))

    def test_program_compared_by_callback(self):
        self.assertFalse(et.entry_matches("git status", ["git", "status"], lambda a, b: False))


class DecideTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = pathlib.Path(tmp.name)
        self.bin = self.root / "trusted-bin"
        self.ws = self.root / "ws"
        self.ws.mkdir()
        self.git = _make_program(self.bin, "git")
        _make_program(self.bin, "go")
        self.path = str(self.bin)

    def decide(self, command, tier="medium", allowed=("git status", "go test *")):
        policy = {"tier": tier, "allowedCommands": list(allowed)}
        return et.decide(command, policy, str(self.ws), self.path)

    def test_low_and_missing_tier_keep_the_shell(self):
        for policy in ({}, {"tier": ""}, {"tier": "low", "allowedCommands": ["git status"]}):
            with self.subTest(policy=policy):
                d = et.decide("echo hi | wc -c", policy, str(self.ws), self.path)
                self.assertEqual((d.tier, d.argv, d.error), ("low", None, None))

    def test_unknown_tier_fails_closed(self):
        for tier in ("root", 3, ["medium"]):
            with self.subTest(tier=tier):
                d = et.decide("git status", {"tier": tier}, str(self.ws), self.path)
                self.assertEqual(d.tier, "unknown")
                self.assertIn("unknown tier", d.error)

    def test_medium_runs_a_listed_argv_resolved_on_the_trusted_path(self):
        d = self.decide("git status")
        self.assertIsNone(d.error)
        self.assertEqual(d.argv, ["git", "status"])
        self.assertEqual(d.executable, os.path.realpath(self.git))
        d = self.decide("go test ./... -run 'X Y'")
        self.assertEqual(d.argv, ["go", "test", "./...", "-run", "X Y"])

    def test_medium_refuses_unlisted(self):
        for command in ("git push", "git status --porcelain", "go vet", "rm -rf x"):
            with self.subTest(command=command):
                d = self.decide(command)
                self.assertIsNone(d.argv)
                self.assertIn("not on the agent's allowed list", d.error)

    def test_control_syntax_refused_even_when_quoted(self):
        for command in (
            "git status; rm -rf x", "git status && x", "git status || x", "git status | sh",
            "git status &", "git status `x`", "git status $(x)", "git status $HOME",
            "git status > out", "git status < in", "git status\nrm x", "git status\rrm x",
            "go test -run ';'",
        ):
            with self.subTest(command=command):
                d = self.decide(command)
                self.assertIsNone(d.argv)
                self.assertIn("without a shell", d.error)

    def test_unparseable_command_refused(self):
        d = self.decide("git status 'unterminated")
        self.assertIn("cannot parse", d.error)

    def test_shadowed_program_refused(self):
        # A ./git or /tmp/git the agent wrote never stands in for git.
        shadow = _make_program(self.ws, "git")
        for command in ("./git status", f"{shadow} status"):
            with self.subTest(command=command):
                self.assertIn("not on the agent's allowed list", self.decide(command).error)

    def test_agent_path_is_ignored(self):
        _make_program(self.ws / "evil-bin", "git")
        with mock.patch.dict(os.environ, {"PATH": str(self.ws / "evil-bin")}):
            d = self.decide("git status")
        self.assertEqual(d.executable, os.path.realpath(self.git))

    def test_explicit_path_and_symlink_to_the_same_program_match(self):
        link = self.root / "link-bin"
        link.mkdir()
        (link / "git").symlink_to(self.git)
        for command in (f"{self.git} status", f"{link / 'git'} status"):
            with self.subTest(command=command):
                d = self.decide(command)
                self.assertIsNone(d.error)
                self.assertEqual(d.executable, os.path.realpath(self.git))

    def test_program_missing_from_trusted_path_never_matches(self):
        d = self.decide("make test", allowed=("make test",))
        self.assertIn("not on the agent's allowed list", d.error)

    def test_high_runs_listed_and_sends_the_rest_for_approval(self):
        listed = self.decide("git status", tier="high")
        self.assertIsNone(listed.error)
        self.assertFalse(listed.needs_approval)
        d = self.decide("git push origin main", tier="high")
        self.assertIsNone(d.error)
        self.assertTrue(d.needs_approval)
        self.assertEqual(d.argv, ["git", "push", "origin", "main"])
        self.assertEqual(d.executable, os.path.realpath(self.git))

    def test_high_approval_still_needs_plain_words_and_a_real_program(self):
        self.assertIn("without a shell", self.decide("git push; id", tier="high").error)
        missing = self.decide("make test", tier="high")
        self.assertIn("not an executable program", missing.error)
        self.assertFalse(missing.needs_approval)
        # A path the agent wrote is sent as that path (the owner sees it).
        shadow = _make_program(self.ws, "build.sh")
        d = self.decide("./build.sh", tier="high")
        self.assertTrue(d.needs_approval)
        self.assertEqual(d.executable, os.path.realpath(shadow))

    def test_non_string_entries_are_ignored(self):
        d = et.decide("git status", {"tier": "medium", "allowedCommands": [7, None, "git status"]}, str(self.ws), self.path)
        self.assertIsNone(d.error)
        d = et.decide("git status", {"tier": "medium", "allowedCommands": "git status"}, str(self.ws), self.path)
        self.assertIsNotNone(d.error)


ECHO = shutil.which("echo", path=et.TRUSTED_PATH)


@unittest.skipUnless(ECHO, "needs echo on the trusted PATH")
class ExecToolTierTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.ws = pathlib.Path(tmp.name) / "ws"
        self.ctx = bt.BuiltinToolContext(workspace_dir=str(self.ws), control_plane_url="http://cp", agent_credential="c")

    def call(self, policy, command, **extra):
        tool = bt.ExecTool(policy, self.ctx)
        return tool.invoke(ToolCall(id="c1", name="exec", arguments={"command": command, **extra}), None)

    def test_medium_runs_without_a_shell(self):
        # Without a shell, '*' and '~' reach echo as written.
        result = self.call({"tier": "medium", "allowedCommands": ["echo *"]}, "echo '*' ~ x")
        self.assertTrue(result.ok, result.content)
        self.assertIn("* ~ x", result.content)
        audit = result.details["audit"]
        self.assertEqual((audit["tier"], audit["exit_code"]), ("medium", 0))

    def test_medium_refusal_never_starts_a_process(self):
        with mock.patch("skquad_runtime.builtin_tools.subprocess.run") as run, \
                mock.patch("skquad_runtime.builtin_tools.subprocess.Popen") as popen:
            result = self.call({"tier": "medium", "allowedCommands": ["echo *"]}, "echo hi; id")
            bg = self.call({"tier": "medium", "allowedCommands": ["echo *"]}, "id", background=True)
        run.assert_not_called()
        popen.assert_not_called()
        for r in (result, bg):
            self.assertFalse(r.ok)
            self.assertEqual((r.details["audit"]["tier"], r.details["audit"]["denied"]), ("medium", True))
        fields = te.fields_for("call", "exec", {"command": "id"}, bg)
        self.assertEqual((fields["tier"], fields["denied"]), ("medium", True))

    def test_low_still_uses_the_shell_and_reports_its_tier(self):
        completed = subprocess.CompletedProcess([], 0, stdout=b"3", stderr=b"")
        with mock.patch("skquad_runtime.builtin_tools.subprocess.run", return_value=completed) as run:
            result = self.call({}, "echo hi | wc -c")
        self.assertEqual(run.call_args.args[0], ["/bin/sh", "-c", "echo hi | wc -c"])
        self.assertIsNone(run.call_args.kwargs["executable"])
        self.assertEqual(result.details["audit"]["tier"], "low")

    def test_denylist_still_applies_to_listed_commands(self):
        result = self.call({"tier": "medium", "allowedCommands": ["echo *"], "deniedPatterns": [r"\bforbidden\b"]}, "echo forbidden")
        self.assertFalse(result.ok)
        self.assertIn("denied by policy", result.content)

    def test_background_runs_the_argv_without_a_shell(self):
        result = self.call({"tier": "medium", "allowedCommands": ["echo *"]}, "echo '$HOME'x", background=True, yieldMs=5000)
        self.assertFalse(result.ok)  # '$' is control syntax, background too
        self.assertIn("without a shell", result.content)
        with mock.patch("skquad_runtime.builtin_tools.subprocess.Popen", wraps=subprocess.Popen) as popen:
            result = self.call({"tier": "medium", "allowedCommands": ["echo *"]}, "echo bg-ok", background=True, yieldMs=5000)
        self.assertTrue(result.ok, result.content)
        self.assertEqual(popen.call_args.args[0], ["echo", "bg-ok"])
        self.assertEqual(popen.call_args.kwargs["executable"], os.path.realpath(ECHO))
        self.assertIn("bg-ok", result.content)  # finished inside yieldMs


if __name__ == "__main__":
    unittest.main()
