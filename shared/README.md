# shared

A small Go module of security-critical code that more than one service must
enforce the same way. Keeping one copy means the control plane, the tool
gateway and the egress proxy cannot drift apart on what they allow.

Module path: `github.com/rossbrigoli/skquad/shared`. The consumers use it
through a `replace` directive in their `go.mod`, so a change here takes
effect in all of them at once.

## Packages

| Package | What it does | Used by |
| --- | --- | --- |
| `netguard` | Dial-time SSRF guard. Every outbound dial resolves the name, refuses loopback, private (RFC 1918), CGNAT, link-local, cloud metadata and IPv6 ULA addresses, and pins the connection to the checked IP. If any address in a DNS answer is blocked, the whole name is denied, which defeats DNS rebinding. Also matches the web driver's domain denylist (a content policy, not a security boundary). | tool-gateway, browser-proxy, control-plane (`web_fetch`) |
| `htmltext` | Turns HTML into readable text for agents: drops scripts, styles and comments, keeps the title, and breaks lines at block elements. Dependency-free. | tool-gateway (`web` driver) |
| `mcppolicy` | Folds an MCP grant's policy layers: the enforced policy is resource config AND ceiling AND grant constraints. A malformed layer denies; it never widens access. | tool-gateway (`mcp` driver), control-plane (what it validates and shows the agent) |
| `confirmgate` | Decides whether a call needs the owner's confirmation, from the grant's config and ceiling (`require_confirmation`). | tool-gateway (every typed driver) |

Because the control plane and the gateway run the same `mcppolicy` code, the
MCP tools an agent is told it can call are exactly the ones the gateway lets
through.

## Test

```bash
go vet ./...
go test ./...
```

A change here can change behaviour in three services. Run their tests too:

```bash
(cd ../tool-gateway && go test ./...)
(cd ../browser-proxy && go test ./...)
(cd ../control-plane && go test ./...)
```

Some control-plane tests need a Postgres database; see
[`control-plane/README.md`](../control-plane/README.md).
