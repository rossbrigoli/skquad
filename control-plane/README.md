# skquad Control Plane (API Server)

The REST API server, written in Go, and the single entry point to skquad.

- It authenticates people (OIDC) and agents (agent credentials), and other
  platform workloads (ServiceAccount tokens).
- It enforces RBAC and grants.
- It owns the domain data in Postgres: squads, agents, tasks, messages,
  resources, grants, models, budgets, memory and audit.
- It writes the `Squad` and `Agent` custom resources that the
  [operator](../operator/README.md) reconciles, through a durable outbox.

See also:

- Design: [`docs/api-design.md`](../docs/api-design.md)
- Identity and RBAC: [`docs/identity-security.md`](../docs/identity-security.md)
- Data model: [`docs/data-model.md`](../docs/data-model.md)

## Layout
```
control-plane/
├── cmd/api/               # API server entrypoint
├── cmd/embed-backfill/    # memory re-embedding job
├── cmd/breakglass-hash/   # break-glass password hash helper
├── internal/httpapi/      # REST handlers and request auth boundary
├── internal/storage/      # Postgres store, in-memory dev store, migrations
├── internal/domain/       # domain entities
├── internal/config/       # env config loader
├── internal/kube/         # Kubernetes client: outbox worker, Squad/Agent CR writer, TokenReview, pods/exec, Secrets, ConfigMap stores
├── internal/…             # auth, breakglass, embeddings, search, egresspolicy, grantlint, promptcompo, metrics, backfill, k8sname
└── go.mod
```

## Run locally

Run the API server in development mode:

```bash
SKQUAD_AUTH_MODE=dev SKQUAD_ADDR=127.0.0.1:8080 go run ./cmd/api
```

By default it uses a process-local in-memory store. Set
`SKQUAD_DATABASE_URL` to use Postgres. Embedded SQL migrations are applied at
startup under a Postgres advisory lock and recorded in `schema_migrations` by
filename and SHA-256 checksum, so multiple API replicas cannot apply migration
files concurrently.

## Authentication mode

`SKQUAD_AUTH_MODE=token` ([ADR-0032](../docs/adr/0032-token-auth-mode.md))
admits Kubernetes ServiceAccount tokens after a TokenReview. It needs
`SKQUAD_K8S_ENABLED=true`, `SKQUAD_TOKEN_AUTH_ADMINS` (comma-separated
`system:serviceaccount:<namespace>:<name>`, each a platform admin) and
optionally `SKQUAD_TOKEN_AUTH_AUDIENCE` (default `skquad-console`). The
service refuses to start otherwise.

`SKQUAD_AUTH_MODE` is required and has no default. If it is unset,
blank, or anything but `oidc` or `dev`, config loading fails and the server
logs `load config: refusing to start` and exits 1. `embed-backfill` serves no
API, so it does not read the auth mode (`config.LoadWithoutAuth`).

- `oidc`: set `SKQUAD_OIDC_ISSUER` and `SKQUAD_OIDC_AUDIENCE` too. The server
  validates OIDC bearer JWTs and provisions users by stable OIDC issuer +
  subject. Email, name, and `email_verified` are treated as profile data.
- `dev`: no login. Every request on the human routes runs as the fixed dev
  principal (`SKQUAD_DEV_EMAIL`, default `dev@skquad.local`;
  `SKQUAD_DEV_NAME`, default `Dev Admin`), which is promoted to
  `platform_admin`. Development only. The server logs a WARN at startup.

Dev mode is fenced:

- It serves only loopback callers: the TCP peer (`r.RemoteAddr`) must be in
  `127.0.0.0/8` or `::1`. `X-Forwarded-For` and similar headers are never read.
  Other callers get `401` with error code `dev_auth_loopback_only`.
- `SKQUAD_DEV_AUTH_ALLOW_REMOTE=true` (default `false`; an unparseable value
  counts as `false`) lifts the loopback limit. The server then logs a louder
  WARN at startup, because any caller that can reach the API is a platform
  admin. The chart sets it from `apiServer.devAuth.allowRemote`, and refuses
  it together with the chart's own Ingress or IngressRoute.
- A request that presents agent credentials is never given the dev
  principal, with or without the flag. Agent credentials are the
  `X-Skquad-Agent-ID` header, or a bearer (scheme matched case-insensitively)
  whose SHA-256 hash is an agent identity's credential hash, so the runtime's
  credential is caught with or without the header. Such a request gets `401`
  with error code `agent_credentials_not_accepted`. If the hash lookup fails
  the request gets `503 credentials_check_unavailable`, never the principal.
  The agent routes (`/api/v1/agents/me/*`, `/api/v1/tools/*`) keep their own
  agent-credential auth and are unaffected.
- An agent that sends no credentials at all looks like any other caller. The
  loopback limit is what keeps agent pods out by default. With
  `SKQUAD_DEV_AUTH_ALLOW_REMOTE=true`, any pod that can reach the API, agent
  pods included, gets platform admin that way. The api-server's ingress
  NetworkPolicy ([ADR-0021](../docs/adr/0021-cp-internal-workload-identity.md)) does not change this: it leaves port
  8080 open to every pod, because agents call `/api/v1/agents/me/*` there.
- Break-glass (`SKQUAD_BREAKGLASS_*`) is checked before the auth mode, so a
  valid break-glass token works in both modes and from any allowlisted peer.

## Grant-set writes

`PUT /api/v1/agents/{id}/permissions` replaces an agent's whole grant set.
`GET` and `PUT` answer an `ETag` (the version of the set). A `PUT` with
`If-Match` is a compare-and-set: `412 precondition_failed` when the set
changed since that read. `SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH=true` (default
`false`) makes `If-Match` required (`428 precondition_required` without
it). Turn it on only once every web and script client sends `If-Match`;
set it with `apiServer.extraEnv`.
The counter `permissions_put_without_if_match_total` on `/metrics` counts
`PUT`s that came without `If-Match` (also when the flag is on and they get
`428`): turn the flag on once it stays flat.

## Listeners, Kubernetes and gateways

The server has three listeners
([ADR-0021](../docs/adr/0021-cp-internal-workload-identity.md)):

- `SKQUAD_ADDR` (default `:8080`): the public API (`/api/v1/*`) and
  `/healthz` only. `/internal/v1/*` and `/metrics` answer 404 here.
- `SKQUAD_INTERNAL_ADDR` (default `:8081`): `/healthz` and `/internal/v1/*`
  for internal callers only. Gateway routes accept only a projected
  ServiceAccount token, checked with TokenReview against
  `SKQUAD_INTERNAL_AUDIENCE`; usernames map to roles through
  `SKQUAD_INTERNAL_WORKLOAD_ROLES` (exact names, roles `gateway` and
  `drift`). Drift routes keep `SKQUAD_DRIFT_INGEST_TOKEN`. Without an
  audience or Kubernetes, the gateway routes answer 503. A
  kube-apiserver audience (`https://kubernetes.default.svc[.cluster.local]`,
  `k3s`, `rke2`) or a `default` ServiceAccount in the role map fails
  startup. Bearers that are not a JWT with a live `exp` and the audience
  in `aud` get 401 without a TokenReview. TokenReviews for cache misses
  are rate limited (10 burst, 1/s per source IP; 40 burst, 20/s in total);
  over the limit the route answers 503 `internal_auth_unavailable`.
  `X-Skquad-Internal-Token` is accepted on no route.
- `SKQUAD_METRICS_ADDR` (default `:9091`): `/metrics`, the only listener
  serving it.

`SKQUAD_GATEWAY_INTERNAL_TOKEN` is the shared token the control plane sends
to the tool gateway's MCP enumerate endpoint; it is not an inbound
credential.

Kubernetes custom-resource writes are disabled by default. Set
`SKQUAD_K8S_ENABLED=true` to start the outbox worker that mirrors squad/agent
mutations into the Kubernetes API for the operator. Optional settings:

- `SKQUAD_K8S_API_BASE` (default `https://kubernetes.default.svc`)
- `SKQUAD_K8S_NAMESPACE` (default `skquad-system`)
- `SKQUAD_K8S_TOKEN_FILE` (default service-account token path)
- `SKQUAD_K8S_GROUP_VERSION` (default `skquad.io/v1`)
- `SKQUAD_K8S_INSECURE` (default `false`, development only)
- `SKQUAD_AGENT_IMAGE` (default `skquad/agent-runtime:0.1.0`)
- `SKQUAD_CONTROL_PLANE_URL` (optional runtime callback URL written to Agent CRs)
- `SKQUAD_LLM_GATEWAY_URL` (optional gateway URL written to Agent CRs)
- `SKQUAD_LITELLM_ADMIN_URL` (optional LiteLLM management URL; defaults to
  `SKQUAD_LLM_GATEWAY_URL`)
- `SKQUAD_LITELLM_MASTER_KEY` (optional LiteLLM admin key; when set, agent
  identity create/rotate provisions a real LiteLLM virtual key)
- `SKQUAD_GATEWAY_CALLBACK_TOKEN` (optional internal bearer token enabling
  LiteLLM gateway metering/failure callbacks into `/api/v1/gateway/metering`)

## What the API covers

Human routes live under `/api/v1`. Agent routes live under
`/api/v1/agents/me/*` and `/api/v1/tools/*`, and use agent credentials.

| Area | Highlights |
| --- | --- |
| Identity | `GET /api/v1/auth/me`; OIDC users provisioned on first login by issuer and subject; platform roles; break-glass access. |
| Squads and agents | Squad and agent CRUD; agent identities with generated credentials and LiteLLM virtual keys; model binding with fallback; agent flavors; resource sizing. |
| Tasks and board | Board, task CRUD and moves, dependencies, rework. Task executions with worker IDs, leases and fencing tokens. A reaper requeues dead executions, and a stuck-task scanner flags stalled ones. |
| Messaging and chat | A durable agent inbox with retry, expiry and dead letters; attachments; user chat with cancel and reset; peer chat history; slash commands. Chat replies can stream over SSE through the chat stream hub ([ADR-0031](../docs/adr/0031-streaming-chat-replies.md)). |
| Work wake-ups | An agent long-poll for assigned tasks and ready inbox messages, backed by Postgres `LISTEN/NOTIFY`. Pending work is mirrored into the `Agent` CR, so the operator scales the agent up. |
| Scheduling | Scheduled jobs (routines) for agents and users; `wait_for`. |
| Resource registry | Providers and models, REST, MCP (enumeration, published tools, drift), SSH, Git, web fetch and browser resources, with server-side credentials. |
| Grants and approvals | Access grants, per-agent grant sets (`ETag` and `If-Match`), built-in tool grants, standing grants, grant requests, confirmations for gated actions, exec risk tiers with owner approvals ([ADR-0028](../docs/adr/0028-exec-risk-tiers.md)). |
| Egress | Each squad's egress host list and private-CIDR grants, mirrored into the `Squad` CR for the operator and the shared proxy ([ADR-0029](../docs/adr/0029-agent-egress-proxy.md)). |
| Memory | Agent memory read, search (semantic, through the embedder), import, delete and compaction plans. |
| Prompts | Organization, squad and agent prompt layers; prompt templates. |
| Cost | Metering from the LLM gateway and tool gateway; budgets with enforcement; squad, agent and platform cost views. |
| Audit | Audit log queries; tool-call events from agent pods. Access-grant and permission changes write their audit row first and fail closed. |
| Operations | Dashboard and platform health ([ADR-0026](../docs/adr/0026-platform-health-surface.md)), notifications and retention, drift reports, admin settings (such as the embedder runtime). |
| Internal | `/internal/v1/*` on the internal listener: gateway policy, credentials, confirmation check and consume, resource usage, drift ingest. |

Errors use one JSON envelope. Without `SKQUAD_DATABASE_URL`, an in-memory
store serves development and handler tests.

## Test

```sh
cd control-plane
go vet ./...
go test ./...
```

Store tests that need Postgres read `SKQUAD_TEST_DATABASE_URL` and skip
without it:

```sh
SKQUAD_TEST_DATABASE_URL=postgres://user:pass@localhost:5432/skquad_test?sslmode=disable go test ./...
```
