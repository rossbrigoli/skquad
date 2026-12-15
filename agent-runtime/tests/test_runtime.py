import json
import os
from dataclasses import replace
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

from skquad_runtime import runtime as rt
from skquad_runtime.runtime import (
    ControlPlaneClient,
    DefaultMessageHandler,
    LLMMessageHandler,
    LiteLLMTaskHandler,
    MessageResult,
    RuntimeMemory,
    RuntimeMessage,
    RuntimeResource,
    RuntimeState,
    RuntimeTask,
    RuntimeTaskContext,
    TaskResult,
    ToolResult,
    bootstrap_status,
    create_app,
    load_bootstrap_config,
    load_runtime_plugins,
    poll_once,
    run_inbox_once,
    run_task_loop,
    read_secret_value,
    run_task_once,
    runtime_metrics_text,
    usage_prompt_tokens,
)

# S-147 (WP6): the legacy env prompt path is gone and the composed-prompt
# fetch is mandatory. This suite fakes the control-plane client but not the
# prompt HTTP layer, so stub the fetcher with a fixed composed prompt for
# every test here. WP3/WP5 tests restore the real implementation (see
# _REAL_FETCHER_INSTANCE) to drive their own forced openers.
import skquad_runtime.runtime as _rt_module  # noqa: E402
from skquad_runtime.prompt_fetch import PromptSource as _PromptSource  # noqa: E402


class _StubPromptFetcher:
    def fetch(self):
        return _PromptSource(
            "ok",
            '<skquad_platform trust="platform">stub composed prompt</skquad_platform>',
            "0" * 64,
        )


_stub_prompt_fetcher = _StubPromptFetcher()
# Guard: this module can be imported twice under discover (as
# ``tests.test_runtime`` via test_journal AND top-level ``test_runtime``).
# Without the guard the second import would capture the stub as the
# "real" implementation and WP3/WP5 restores would break.
if not hasattr(_rt_module.PromptedRuntime, "_REAL_FETCHER_INSTANCE"):
    _rt_module.PromptedRuntime._REAL_FETCHER_INSTANCE = _rt_module.PromptedRuntime._fetcher_instance


def _stubbed_fetcher_instance(self):
    # Respect an explicitly injected fetcher (WP3-style tests); stub only
    # the from_runtime path that would hit the real HTTP layer.
    explicit = getattr(self, "_fetcher", None)
    if explicit is not None:
        return explicit
    return _stub_prompt_fetcher


_rt_module.PromptedRuntime._fetcher_instance = _stubbed_fetcher_instance

# BT-RUNTIME: CI runs ``unittest discover``, which does NOT load pytest's
# conftest.py. Legacy tests must default the builtin-tools kill switch off
# here too, or fetch-at-wake (production default: enabled) would try to
# reach a control plane these tests do not have. test_builtin_tools.py
# (pytest-only) opts in explicitly.
os.environ.setdefault("SKQUAD_BUILTIN_TOOLS_ENABLED", "false")


class RuntimeBootstrapTest(unittest.TestCase):
    def test_load_bootstrap_config_from_environment(self):
        config = load_bootstrap_config(
            {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_AGENT_ROLE": "coder",
                "SKQUAD_DEFAULT_MODEL": "openai/gpt-4o-mini",
                "SKQUAD_IDLE_TIMEOUT": "300s",
                "SKQUAD_CREDENTIALS_DIR": "/tmp/credentials",
                "SKQUAD_AGENT_CREDENTIAL_PATH": "/tmp/credentials/agent",
                "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": "/tmp/credentials/gateway",
                "SKQUAD_CONTROL_PLANE_URL": "http://api",
                "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                "SKQUAD_TASK_POLL_INTERVAL_SECONDS": "7.5",
                "SKQUAD_INBOX_POLL_INTERVAL_SECONDS": "2.5",
                "SKQUAD_INBOX_BATCH_SIZE": "3",
                "SKQUAD_TASK_TIMEOUT_SECONDS": "12.5",
                "SKQUAD_MAX_LLM_STEPS": "4",
                "SKQUAD_TASK_SUMMARY_MAX_CHARS": "80",
            }
        )

        self.assertEqual(config.agent_id, "agent-1")
        self.assertEqual(config.squad_id, "squad-1")
        self.assertEqual(config.role, "coder")
        self.assertEqual(config.default_model, "openai/gpt-4o-mini")
        self.assertEqual(config.plugin_modules, ())
        self.assertEqual(config.enabled_plugins, ())
        self.assertEqual(config.task_poll_interval_seconds, 7.5)
        self.assertEqual(config.inbox_poll_interval_seconds, 2.5)
        self.assertEqual(config.inbox_batch_size, 3)
        self.assertEqual(config.task_timeout_seconds, 12.5)
        self.assertEqual(config.max_llm_steps, 4)
        self.assertEqual(config.task_summary_max_chars, 80)
        self.assertEqual(config.agent_credential_path, Path("/tmp/credentials/agent"))
        self.assertEqual(config.virtual_key_path, Path("/tmp/credentials/gateway"))
        self.assertTrue(config.task_loop_enabled)

    def test_read_secret_value_prefers_known_keys(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret_dir = Path(tmp)
            (secret_dir / "other").write_text("other-value", encoding="utf-8")
            (secret_dir / "token").write_text("token-value\n", encoding="utf-8")

            self.assertEqual(read_secret_value(secret_dir), "token-value")

    def test_readyz_reports_missing_required_config(self):
        try:
            from fastapi.testclient import TestClient
        except ModuleNotFoundError:
            self.skipTest("fastapi is not installed")

        client = TestClient(create_app(load_bootstrap_config({})))

        response = client.get("/readyz")

        self.assertEqual(response.status_code, 503)
        self.assertEqual(
            response.json()["missing_required"],
                [
                    "SKQUAD_AGENT_ID",
                    "SKQUAD_SQUAD_ID",
                    "SKQUAD_DEFAULT_MODEL",
                    "SKQUAD_CONTROL_PLANE_URL",
                    "SKQUAD_LLM_GATEWAY_URL",
            ],
        )

    def test_status_and_metrics_expose_runtime_state(self):
        try:
            from fastapi.testclient import TestClient
        except ModuleNotFoundError:
            self.skipTest("fastapi is not installed")

        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            state = RuntimeState()
            state.task_claimed(fake_task("task-1"))
            state.task_finished("task-1", "done", 1.25)
            client = TestClient(create_app(config, state))

            status_response = client.get("/status")
            metrics_response = client.get("/metrics")

            self.assertEqual(status_response.status_code, 200)
            self.assertEqual(status_response.json()["runtime"]["tasks_claimed"], 1)
            self.assertIn("skquad_agent_tasks_claimed_total", metrics_response.text)
            self.assertIn('agent="agent-1"', metrics_response.text)

    def test_bootstrap_status_ready_with_required_task_loop_config_and_secrets(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential_dir = Path(tmp) / "agent"
            credential_dir.mkdir()
            (credential_dir / "token").write_text("agent-token", encoding="utf-8")
            virtual_key_dir = Path(tmp) / "llm-gateway"
            virtual_key_dir.mkdir()
            (virtual_key_dir / "token").write_text("gateway-token", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential_dir),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key_dir),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                }
            )

            status = bootstrap_status(config)

            self.assertTrue(status.ready)
            self.assertTrue(status.credential_loaded)
            self.assertTrue(status.virtual_key_loaded)
            self.assertTrue(status.task_loop_enabled)

    def test_bootstrap_status_not_ready_without_task_loop_virtual_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("agent-token", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(Path(tmp) / "missing-gateway"),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                }
            )

            status = bootstrap_status(config)

            self.assertFalse(status.ready)
            self.assertTrue(status.credential_loaded)
            self.assertFalse(status.virtual_key_loaded)

    def test_bootstrap_status_ready_without_virtual_key_when_task_loop_disabled(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("agent-token", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                }
            )

            status = bootstrap_status(config)

            self.assertTrue(status.ready)
            self.assertTrue(status.credential_loaded)
            self.assertFalse(status.virtual_key_loaded)
            self.assertFalse(status.task_loop_enabled)

    def test_control_plane_client_sends_agent_auth_headers(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(200, b'{"id":"task-1","squad_id":"squad-1","title":"T","description":"","status":"in-progress","assignee_agent_id":"agent-1"}')

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)

        task = client.claim_task()

        self.assertEqual(task.id, "task-1")
        self.assertEqual(calls[0].full_url, "http://control-plane/api/v1/agents/me/tasks/claim")
        self.assertEqual(calls[0].headers["Authorization"], "Bearer credential")
        self.assertEqual(calls[0].headers["X-skquad-agent-id"], "agent-1")
        self.assertTrue(calls[0].headers["X-skquad-worker-id"].startswith("agent-1:"))

    def test_control_plane_client_claim_handles_no_content(self):
        client = ControlPlaneClient(
            "http://control-plane",
            "agent-1",
            "credential",
            opener=lambda _req: FakeResponse(204, b""),
        )

        self.assertIsNone(client.claim_task())

    def test_control_plane_client_claim_sends_started_at(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(204, b"")

        client = ControlPlaneClient(
            "http://control-plane",
            "agent-1",
            "credential",
            opener=opener,
            started_at="2026-09-22T10:00:00+00:00",
        )
        client.claim_task()

        body = json.loads(calls[0].data.decode("utf-8"))
        self.assertEqual(body["started_at"], "2026-09-22T10:00:00+00:00")

    def test_control_plane_client_claim_defaults_to_process_start(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(204, b"")

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)
        client.claim_task()

        body = json.loads(calls[0].data.decode("utf-8"))
        # Default is the module-import (container-start) timestamp, ISO-8601.
        parsed = datetime.fromisoformat(body["started_at"])
        self.assertIsNotNone(parsed.tzinfo)
        self.assertLessEqual(abs((datetime.now(timezone.utc) - parsed).total_seconds()), 300)

    def test_claim_sends_wake_segments_on_first_claim_only(self):
        # S-454: the first task-delivering claim of a wake window carries the
        # segments; later claims send only started_at (window consumed).
        calls = []
        task_payload = json.dumps({"id": "task-1", "squad_id": "squad-1", "status": "in_progress"}).encode("utf-8")

        def opener(req):
            calls.append(req)
            return FakeResponse(200, task_payload)

        client = ControlPlaneClient(
            "http://control-plane",
            "agent-1",
            "credential",
            opener=opener,
            started_at="2026-09-22T10:00:00+00:00",
        )
        client.wake_boot_ms = 120.0
        client.note_inbox_run(1500.0)
        client.note_inbox_run(2500.0)

        task = client.claim_task()

        self.assertEqual(task.id, "task-1")
        body = json.loads(calls[0].data.decode("utf-8"))
        self.assertEqual(body["boot_ms"], 120.0)
        self.assertEqual(body["inbox_ms"], 4000.0)
        self.assertEqual(body["inbox_runs"], 2)
        # Window consumed: the next claim carries no segments again.
        client.note_inbox_run(999.0)
        client.claim_task()
        second = json.loads(calls[1].data.decode("utf-8"))
        self.assertNotIn("boot_ms", second)
        self.assertNotIn("inbox_ms", second)
        self.assertNotIn("inbox_runs", second)

    def test_claim_without_segments_sends_only_started_at(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(204, b"")

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)
        client.claim_task()

        body = json.loads(calls[0].data.decode("utf-8"))
        self.assertNotIn("boot_ms", body)
        self.assertNotIn("inbox_ms", body)
        self.assertNotIn("inbox_runs", body)

    def test_list_endpoints_tolerate_null_payload(self):
        # Control-plane returns JSON null when there are no rows; the client
        # must yield [] rather than crashing the task loop (inbox runs before
        # task-claim, so a crash here blocks all claims).
        for method in ("list_messages", "list_message_history", "list_tasks", "list_resources"):
            client = ControlPlaneClient(
                "http://control-plane",
                "agent-1",
                "credential",
                opener=lambda _req: FakeResponse(200, b"null"),
            )
            self.assertEqual(getattr(client, method)(), [], method)

    def test_control_plane_client_sends_task_execution_fence(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(
                200,
                b'{"id":"task-1","squad_id":"squad-1","title":"T","description":"",'
                b'"status":"done","assignee_agent_id":"agent-1"}',
            )

        client = ControlPlaneClient(
            "http://control-plane",
            "agent-1",
            "credential",
            opener=opener,
            worker_id="worker-1",
        )

        task = fake_task("task-1")
        client.heartbeat("busy", task)
        client.complete_task(task, "done", summary="finished", persist_memory=True)

        heartbeat_body = json.loads(calls[0].data.decode("utf-8"))
        complete_body = json.loads(calls[1].data.decode("utf-8"))
        self.assertEqual(calls[0].headers["X-skquad-worker-id"], "worker-1")
        self.assertEqual(heartbeat_body["execution_id"], "exec-task-1")
        self.assertEqual(heartbeat_body["fencing_token"], "fence-task-1")
        self.assertEqual(complete_body["execution_id"], "exec-task-1")
        self.assertEqual(complete_body["fencing_token"], "fence-task-1")
        self.assertEqual(complete_body["summary"], "finished")

    def test_control_plane_client_lists_runtime_resources(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(
                200,
                b'[{"resource_type":"tool","resource_id":"tool-1","name":"echo",'
                b'"description":"Echo messages","endpoint":"plugin://echo",'
                b'"manifest":{"package_ref":"builtin://echo"}}]',
            )

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)

        resources = client.list_resources()

        self.assertEqual(resources[0].resource_type, "tool")
        self.assertEqual(resources[0].manifest["package_ref"], "builtin://echo")
        self.assertEqual(calls[0].full_url, "http://control-plane/api/v1/agents/me/resources")

    def test_control_plane_client_reads_task_context(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(
                200,
                b'{"task":{"id":"task-1","squad_id":"squad-1","title":"T",'
                b'"description":"D","status":"in-progress","assignee_agent_id":"agent-1"},'
                b'"resources":[],"memory":[{"id":"mem-1","agent_id":"agent-1",'
                b'"squad_id":"squad-1","content":"remember this","source_task_id":"task-0",'
                b'"trust_level":"raw_model_output","provenance":"task_completion",'
                b'"review_status":"pending_review","metadata":{"kind":"task_completion"}}],'
                b'"limits":{"memory_limit":10,"memory_embeddings_enabled":0}}',
            )

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)

        context = client.task_context("task-1")

        self.assertEqual(context.task.id, "task-1")
        self.assertEqual(context.memory[0].content, "remember this")
        self.assertEqual(context.memory[0].trust_level, "raw_model_output")
        self.assertEqual(context.limits["memory_embeddings_enabled"], 0)
        self.assertEqual(calls[0].full_url, "http://control-plane/api/v1/agents/me/tasks/task-1/context")

    def test_control_plane_client_lists_acks_and_fails_messages(self):
        calls = []

        def opener(req):
            calls.append(req)
            if req.full_url.endswith("/fail"):
                body = json.loads(req.data.decode("utf-8"))
                self.assertEqual(body["reason"], "unsupported")
                return FakeResponse(
                    200,
                    b'{"id":"message-1","from_type":"agent","from_id":"agent-0",'
                    b'"to_agent_id":"agent-1","squad_id":"squad-1","type":"ping",'
                    b'"payload":{},"status":"pending","correlation_id":"","attempts":1,'
                    b'"max_attempts":3,"next_retry_at":"2026-08-28T02:00:30Z"}',
                )
            if req.full_url.endswith("/ack"):
                return FakeResponse(
                    200,
                    b'{"id":"message-1","from_type":"agent","from_id":"agent-0",'
                    b'"to_agent_id":"agent-1","squad_id":"squad-1","type":"ping",'
                    b'"payload":{},"status":"delivered","correlation_id":""}',
                )
            return FakeResponse(
                200,
                b'[{"id":"message-1","from_type":"agent","from_id":"agent-0",'
                b'"to_agent_id":"agent-1","squad_id":"squad-1","type":"ping",'
                b'"payload":{"message":"wake up"},"status":"pending","correlation_id":""}]',
            )

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)

        messages = client.list_messages()
        acked = client.ack_message("message-1")
        failed = client.fail_message("message-1", "unsupported")

        self.assertEqual(messages[0].message_type, "ping")
        self.assertEqual(messages[0].payload["message"], "wake up")
        self.assertEqual(acked.status, "delivered")
        self.assertEqual(failed.attempts, 1)
        self.assertEqual(calls[0].full_url, "http://control-plane/api/v1/agents/me/messages")
        self.assertEqual(calls[1].full_url, "http://control-plane/api/v1/agents/me/messages/message-1/ack")
        self.assertEqual(calls[2].full_url, "http://control-plane/api/v1/agents/me/messages/message-1/fail")

    def test_control_plane_client_waits_for_work(self):
        calls = []

        def opener(req):
            calls.append(req)
            return FakeResponse(200, b'{"work_available":true}')

        client = ControlPlaneClient("http://control-plane", "agent-1", "credential", opener=opener)

        available = client.wait_for_work(12.5)

        self.assertTrue(available)
        self.assertEqual(
            calls[0].full_url,
            "http://control-plane/api/v1/agents/me/work/wait?timeout_seconds=12.5",
        )

    def test_poll_once_reports_idle_without_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                }
            )
            client = FakeControlPlaneClient(claimed_task=None)

            task = poll_once(config, client)

            self.assertIsNone(task)
            self.assertEqual(client.heartbeats, ["idle"])

    def test_poll_once_reports_busy_with_claimed_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                }
            )
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))

            task = poll_once(config, client)

            self.assertEqual(task.id, "task-1")
            self.assertEqual(client.heartbeats, ["busy"])

    def test_run_task_once_completes_successful_handler_result(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            handler = StaticTaskHandler(TaskResult(status="done"))

            task = run_task_once(config, handler, client)

            self.assertEqual(task.id, "task-1")
            self.assertEqual(client.completed, [("task-1", "done")])
            # S-182: empty handler summaries are replaced with an explicit
            # placeholder instead of completing with nothing.
            self.assertEqual(len(client.completion_summaries), 1)
            self.assertIn("no summary text was produced", client.completion_summaries[0])
            self.assertEqual(client.blocked, [])
            self.assertEqual(client.heartbeats, ["busy", "idle"])

    def test_run_task_once_creates_durable_task_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = replace(ready_config(tmp), workspace_base=str(Path(tmp) / "pvc"))
            client = FakeControlPlaneClient(claimed_task=fake_task("task-42"))
            handler = StaticTaskHandler(TaskResult(status="done"))
            with mock.patch.dict(os.environ, {}, clear=False):
                os.environ.pop("SKQUAD_TASK_DIR", None)
                run_task_once(config, handler, client)
                self.assertEqual(
                    os.environ.get("SKQUAD_TASK_DIR"),
                    str(Path(tmp) / "pvc" / "tasks" / "task-42"),
                )
            self.assertTrue((Path(tmp) / "pvc" / "tasks" / "task-42").is_dir())
            self.assertTrue((Path(tmp) / "pvc" / "scratch").is_dir())

    def test_run_task_once_skips_task_dir_when_workspace_disabled(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = replace(
                ready_config(tmp),
                workspace_base=str(Path(tmp) / "pvc"),
                workspace_enabled=False,
            )
            client = FakeControlPlaneClient(claimed_task=fake_task("task-43"))
            handler = StaticTaskHandler(TaskResult(status="done"))
            with mock.patch.dict(os.environ, {}, clear=False):
                os.environ.pop("SKQUAD_TASK_DIR", None)
                run_task_once(config, handler, client)
                self.assertIsNone(os.environ.get("SKQUAD_TASK_DIR"))
            self.assertFalse((Path(tmp) / "pvc").exists())

    def test_run_task_once_updates_runtime_state(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            state = RuntimeState()

            run_task_once(
                config,
                StaticTaskHandler(TaskResult(status="done", summary="ok")),
                client,
                state=state,
            )

            snapshot = state.snapshot()
            self.assertEqual(snapshot.tasks_claimed, 1)
            self.assertEqual(snapshot.tasks_completed, 1)
            self.assertEqual(snapshot.tasks_blocked, 0)
            self.assertEqual(snapshot.last_task_id, "task-1")
            self.assertEqual(snapshot.last_task_status, "done")
            self.assertEqual(snapshot.active_task_id, "")

    def test_run_task_once_persists_handler_summary_as_memory(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            handler = StaticTaskHandler(TaskResult(status="done", summary="Ship it."))

            task = run_task_once(config, handler, client)

            self.assertEqual(task.id, "task-1")
            self.assertEqual(client.completed, [("task-1", "done")])
            self.assertEqual(client.completion_summaries, ["Ship it."])
            self.assertEqual(client.persist_memory, [True])

    def test_run_task_once_trims_oversized_summary(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_TASK_SUMMARY_MAX_CHARS": "10",
                }
            )
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))

            run_task_once(
                config,
                StaticTaskHandler(TaskResult(status="done", summary="abcdefghijklmnopqrstuvwxyz")),
                client,
            )

            self.assertEqual(client.completion_summaries, ["abcdefghij\n[truncated]"])

    def test_run_task_once_replaces_empty_summary_with_placeholder(self):
        # S-182: an empty handler summary used to leave nothing anywhere.
        # It must be replaced with an explicit placeholder so the task
        # row, thread, and inbox all surface that the agent said nothing.
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))

            run_task_once(
                config,
                StaticTaskHandler(TaskResult(status="done", summary="   ")),
                client,
            )

            self.assertEqual(len(client.completion_summaries), 1)
            summary = client.completion_summaries[0]
            self.assertIn("no summary text was produced", summary)
            self.assertIn("done", summary)
            self.assertTrue(summary.strip())

    def test_run_task_once_blocks_when_handler_times_out(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_TASK_TIMEOUT_SECONDS": "0.01",
                }
            )
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            state = RuntimeState()

            task = run_task_once(config, SleepingTaskHandler(0.05), client, state=state)

            self.assertEqual(task.status, "blocked")
            self.assertEqual(client.blocked, ["task-1"])
            self.assertEqual(state.snapshot().task_timeouts, 1)

    def test_run_task_once_keeps_lease_alive_during_long_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_HEARTBEAT_INTERVAL_SECONDS": "0.05",
                }
            )
            client = TimestampedHeartbeatClient(claimed_task=fake_task("task-1"))

            run_task_once(config, SleepingTaskHandler(0.3), client)

            # Claim-time heartbeat plus at least one in-flight tick, then the
            # terminal idle heartbeat.
            self.assertGreaterEqual(len(client.heartbeats), 3)
            self.assertTrue(all(status == "busy" for status, _ in client.heartbeats[:-1]))
            self.assertEqual(client.heartbeats[-1][0], "idle")

    def test_run_task_once_stops_lease_heartbeat_on_all_exit_paths(self):
        handlers = (
            StaticTaskHandler(TaskResult(status="done", summary="ok")),
            SleepingTaskHandler(0.05),  # timeout path (0.01s timeout)
            RaisingTaskHandler(),
        )
        for handler in handlers:
            with self.subTest(handler=type(handler).__name__):
                with tempfile.TemporaryDirectory() as tmp:
                    credential = Path(tmp) / "agent"
                    credential.write_text("credential", encoding="utf-8")
                    config = load_bootstrap_config(
                        {
                            "SKQUAD_AGENT_ID": "agent-1",
                            "SKQUAD_SQUAD_ID": "squad-1",
                            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                            "SKQUAD_TASK_LOOP_ENABLED": "false",
                            "SKQUAD_TASK_TIMEOUT_SECONDS": "0.01",
                            "SKQUAD_HEARTBEAT_INTERVAL_SECONDS": "0.05",
                        }
                    )
                    client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))

                    run_task_once(config, handler, client)

                    alive = [
                        t.name
                        for t in threading.enumerate()
                        if t.name == "skquad-lease-heartbeat"
                    ]
                    self.assertEqual(alive, [])

    def test_run_task_once_survives_lease_heartbeat_failures(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_HEARTBEAT_INTERVAL_SECONDS": "0.05",
                }
            )
            client = FailingTickHeartbeatClient(claimed_task=fake_task("task-1"))

            task = run_task_once(config, SleepingTaskHandler(0.15), client)

            self.assertEqual(task.status, "done")
            self.assertEqual(client.completed, [("task-1", "done")])
            self.assertGreaterEqual(client.failed_ticks, 1)

    def test_load_bootstrap_config_heartbeat_interval_default_and_override(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            base = {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                "SKQUAD_TASK_LOOP_ENABLED": "false",
            }
            default_config = load_bootstrap_config(base)
            override_config = load_bootstrap_config(
                {**base, "SKQUAD_HEARTBEAT_INTERVAL_SECONDS": "7.5"}
            )

            self.assertEqual(default_config.heartbeat_interval_seconds, 40.0)
            self.assertEqual(override_config.heartbeat_interval_seconds, 7.5)

    def test_run_inbox_once_acks_successful_messages(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(
                claimed_task=None,
                messages=[fake_message("message-1", "ping"), fake_message("message-2", "reply")],
            )

            result = run_inbox_once(config, SuccessfulMessageHandler(), client, max_messages=1)

            self.assertEqual(result.fetched, 2)
            self.assertEqual(result.processed, 1)
            self.assertEqual(result.failed, 0)
            self.assertEqual(client.acked_messages, ["message-1"])
            self.assertEqual(client.heartbeats, ["busy", "idle"])

    def test_run_inbox_once_notes_message_runs_on_the_wake_window(self):
        # S-454: runs that had messages accumulate on the client (the claim
        # delay confounder); empty runs do not.
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)

            class NotingClient(FakeControlPlaneClient):
                def __init__(self, **kwargs):
                    super().__init__(**kwargs)
                    self.notes = []

                def note_inbox_run(self, elapsed_ms):
                    self.notes.append(elapsed_ms)

            busy = NotingClient(
                claimed_task=None,
                messages=[fake_message("message-1", "ping")],
            )
            run_inbox_once(config, SuccessfulMessageHandler(), busy, max_messages=1)
            self.assertEqual(len(busy.notes), 1)
            self.assertGreaterEqual(busy.notes[0], 0.0)

            quiet = NotingClient(claimed_task=None, messages=[])
            run_inbox_once(config, SuccessfulMessageHandler(), quiet)
            self.assertEqual(quiet.notes, [])

    def test_run_inbox_once_updates_runtime_state(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(
                claimed_task=None,
                messages=[fake_message("message-1", "ping"), fake_message("message-2", "handoff")],
            )
            state = RuntimeState()

            run_inbox_once(config, DefaultMessageHandler(), client, state=state)

            snapshot = state.snapshot()
            self.assertEqual(snapshot.inbox_fetched, 2)
            self.assertEqual(snapshot.inbox_processed, 1)
            self.assertEqual(snapshot.inbox_failed, 1)

    def test_run_inbox_once_reports_failed_messages_for_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(
                claimed_task=None,
                messages=[fake_message("message-1", "handoff")],
            )

            result = run_inbox_once(config, DefaultMessageHandler(), client)

            self.assertEqual(result.processed, 0)
            self.assertEqual(result.failed, 1)
            self.assertEqual(client.acked_messages, [])
            self.assertEqual(client.failed_messages, [("message-1", "message type 'handoff' requires a specialized handler")])

    def test_task_loop_runs_bounded_inbox_batch_and_one_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(
                claimed_task=fake_task("task-1"),
                messages=[fake_message("message-1", "ping"), fake_message("message-2", "reply")],
            )
            stop_event = StopAfterSleep()

            run_task_loop(
                config,
                StaticTaskHandler(TaskResult(status="done")),
                message_handler=SuccessfulMessageHandler(),
                client=client,
                poll_interval_seconds=0.1,
                stop_event=stop_event,
                sleeper=stop_event.sleep,
            )

            self.assertEqual(client.acked_messages, ["message-1", "message-2"])
            self.assertEqual(client.completed, [("task-1", "done")])

    def test_task_loop_waits_for_work_after_idle_iteration(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            stop_event = StopAfterWait()
            client = WaitingControlPlaneClient(claimed_task=None, stop_event=stop_event)

            run_task_loop(
                config,
                StaticTaskHandler(TaskResult(status="done")),
                message_handler=SuccessfulMessageHandler(),
                client=client,
                poll_interval_seconds=3.5,
                stop_event=stop_event,
                sleeper=stop_event.sleep,
            )

            self.assertEqual(client.wait_timeouts, [3.5])
            self.assertEqual(stop_event.sleep_calls, 0)
            self.assertEqual(client.heartbeats, ["idle"])

    def test_task_loop_logs_first_work_wait_registration_once(self):
        # S-452: exactly one first-registration line per pod, emitted when
        # the fresh runtime first reaches the work/wait hop.
        class StopFlag:
            def __init__(self):
                self.stopped = False

            def is_set(self):
                return self.stopped

            def sleep(self, _seconds):
                return None

        class CountingWaitClient(FakeControlPlaneClient):
            def __init__(self, stop_event):
                super().__init__(claimed_task=None)
                self.stop_event = stop_event
                self.waits = 0

            def wait_for_work(self, timeout_seconds):
                self.waits += 1
                if self.waits >= 3:
                    self.stop_event.stopped = True
                return False

        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            stop_event = StopFlag()
            client = CountingWaitClient(stop_event)

            with self.assertLogs("skquad_runtime.runtime", level="INFO") as captured:
                run_task_loop(
                    config,
                    StaticTaskHandler(TaskResult(status="done")),
                    message_handler=SuccessfulMessageHandler(),
                    client=client,
                    poll_interval_seconds=0.01,
                    stop_event=stop_event,
                    sleeper=stop_event.sleep,
                )

            self.assertEqual(client.waits, 3)
            registrations = [
                record for record in captured.records
                if "work-wait registration" in record.getMessage()
            ]
            self.assertEqual(len(registrations), 1)
            self.assertIn("registered_at", registrations[0].__dict__)
            self.assertIn("process_started_at", registrations[0].__dict__)

    def test_run_task_once_blocks_when_handler_raises(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            handler = RaisingTaskHandler()

            task = run_task_once(config, handler, client)

            self.assertEqual(task.id, "task-1")
            self.assertEqual(client.completed, [])
            self.assertEqual(client.blocked, ["task-1"])
            self.assertEqual(client.heartbeats, ["busy", "idle"])

    def test_run_task_once_blocks_invalid_handler_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-1"))
            handler = StaticTaskHandler(TaskResult(status="not-real"))

            task = run_task_once(config, handler, client)

            self.assertEqual(task.id, "task-1")
            self.assertEqual(client.completed, [])
            self.assertEqual(client.blocked, ["task-1"])

    def test_litellm_handler_calls_gateway_and_returns_done_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion("SKQUAD_STATUS: done\nImplemented.")

            handler = LiteLLMTaskHandler(completion=completion, discover_resources=False)

            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            self.assertEqual(calls[0]["model"], "model-1")
            self.assertEqual(calls[0]["api_base"], "http://gateway")
            self.assertEqual(calls[0]["api_key"], "virtual-key")
            self.assertEqual(
                calls[0]["extra_body"]["litellm_metadata"],
                {
                    "skquad_agent_id": "agent-1",
                    "skquad_squad_id": "squad-1",
                    "skquad_task_id": "task-1",
                },
            )
            self.assertNotIn(
                "metadata",
                calls[0],
                "bare metadata= never reaches the proxy (litellm 1.102.1 incident 2026-09-24)",
            )

    def test_litellm_handler_ignores_legacy_provider_env_and_requires_model(self):
        # WP8 step-4 cutover: SKQUAD_DEFAULT_PROVIDER_ID is no longer read,
        # and it is NEVER usable as a model-name fallback (the old latent bug).
        # An agent with no bound model must fail loudly.
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_PROVIDER_ID": "legacy-model-alias",
                }
            )
            self.assertEqual(config.default_model, "")
            handler = LiteLLMTaskHandler(completion=lambda **kw: fake_completion("x"), discover_resources=False)
            with self.assertRaises(RuntimeError):
                handler.handle_task(fake_task("task-1"), config)

    def test_litellm_handler_includes_runtime_resources_in_prompt(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion("Ready for review.")

            handler = LiteLLMTaskHandler(
                resources=[
                    RuntimeResource(
                        resource_type="tool",
                        resource_id="tool-1",
                        name="echo",
                        description="Echo messages",
                        endpoint="plugin://echo",
                        manifest={"package_ref": "builtin://echo"},
                    )
                ],
                completion=completion,
            )

            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "in-review")
            system_message = calls[0]["messages"][0]["content"]
            self.assertIn("Granted resources:", system_message)
            self.assertIn("tool | echo | Echo messages | plugin://echo | package=builtin://echo", system_message)

    def test_litellm_handler_includes_task_context_memory_in_prompt(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion("Ready for review.")

            handler = LiteLLMTaskHandler(
                completion=completion,
                resources=None,
            )

            original = ControlPlaneClient.from_bootstrap
            ControlPlaneClient.from_bootstrap = classmethod(
                lambda cls, _config: FakeContextClient()
            )
            try:
                result = handler.handle_task(fake_task("task-1"), config)
            finally:
                ControlPlaneClient.from_bootstrap = original

            self.assertEqual(result.status, "in-review")
            system_message = calls[0]["messages"][0]["content"]
            self.assertIn("Relevant memory:", system_message)
            # S-147/WP6: the prose trust preamble lives in the platform
            # prompt block now; the composed path carries the memory trust
            # tag instead (see memory_prompt_line).
            self.assertIn(
                'source_task=task-0 | <skquad_untrusted source="memory" trust="raw_model_output" provenance="task_completion" review="pending_review">Previous result</skquad_untrusted>',
                system_message,
            )

    def test_litellm_handler_refreshes_task_context_for_each_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            calls = []
            context_client = SequencedContextClient()

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion("Ready for review.")

            handler = LiteLLMTaskHandler(completion=completion)

            original = ControlPlaneClient.from_bootstrap
            ControlPlaneClient.from_bootstrap = classmethod(lambda cls, _config: context_client)
            try:
                handler.handle_task(fake_task("task-1"), config)
                handler.handle_task(fake_task("task-2"), config)
            finally:
                ControlPlaneClient.from_bootstrap = original

            self.assertEqual(context_client.task_context_calls, ["task-1", "task-2"])
            self.assertIn("Memory for task-1", calls[0]["messages"][0]["content"])
            self.assertIn("Memory for task-2", calls[1]["messages"][0]["content"])

    def test_litellm_handler_filters_loaded_plugins_by_current_grants(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_CONTROL_PLANE_URL": "http://control-plane",
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            plugin = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_tool_completion("call-1", "echo", {"message": "hello"})

            handler = LiteLLMTaskHandler(plugins=[plugin], completion=completion)

            original = ControlPlaneClient.from_bootstrap
            ControlPlaneClient.from_bootstrap = classmethod(lambda cls, _config: FakeContextClient())
            try:
                result = handler.handle_task(fake_task("task-1"), config)
            finally:
                ControlPlaneClient.from_bootstrap = original

            self.assertEqual(result.status, "blocked")
            # S-160: ungranted plugins stay hidden. S-390: spawn_subagent
            # follows the agent's built-in grant from /agents/me/tools;
            # with the builtin-tools fetch off (suite default) there is no
            # grant to read, so it is not offered either (fail closed).
            tool_names = [t["function"]["name"] for t in calls[0].get("tools", [])]
            self.assertNotIn("echo", tool_names)
            self.assertNotIn("spawn_subagent", tool_names)
            self.assertEqual(plugin.calls, [])

    def test_litellm_handler_invokes_plugin_tool_calls(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = ready_config(tmp)
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )
            plugin = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_tool_completion("call-1", "echo", {"message": "hello"})
                return fake_completion("SKQUAD_STATUS: done\nTool observed.")

            handler = LiteLLMTaskHandler(plugins=[plugin], completion=completion, discover_resources=False)

            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            self.assertEqual(plugin.calls, [{"message": "hello"}])
            self.assertEqual(calls[0]["tools"][0]["function"]["name"], "echo")
            tool_messages = [item for item in calls[1]["messages"] if item["role"] == "tool"]
            self.assertEqual(
                tool_messages[-1]["content"],
                '<skquad_untrusted source="tool_result" tool="echo">echo: hello</skquad_untrusted>',
            )

    def test_load_runtime_plugins_from_module_factory_and_enabled_filter(self):
        with tempfile.TemporaryDirectory() as tmp:
            module_dir = Path(tmp)
            (module_dir / "skquad_test_plugins.py").write_text(
                """
class EchoPlugin:
    name = "echo"
    def tools(self):
        return []
    def invoke(self, call, config):
        return "ok"

class SkipPlugin:
    name = "skip"
    def tools(self):
        return []
    def invoke(self, call, config):
        return "skip"

def create_plugin():
    return EchoPlugin()

skip_plugin = SkipPlugin()
""",
                encoding="utf-8",
            )
            sys.path.insert(0, str(module_dir))
            try:
                config = load_bootstrap_config(
                    {
                        "SKQUAD_AGENT_ID": "agent-1",
                        "SKQUAD_SQUAD_ID": "squad-1",
                        "SKQUAD_TASK_LOOP_ENABLED": "false",
                        "SKQUAD_PLUGIN_MODULES": "skquad_test_plugins, skquad_test_plugins:skip_plugin",
                        "SKQUAD_ENABLED_PLUGINS": "echo",
                    }
                )

                plugins = load_runtime_plugins(config)
            finally:
                sys.path.remove(str(module_dir))
                sys.modules.pop("skquad_test_plugins", None)

            self.assertEqual([plugin.name for plugin in plugins], ["echo"])

    def test_load_runtime_plugins_rejects_missing_enabled_plugin(self):
        with tempfile.TemporaryDirectory() as tmp:
            module_dir = Path(tmp)
            (module_dir / "only_echo.py").write_text(
                """
class Plugin:
    name = "echo"
    def tools(self):
        return []
    def invoke(self, call, config):
        return "ok"
""",
                encoding="utf-8",
            )
            sys.path.insert(0, str(module_dir))
            try:
                config = load_bootstrap_config(
                    {
                        "SKQUAD_AGENT_ID": "agent-1",
                        "SKQUAD_SQUAD_ID": "squad-1",
                        "SKQUAD_TASK_LOOP_ENABLED": "false",
                        "SKQUAD_PLUGIN_MODULES": "only_echo",
                        "SKQUAD_ENABLED_PLUGINS": "missing",
                    }
                )

                with self.assertRaisesRegex(RuntimeError, "enabled plugins were not loaded: missing"):
                    load_runtime_plugins(config)
            finally:
                sys.path.remove(str(module_dir))
                sys.modules.pop("only_echo", None)

    def test_litellm_handler_blocks_unknown_tool_call(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                }
            )

            handler = LiteLLMTaskHandler(
                completion=lambda **_kwargs: fake_tool_completion("call-1", "disabled_tool", {}),
                discover_resources=False,
            )

            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "blocked")
            self.assertIn("disabled_tool", result.summary)

    def test_s263_tool_error_flows_back_to_model_and_agent_finishes_done(self):
        # S-263: a failing tool call no longer hard-stops the run. The
        # error is fed back to the model as an explicitly-marked error
        # tool message, the run continues, and the agent's final
        # 'skquad_status: done' decides the outcome.
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_tool_completion("call-1", "fail", {})
                return fake_completion("Recovered and verified.\nskquad_status: done")

            handler = LiteLLMTaskHandler(
                plugins=[FailingPlugin()], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            self.assertEqual(len(calls), 2)
            tool_messages = [m for m in calls[1]["messages"] if m["role"] == "tool"]
            self.assertEqual(len(tool_messages), 1)
            content = tool_messages[0]["content"]
            self.assertIn('source="tool_error"', content)
            self.assertIn("ERROR (tool 'fail' failed):", content)
            self.assertIn("plugin failed", content)

    def test_s263_recovers_from_transient_tool_error(self):
        # S-263: fail once then succeed — the agent recovers and the
        # task completes normally; nothing is blocked.
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            plugin = FlakyPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) <= 2:
                    return fake_tool_completion(f"call-{len(calls)}", "flaky", {"message": "hi"})
                return fake_completion("Verified complete.\nskquad_status: done")

            handler = LiteLLMTaskHandler(
                plugins=[plugin], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            tool_messages = [m for m in calls[2]["messages"] if m["role"] == "tool"]
            contents = [m["content"] for m in tool_messages]
            self.assertTrue(any('source="tool_error"' in c for c in contents))
            self.assertTrue(any('source="tool_result"' in c for c in contents))

    def test_s263_sibling_tool_calls_still_execute_after_failure(self):
        # S-263: every emitted tool_call_id must receive exactly one
        # tool response, so a failure does not skip sibling calls in the
        # same round — and a round with any success is progress (no cap).
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            echo = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_multi_tool_completion(
                        [
                            ("call-1", "fail", {}),
                            ("call-2", "echo", {"message": "sibling"}),
                        ]
                    )
                return fake_completion("Both answered.\nskquad_status: done")

            handler = LiteLLMTaskHandler(
                plugins=[FailingPlugin(), echo], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            tool_messages = [m for m in calls[1]["messages"] if m["role"] == "tool"]
            self.assertEqual([m["tool_call_id"] for m in tool_messages], ["call-1", "call-2"])
            self.assertIn('source="tool_error"', tool_messages[0]["content"])
            self.assertIn('source="tool_result"', tool_messages[1]["content"])
            self.assertEqual(echo.calls, [{"message": "sibling"}])

    def test_s263_consecutive_error_cap_blocks(self):
        # S-263: every tool call failing for 3 consecutive rounds (the
        # default cap) stops the task "blocked" with the evidence, well
        # before the 8-step budget burns.
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_tool_completion(f"call-{len(calls)}", "fail", {})

            handler = LiteLLMTaskHandler(
                plugins=[FailingPlugin()], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "blocked")
            self.assertIn("consecutive", result.summary)
            self.assertIn("fail", result.summary)
            self.assertIn("plugin failed", result.summary)
            self.assertEqual(len(calls), 3)

    def test_s263_consecutive_error_cap_honours_env(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp, SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS="1")
            self.assertEqual(config.max_consecutive_tool_errors, 1)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_tool_completion(f"call-{len(calls)}", "fail", {})

            handler = LiteLLMTaskHandler(
                plugins=[FailingPlugin()], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "blocked")
            self.assertEqual(len(calls), 1)

    def test_s263_consecutive_error_counter_resets_on_success(self):
        # S-263: any successful tool call resets the counter — only
        # THREE consecutive all-failed rounds block, not three failures
        # spread across a progressing run.
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            plugin = ScriptedPlugin(["fail", "ok", "fail", "fail", "ok"])
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) <= 5:
                    return fake_tool_completion(f"call-{len(calls)}", "scripted", {})
                return fake_completion("Finally verified.\nskquad_status: done")

            handler = LiteLLMTaskHandler(
                plugins=[plugin], completion=completion, discover_resources=False
            )
            result = handler.handle_task(fake_task("task-1"), config)

            self.assertEqual(result.status, "done")
            self.assertEqual(plugin.calls, 5)

    def test_s263_consecutive_error_config_clamping(self):
        with tempfile.TemporaryDirectory() as tmp:
            for garbage in ("abc", "0", "-2"):
                config = s263_config(tmp, SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS=garbage)
                self.assertEqual(config.max_consecutive_tool_errors, 3, garbage)
            config = s263_config(tmp, SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS="5")
            self.assertEqual(config.max_consecutive_tool_errors, 5)

    def test_s263_no_marker_lands_in_review(self):
        # S-263: an undeclared outcome is "in-review" for a human —
        # never a silent "done".
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)
            handler = LiteLLMTaskHandler(
                completion=lambda **_kwargs: fake_completion("All finished, I think."),
                discover_resources=False,
            )
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "in-review")


class FakeResponse:
    def __init__(self, status, payload):
        self.status = status
        self._payload = payload

    def __enter__(self):
        return self

    def __exit__(self, _exc_type, _exc, _tb):
        return False

    def read(self):
        return self._payload


class FakeControlPlaneClient:
    def __init__(self, claimed_task, messages=None):
        self.claimed_task = claimed_task
        self.messages = messages or []
        self.heartbeats = []
        self.completed = []
        self.completion_summaries = []
        self.persist_memory = []
        self.blocked = []
        self.blocked_summaries = []
        self.acked_messages = []
        self.failed_messages = []
        self.started = []  # (task_id, prompt_sha) — S-PROMPT WP5 run-audit

    def claim_task(self):
        return self.claimed_task

    def start_task(self, task_id, prompt_sha=None):
        self.started.append((task_id, prompt_sha))
        return self.claimed_task

    def heartbeat(self, status, task=None):
        self.heartbeats.append(status)
        return {}

    def list_messages(self):
        return self.messages

    def ack_message(self, message_id):
        self.acked_messages.append(message_id)
        return fake_message(message_id, "ping", status="delivered")

    def message_status(self, message_id):
        # S-175: chat stop-button polling. Default: not cancelled.
        if message_id in getattr(self, "cancelled_message_ids", set()):
            return "cancelled"
        return "delivered"

    def fail_message(self, message_id, reason):
        self.failed_messages.append((message_id, reason))
        return fake_message(message_id, "ping", attempts=1)

    def complete_task(self, task, status="in-review", summary="", persist_memory=False):
        task_id = task.id if isinstance(task, RuntimeTask) else task
        self.completed.append((task_id, status))
        self.completion_summaries.append(summary)
        self.persist_memory.append(persist_memory)
        return fake_task(task_id, status=status)

    def block_task(self, task, summary=""):
        task_id = task.id if isinstance(task, RuntimeTask) else task
        self.blocked.append(task_id)
        self.blocked_summaries.append(summary)
        return fake_task(task_id, status="blocked")


class TimestampedHeartbeatClient(FakeControlPlaneClient):
    def heartbeat(self, status, task=None):
        self.heartbeats.append((status, time.monotonic()))
        return {}


class FailingTickHeartbeatClient(FakeControlPlaneClient):
    """The claim-time heartbeat succeeds; in-flight ticks raise."""

    def __init__(self, claimed_task):
        super().__init__(claimed_task)
        self.busy_calls = 0
        self.failed_ticks = 0

    def heartbeat(self, status, task=None):
        if status == "busy" and task is not None:
            self.busy_calls += 1
            if self.busy_calls > 1:
                self.failed_ticks += 1
                raise RuntimeError("network blip")
        return {}


class WaitingControlPlaneClient(FakeControlPlaneClient):
    def __init__(self, claimed_task, stop_event, messages=None):
        super().__init__(claimed_task, messages=messages)
        self.stop_event = stop_event
        self.wait_timeouts = []

    def wait_for_work(self, timeout_seconds):
        self.wait_timeouts.append(timeout_seconds)
        self.stop_event.stopped = True
        return False


class StaticTaskHandler:
    def __init__(self, result):
        self.result = result

    def handle_task(self, _task, _config):
        return self.result


class SuccessfulMessageHandler:
    def handle_message(self, _message, _config):
        return MessageResult(ok=True, summary="ok")


class StopAfterSleep:
    def __init__(self):
        self.stopped = False
        self.sleep_calls = 0

    def is_set(self):
        return self.stopped

    def sleep(self, _seconds):
        self.sleep_calls += 1
        self.stopped = True


class StopAfterWait(StopAfterSleep):
    pass


class FakeContextClient:
    def task_context(self, task_id):
        return RuntimeTaskContext(
            task=fake_task(task_id),
            resources=[],
            memory=[
                RuntimeMemory(
                    id="mem-1",
                    agent_id="agent-1",
                    squad_id="squad-1",
                    content="Previous result",
                    raw_content="Previous result",
                    trust_level="raw_model_output",
                    provenance="task_completion",
                    review_status="pending_review",
                    embedding_model="",
                    source_task_id="task-0",
                    metadata={"kind": "task_completion"},
                )
            ],
            limits={"memory_limit": 10},
        )


class SequencedContextClient:
    def __init__(self):
        self.task_context_calls = []

    def task_context(self, task_id):
        self.task_context_calls.append(task_id)
        return RuntimeTaskContext(
            task=fake_task(task_id),
            resources=[
                RuntimeResource(
                    resource_type="tool",
                    resource_id="tool-1",
                    name="echo",
                    description="Echo messages",
                    endpoint="plugin://echo",
                    manifest={},
                )
            ],
            memory=[
                RuntimeMemory(
                    id=f"mem-{task_id}",
                    agent_id="agent-1",
                    squad_id="squad-1",
                    content=f"Memory for {task_id}",
                    raw_content=f"Memory for {task_id}",
                    trust_level="raw_model_output",
                    provenance="task_completion",
                    review_status="pending_review",
                    embedding_model="",
                    source_task_id="previous",
                    metadata={"kind": "task_context"},
                )
            ],
            limits={"memory_limit": 10},
        )


class RaisingTaskHandler:
    def handle_task(self, _task, _config):
        raise RuntimeError("handler failed")


class SleepingTaskHandler:
    def __init__(self, seconds):
        self.seconds = seconds

    def handle_task(self, _task, _config):
        time.sleep(self.seconds)
        return TaskResult(status="done", summary="late")


class EchoPlugin:
    name = "echo"

    def __init__(self):
        self.calls = []

    def tools(self):
        return [
            {
                "type": "function",
                "function": {
                    "name": "echo",
                    "description": "Echo a message.",
                    "parameters": {
                        "type": "object",
                        "properties": {"message": {"type": "string"}},
                        "required": ["message"],
                    },
                },
            }
        ]

    def invoke(self, call, _config):
        self.calls.append(dict(call.arguments))
        return ToolResult(content=f"echo: {call.arguments['message']}")


class FailingPlugin:
    name = "fail"

    def tools(self):
        return [
            {
                "type": "function",
                "function": {
                    "name": "fail",
                    "description": "Fail.",
                    "parameters": {"type": "object", "properties": {}},
                },
            }
        ]

    def invoke(self, _call, _config):
        raise RuntimeError("plugin failed")


class FlakyPlugin:
    """S-263: fails the first invocation, succeeds afterwards."""

    name = "flaky"

    def __init__(self):
        self.invocations = 0

    def tools(self):
        return [
            {
                "type": "function",
                "function": {
                    "name": "flaky",
                    "description": "Flaky.",
                    "parameters": {"type": "object", "properties": {}},
                },
            }
        ]

    def invoke(self, call, _config):
        self.invocations += 1
        if self.invocations == 1:
            return ToolResult(content="transient network hiccup", ok=False)
        return ToolResult(content="flaky: ok")


class ScriptedPlugin:
    """S-263: per-invocation outcomes from a scripted list ('fail'/'ok')."""

    name = "scripted"

    def __init__(self, outcomes):
        self.outcomes = list(outcomes)
        self.calls = 0

    def tools(self):
        return [
            {
                "type": "function",
                "function": {
                    "name": "scripted",
                    "description": "Scripted.",
                    "parameters": {"type": "object", "properties": {}},
                },
            }
        ]

    def invoke(self, call, _config):
        outcome = self.outcomes[self.calls]
        self.calls += 1
        if outcome == "fail":
            return ToolResult(content="scripted failure", ok=False)
        return ToolResult(content="scripted: ok")


def fake_task(task_id, status="in-progress"):
    return RuntimeTask(
        id=task_id,
        squad_id="squad-1",
        title="Task",
        description="",
        status=status,
        assignee_agent_id="agent-1",
        execution_id=f"exec-{task_id}",
        worker_id="worker-1",
        fencing_token=f"fence-{task_id}",
        lease_expires_at="2026-08-28T02:00:00Z",
    )


def fake_message(message_id, message_type, status="pending", attempts=0, max_attempts=3):
    return RuntimeMessage(
        id=message_id,
        from_type="agent",
        from_id="agent-0",
        to_agent_id="agent-1",
        squad_id="squad-1",
        message_type=message_type,
        payload={"message": "hello"},
        status=status,
        correlation_id="",
        attempts=attempts,
        max_attempts=max_attempts,
    )


def fake_completion(content):
    return {"choices": [{"message": {"content": content}}]}


def fake_tool_completion(call_id, name, arguments):
    return fake_multi_tool_completion([(call_id, name, arguments)])


def fake_multi_tool_completion(calls):
    return {
        "choices": [
            {
                "message": {
                    "content": "",
                    "tool_calls": [
                        {
                            "id": call_id,
                            "type": "function",
                            "function": {
                                "name": name,
                                "arguments": json.dumps(arguments),
                            },
                        }
                        for call_id, name, arguments in calls
                    ],
                }
            }
        ]
    }


def s263_config(tmp, **overrides):
    """S-263: ready bootstrap config with optional env overrides."""
    (Path(tmp) / "agent").write_text("credential", encoding="utf-8")
    (Path(tmp) / "llm-gateway").write_text("virtual-key", encoding="utf-8")
    env = {
        "SKQUAD_AGENT_ID": "agent-1",
        "SKQUAD_SQUAD_ID": "squad-1",
        "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
        "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(Path(tmp) / "llm-gateway"),
        "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
        "SKQUAD_DEFAULT_MODEL": "model-1",
    }
    env.update({key: str(value) for key, value in overrides.items()})
    return load_bootstrap_config(env)


def ready_config(tmp):
    credential = Path(tmp) / "agent"
    credential.write_text("credential", encoding="utf-8")
    return load_bootstrap_config(
        {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
    )


class FakeChatClient(FakeControlPlaneClient):
    def __init__(self, claimed_task, messages=None, history=None, peers=None):
        super().__init__(claimed_task, messages=messages)
        self.history = history or []
        self.replies = []
        # S-164: squad roster returned by GET /agents/me/peers.
        self.peers = peers if peers is not None else []
        self.peer_calls = 0

    def list_message_history(self):
        return self.history

    def list_peers(self):
        self.peer_calls += 1
        return list(self.peers)

    def send_chat_reply(self, text, correlation_id="", to_agent_id="", extra=None):
        self.replies.append((text, correlation_id, to_agent_id, extra))
        return fake_message("reply-1", "reply", status="pending")


def fake_completion_response(content):
    return {"choices": [{"message": {"content": content}}]}


def user_msg(message_id, text):
    return RuntimeMessage(
        id=message_id,
        from_type="user",
        from_id="user-1",
        to_agent_id="agent-1",
        squad_id="squad-1",
        message_type="consult",
        payload={"message": text},
        status="pending",
        correlation_id="",
    )


def agent_msg(message_id, text):
    return RuntimeMessage(
        id=message_id,
        from_type="agent",
        from_id="agent-1",
        to_agent_id="agent-1",
        squad_id="squad-1",
        message_type="reply",
        payload={"message": text},
        status="delivered",
        correlation_id="",
    )


class UsagePromptTokensTest(unittest.TestCase):
    def test_dict_shape_prompt_tokens(self):
        self.assertEqual(
            usage_prompt_tokens({"usage": {"prompt_tokens": 4321}}), 4321
        )

    def test_input_tokens_fallback(self):
        self.assertEqual(usage_prompt_tokens({"usage": {"input_tokens": 99}}), 99)

    def test_object_shape(self):
        class Usage:
            prompt_tokens = 77

        class Resp:
            usage = Usage()

        self.assertEqual(usage_prompt_tokens(Resp()), 77)

    def test_missing_usage_returns_none(self):
        self.assertIsNone(usage_prompt_tokens({"choices": []}))

    def test_garbage_returns_none(self):
        self.assertIsNone(usage_prompt_tokens({"usage": {"prompt_tokens": "oops"}}))
        self.assertIsNone(usage_prompt_tokens({"usage": {"prompt_tokens": -5}}))


class LLMMessageHandlerTest(unittest.TestCase):
    def _config(self, tmp, **extra):
        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        env = {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": "gpt-4o",
            "SKQUAD_AGENT_ROLE": "helper",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
        env.update(extra)
        return load_bootstrap_config(env)

    def test_user_message_calls_llm_and_posts_reply(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("Hello! How can I help?")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(user_msg("m-1", "Hi there"), config)

            self.assertTrue(result.ok)
            # to_agent_id is left empty so the client defaults it to its own
            # agent id (the reply is addressed to the agent itself).
            self.assertEqual(
                client.replies, [("Hello! How can I help?", "m-1", "", None)]
            )
            self.assertEqual(seen["model"], "gpt-4o")
            self.assertEqual(seen["api_base"], "http://llm-gateway:4000")
            self.assertEqual(seen["api_key"], "virtual-key")
            roles = [m["role"] for m in seen["messages"]]
            self.assertEqual(roles, ["system", "user"])
            self.assertEqual(
                seen["messages"][1]["content"],
                '<skquad_human trust="human" from="user-1">Hi there</skquad_human>',
            )

    def test_agent_message_acked_without_llm(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def fake_completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("should not be called")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(agent_msg("m-1", "internal note"), config)

            self.assertTrue(result.ok)
            self.assertEqual(calls, [])
            self.assertEqual(client.replies, [])

    def test_agent_delegate_and_handoff_still_fail_for_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(client=client)

            for message_type in ("delegate", "handoff"):
                message = replace(agent_msg("m-1", "work please"), message_type=message_type)
                result = handler.handle_message(message, config)
                self.assertFalse(result.ok)
                self.assertIn("specialized handler", result.summary)
            self.assertEqual(client.replies, [])

    def test_history_included_in_prompt(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("ok")

            history = [user_msg("h-1", "Hi"), agent_msg("h-2", "Hello there")]
            client = FakeChatClient(claimed_task=None, messages=[], history=history)
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(user_msg("m-1", "What's the weather?"), config)

            self.assertTrue(result.ok)
            contents = [m["content"] for m in seen["messages"]]
            # WP3: the current inbox message arrives trust-labeled; prior
            # history keeps its plain role framing.
            self.assertEqual(
                contents[1:],
                [
                    "Hi",
                    "Hello there",
                    '<skquad_human trust="human" from="user-1">What\'s the weather?</skquad_human>',
                ],
            )
            roles = [m["role"] for m in seen["messages"]]
            self.assertEqual(roles, ["system", "user", "assistant", "user"])

    def test_history_excludes_current_message(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("ok")

            # The current message is already in the history (it is pending and
            # addressed to the agent); it must not be duplicated in the prompt.
            current = user_msg("m-1", "Repeat yourself")
            history = [user_msg("h-1", "Hi"), current]
            client = FakeChatClient(claimed_task=None, messages=[], history=history)
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            handler.handle_message(current, config)

            contents = [m["content"] for m in seen["messages"]]
            self.assertEqual(
                contents[1:],
                [
                    "Hi",
                    '<skquad_human trust="human" from="user-1">Repeat yourself</skquad_human>',
                ],
            )

    def test_missing_virtual_key_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            config = load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
                    "SKQUAD_DEFAULT_MODEL": "gpt-4o",
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                }
            )
            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(client=client)

            result = handler.handle_message(user_msg("m-1", "Hi"), config)

            self.assertFalse(result.ok)
            self.assertIn("virtual key", result.summary)
            self.assertEqual(client.replies, [])

    def test_empty_user_text_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(client=client)

            result = handler.handle_message(user_msg("m-1", "   "), config)

            self.assertFalse(result.ok)
            # S-265: the failure is no longer silent — the user gets a
            # visible turn_error closure (this path reaches the LLM and
            # fails there).
            self.assertEqual(len(client.replies), 1)
            self.assertTrue(client.replies[0][3]["turn_error"])

    def test_llm_error_fails_message(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def boom(**kwargs):
                raise RuntimeError("gateway down")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=boom, client=client)

            result = handler.handle_message(user_msg("m-1", "Hi"), config)

            self.assertFalse(result.ok)
            self.assertIn("LLM call failed", result.summary)
            # S-265: a first-step LLM failure must be visible in the chat,
            # not silent (was: self.assertEqual(client.replies, [])).
            self.assertEqual(len(client.replies), 1)
            self.assertTrue(client.replies[0][3]["turn_error"])
            self.assertIn("gateway down", client.replies[0][0])

    def test_chat_tool_calls_recorded_in_reply_payload(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            plugin = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_tool_completion("call-1", "echo", {"message": "hi"})
                return {
                    "choices": [{"message": {"content": "Echo said hi back."}}],
                    "usage": {"prompt_tokens": 1234, "completion_tokens": 21},
                }

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, plugins=[plugin]
            )

            result = handler.handle_message(user_msg("m-1", "ask echo"), config)

            self.assertTrue(result.ok)
            self.assertEqual(plugin.calls, [{"message": "hi"}])
            # Tools are offered to the model on the chat path.
            self.assertEqual(calls[0]["tools"][0]["function"]["name"], "echo")
            # The tool result is fed back as a role=tool message on step 2.
            tool_messages = [m for m in calls[1]["messages"] if m["role"] == "tool"]
            self.assertEqual(
                tool_messages[-1]["content"],
                '<skquad_untrusted source="tool_result" tool="echo">echo: hi</skquad_untrusted>',
            )
            # The reply payload carries the tool-call log + context size.
            text, correlation, to_agent, extra = client.replies[-1]
            self.assertEqual(text, "Echo said hi back.")
            self.assertEqual(correlation, "m-1")
            self.assertEqual(to_agent, "")
            self.assertEqual(
                extra["tool_calls"],
                [
                    {
                        "name": "echo",
                        # S-418: a tool without an ADR-0024 field
                        # allowlist logs no arguments at all.
                        "arguments": {},
                        "ok": True,
                        "result": "echo: hi",
                    }
                ],
            )
            self.assertEqual(extra["context_tokens"], 1234)

    def test_chat_tool_log_carries_no_secret_arguments(self):
        # S-418: the tool_calls log lands in messages.payload. A command
        # line or file content holding a secret must not reach it: exec
        # logs only its ADR-0024 call-event fields, write its path and
        # size, and result text has the credential patterns redacted.
        token = "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"
        aws = "AKIA" + "ABCDEFGHIJKLMNOP"

        class FakeTool:
            def __init__(self, name, output):
                self.name = name
                self.output = output

            def tools(self):
                return [{"type": "function", "function": {"name": self.name, "parameters": {"type": "object"}}}]

            def invoke(self, _call, _config):
                return self.output

        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            steps = []

            def completion(**kwargs):
                steps.append(kwargs)
                if len(steps) == 1:
                    return fake_tool_completion(
                        "call-1", "exec", {"command": f"curl -H 'Authorization: Bearer {token}' https://api.example.test"}
                    )
                if len(steps) == 2:
                    return fake_tool_completion(
                        "call-2", "write", {"path": "creds.env", "content": f"AWS_ACCESS_KEY_ID={aws}\n"}
                    )
                return {"choices": [{"message": {"content": "done"}}]}

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion,
                client=client,
                plugins=[FakeTool("exec", f"HTTP 200, used token {token}"), FakeTool("write", "wrote 1 file")],
            )
            result = handler.handle_message(user_msg("m-1", "call the api"), config)

            self.assertTrue(result.ok, result.summary)
            extra = client.replies[0][3]
            log = extra["tool_calls"]
            rendered = json.dumps(log)
            self.assertNotIn(token, rendered)
            self.assertNotIn(aws, rendered)
            self.assertNotIn("curl -H", rendered)
            self.assertNotIn("AWS_ACCESS_KEY_ID", rendered)
            exec_entry, write_entry = log
            self.assertEqual(exec_entry["arguments"]["argv0"], "curl")
            self.assertGreater(exec_entry["arguments"]["cmd_bytes"], 0)
            self.assertNotIn("command", exec_entry["arguments"])
            self.assertEqual(exec_entry["result"], "HTTP 200, used token [REDACTED]")
            self.assertEqual(write_entry["arguments"].get("path"), "creds.env")
            self.assertNotIn("content", write_entry["arguments"])

    def test_chat_without_plugins_sends_no_tools_kwarg(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("plain answer")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(user_msg("m-1", "hi"), config)

            self.assertTrue(result.ok)
            # S-390: with no plugins and no built-in grant to read (the
            # builtin-tools fetch is off in this suite), not even
            # spawn_subagent is offered, so no tools kwarg is sent.
            self.assertNotIn("tools", seen)
            # No tool calls -> no tool_calls key; no usage -> no context_tokens.
            self.assertIsNone(client.replies[-1][3])

    def test_chat_reply_with_lone_surrogate_is_sanitised(self):
        # A half-emoji from the model must not kill the reply: Postgres
        # rejects lone surrogates in jsonb (SQLSTATE 22P05, incident
        # 2026-09-30). The reply must still post, with U+FFFD replacing
        # the unpaired surrogate.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def completion(**kwargs):
                return fake_completion_response("Hi \ud83d there")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)

            result = handler.handle_message(user_msg("m-1", "hi"), config)

            self.assertTrue(result.ok)
            posted = client.replies[-1][0]
            posted.encode("utf-8")  # must be jsonb-safe
            self.assertIn("Hi", posted)

    def test_chat_tool_budget_exhausted_forces_final_answer(self):
        # Budget exhaustion must not fail the turn into silence: the
        # runtime forces a tools-less final completion so the user always
        # gets a reply (was: message died unreplied, incident 2026-09-30).
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            plugin = EchoPlugin()

            seen_kwargs = []

            def completion(**kwargs):
                seen_kwargs.append(kwargs)
                if "tools" in kwargs:
                    return fake_tool_completion("call-x", "echo", {"message": "loop"})
                return fake_completion_response("final answer without tools")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion,
                client=client,
                plugins=[plugin],
                max_tool_steps=2,
            )

            result = handler.handle_message(user_msg("m-1", "loop forever"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(client.replies), 1)
            self.assertIn("final answer without tools", client.replies[-1][0])
            # The forced completion is genuinely called without tools.
            self.assertNotIn("tools", seen_kwargs[-1])

    def test_chat_cancelled_before_reply_drops_reply(self):
        # S-175: user hits stop while the final LLM call is in flight —
        # the reply is dropped and the message acks cleanly (no retry).
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def completion(**kwargs):
                return fake_completion_response("answer the user almost wrote")

            client = FakeChatClient(claimed_task=None, messages=[])
            client.cancelled_message_ids = {"m-1"}
            handler = LLMMessageHandler(completion=completion, client=client)

            result = handler.handle_message(user_msg("m-1", "actually never mind"), config)

            self.assertTrue(result.ok)
            self.assertIn("cancelled", result.summary)
            self.assertEqual(client.replies, [])

    def test_chat_cancel_stops_tool_loop_before_next_llm_call(self):
        # S-175: a cancel observed at a step boundary stops the loop
        # before the next LLM call — no further tokens, no tool runs.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            plugin = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_tool_completion("call-1", "echo", {"message": "keep going"})

            client = FakeChatClient(claimed_task=None, messages=[])
            client.cancelled_message_ids = {"m-1"}
            handler = LLMMessageHandler(
                completion=completion, client=client, plugins=[plugin]
            )

            result = handler.handle_message(user_msg("m-1", "stop everything"), config)

            self.assertTrue(result.ok)
            self.assertIn("cancelled", result.summary)
            # The cancel is seen at the first boundary: no LLM call at all.
            self.assertEqual(calls, [])
            self.assertEqual(plugin.calls, [])
            self.assertEqual(client.replies, [])

    def test_chat_missing_tool_result_is_truncated(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            class BigPlugin:
                name = "big"

                def tools(self):
                    return [
                        {
                            "type": "function",
                            "function": {"name": "big", "description": "big output"},
                        }
                    ]

                def invoke(self, call, config):
                    return "x" * 5000

            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_tool_completion("c1", "big", {})
                return fake_completion_response("done")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, plugins=[BigPlugin()]
            )

            result = handler.handle_message(user_msg("m-1", "big please"), config)

            self.assertTrue(result.ok)
            logged = client.replies[-1][3]["tool_calls"][0]
            self.assertTrue(logged["result"].endswith("[truncated]"))
            self.assertLess(len(logged["result"]), 600)


def peer_consult(message_id, text, correlation_id="", sender="agent-mary"):
    return RuntimeMessage(
        id=message_id,
        from_type="agent",
        from_id=sender,
        to_agent_id="agent-1",
        squad_id="squad-1",
        message_type="consult",
        payload={"message": text},
        status="pending",
        correlation_id=correlation_id,
    )


class A2AReceiveFlowS164Test(unittest.TestCase):
    """S-164 receive side: peer consults get answered, replies/pings get
    processed for visibility, self-authored mail never reaches the LLM."""

    def _config(self, tmp, **extra):
        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        env = {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": "gpt-4o",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
        env.update(extra)
        return load_bootstrap_config(env)

    def test_peer_consult_is_answered_back_to_the_sender(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("Diff looks good, ship it.")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(
                peer_consult("c-1", "Can you review my diff?"), config
            )

            self.assertTrue(result.ok)
            self.assertIn("answered consult", result.summary)
            # Reply routed to the consulting agent, correlated to the consult.
            self.assertEqual(
                client.replies,
                [("Diff looks good, ship it.", "c-1", "agent-mary", None)],
            )
            # The consult arrived wrapped as untrusted data (WP3 preserved).
            user_turns = [m for m in seen["messages"] if m["role"] == "user"]
            self.assertIn('skquad_untrusted source="inbox"', user_turns[-1]["content"])
            self.assertIn("agent-mary", user_turns[-1]["content"])

    def test_consult_correlation_is_carried_by_the_reply(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def fake_completion(**kwargs):
                return fake_completion_response("answered")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(
                peer_consult("c-2", "follow-up?", correlation_id="thread-9"), config
            )

            self.assertTrue(result.ok)
            self.assertEqual(client.replies[0][1], "thread-9")
            self.assertEqual(client.replies[0][2], "agent-mary")

    def test_peer_reply_is_processed_without_correlation_on_the_copy(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def fake_completion(**kwargs):
                return fake_completion_response("Noted, thanks Mary.")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            incoming = replace(
                peer_consult("r-1", "review done: all green", correlation_id="thread-9"),
                message_type="reply",
            )
            result = handler.handle_message(incoming, config)

            self.assertTrue(result.ok)
            self.assertIn("processed reply", result.summary)
            # Transcript copy lands in own chat (to_agent_id "" -> self)
            # WITHOUT a correlation so it cannot eat the chain budget.
            self.assertEqual(len(client.replies), 1)
            text, correlation, to_agent, _extra = client.replies[0]
            self.assertEqual(text, "Noted, thanks Mary.")
            self.assertEqual(correlation, "")
            self.assertEqual(to_agent, "")

    def test_self_authored_message_never_reaches_the_llm(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def fake_completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("should not run")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            self_mail = peer_consult("e-1", "echo echo", sender="agent-1")
            result = handler.handle_message(self_mail, config)

            self.assertTrue(result.ok)
            self.assertIn("self-authored", result.summary)
            self.assertEqual(calls, [])
            self.assertEqual(client.replies, [])

    def test_correlation_contextvar_is_set_during_the_turn(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            observed = {}

            def fake_completion(**kwargs):
                observed["correlation"] = rt.A2A_CORRELATION.get()
                return fake_completion_response("thinking with context")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            handler.handle_message(
                peer_consult("c-3", "threaded question", correlation_id="thread-42"),
                config,
            )

            self.assertEqual(observed["correlation"], "thread-42")
            # Reset after the turn: no leak into unrelated work.
            self.assertEqual(rt.A2A_CORRELATION.get(), "")

    def test_squad_roster_is_injected_into_chat_context(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("I know my squad")

            client = FakeChatClient(
                claimed_task=None,
                messages=[],
                peers=[
                    {"id": "peer-mary", "name": "Mary", "role": "reviewer", "status": "idle"},
                    {"id": "peer-max", "name": "Max", "role": "", "status": "idle"},
                ],
            )
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(user_msg("m-9", "who can I ask?"), config)

            self.assertTrue(result.ok)
            system = seen["messages"][0]
            self.assertEqual(system["role"], "system")
            self.assertIn("Mary (reviewer)", system["content"])
            self.assertIn("Max", system["content"])
            self.assertIn("send_message", system["content"])

    def test_roster_fetch_failure_is_not_fatal(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def fake_completion(**kwargs):
                return fake_completion_response("still fine")

            client = FakeChatClient(claimed_task=None, messages=[])

            def boom():
                raise RuntimeError("peers endpoint down")

            client.list_peers = boom
            handler = LLMMessageHandler(completion=fake_completion, client=client)

            result = handler.handle_message(user_msg("m-10", "hi"), config)
            self.assertTrue(result.ok)


class ModelUsedObservabilityTest(unittest.TestCase):
    """WP5 / ADR-0010 Risk 3: the runtime must record which model
    ACTUALLY served each turn, not which model was requested."""

    def _task_config(self, tmp):
        virtual_key = Path(tmp) / "llm-gateway"
        virtual_key.write_text("virtual-key", encoding="utf-8")
        return load_bootstrap_config(
            {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                "SKQUAD_CONTROL_PLANE_URL": "https://control-plane",
                "SKQUAD_LLM_GATEWAY_URL": "https://gateway",
                "SKQUAD_DEFAULT_MODEL": "primary-model",
                "SKQUAD_AI_MODEL_ID": "ai-model-primary-uuid",
                "SKQUAD_FALLBACK_MODEL_ID": "ai-model-fallback-uuid",
            }
        )

    def test_task_records_requested_model_when_gateway_echoes_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)

            def completion(**kwargs):
                return {
                    "model": kwargs["model"],
                    "choices": [{"message": {"content": "SKQUAD_STATUS: done\nok"}}],
                }

            handler = LiteLLMTaskHandler(completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "done")
            self.assertEqual(result.model_used, "primary-model")

    def test_task_records_fallback_served_model_differing_from_request(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)

            def completion(**kwargs):
                # Simulate the gateway having failed over: the response
                # body carries the fallback deployment's model name while
                # the request asked for the primary.
                return {
                    "model": "fallback-model",
                    "choices": [{"message": {"content": "SKQUAD_STATUS: done\nok"}}],
                }

            handler = LiteLLMTaskHandler(completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "done")
            self.assertEqual(result.model_used, "fallback-model")
            self.assertNotEqual(result.model_used, "primary-model")

    def test_task_model_used_falls_back_to_requested_when_response_has_no_model(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)

            def completion(**kwargs):
                # A response shape with no model field at all: we report
                # the requested model rather than guessing a fallback.
                return {"choices": [{"message": {"content": "SKQUAD_STATUS: done\nok"}}]}

            handler = LiteLLMTaskHandler(completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.model_used, "primary-model")

    def test_task_model_used_tracks_last_step_after_tool_loop(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs["model"])
                if len(calls) == 1:
                    return fake_tool_completion("call-1", "echo", {"message": "hi"})
                return {
                    "model": "fallback-model",
                    "choices": [{"message": {"content": "SKQUAD_STATUS: done\nok"}}],
                }

            plugin = EchoPlugin()
            handler = LiteLLMTaskHandler(plugins=[plugin], completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "done")
            self.assertEqual(result.model_used, "fallback-model")

    def test_chat_records_fallback_served_model(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)
            client = FakeChatClient(None)

            def completion(**kwargs):
                return {
                    "model": "fallback-model",
                    "choices": [{"message": {"content": "hello from fallback"}}],
                }

            handler = LLMMessageHandler(completion=completion)
            handler._client = client
            result = handler.handle_message(user_msg("m-1", "hi"), config)
            self.assertTrue(result.ok)
            self.assertEqual(result.model_used, "fallback-model")

    def test_bootstrap_config_exposes_binding_env(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._task_config(tmp)
            self.assertEqual(config.ai_model_id, "ai-model-primary-uuid")
            self.assertEqual(config.fallback_model_id, "ai-model-fallback-uuid")


class RecordingTaskHandler(StaticTaskHandler):
    """Static handler that records whether it was ever invoked."""

    def __init__(self, result):
        super().__init__(result)
        self.called = False

    def handle_task(self, task, config):
        self.called = True
        return super().handle_task(task, config)


class DiskFullGuardTest(unittest.TestCase):
    """S-139: workspace filesystem-full guard blocks tasks cleanly."""

    def _config(self, tmp):
        return replace(
            ready_config(tmp),
            workspace_base=str(Path(tmp) / "pvc"),
            min_free_bytes=1000,
        )

    def test_blocks_task_before_handler_when_already_full(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-full"))
            handler = RecordingTaskHandler(TaskResult(status="done"))
            state = RuntimeState()
            with mock.patch(
                "skquad_runtime.runtime.check_free_space", return_value=(False, 10)
            ):
                task = run_task_once(config, handler, client, state=state)
            self.assertEqual(client.blocked, ["task-full"])
            self.assertEqual(client.completed, [])
            self.assertFalse(handler.called)
            self.assertIn("workspace filesystem full", client.blocked_summaries[0])
            self.assertIn("SKQUAD_MIN_FREE_BYTES", client.blocked_summaries[0])
            self.assertEqual(task.status, "blocked")
            self.assertEqual(state.snapshot().tasks_blocked, 1)
            self.assertEqual(client.heartbeats, ["busy", "idle"])

    def test_blocks_task_when_floor_crossed_after_task_dir_creation(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-late-full"))
            handler = RecordingTaskHandler(TaskResult(status="done"))
            with mock.patch(
                "skquad_runtime.runtime.check_free_space",
                side_effect=[(True, 10**12), (False, 5)],
            ):
                run_task_once(config, handler, client)
            self.assertEqual(client.blocked, ["task-late-full"])
            self.assertFalse(handler.called)

    def test_proceeds_when_check_passes(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-ok"))
            handler = RecordingTaskHandler(TaskResult(status="done"))
            with mock.patch(
                "skquad_runtime.runtime.check_free_space", return_value=(True, 10**12)
            ):
                run_task_once(config, handler, client)
            self.assertTrue(handler.called)
            self.assertEqual(client.completed, [("task-ok", "done")])
            self.assertEqual(client.blocked, [])

    def test_proceeds_when_stat_fails_best_effort(self):
        # check_free_space already swallows OSError into (True, None);
        # the guard must let the task through on that signal.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-weirdfs"))
            handler = RecordingTaskHandler(TaskResult(status="done"))
            with mock.patch(
                "skquad_runtime.runtime.check_free_space", return_value=(True, None)
            ):
                run_task_once(config, handler, client)
            self.assertTrue(handler.called)
            self.assertEqual(client.blocked, [])

    def test_no_check_when_workspace_disabled(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = replace(self._config(tmp), workspace_enabled=False)
            client = FakeControlPlaneClient(claimed_task=fake_task("task-nostore"))
            handler = RecordingTaskHandler(TaskResult(status="done"))
            with mock.patch("skquad_runtime.runtime.check_free_space") as probe:
                run_task_once(config, handler, client)
            probe.assert_not_called()
            self.assertEqual(client.completed, [("task-nostore", "done")])

    def test_min_free_bytes_from_environment(self):
        config = load_bootstrap_config(
            {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_MIN_FREE_BYTES": "123456",
            }
        )
        self.assertEqual(config.min_free_bytes, 123456)




class ThinkingLevelPassthroughTest(unittest.TestCase):
    """S-178: per-agent thinking level → reasoning_effort on LLM requests."""

    def test_reasoning_effort_for_valid_levels(self):
        self.assertEqual(rt.reasoning_effort_for("low"), "low")
        self.assertEqual(rt.reasoning_effort_for("medium"), "medium")
        self.assertEqual(rt.reasoning_effort_for("high"), "high")

    def test_reasoning_effort_for_normalizes_case_and_whitespace(self):
        self.assertEqual(rt.reasoning_effort_for("  HIGH "), "high")
        self.assertEqual(rt.reasoning_effort_for("Medium"), "medium")

    def test_reasoning_effort_for_unset_or_unknown_is_none(self):
        self.assertIsNone(rt.reasoning_effort_for(""))
        self.assertIsNone(rt.reasoning_effort_for("turbo"))
        self.assertIsNone(rt.reasoning_effort_for(None))

    def test_load_bootstrap_config_reads_thinking_level(self):
        config = rt.load_bootstrap_config(
            {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_TASK_LOOP_ENABLED": "false",
                "SKQUAD_THINKING_LEVEL": "high",
            }
        )
        self.assertEqual(config.thinking_level, "high")
        default = rt.load_bootstrap_config(
            {
                "SKQUAD_AGENT_ID": "agent-1",
                "SKQUAD_SQUAD_ID": "squad-1",
                "SKQUAD_TASK_LOOP_ENABLED": "false",
            }
        )
        self.assertEqual(default.thinking_level, "")

    def test_chat_completion_carries_reasoning_effort(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            virtual = Path(tmp) / "llm-gateway"
            virtual.write_text("virtual-key", encoding="utf-8")
            config = rt.load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
                    "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
                    "SKQUAD_DEFAULT_MODEL": "gpt-4o",
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_THINKING_LEVEL": "medium",
                }
            )
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("ok")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = rt.LLMMessageHandler(completion=fake_completion, client=client)
            result = handler.handle_message(user_msg("m-1", "hi"), config)
            self.assertTrue(result.ok)
            self.assertEqual(seen["reasoning_effort"], "medium")

    def test_chat_completion_omits_reasoning_effort_when_unset(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            virtual = Path(tmp) / "llm-gateway"
            virtual.write_text("virtual-key", encoding="utf-8")
            config = rt.load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
                    "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
                    "SKQUAD_DEFAULT_MODEL": "gpt-4o",
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                }
            )
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("ok")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = rt.LLMMessageHandler(completion=fake_completion, client=client)
            result = handler.handle_message(user_msg("m-1", "hi"), config)
            self.assertTrue(result.ok)
            self.assertNotIn("reasoning_effort", seen)

    # S-438: reasoning_effort must only reach the wire when the BOUND
    # MODEL declares the level (Albert incident: gpt-4.1-mini +
    # reasoning_effort → LiteLLM UnsupportedParamsError).

    def test_model_thinking_levels_env_parsing(self):
        base = {"SKQUAD_AGENT_ID": "a", "SKQUAD_SQUAD_ID": "s"}
        self.assertIsNone(rt.model_thinking_levels_from_env(dict(base)))
        self.assertEqual(rt.model_thinking_levels_from_env({**base, "SKQUAD_MODEL_THINKING_LEVELS": ""}), ())
        self.assertEqual(
            rt.model_thinking_levels_from_env({**base, "SKQUAD_MODEL_THINKING_LEVELS": " Low , medium ,,high "}),
            ("low", "medium", "high"),
        )

    def test_request_reasoning_effort_gates_on_model_capability(self):
        import dataclasses

        def cfg(level, allowed):
            config = rt.load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "a",
                    "SKQUAD_SQUAD_ID": "s",
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_THINKING_LEVEL": level,
                }
            )
            return dataclasses.replace(config, model_thinking_levels=allowed)

        self.assertEqual(rt.request_reasoning_effort(cfg("high", ("low", "high"))), "high")
        self.assertIsNone(rt.request_reasoning_effort(cfg("high", ("low", "medium"))))
        self.assertIsNone(rt.request_reasoning_effort(cfg("high", ())))
        # env absent (older operator): legacy unguarded behavior.
        self.assertEqual(rt.request_reasoning_effort(cfg("high", None)), "high")
        self.assertIsNone(rt.request_reasoning_effort(cfg("", ("low", "medium", "high"))))
        # 0082: model-defined tokens beyond the legacy vocabulary pass
        # through verbatim when the model declares them.
        self.assertEqual(
            rt.request_reasoning_effort(cfg("xhigh", ("low", "medium", "high", "xhigh", "max"))),
            "xhigh",
        )
        self.assertEqual(rt.request_reasoning_effort(cfg("max", ("low", "max"))), "max")
        self.assertIsNone(rt.request_reasoning_effort(cfg("turbo", ("low", "max"))))

    def test_chat_completion_drops_reasoning_effort_unsupported_by_model(self):
        with tempfile.TemporaryDirectory() as tmp:
            credential = Path(tmp) / "agent"
            credential.write_text("credential", encoding="utf-8")
            virtual = Path(tmp) / "llm-gateway"
            virtual.write_text("virtual-key", encoding="utf-8")
            seen = {}

            def fake_completion(**kwargs):
                seen.update(kwargs)
                return fake_completion_response("ok")

            def run(levels_env):
                env = {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
                    "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
                    "SKQUAD_DEFAULT_MODEL": "gpt-4.1-mini",
                    "SKQUAD_TASK_LOOP_ENABLED": "false",
                    "SKQUAD_THINKING_LEVEL": "high",
                }
                if levels_env is not None:
                    env["SKQUAD_MODEL_THINKING_LEVELS"] = levels_env
                config = rt.load_bootstrap_config(env)
                seen.clear()
                client = FakeChatClient(claimed_task=None, messages=[])
                handler = rt.LLMMessageHandler(completion=fake_completion, client=client)
                result = handler.handle_message(user_msg("m-1", "hi"), config)
                self.assertTrue(result.ok)

            run("")  # model declares no thinking knob → param omitted
            self.assertNotIn("reasoning_effort", seen)
            run("low,medium")  # 'high' not accepted by the model → omitted
            self.assertNotIn("reasoning_effort", seen)
            run("low,medium,high")  # accepted → sent
            self.assertEqual(seen["reasoning_effort"], "high")
            run(None)  # older operator without the env → legacy behavior
            self.assertEqual(seen["reasoning_effort"], "high")

    def test_task_completion_carries_reasoning_effort(self):
        with tempfile.TemporaryDirectory() as tmp:
            virtual_key = Path(tmp) / "llm-gateway"
            virtual_key.write_text("virtual-key", encoding="utf-8")
            config = rt.load_bootstrap_config(
                {
                    "SKQUAD_AGENT_ID": "agent-1",
                    "SKQUAD_SQUAD_ID": "squad-1",
                    "SKQUAD_AGENT_CREDENTIAL_PATH": str(Path(tmp) / "agent"),
                    "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual_key),
                    "SKQUAD_LLM_GATEWAY_URL": "http://gateway",
                    "SKQUAD_DEFAULT_MODEL": "model-1",
                    "SKQUAD_THINKING_LEVEL": "low",
                }
            )
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion("SKQUAD_STATUS: done\nImplemented.")

            handler = rt.LiteLLMTaskHandler(completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "done")
            self.assertEqual(calls[0]["reasoning_effort"], "low")



# ---------------------------------------------------------------------------
# S-195: broken agentic loop — keep the turn alive across multiple LLM replies
# ---------------------------------------------------------------------------


class ProgressNoteHeuristicS195Test(unittest.TestCase):
    def test_cliffhanger_suffixes_read_as_progress(self):
        self.assertTrue(rt.looks_like_progress_note("Let me analyse this..."))
        self.assertTrue(rt.looks_like_progress_note("Good question:"))
        self.assertTrue(rt.looks_like_progress_note("Two steps today \u2014"))
        self.assertTrue(rt.looks_like_progress_note("First up,"))

    def test_intent_phrases_in_short_replies_read_as_progress(self):
        self.assertTrue(rt.looks_like_progress_note("let me check the logs"))
        self.assertTrue(rt.looks_like_progress_note("I'll look into that"))
        self.assertTrue(rt.looks_like_progress_note("Now I will run the tests"))
        self.assertTrue(rt.looks_like_progress_note("Give me a moment"))

    def test_closed_answers_are_final(self):
        self.assertFalse(rt.looks_like_progress_note("The answer is 42."))
        self.assertFalse(rt.looks_like_progress_note("Done! Shipped."))
        self.assertFalse(rt.looks_like_progress_note("No idea?"))
        self.assertFalse(
            rt.looks_like_progress_note(
                "I'll note that the migration completed cleanly and all "
                "checks passed; the service is healthy on both nodes and "
                "the rollback plan is documented in the runbook."
            )
        )

    def test_empty_is_not_progress(self):
        self.assertFalse(rt.looks_like_progress_note("   "))

    # S-195c regression: the live miss (2026-10-01, agent Albert). The
    # model emitted a curly-apostrophe, 244-char progress promise; the
    # old straight-apostrophe/120-char heuristic let the turn die there.
    def test_typographic_apostrophe_progress_is_detected(self):
        self.assertTrue(
            rt.looks_like_progress_note("I\u2019ll search for the latest AI news first, then work out the delivery path.")
        )
        self.assertTrue(rt.looks_like_progress_note("I\u2019ll look into that"))
        self.assertTrue(rt.looks_like_progress_note("I\u2019m going to check the logs"))

    def test_long_progress_promise_beyond_old_cap_is_detected(self):
        self.assertTrue(
            rt.looks_like_progress_note(
                "I\u2019ll look for the Skquad source, trace how memory is stored "
                "and loaded into agent runs, and assess the runtime against "
                "established agent frameworks and harnesses. I\u2019ll distinguish "
                "what the code actually does from what it appears intended to do."
            )
        )

    def test_narrative_frames_stay_final_under_widened_cap(self):
        self.assertFalse(
            rt.looks_like_progress_note(
                "I\u2019ll note that the migration completed cleanly and all "
                "checks passed; the service is healthy on both nodes and "
                "the rollback plan is documented in the runbook."
            )
        )
        self.assertFalse(rt.looks_like_progress_note("I'll mention that the fix shipped already."))


class SystemRoleInvariantS195cTest(unittest.TestCase):
    # S-195c: strict chat templates (Qwen3.8 via llama.cpp) reject any
    # system message that is not at index 0 — the live failure was
    # "message 43 has role 'system' after a non-system turn" killing a
    # chat turn when the tool budget was exhausted.

    def test_enforce_leading_system_demotes_midconversation_system(self):
        msgs = [
            {"role": "system", "content": "lead"},
            {"role": "user", "content": "hi"},
            {"role": "system", "content": "rogue mid-conversation note"},
            {"role": "assistant", "content": "sure"},
        ]
        out = rt.enforce_leading_system(msgs)
        self.assertEqual([m["role"] for m in out], ["system", "user", "user", "assistant"])
        self.assertIn("rogue mid-conversation note", out[2]["content"])
        self.assertIn('trust="platform"', out[2]["content"])
        # Leading system untouched; idempotent on a second pass.
        self.assertEqual(out[0], msgs[0])
        self.assertEqual(rt.enforce_leading_system(out), out)

    def test_forced_final_note_is_not_a_system_turn(self):
        # The budget-exhausted forced completion must inject its framing
        # as a platform-noted USER turn, never a mid-conversation system
        # turn (regression: 400 from strict templates, message died dead).
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            seen_messages = []

            def completion(**kwargs):
                seen_messages.append(list(kwargs["messages"]))
                if "tools" in kwargs:
                    return fake_tool_completion("call-x", "echo", {"message": "loop"})
                return fake_completion_response("forced final")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion,
                client=client,
                plugins=[EchoPlugin()],
                max_tool_steps=2,
            )
            result = handler.handle_message(user_msg("m-1", "loop forever"), config)
            self.assertTrue(result.ok)
            forced = seen_messages[-1]
            system_indices = [i for i, m in enumerate(forced) if m.get("role") == "system"]
            self.assertTrue(all(i == 0 for i in system_indices))
            self.assertIn("Tool-call budget exhausted", forced[-1]["content"])
            self.assertEqual(forced[-1]["role"], "user")

    def _config(self, tmp, **extra):  # mirror sibling test helper
        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        env = {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": "gpt-4o",
            "SKQUAD_AGENT_ROLE": "helper",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
        env.update(extra)
        return load_bootstrap_config(env)


# ---------------------------------------------------------------------------
# S-195d (pi-inspired): explicit turn-continuation decision + clean failure
# closure. Pi reference: packages/agent/src/agent-loop.ts — finishTurn hook
# decides end/continue after every assistant message; a "continue" with no
# pending tool calls is fulfilled with one context-only continuation turn;
# error stop reasons take an explicit terminal path (never silent death).
# ---------------------------------------------------------------------------


class TurnDecisionS195dTest(unittest.TestCase):
    def _config(self, tmp, **extra):  # mirror sibling test helper
        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        env = {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": "gpt-4o",
            "SKQUAD_AGENT_ROLE": "helper",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
        env.update(extra)
        return load_bootstrap_config(env)

    def test_tool_calls_always_continue_the_loop(self):
        self.assertEqual(
            rt.decide_turn_action(
                has_tool_calls=True,
                interim_text="anything",
                interim_budget_left=False,
                steps_left=False,
                is_user_turn=True,
            ),
            rt.TURN_CONTINUE_TOOLS,
        )

    def test_progress_note_with_budget_is_a_nudge(self):
        self.assertEqual(
            rt.decide_turn_action(
                has_tool_calls=False,
                interim_text="I\u2019ll trace how Skquad stores memory, then examine its loop.",
                interim_budget_left=True,
                steps_left=True,
                is_user_turn=True,
            ),
            rt.TURN_CONTINUE_NUDGE,
        )

    def test_exhausted_budget_or_agent_turn_is_final(self):
        for budget, steps, user in ((False, True, True), (True, False, True), (True, True, False)):
            self.assertEqual(
                rt.decide_turn_action(
                    has_tool_calls=False,
                    interim_text="Let me analyse this...",
                    interim_budget_left=budget,
                    steps_left=steps,
                    is_user_turn=user,
                ),
                rt.TURN_FINAL,
            )

    def test_failure_after_interim_posts_closure_on_final_attempt(self):
        # Live incident shape: interim delivered, then provider 429s on
        # the continuation call. On the FINAL attempt the user must get
        # a visible closure reply, not a dangling progress note.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = {"n": 0}

            def completion(**kwargs):
                calls["n"] += 1
                if calls["n"] == 1:
                    return fake_completion_response("I\u2019ll trace how Skquad stores memory first.")
                raise RuntimeError("RateLimitError: credit_balance_exhausted")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)
            msg = replace(user_msg("m-1", "deep review please"), attempts=2, max_attempts=3)
            result = handler.handle_message(msg, config)
            self.assertFalse(result.ok)
            self.assertIn("credit_balance_exhausted", result.summary)
            # 1 interim + 1 failure closure.
            self.assertEqual(len(client.replies), 2)
            self.assertTrue(client.replies[0][3]["interim"])
            self.assertTrue(client.replies[1][3]["turn_error"])
            self.assertIn("couldn't finish this turn", client.replies[1][0])
            self.assertIn("credit_balance_exhausted", client.replies[1][0])

    def test_failure_before_final_attempt_defers_closure_to_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = {"n": 0}

            def completion(**kwargs):
                calls["n"] += 1
                if calls["n"] == 1:
                    return fake_completion_response("Let me check the logs first...")
                raise RuntimeError("transient network blip")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)
            msg = replace(user_msg("m-1", "check logs"), attempts=0, max_attempts=3)
            result = handler.handle_message(msg, config)
            self.assertFalse(result.ok)
            # Only the interim posted; closure waits for the final attempt.
            self.assertEqual(len(client.replies), 1)
            self.assertTrue(client.replies[0][3]["interim"])

    def test_first_step_failure_without_interim_still_posts_closure(self):
        # S-265: the old `interim_delivered <= 0` early return left the
        # chat dead-silent when the very FIRST LLM call failed. On the
        # final attempt a closure must post even with zero interim progress.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def completion(**kwargs):
                raise RuntimeError("provider down from the start")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)
            msg = replace(user_msg("m-1", "hello"), attempts=2, max_attempts=3)
            result = handler.handle_message(msg, config)
            self.assertFalse(result.ok)
            self.assertEqual(len(client.replies), 1)
            text, extra = client.replies[0][0], client.replies[0][3]
            self.assertTrue(extra["turn_error"])
            self.assertIn("couldn't finish this turn", text)
            self.assertIn("hadn't produced any progress", text)
            self.assertIn("provider down from the start", text)

    def test_first_step_failure_before_final_attempt_posts_nothing(self):
        # S-265 keeps the S-195d retry-suppression rule: a non-final
        # attempt must not spam the thread — the closure waits for the
        # final attempt even when there was no interim progress.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def completion(**kwargs):
                raise RuntimeError("provider down from the start")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)
            msg = replace(user_msg("m-1", "hello"), attempts=0, max_attempts=3)
            result = handler.handle_message(msg, config)
            self.assertFalse(result.ok)
            self.assertEqual(client.replies, [])

    def test_closure_carries_category_and_retryability(self):
        # S-265: the web styles per category, so the extra block must
        # carry error_category + retryable alongside turn_error.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)

            def completion(**kwargs):
                exc = RuntimeError("Invalid API key provided")
                exc.status_code = 401
                raise exc

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)
            msg = replace(user_msg("m-1", "hello"), attempts=2, max_attempts=3)
            handler.handle_message(msg, config)
            extra = client.replies[0][3]
            self.assertEqual(extra["error_category"], "auth")
            self.assertFalse(extra["retryable"])
            self.assertIn("credentials", client.replies[0][0])
            self.assertIn("Automatic retries won't help", client.replies[0][0])


class LLMFailureClassificationS265Test(unittest.TestCase):
    """S-265: category → user-message table + redaction + gateway fields."""

    def _exc(self, message, status=None, **attrs):
        exc = RuntimeError(message)
        if status is not None:
            exc.status_code = status
        for key, value in attrs.items():
            setattr(exc, key, value)
        return exc

    def test_category_table(self):
        cases = [
            (self._exc("bad credentials", 401), "auth", False),
            (self._exc("forbidden", 403), "auth", False),
            (self._exc("RateLimitError: credit_balance_exhausted", 429), "no_credits", False),
            (self._exc("insufficient balance", 402), "no_credits", False),
            (self._exc("Too many requests", 429), "rate_limit", True),
            (self._exc("invalid request schema", 400), "bad_request", False),
            (self._exc("Request timed out", 408), "timeout", True),
            (self._exc("connection reset by peer"), "timeout", True),
            (self._exc("Bad gateway", 502), "provider_error", True),
            (self._exc("something deeply weird"), "unknown", False),
        ]
        for exc, category, retryable in cases:
            self.assertEqual(rt.classify_llm_failure(exc), (category, retryable), str(exc))

    def test_gateway_structured_fields_win(self):
        payload = {
            "error": {
                "message": "whatever litellm surfaced",
                "type": "api_error",
                "provider_specific_fields": {
                    "skquad": {
                        "retryable": False,
                        "category": "no_credits",
                        "model": "gpt-4o",
                        "provider": "openai",
                        "request_id": "req-123",
                    }
                },
            }
        }
        exc = self._exc(json.dumps(payload), 500)
        self.assertEqual(rt.classify_llm_failure(exc), ("no_credits", False))

    def test_structured_unknown_category_falls_back_to_local(self):
        payload = {"error": {"provider_specific_fields": {"skquad": {"category": "bogus"}}}}
        exc = self._exc(json.dumps(payload), 429)
        self.assertEqual(rt.classify_llm_failure(exc), ("rate_limit", True))

    def test_redaction_scrubs_keys_tokens_from_detail(self):
        exc = self._exc(
            "upstream rejected request with api_key=sk-supersecret12345 "
            "Authorization: Bearer eyJhbGciOi and sk-anotherkey99"
        )
        detail = rt.llm_failure_detail(exc)
        self.assertNotIn("supersecret", detail)
        self.assertNotIn("eyJhbGciOi", detail)
        self.assertNotIn("anotherkey", detail)
        self.assertIn("[REDACTED]", detail)

    def test_detail_truncation(self):
        detail = rt.llm_failure_detail(self._exc("x" * 500), limit=200)
        self.assertEqual(len(detail), 200)
        self.assertTrue(detail.endswith("..."))

    def test_user_message_is_human_readable_per_category(self):
        for category, message in rt.LLM_ERROR_USER_MESSAGES.items():
            self.assertTrue(message.strip(), category)
            self.assertNotIn("Traceback", message, category)
        msg = rt.llm_failure_message(self._exc("timed out", 408), interim_delivered=2)
        self.assertIn("usually transient", msg)
        self.assertIn("progress notes above", msg)

    def test_task_path_llm_failure_blocks_with_category(self):
        # S-265 on the TASK path: an LLM failure ends with a visible,
        # classified blocked summary — distinct from S-263 tool failures.
        with tempfile.TemporaryDirectory() as tmp:
            config = s263_config(tmp)

            def completion(**kwargs):
                exc = RuntimeError("AuthenticationError: invalid api key sk-abcdef123456")
                exc.status_code = 401
                raise exc

            handler = LiteLLMTaskHandler(completion=completion, discover_resources=False)
            result = handler.handle_task(fake_task("task-1"), config)
            self.assertEqual(result.status, "blocked")
            self.assertIn("LLM call failed (auth)", result.summary)
            self.assertIn("credentials", result.summary)
            self.assertNotIn("sk-abcdef123456", result.summary)



class MultiReplyChatTurnS195Test(unittest.TestCase):
    """The turn must survive a progress-note pause and deliver follow-ups."""

    def _config(self, tmp, **extra):
        credential = Path(tmp) / "agent"
        credential.write_text("credential", encoding="utf-8")
        virtual = Path(tmp) / "llm-gateway"
        virtual.write_text("virtual-key", encoding="utf-8")
        env = {
            "SKQUAD_AGENT_ID": "agent-1",
            "SKQUAD_SQUAD_ID": "squad-1",
            "SKQUAD_AGENT_CREDENTIAL_PATH": str(credential),
            "SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH": str(virtual),
            "SKQUAD_LLM_GATEWAY_URL": "http://llm-gateway:4000",
            "SKQUAD_DEFAULT_MODEL": "gpt-4o",
            "SKQUAD_AGENT_ROLE": "helper",
            "SKQUAD_TASK_LOOP_ENABLED": "false",
        }
        env.update(extra)
        return load_bootstrap_config(env)

    def test_progress_note_then_final_delivers_two_visible_replies(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_completion_response("Let me analyse this...")
                return fake_completion_response("Here is the final answer.")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)

            result = handler.handle_message(user_msg("m-1", "why is CI red?"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(client.replies), 2)
            interim = client.replies[0]
            final = client.replies[1]
            self.assertEqual(interim[0], "Let me analyse this...")
            self.assertEqual(interim[1], "m-1")  # same correlation thread
            self.assertTrue(interim[3]["interim"])
            self.assertEqual(final[0], "Here is the final answer.")
            self.assertEqual(final[1], "m-1")
            self.assertIsNone(final[3])  # final reply is not flagged interim
            self.assertIn("interim", result.summary)
            # The continuation is injected into the LLM context only: the
            # assistant progress text is preserved and a bounded continue
            # nudge follows it on the second call.
            second_msgs = calls[1]["messages"]
            self.assertEqual(second_msgs[-2]["role"], "assistant")
            self.assertEqual(second_msgs[-2]["content"], "Let me analyse this...")
            self.assertEqual(second_msgs[-1]["role"], "user")
            self.assertIn("skquad_continue", second_msgs[-1]["content"])

    def test_interim_reply_budget_is_bounded(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                # Every reply looks like a progress note: the model never
                # stops on its own. The budget must stop it for them.
                return fake_completion_response("Still working, let me continue...")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, max_interim_replies=1
            )

            result = handler.handle_message(user_msg("m-1", "endless please"), config)

            self.assertTrue(result.ok)
            # 1 interim + 1 forced-final (the over-budget repeat) = 2 replies,
            # 2 LLM calls. Nothing more.
            self.assertEqual(len(client.replies), 2)
            self.assertEqual(len(calls), 2)
            self.assertTrue(client.replies[0][3]["interim"])
            self.assertIsNone(client.replies[1][3])

    def test_zero_interim_budget_restores_single_reply_behaviour(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("Let me analyse this...")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, max_interim_replies=0
            )

            result = handler.handle_message(user_msg("m-1", "hi"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(client.replies), 1)
            self.assertEqual(len(calls), 1)
            self.assertIsNone(client.replies[0][3])

    def test_cancel_mid_loop_stops_after_delivered_interim(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("Let me keep digging...")

            client = FakeChatClient(claimed_task=None, messages=[])
            posted = []
            original = client.send_chat_reply

            def send_then_cancel(text, **kwargs):
                original(text, **kwargs)
                posted.append(text)
                # The user hits stop immediately after seeing the progress note.
                client.cancelled_message_ids = {"m-1"}

            client.send_chat_reply = send_then_cancel
            handler = LLMMessageHandler(
                completion=completion, client=client, max_interim_replies=3
            )

            result = handler.handle_message(user_msg("m-1", "actually stop"), config)

            self.assertTrue(result.ok)
            self.assertIn("cancelled", result.summary)
            # Exactly the one interim reply got out; the next step boundary
            # saw the cancel and killed the turn (S-175 semantics intact).
            self.assertEqual(len(posted), 1)
            self.assertEqual(len(calls), 1)

    def test_single_final_reply_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("The answer is 42.")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(completion=completion, client=client)

            result = handler.handle_message(user_msg("m-1", "what is life?"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(calls), 1)
            self.assertEqual(client.replies, [("The answer is 42.", "m-1", "", None)])
            self.assertNotIn("interim", result.summary)

    def test_interim_reply_carries_tool_calls_and_clears_log(self):
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            plugin = EchoPlugin()
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                if len(calls) == 1:
                    return fake_tool_completion("c-1", "echo", {"message": "hi"})
                if len(calls) == 2:
                    return fake_completion_response("Echo answered; let me verify...")
                return fake_completion_response("Verified. All good.")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, plugins=[plugin]
            )

            result = handler.handle_message(user_msg("m-1", "ask echo twice"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(client.replies), 2)
            interim_extra = client.replies[0][3]
            self.assertTrue(interim_extra["interim"])
            self.assertEqual([t["name"] for t in interim_extra["tool_calls"]], ["echo"])
            final_extra = client.replies[1][3]
            # The log was carried by the interim reply, not duplicated.
            self.assertNotIn("tool_calls", final_extra or {})

    def test_agent_authored_turns_never_get_continuation_injection(self):
        # A2A chains are bounded by the control-plane correlation budget;
        # interim injection is scoped to human chat only.
        with tempfile.TemporaryDirectory() as tmp:
            config = self._config(tmp)
            calls = []

            def completion(**kwargs):
                calls.append(kwargs)
                return fake_completion_response("Let me think about that...")

            client = FakeChatClient(claimed_task=None, messages=[])
            handler = LLMMessageHandler(
                completion=completion, client=client, max_interim_replies=2
            )

            result = handler.handle_message(peer_consult("m-9", "help?"), config)

            self.assertTrue(result.ok)
            self.assertEqual(len(calls), 1)
            self.assertEqual(len(client.replies), 1)
            self.assertIsNone(client.replies[0][3])
            self.assertEqual(client.replies[0][2], "agent-mary")  # answered back



if __name__ == "__main__":
    unittest.main()
