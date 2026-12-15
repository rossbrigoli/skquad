"""TG-4d (S-264): synthetic gateway-backed tools for the runtime.

Synthetic tools are NOT loaded plugins (``SKQUAD_PLUGIN_MODULES``) and
NOT platform builtins (``builtin_tools``): they are constructed at wake
time from the fetch-at-wake resource surface (the ``tools`` array the
control plane publishes on granted resources, TG-4) and routed through
the tool gateway. They implement the same ``RuntimePlugin`` protocol
(``name`` / ``tools()`` / ``invoke(call, config)``) so the chat and task
tool loops dispatch to them unchanged via ``invoke_plugin_tool``.

The registry is generic on purpose: future drivers (``mcp_call``,
``browser``, ``ssh``) add a builder to ``SYNTHETIC_TOOL_BUILDERS`` and
join both turn paths the same way. The composition layer in
``runtime.py`` must not make rest-specific assumptions.

Fail-closed contract: a synthetic tool appears ONLY when the agent holds
a qualifying grant AND the runtime is configured for it
(``SKQUAD_TOOL_GATEWAY_URL``). No grant or no gateway URL => the tool is
absent from the schema list entirely, so the model can never request it.

Security: the agent's own credential is read at invoke time from the
credential mount (same ``read_secret_value`` pattern as
``ControlPlaneClient.from_bootstrap``) and sent to the gateway as the
Bearer token. It is never logged; error strings are built from status
codes and gateway-provided messages only.
"""

from __future__ import annotations

import base64
import json
import logging
from typing import Callable, Mapping
from urllib import error, request
from urllib.parse import quote

from .runtime import (
    BootstrapConfig,
    RuntimeResource,
    ToolCall,
    ToolResult,
    is_browser_resource,
    read_secret_value,
)

logger = logging.getLogger(__name__)

# The single synthetic tool name published for REST resources (matches the
# control-plane published schema name, rest_tool_surface.go).
REST_CALL_TOOL_NAME = "rest_call"

# TG-5 slice C: the two synthetic MCP tools. One instance of each covers
# ALL granted mcp resources (resource_id enum = granted ids).
MCP_LIST_TOOL_NAME = "mcp_list"
MCP_CALL_TOOL_NAME = "mcp_call"

# Shared literals (S-268 / S1192): the fail-closed grant-rejection message
# and the gateway JSON content type.
RESOURCE_NOT_GRANTED = "resource not granted"
JSON_CONTENT_TYPE = "application/json"

# Opener injection point for tests (same shape as ControlPlaneClient).
Opener = Callable[[request.Request], object]


class RestCallTool:
    """Synthetic ``rest_call`` plugin: governed REST via the tool gateway.

    One instance covers ALL granted REST resources for the wake: the
    schema's ``resource_id`` enum is the granted-id list, so the model
    can only address resources this agent actually holds a grant for.
    The gateway re-validates everything server-side; this client-side
    check is a fast, network-free rejection (fail-closed).
    """

    name = REST_CALL_TOOL_NAME

    def __init__(
        self,
        gateway_url: str,
        resource_ids: tuple[str, ...],
        methods: tuple[str, ...],
        opener: Opener | None = None,
    ) -> None:
        self.gateway_url = gateway_url.rstrip("/")
        self.resource_ids = resource_ids
        self.methods = methods
        self._opener = opener or request.urlopen

    def tools(self) -> list[Mapping[str, object]]:
        return [
            {
                "type": "function",
                "function": {
                    "name": REST_CALL_TOOL_NAME,
                    "description": (
                        "Call granted REST resources through the tool gateway. "
                        "Credentials are injected at the gateway (never visible to you); "
                        "every call is policy-checked and audited. "
                        "Only the resource_ids, methods and paths in your grants are allowed."
                    ),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "resource_id": {
                                "type": "string",
                                "enum": list(self.resource_ids),
                                "description": "The granted REST resource to call.",
                            },
                            "method": {
                                "type": "string",
                                "enum": list(self.methods),
                                "description": "HTTP method; must be within the resource's effective ceiling.",
                            },
                            "path": {
                                "type": "string",
                                "description": "Relative path under the resource base_url (query string allowed).",
                            },
                            "headers": {
                                "type": "object",
                                "additionalProperties": {"type": "string"},
                                "description": "Optional agent-controlled headers (allowlist: accept, content-type).",
                            },
                            "body": {
                                "type": "string",
                                "description": "Optional request body.",
                            },
                        },
                        "required": ["resource_id", "method", "path"],
                        "additionalProperties": False,
                    },
                },
            }
        ]

    def invoke(self, call: ToolCall, config: BootstrapConfig) -> ToolResult:
        args = call.arguments if isinstance(call.arguments, Mapping) else {}
        resource_id = str(args.get("resource_id", ""))
        # Client-side grant check: never touch the gateway for an id the
        # agent was not granted (defense in depth; the gateway enforces too).
        if resource_id not in self.resource_ids:
            return ToolResult(content=RESOURCE_NOT_GRANTED, ok=False)
        method = str(args.get("method", ""))
        path = str(args.get("path", ""))
        payload: dict[str, object] = {"method": method, "path": path}
        headers_arg = args.get("headers")
        if isinstance(headers_arg, Mapping) and headers_arg:
            payload["headers"] = {str(k): str(v) for k, v in headers_arg.items()}
        body_arg = args.get("body")
        if body_arg is not None and str(body_arg) != "":
            payload["body"] = str(body_arg)

        credential = read_secret_value(config.agent_credential_path) or ""
        url = f"{self.gateway_url}/v1/rest/{quote(resource_id, safe='')}"
        req = request.Request(
            url,
            data=json.dumps(payload).encode("utf-8"),
            headers={
                "Authorization": f"Bearer {credential}",
                "X-Skquad-Agent-ID": config.agent_id,
                "Content-Type": JSON_CONTENT_TYPE,
                "Accept": JSON_CONTENT_TYPE,
            },
            method="POST",
        )
        try:
            with self._opener(req) as response:
                raw = response.read()
        except error.HTTPError as exc:
            # Gateway/policy rejection (4xx/5xx): the LLM must SEE the
            # rejection, so carry it as a successful tool result. The
            # gateway error body is a controlled JSON envelope
            # ({error:{code,message}}); never echo the raw exception
            # (it can carry request headers in its repr).
            body_text = _safe_read_error_body(exc)
            logger.info(
                "rest_call: gateway rejected call for resource=%s: HTTP %s %s",
                resource_id,
                exc.code,
                body_text,
            )
            return ToolResult(
                content=f"gateway rejected the call: HTTP {exc.code} {body_text}".strip(),
                ok=True,
            )
        except Exception as exc:  # noqa: BLE001 — transport failure
            logger.warning(
                "rest_call: gateway transport failure for resource %s: %s",
                resource_id,
                type(exc).__name__,
            )
            return ToolResult(content="tool 'rest_call' failed: gateway unreachable", ok=False)

        try:
            envelope = json.loads(raw.decode("utf-8"))
        except ValueError:
            return ToolResult(content="tool 'rest_call' failed: malformed gateway response", ok=False)
        if not isinstance(envelope, Mapping):
            return ToolResult(content="tool 'rest_call' failed: malformed gateway response", ok=False)
        # Audit-friendly, credential-free trace of the governed call.
        logger.info(
            "rest_call: resource=%s method=%s gateway_status=%s truncated=%s",
            resource_id,
            method,
            envelope.get("status", "?"),
            bool(envelope.get("truncated", False)),
        )
        return ToolResult(content=_render_gateway_envelope(envelope), ok=True)


def _render_gateway_envelope(envelope: Mapping[str, object]) -> str:
    """Map the gateway Response ({status, headers, bodyB64, truncated})."""
    status = envelope.get("status", "?")
    body_b64 = str(envelope.get("bodyB64", "") or "")
    truncated = bool(envelope.get("truncated", False))
    body_text = ""
    if body_b64:
        try:
            body_text = base64.b64decode(body_b64).decode("utf-8", errors="replace")
        except ValueError:
            body_text = "(undecodable body)"
    marker = " [truncated]" if truncated else ""
    return f"HTTP {status}{marker}\n{body_text}"


def _safe_read_error_body(exc: error.HTTPError) -> str:
    """Best-effort, bounded read of the gateway's error envelope."""
    try:
        raw = exc.read(4096)
    except Exception:  # noqa: BLE001
        return ""
    if not raw:
        return ""
    try:
        parsed = json.loads(raw.decode("utf-8", errors="replace"))
    except ValueError:
        return ""
    if isinstance(parsed, Mapping):
        err = parsed.get("error")
        if isinstance(err, Mapping):
            return f"{err.get('code', '')} {err.get('message', '')}".strip()
        # Flat gateway envelope (writeError): {"error": kind, "message": ...}
        if isinstance(err, str) and err:
            msg = parsed.get("message")
            return f"{err} {msg}".strip() if isinstance(msg, str) else err
    return ""


def granted_rest_resources(resources: list[RuntimeResource]) -> list[RuntimeResource]:
    """Rest resources that publish a non-empty ``tools`` array (TG-4)."""
    return [
        resource
        for resource in resources
        if resource.resource_type == "rest" and resource.tools
    ]


def _published_method_enum(tool: Mapping[str, object]) -> object:
    """``parameters.properties.method.enum`` from a published tool schema."""
    parameters = tool.get("parameters")
    if isinstance(parameters, Mapping):
        properties = parameters.get("properties")
        if isinstance(properties, Mapping):
            method_prop = properties.get("method")
            if isinstance(method_prop, Mapping):
                return method_prop.get("enum")
    return None


def _constraint_method_enum(tool: Mapping[str, object]) -> object:
    """``constraints.methods`` fallback carried by the TG-4 surface."""
    constraints = tool.get("constraints")
    if isinstance(constraints, Mapping):
        return constraints.get("methods")
    return None


def _tool_method_items(tool: Mapping[str, object]) -> list[str]:
    """Effective method list for one published rest_call schema: the
    schema's own enum, falling back to the grant constraints."""
    enum = _published_method_enum(tool)
    if not isinstance(enum, list) or not enum:
        enum = _constraint_method_enum(tool)
    if not isinstance(enum, list):
        return []
    items: list[str] = []
    for value in enum:
        item = str(value)
        if item and item not in items:
            items.append(item)
    return items


def _rest_call_method_union(rest_resources: list[RuntimeResource]) -> tuple[str, ...]:
    """Union of the method enums across the granted resources' published
    schemas (parameters.properties.method.enum, falling back to the
    constraints.methods the TG-4 surface carries)."""
    methods: list[str] = []
    for resource in rest_resources:
        for tool in resource.tools:
            if str(tool.get("name", "")) != REST_CALL_TOOL_NAME:
                continue
            for item in _tool_method_items(tool):
                if item not in methods:
                    methods.append(item)
    return tuple(methods)


def build_rest_call_tools(
    resources: list[RuntimeResource], config: BootstrapConfig
) -> list[RestCallTool]:
    """Register the single synthetic rest_call tool (TG-4d contract).

    Present only when (a) at least one granted rest resource publishes a
    tools array AND (b) SKQUAD_TOOL_GATEWAY_URL is configured. Otherwise
    [] — the tool is absent, fail-closed.
    """
    rest_resources = granted_rest_resources(resources)
    if not rest_resources:
        return []
    if not config.tool_gateway_url:
        logger.info(
            "rest_call: %d rest grant(s) present but SKQUAD_TOOL_GATEWAY_URL is unset; "
            "tool not registered (fail-closed)",
            len(rest_resources),
        )
        return []
    resource_ids = tuple(r.resource_id for r in rest_resources if r.resource_id)
    if not resource_ids:
        return []
    methods = _rest_call_method_union(rest_resources)
    return [RestCallTool(config.tool_gateway_url, resource_ids, methods)]


def granted_mcp_resources(resources: list[RuntimeResource]) -> list[RuntimeResource]:
    """MCP resources the agent holds a grant for (TG-5 slice C), browser
    grants excluded (S-387): the browser built-in serves those, with its
    session handling and browser_starting retries.
    """
    return [
        resource
        for resource in resources
        if resource.resource_type == "mcp"
        and resource.resource_id
        and not is_browser_resource(resource)
    ]


class McpListing:
    """What mcp_list shows for one resource. ``authoritative`` is True
    when the control plane published the list (S-387 ``mcp_tools``): an
    empty list then means no tool is callable."""

    __slots__ = ("names", "patterns", "authoritative")

    def __init__(self, names: tuple[str, ...], patterns: tuple[str, ...] = (), authoritative: bool = False) -> None:
        self.names = names
        self.patterns = patterns
        self.authoritative = authoritative


def _mcp_allowed_tool_names(resource: RuntimeResource) -> McpListing:
    """The tools mcp_list shows for a resource.

    S-387: the control plane's published ``mcp_tools`` when present (the
    gateway's own fold over ceiling, grant and drift state). Otherwise
    (an older control plane) the grant's ``constraints.tools_allow``,
    rendered verbatim; wildcard resolution stays the gateway's job.
    """
    view = resource.mcp_tools
    if view is not None:
        return McpListing(view.tools, view.patterns, authoritative=True)
    raw = resource.constraints.get("tools_allow")
    if not isinstance(raw, list):
        return McpListing(())
    names: list[str] = []
    for item in raw:
        name = str(item).strip()
        if name and name not in names:
            names.append(name)
    return McpListing(tuple(names))


def _mcp_confirmation_map(resources: list[RuntimeResource]) -> dict[str, set[str]]:
    """resource_id -> tools marked ``requires_confirmation`` in the
    grant's ``constraints.per_tool`` (subset.go: a grant may tighten but
    never loosen; the gateway driver denies these fail-closed too)."""
    confirmations: dict[str, set[str]] = {}
    for resource in resources:
        per_tool = resource.constraints.get("per_tool")
        if not isinstance(per_tool, Mapping):
            continue
        for tool_name, rule in per_tool.items():
            if isinstance(rule, Mapping) and bool(rule.get("requires_confirmation", False)):
                confirmations.setdefault(resource.resource_id, set()).add(str(tool_name))
    return confirmations


class McpListTool:
    """Synthetic ``mcp_list`` plugin: wake-time discovery of the allowed
    MCP tools per granted resource. Reads ONLY the cached wake surface —
    it never touches the gateway or the network."""

    name = MCP_LIST_TOOL_NAME

    def __init__(self, tools_by_resource: Mapping[str, McpListing]) -> None:
        self.tools_by_resource = tools_by_resource

    def tools(self) -> list[Mapping[str, object]]:
        return [
            {
                "type": "function",
                "function": {
                    "name": MCP_LIST_TOOL_NAME,
                    "description": (
                        "List the MCP tools you may call on a granted mcp resource "
                        "(from your wake-time grant; no network call). "
                        "Use the names with mcp_call."
                    ),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "resource_id": {
                                "type": "string",
                                "enum": sorted(self.tools_by_resource),
                                "description": "The granted MCP resource to enumerate.",
                            },
                        },
                        "required": ["resource_id"],
                        "additionalProperties": False,
                    },
                },
            }
        ]

    def invoke(self, call: ToolCall, _config: BootstrapConfig) -> ToolResult:
        # mcp_list reads only the cached wake surface; the config arg is
        # kept (positional RuntimePlugin protocol) but unused (S1172).
        args = call.arguments if isinstance(call.arguments, Mapping) else {}
        resource_id = str(args.get("resource_id", ""))
        if resource_id not in self.tools_by_resource:
            return ToolResult(content=RESOURCE_NOT_GRANTED, ok=False)
        listing = self.tools_by_resource[resource_id]
        if not listing.names and not listing.patterns:
            if listing.authoritative:
                return ToolResult(
                    content=f"resource {resource_id}: no tools are callable on this resource",
                    ok=True,
                )
            return ToolResult(
                content=(
                    f"resource {resource_id}: no allowed tools published "
                    "(the gateway default-denies unlisted tools)"
                ),
                ok=True,
            )
        # Descriptions are not carried on the agent wake surface (the CP
        # keeps the enumerated snapshot admin-side); names only, compact.
        lines = [f"- {name}" for name in listing.names]
        lines += [f"- any tool matching {pattern}" for pattern in listing.patterns]
        logger.info(
            "mcp_list: resource=%s allowed_tools=%d patterns=%d",
            resource_id,
            len(listing.names),
            len(listing.patterns),
        )
        body = "\n".join(lines)
        return ToolResult(content=f"allowed tools for {resource_id}:\n{body}", ok=True)


class McpCallTool:
    """Synthetic ``mcp_call`` plugin: governed MCP tool invocation via
    the tool gateway. One instance covers ALL granted mcp resources.

    Client-side checks (fail-closed, network-free): the resource must be
    granted, and tools the grant marks ``requires_confirmation`` are
    never auto-executed (the approval flow lands in TG-8; until then a
    confirmation-required tool is a hard no). Tool-name allowlisting and
    wildcard resolution stay the gateway's job — it re-validates every
    call against the effective policy and audits it.
    """

    name = MCP_CALL_TOOL_NAME

    def __init__(
        self,
        gateway_url: str,
        resource_ids: tuple[str, ...],
        confirmation_required: Mapping[str, set[str]],
        opener: Opener | None = None,
    ) -> None:
        self.gateway_url = gateway_url.rstrip("/")
        self.resource_ids = resource_ids
        self.confirmation_required = confirmation_required
        self._opener = opener or request.urlopen

    def tools(self) -> list[Mapping[str, object]]:
        return [
            {
                "type": "function",
                "function": {
                    "name": MCP_CALL_TOOL_NAME,
                    "description": (
                        "Call a tool on a granted MCP resource through the tool "
                        "gateway. Credentials are injected at the gateway (never "
                        "visible to you); every call is policy-checked and audited. "
                        "Discover callable tool names with mcp_list."
                    ),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "resource_id": {
                                "type": "string",
                                "enum": list(self.resource_ids),
                                "description": "The granted MCP resource to call.",
                            },
                            "tool": {
                                "type": "string",
                                "description": "The MCP tool name (see mcp_list).",
                            },
                            "arguments": {
                                "type": "object",
                                "additionalProperties": True,
                                "description": "Tool arguments as a JSON object.",
                            },
                        },
                        "required": ["resource_id", "tool"],
                        "additionalProperties": False,
                    },
                },
            }
        ]

    def invoke(self, call: ToolCall, config: BootstrapConfig) -> ToolResult:
        args = call.arguments if isinstance(call.arguments, Mapping) else {}
        resource_id = str(args.get("resource_id", ""))
        # Client-side grant check: never touch the gateway for an id the
        # agent was not granted (defense in depth; the gateway enforces too).
        if resource_id not in self.resource_ids:
            return ToolResult(content=RESOURCE_NOT_GRANTED, ok=False)
        tool_name = str(args.get("tool", ""))
        if not tool_name:
            return ToolResult(content="mcp_call requires a non-empty 'tool' name", ok=False)
        # Interim confirmation gate (TG-8 lands the approval flow): a tool
        # the grant marks requires_confirmation is NEVER auto-executed.
        if tool_name in self.confirmation_required.get(resource_id, set()):
            logger.info(
                "mcp_call: tool=%s on resource=%s requires admin confirmation; "
                "not executed",
                tool_name,
                resource_id,
            )
            return ToolResult(
                content=(
                    f"tool '{tool_name}' on resource {resource_id} requires admin "
                    "confirmation — not executed"
                ),
                ok=False,
            )
        arguments_arg = args.get("arguments")
        arguments: dict[str, object] = (
            {str(k): v for k, v in arguments_arg.items()}
            if isinstance(arguments_arg, Mapping)
            else {}
        )
        payload: dict[str, object] = {"tool": tool_name, "arguments": arguments}

        credential = read_secret_value(config.agent_credential_path) or ""
        url = f"{self.gateway_url}/v1/mcp/{quote(resource_id, safe='')}/call"
        req = request.Request(
            url,
            data=json.dumps(payload).encode("utf-8"),
            headers={
                "Authorization": f"Bearer {credential}",
                "X-Skquad-Agent-ID": config.agent_id,
                "Content-Type": JSON_CONTENT_TYPE,
                "Accept": JSON_CONTENT_TYPE,
            },
            method="POST",
        )
        try:
            with self._opener(req) as response:
                raw = response.read()
        except error.HTTPError as exc:
            # Gateway/policy rejection (4xx/5xx): the LLM must SEE the
            # rejection, so carry it as a successful tool result. The
            # gateway error body is a controlled JSON envelope
            # ({error:{code,message}}); never echo the raw exception
            # (it can carry request headers in its repr).
            body_text = _safe_read_error_body(exc)
            logger.info(
                "mcp_call: gateway rejected call for resource=%s tool=%s: HTTP %s %s",
                resource_id,
                tool_name,
                exc.code,
                body_text,
            )
            return ToolResult(
                content=f"gateway rejected the call: HTTP {exc.code} {body_text}".strip(),
                ok=True,
            )
        except Exception as exc:  # noqa: BLE001 — transport failure
            logger.warning(
                "mcp_call: gateway transport failure for resource %s: %s",
                resource_id,
                type(exc).__name__,
            )
            return ToolResult(content="tool 'mcp_call' failed: gateway unreachable", ok=False)

        try:
            envelope = json.loads(raw.decode("utf-8"))
        except ValueError:
            return ToolResult(content="tool 'mcp_call' failed: malformed gateway response", ok=False)
        if not isinstance(envelope, Mapping):
            return ToolResult(content="tool 'mcp_call' failed: malformed gateway response", ok=False)
        # Audit-friendly, credential-free trace of the governed call.
        logger.info(
            "mcp_call: resource=%s tool=%s gateway_status=2xx result_keys=%d",
            resource_id,
            tool_name,
            len(envelope),
        )
        # The gateway already wrapped the upstream result as untrusted
        # data; hand the JSON through verbatim.
        return ToolResult(content=json.dumps(envelope), ok=True)


def build_mcp_tools(
    resources: list[RuntimeResource], config: BootstrapConfig
) -> list:
    """Register the two synthetic MCP tools (TG-5 slice C contract).

    Present only when (a) at least one granted mcp resource exists AND
    (b) SKQUAD_TOOL_GATEWAY_URL is configured. Otherwise [] — the tools
    are absent, fail-closed. Exactly ONE mcp_list + ONE mcp_call per
    wake regardless of how many mcp resources are granted.
    """
    mcp_resources = granted_mcp_resources(resources)
    if not mcp_resources:
        return []
    if not config.tool_gateway_url:
        logger.info(
            "mcp: %d mcp grant(s) present but SKQUAD_TOOL_GATEWAY_URL is unset; "
            "tools not registered (fail-closed)",
            len(mcp_resources),
        )
        return []
    resource_ids = tuple(r.resource_id for r in mcp_resources if r.resource_id)
    if not resource_ids:
        return []
    tools_by_resource = {
        rid: _mcp_allowed_tool_names(resource) for rid, resource in zip(resource_ids, mcp_resources)
    }
    confirmation_required = _mcp_confirmation_map(mcp_resources)
    return [
        McpListTool(tools_by_resource),
        McpCallTool(config.tool_gateway_url, resource_ids, confirmation_required),
    ]


# MIG-6 (S-312): ssh_exec — governed SSH diagnostics via the terminal
# service. Phase A of docs/tool-gateway.md §6.6 ("ssh_exec first"): the
# per-command tool surface. The interactive session family
# (ssh_session_*) and the TG-11 apply lane are routable at the gateway
# but not registered to agents in this slice.
SSH_EXEC_TOOL_NAME = "ssh_exec"


class SshExecTool:
    """Synthetic ``ssh_exec`` plugin: one governed command on an
    allowlisted host, executed in the quarantined terminal-service.

    One instance covers ALL granted ssh resources for the wake (the
    schema's ``resource_id`` enum is the granted-id list). The agent
    holds NO ssh credentials: the gateway resolves them from custody
    (CA-minted or BYO static key) and the terminal-service owns the
    wire. Every command is audited BEFORE execution; deny-pattern hits
    surface as a pending-confirmation result the agent retries with
    after owner approval.
    """

    name = SSH_EXEC_TOOL_NAME

    def __init__(self, gateway_url: str, resource_ids: tuple[str, ...]) -> None:
        self.gateway_url = gateway_url.rstrip("/")
        self.resource_ids = resource_ids
        self._opener = request.urlopen

    def tools(self) -> list[Mapping[str, object]]:
        return [
            {
                "type": "function",
                "function": {
                    "name": SSH_EXEC_TOOL_NAME,
                    "description": (
                        "Run one command on an allowlisted host through the skquad "
                        "tool gateway (diagnostic path: logs, status, inspection). "
                        "SSH credentials never enter your sandbox; every command is "
                        "audited before execution. Commands matching denied patterns "
                        "pause for owner confirmation and can be retried with the "
                        "returned confirmation id. No scp, no port-forwarding."
                    ),
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "resource_id": {
                                "type": "string",
                                "enum": list(self.resource_ids),
                                "description": "The granted ssh resource (host inventory) to target.",
                            },
                            "host": {
                                "type": "string",
                                "description": "Target host. Must match the grant's hosts_allow and no hosts_deny pattern.",
                            },
                            "command": {
                                "type": "string",
                                "description": "Shell command to execute on the host.",
                            },
                            "timeout_seconds": {
                                "type": "integer",
                                "description": "Optional exec timeout; the effective timeout is min(requested, ceiling).",
                            },
                        },
                        "required": ["resource_id", "host", "command"],
                        "additionalProperties": False,
                    },
                },
            }
        ]

    def invoke(self, call: ToolCall, config: BootstrapConfig) -> ToolResult:
        args = call.arguments if isinstance(call.arguments, Mapping) else {}
        resource_id = str(args.get("resource_id", ""))
        if resource_id not in self.resource_ids:
            return ToolResult(content=RESOURCE_NOT_GRANTED, ok=False)
        host = str(args.get("host", "")).strip()
        command = str(args.get("command", ""))
        if not host or not command:
            return ToolResult(content="ssh_exec: 'host' and 'command' are required", ok=False)

        payload: dict[str, object] = {
            "tool": SSH_EXEC_TOOL_NAME,
            "host": host,
            "command": command,
        }
        timeout = args.get("timeout_seconds")
        if isinstance(timeout, int) and timeout > 0:
            payload["timeout_seconds"] = timeout

        credential = read_secret_value(config.agent_credential_path) or ""
        url = f"{self.gateway_url}/v1/ssh/{quote(resource_id, safe='')}"
        req = request.Request(
            url,
            data=json.dumps(payload).encode("utf-8"),
            headers={
                "Authorization": f"Bearer {credential}",
                "X-Skquad-Agent-ID": config.agent_id,
                "Content-Type": JSON_CONTENT_TYPE,
                "Accept": JSON_CONTENT_TYPE,
            },
            method="POST",
        )
        try:
            with self._opener(req) as response:
                status = getattr(response, "status", None) or response.getcode()
                raw = response.read()
        except error.HTTPError as exc:
            body_text = _safe_read_error_body(exc)
            logger.info(
                "ssh_exec: gateway rejected call for resource=%s: HTTP %s %s",
                resource_id,
                exc.code,
                body_text,
            )
            return ToolResult(
                content=f"gateway rejected the call: HTTP {exc.code} {body_text}".strip(),
                ok=True,
            )
        except Exception as exc:  # noqa: BLE001 — transport failure
            logger.warning(
                "ssh_exec: gateway transport failure for resource %s: %s",
                resource_id,
                type(exc).__name__,
            )
            return ToolResult(content="tool 'ssh_exec' failed: gateway unreachable", ok=False)

        try:
            envelope = json.loads(raw.decode("utf-8", errors="replace"))
        except ValueError:
            return ToolResult(content="tool 'ssh_exec' failed: malformed gateway response", ok=False)
        if not isinstance(envelope, Mapping):
            return ToolResult(content="tool 'ssh_exec' failed: malformed gateway response", ok=False)

        # 202 pending_confirmation: the deny-pattern gate paused this
        # command. Surface the id + retry contract, never execute-blind.
        if status == 202 or envelope.get("error") == "pending_confirmation":
            conf_id = str(envelope.get("confirmation_id", "") or "")
            return ToolResult(
                content=(
                    "PENDING OWNER CONFIRMATION: this command matched a denied "
                    f"pattern and was NOT executed. confirmation_id={conf_id} — "
                    "after the owner approves, retry the identical command with "
                    "that confirmation id."
                ),
                ok=True,
            )

        logger.info(
            "ssh_exec: resource=%s host=%s exit_code=%s recording=%s",
            resource_id,
            host,
            envelope.get("exit_code", "?"),
            bool(envelope.get("recording_id")),
        )
        return ToolResult(content=json.dumps(dict(envelope)), ok=True)


def granted_ssh_resources(resources: list[RuntimeResource]) -> list[RuntimeResource]:
    """Ssh resources whose published tool surface includes ``ssh_exec``
    (the CP's ssh_tool_surface.go publishes it exactly when an active
    grant exists — the fetch-at-wake contract)."""
    granted: list[RuntimeResource] = []
    for resource in resources:
        if resource.resource_type != "ssh" or not resource.resource_id:
            continue
        names = {str(tool.get("name", "")) for tool in resource.tools}
        if SSH_EXEC_TOOL_NAME in names:
            granted.append(resource)
    return granted


def build_ssh_tools(
    resources: list[RuntimeResource], config: BootstrapConfig
) -> list:
    """Register the single synthetic ssh_exec tool (MIG-6 slice).

    Present only when (a) at least one granted ssh resource publishes
    the ssh_exec surface AND (b) SKQUAD_TOOL_GATEWAY_URL is configured.
    Otherwise [] — absent, fail-closed.
    """
    ssh_resources = granted_ssh_resources(resources)
    if not ssh_resources:
        return []
    if not config.tool_gateway_url:
        logger.info(
            "ssh_exec: %d ssh grant(s) present but SKQUAD_TOOL_GATEWAY_URL is unset; "
            "tool not registered (fail-closed)",
            len(ssh_resources),
        )
        return []
    resource_ids = tuple(r.resource_id for r in ssh_resources if r.resource_id)
    if not resource_ids:
        return []
    return [SshExecTool(config.tool_gateway_url, resource_ids)]


# Generic synthetic-tool registry: future drivers (browser, ssh) append
# their builder here and inherit both turn paths.
SYNTHETIC_TOOL_BUILDERS: tuple[
    Callable[[list[RuntimeResource], BootstrapConfig], list], ...
] = (build_rest_call_tools, build_mcp_tools, build_ssh_tools)


def build_synthetic_tools(
    resources: list[RuntimeResource], config: BootstrapConfig
) -> list:
    """All synthetic tools for this wake (never raises; absent on any gap)."""
    tools: list = []
    for builder in SYNTHETIC_TOOL_BUILDERS:
        try:
            tools.extend(builder(resources, config))
        except Exception as exc:  # noqa: BLE001 — synthetic tools never break a wake
            logger.warning(
                "synthetic_tools: builder %s failed: %s", builder.__name__, type(exc).__name__
            )
    return tools
