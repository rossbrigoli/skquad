"""S-T6 (2026-11-04): unit tests for the agent git credential helper."""

from __future__ import annotations

import io
import unittest
from unittest import mock

from skquad_runtime import git_credential as gc


def _env(tmp_path=None, **overrides):
    env = {
        "SKQUAD_AGENT_ID": "agent-abc",
        "SKQUAD_TOOL_GATEWAY_URL": (
            "http://skquad-tool-gateway.skquad-system.svc.cluster.local:8080"
        ),
        "SKQUAD_AGENT_CREDENTIAL_PATH": str(_cred_file(tmp_path)),
    }
    env.update(overrides)
    return env


def _cred_file(tmp_path=None):
    import tempfile
    import os

    fd, path = tempfile.mkstemp(prefix="cred-")
    with os.fdopen(fd, "w") as fh:
        fh.write("s3cret-agent-cred\n")
    return path


class GatewayHostTests(unittest.TestCase):
    def test_host_with_port(self):
        self.assertEqual(
            gc.gateway_host({"SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal:8080"}),
            "gw.internal:8080",
        )

    def test_host_without_port(self):
        self.assertEqual(gc.gateway_host({"SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal"}), "gw.internal")

    def test_https_default_port_not_included(self):
        self.assertEqual(
            gc.gateway_host({"SKQUAD_TOOL_GATEWAY_URL": "https://gw.internal:443"}), "gw.internal:443"
        )

    def test_unset(self):
        self.assertEqual(gc.gateway_host({}), "")

    def test_bogus_url(self):
        self.assertEqual(gc.gateway_host({"SKQUAD_TOOL_GATEWAY_URL": "not a url"}), "")


class CredentialForTests(unittest.TestCase):
    def test_gateway_host_gets_agent_identity(self):
        import tempfile
        import os

        fd, cred = tempfile.mkstemp(prefix="cred-")
        with os.fdopen(fd, "w") as fh:
            fh.write("tok123\n")
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal:8080",
            "SKQUAD_AGENT_CREDENTIAL_PATH": cred,
        }
        pair = gc.credential_for({"host": "gw.internal:8080", "protocol": "http"}, env)
        self.assertEqual(pair, ("agent-abc", "tok123"))
        os.unlink(cred)

    def test_other_host_never_answered(self):
        import tempfile
        import os

        fd, cred = tempfile.mkstemp(prefix="cred-")
        with os.fdopen(fd, "w") as fh:
            fh.write("tok123")
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal:8080",
            "SKQUAD_AGENT_CREDENTIAL_PATH": cred,
        }
        for host in ("github.com", "gw.internal.evil", "gw.internal:9090", "npmjs.org"):
            self.assertIsNone(gc.credential_for({"host": host}, env), host)
        os.unlink(cred)

    def test_default_port_normalization(self):
        import tempfile
        import os

        fd, cred = tempfile.mkstemp(prefix="cred-")
        with os.fdopen(fd, "w") as fh:
            fh.write("tok123")
        env = {
            "SKQUAD_AGENT_ID": "a",
            "SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal:80",
            "SKQUAD_AGENT_CREDENTIAL_PATH": cred,
        }
        self.assertEqual(gc.credential_for({"host": "gw.internal"}, env), ("a", "tok123"))
        os.unlink(cred)

    def test_missing_agent_id_silent(self):
        env = _env(SKQUAD_AGENT_ID="")
        self.assertIsNone(gc.credential_for({"host": "gw.internal:8080"}, env))

    def test_missing_credential_file_silent(self):
        env = _env(SKQUAD_AGENT_CREDENTIAL_PATH="/nonexistent/cred")
        self.assertIsNone(gc.credential_for({"host": "gw.internal:8080"}, env))

    def test_empty_credential_silent(self):
        import tempfile
        import os

        fd, cred = tempfile.mkstemp(prefix="cred-")
        os.close(fd)
        env = _env(SKQUAD_AGENT_CREDENTIAL_PATH=cred)
        self.assertIsNone(gc.credential_for({"host": "gw.internal:8080"}, env))
        os.unlink(cred)


class RealPodShapeTests(unittest.TestCase):
    """S-329: regressions for the two bugs that made plain `git clone`
    fail in live pods — git's separate `port=` field was ignored (the
    gateway runs on :8080) and the credential mount is a DIRECTORY
    (Secret keys as files), not a plain file."""

    GW = "http://skquad-tool-gateway.skquad-system.svc.cluster.local:8080"

    def _dir_mount(self, key="token"):
        import tempfile
        import os

        d = tempfile.mkdtemp(prefix="credmount-")
        with open(os.path.join(d, key), "w") as fh:
            fh.write("tok123\n")
        return d

    def test_separate_port_field_matches(self):
        # Exactly what git sends for http://gw...:8080/path — host and
        # port arrive as separate lines; port has no default to omit to.
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": self.GW,
            "SKQUAD_AGENT_CREDENTIAL_PATH": self._dir_mount(),
        }
        out = io.StringIO()
        rc = gc.main(
            ["get"],
            stdin=io.StringIO(
                "protocol=http\n"
                "host=skquad-tool-gateway.skquad-system.svc.cluster.local\n"
                "port=8080\n"
                "path=/git/r/x.git\n"
            ),
            environ=env,
            stdout=out,
        )
        self.assertEqual(rc, 0)
        self.assertEqual(out.getvalue(), "username=agent-abc\npassword=tok123\n")

    def test_wrong_port_field_rejected(self):
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": self.GW,
            "SKQUAD_AGENT_CREDENTIAL_PATH": self._dir_mount(),
        }
        out = io.StringIO()
        gc.main(
            ["get"],
            stdin=io.StringIO("protocol=http\nhost=skquad-tool-gateway.skquad-system.svc.cluster.local\nport=9090\n"),
            environ=env,
            stdout=out,
        )
        self.assertEqual(out.getvalue(), "")

    def test_directory_mount_reads_token_key(self):
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": self.GW,
            "SKQUAD_AGENT_CREDENTIAL_PATH": self._dir_mount("token"),
        }
        self.assertEqual(
            gc.credential_for(
                {"protocol": "http",
                 "host": "skquad-tool-gateway.skquad-system.svc.cluster.local",
                 "port": "8080"},
                env,
            ),
            ("agent-abc", "tok123"),
        )

    def test_directory_mount_alternate_key(self):
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": self.GW,
            "SKQUAD_AGENT_CREDENTIAL_PATH": self._dir_mount("credential"),
        }
        self.assertEqual(
            gc.read_credential(env["SKQUAD_AGENT_CREDENTIAL_PATH"]), "tok123"
        )

    def test_directory_mount_without_known_key_silent(self):
        import tempfile
        import os

        d = tempfile.mkdtemp(prefix="credmount-empty-")
        with open(os.path.join(d, "unrelated"), "w") as fh:
            fh.write("x")
        self.assertIsNone(gc.read_credential(d))


class MainTests(unittest.TestCase):
    def test_get_emits_pair(self):
        import tempfile
        import os

        fd, cred = tempfile.mkstemp(prefix="cred-")
        with os.fdopen(fd, "w") as fh:
            fh.write("tok123")
        env = {
            "SKQUAD_AGENT_ID": "agent-abc",
            "SKQUAD_TOOL_GATEWAY_URL": "http://gw.internal:8080",
            "SKQUAD_AGENT_CREDENTIAL_PATH": cred,
        }
        out = io.StringIO()
        rc = gc.main(
            ["get"],
            stdin=io.StringIO("protocol=http\nhost=gw.internal:8080\npath=/git/r/x.git\n"),
            environ=env,
            stdout=out,
        )
        self.assertEqual(rc, 0)
        self.assertEqual(out.getvalue(), "username=agent-abc\npassword=tok123\n")
        # Regression (0.1.360): the shipped helper wrote a literal masked
        # placeholder instead of the credential, and this assertion was
        # corrupted identically, so the suite stayed green while every
        # real git-over-gateway auth 401ed. Guard the real value AND
        # the absence of any mask placeholder.
        self.assertNotIn("***", out.getvalue())
        os.unlink(cred)

    def test_store_is_noop(self):
        out = io.StringIO()
        rc = gc.main(["store"], stdin=io.StringIO("host=gw.internal:8080\n"), environ=_env(), stdout=out)
        self.assertEqual(rc, 0)
        self.assertEqual(out.getvalue(), "")

    def test_no_args_is_noop(self):
        out = io.StringIO()
        rc = gc.main([], stdin=io.StringIO(""), environ=_env(), stdout=out)
        self.assertEqual(rc, 0)
        self.assertEqual(out.getvalue(), "")

    def test_non_gateway_host_silent(self):
        out = io.StringIO()
        rc = gc.main(["get"], stdin=io.StringIO("host=github.com\n"), environ=_env(), stdout=out)
        self.assertEqual(rc, 0)
        self.assertEqual(out.getvalue(), "")


if __name__ == "__main__":  # pragma: no cover
    unittest.main()
