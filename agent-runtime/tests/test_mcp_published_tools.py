"""S-387: the runtime renders the mcp tool list the control plane
publishes (``mcp_tools``) and leaves browser grants to the browser
built-in."""

from __future__ import annotations

import os
import tempfile
import unittest

os.environ.setdefault("SKQUAD_BUILTIN_TOOLS_ENABLED", "false")

from skquad_runtime.runtime import (  # noqa: E402
    McpToolsView,
    ToolCall,
    browser_resource_id,
    is_browser_resource,
    mcp_tools_view,
    resource_prompt_line,
    runtime_resource,
)
from skquad_runtime.synthetic_tools import (  # noqa: E402
    build_mcp_tools,
    granted_mcp_resources,
)

from test_tg5c_mcp_tools import gateway_config, mcp_payload  # noqa: E402


def with_published(payload: dict, tools: object, patterns: object = None) -> dict:
    published: dict = {"tools": tools}
    if patterns is not None:
        published["patterns"] = patterns
    return {**payload, "mcp_tools": published}


def browser_payload(resource_id: str = "browser-1") -> dict:
    return {
        "resource_type": "mcp",
        "resource_id": resource_id,
        "name": "Browser",
        "manifest": {},
        "endpoint_config": {"url": "http://browser.svc/mcp", "driver": "Browser"},
        "constraints": {},
    }


def mcp_list(resources: list, resource_id: str) -> str:
    with tempfile.TemporaryDirectory() as tmp:
        tools = build_mcp_tools(resources, gateway_config(tmp))
    listing = tools[0]
    result = listing.invoke(ToolCall(id="call-1", name="mcp_list", arguments={"resource_id": resource_id}), None)
    return result.content


class McpToolsViewTest(unittest.TestCase):
    def test_absent_or_malformed_reads_as_absent(self) -> None:
        self.assertIsNone(mcp_tools_view(None))
        self.assertIsNone(mcp_tools_view(["get_issue"]))
        self.assertIsNone(runtime_resource(mcp_payload("m1", "GitHub")).mcp_tools)

    def test_cleans_names(self) -> None:
        view = mcp_tools_view({"tools": ["b", " a ", "", "b", 3, None], "patterns": ["x_*", "x_*"]})
        self.assertEqual(view, McpToolsView(tools=("b", "a"), patterns=("x_*",)))
        self.assertEqual(mcp_tools_view({"tools": "nope"}), McpToolsView())

    def test_runtime_resource_carries_the_view(self) -> None:
        resource = runtime_resource(with_published(mcp_payload("m1", "GitHub"), ["get_issue"]))
        self.assertEqual(resource.mcp_tools, McpToolsView(tools=("get_issue",)))


class McpListTest(unittest.TestCase):
    def test_published_list_wins_over_tools_allow(self) -> None:
        payload = with_published(mcp_payload("m1", "GitHub", tools_allow=["*"]), ["get_issue", "list_issues"])
        content = mcp_list([runtime_resource(payload)], "m1")
        self.assertEqual(content, "allowed tools for m1:\n- get_issue\n- list_issues")

    def test_patterns_are_listed(self) -> None:
        payload = with_published(mcp_payload("m1", "GitHub"), ["get_issue"], ["list_*"])
        content = mcp_list([runtime_resource(payload)], "m1")
        self.assertIn("- get_issue", content)
        self.assertIn("- any tool matching list_*", content)

    def test_empty_published_list_is_authoritative(self) -> None:
        payload = with_published(mcp_payload("m1", "GitHub", tools_allow=["get_issue"]), [])
        content = mcp_list([runtime_resource(payload)], "m1")
        self.assertEqual(content, "resource m1: no tools are callable on this resource")

    def test_older_control_plane_falls_back_to_tools_allow(self) -> None:
        resource = runtime_resource(mcp_payload("m1", "GitHub", tools_allow=["get_issue"]))
        self.assertEqual(mcp_list([resource], "m1"), "allowed tools for m1:\n- get_issue")
        bare = runtime_resource(mcp_payload("m2", "Bare"))
        self.assertIn("no allowed tools published", mcp_list([bare], "m2"))


class BrowserGrantTest(unittest.TestCase):
    def test_browser_grants_are_not_mcp_tool_resources(self) -> None:
        browser = runtime_resource(browser_payload())
        plain = runtime_resource(mcp_payload("m1", "GitHub", tools_allow=["get_issue"]))
        self.assertTrue(is_browser_resource(browser))
        self.assertFalse(is_browser_resource(plain))
        self.assertEqual(granted_mcp_resources([browser, plain]), [plain])
        self.assertEqual(browser_resource_id([plain, browser]), "browser-1")
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(build_mcp_tools([browser], gateway_config(tmp)), [])
            tools = build_mcp_tools([browser, plain], gateway_config(tmp))
        enum = tools[0].tools()[0]["function"]["parameters"]["properties"]["resource_id"]["enum"]
        self.assertEqual(enum, ["m1"])

    def test_non_mcp_and_odd_config_are_not_browsers(self) -> None:
        self.assertFalse(is_browser_resource(runtime_resource({**browser_payload(), "resource_type": "rest"})))
        self.assertFalse(is_browser_resource(object()))


class PromptLineTest(unittest.TestCase):
    def test_published_list(self) -> None:
        line = resource_prompt_line(runtime_resource(with_published(mcp_payload("m1", "GitHub", tools_allow=["*"]), ["get_issue"], ["list_*"])))
        self.assertIn("id=m1", line)
        self.assertIn("tools=[get_issue]", line)
        self.assertIn("tool_patterns=[list_*]", line)
        self.assertNotIn("tools=[*]", line)

    def test_empty_published_list(self) -> None:
        line = resource_prompt_line(runtime_resource(with_published(mcp_payload("m1", "GitHub"), [])))
        self.assertIn("tools=none", line)

    def test_fallback_and_browser(self) -> None:
        line = resource_prompt_line(runtime_resource(mcp_payload("m1", "GitHub", tools_allow=["get_issue", " "])))
        self.assertIn("tools=[get_issue]", line)
        self.assertNotIn("tools=", resource_prompt_line(runtime_resource(mcp_payload("m2", "Bare"))))
        browser_line = resource_prompt_line(runtime_resource(browser_payload()))
        self.assertNotIn("id=", browser_line)
        self.assertNotIn("tools=", browser_line)


if __name__ == "__main__":
    unittest.main()
