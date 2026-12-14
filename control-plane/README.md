# skquad Control Plane (API Server)

The REST API server (Go). Single entry point: OIDC authN, user RBAC, access
grants, domain CRUD, and durable Kubernetes outbox intents for the `Squad` and
`Agent` CRs the operator reconciles.

- Design: [`docs/api-design.md`](../docs/api-design.md)
- Identity & RBAC: [`docs/identity-security.md`](../docs/identity-security.md)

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

## Current implementation

The API server is runnable in development mode:

```bash
SKQUAD_AUTH_MODE=dev SKQUAD_ADDR=127.0.0.1:8080 go run ./cmd/api
```

By default it uses a process-local in-memory store. Set
`SKQUAD_DATABASE_URL` to use Postgres. Embedded SQL migrations are applied at
startup under a Postgres advisory lock and recorded in `schema_migrations` by
filename and SHA-256 checksum, so multiple API replicas cannot apply migration
files concurrently.

### Authentication mode

`SKQUAD_AUTH_MODE` is required and has no default (S-361). If it is unset,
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
  it together with the chart's own Ingress or IngressRoute (S-394).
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
  NetworkPolicy (ADR-0021 release N+1) does not change this: it leaves port
  8080 open to every pod, because agents call `/api/v1/agents/me/*` there.
- Break-glass (`SKQUAD_BREAKGLASS_*`) is checked before the auth mode, so a
  valid break-glass token works in both modes and from any allowlisted peer.

### Grant-set writes (S-385)

`PUT /api/v1/agents/{id}/permissions` replaces an agent's whole grant set.
`GET` and `PUT` answer an `ETag` (the version of the set). A `PUT` with
`If-Match` is a compare-and-set: `412 precondition_failed` when the set
changed since that read. `SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH=true` (default
`false`) makes `If-Match` required (`428 precondition_required` without
it); leave it off while older web or script clients are deployed, and set
it with `apiServer.extraEnv`.
The counter `permissions_put_without_if_match_total` on `/metrics` counts
`PUT`s that came without `If-Match` (also when the flag is on and they get
`428`): turn the flag on once it stays flat.

### Kubernetes and gateways

Listeners (ADR-0021, S-359):

- `SKQUAD_ADDR` (default `:8080`): the public API (`/api/v1/*`) and
  `/healthz` only. Since release N+1 `/internal/v1/*` and `/metrics` answer
  404 here.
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
to the tool gateway's MCP enumerate endpoint (TG-5); it is not an inbound
credential. The removed `SKQUAD_INTERNAL_IP_GUARD`,
`SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS` and
`SKQUAD_INTERNAL_IP_GUARD_SELECTOR` are ignored if still set.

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

### Implemented slice

- `GET /healthz`
- `GET /api/v1/auth/me` with dev-mode principal provisioning
- Squad CRUD under `/api/v1/squads`
- Agent CRUD for squads
- Agent identity create/rotate endpoints with generated credential and
  LiteLLM virtual-key Secret material when gateway admin credentials are
  configured, stored credential verifier hashes, and public secret references
- Agent registry permission list/set endpoints
- Agent-facing `/api/v1/agents/me` endpoints for task listing, task claiming,
  granted active resource discovery, task start/fenced complete/block, queued
  message send/retry-due list/ack/fail, and status heartbeats
- User-facing agent chat endpoints that enqueue durable messages for owned or
  granted agents
- Board retrieval and task create/update/move/delete
- Access grant create/list/delete
- LLM provider registry create/list/get/update/deprecate
- Generic registry resource create/list/get/update/deprecate for skills, tools,
  APIs, knowledge bases, and project workspaces
- Metering reads for squad, agent, and platform-admin summary views
- Audit log reads for squad owners and platform admins
- Best-effort audit recording for most control-plane mutations; access-grant
  and agent-permission mutations require a pre-mutation audit write and fail
  closed if that write is unavailable
- Durable Kubernetes outbox for `Squad`/`Agent` CR create/update/delete/status
  intents, including the generated squad namespace in `Squad.spec.namespace`
- Consistent JSON error envelopes
- Process-local in-memory store for development and handler tests
- Postgres-backed user/squad/agent/identity/permission/board/task/access-grant/
  registry, metering, audit, message-inbox schema, and agent-memory schema
- Agent task-context endpoint with assigned-task metadata, granted active
  resource descriptors, bounded recent memory, and opt-in completion-summary
  memory writes
- Task execution attempts with worker IDs, active leases, fencing tokens, and
  terminal result summaries stored atomically with task status transitions
- OIDC bearer JWT validation with first-login user provisioning by issuer +
  subject and rejection of explicitly unverified email claims
- Owner/admin/granted-user scoped authorization for squad reads and user chat
- Platform-admin authorization for registry writes
- Agent credential auth for runtime endpoints using one-way credential verifier
  hashes, with credential-ref matching retained only for old rows without hashes
- Assigned `todo`/`in-progress` task state and pending inbox messages mirrored
  into the `Agent` CR so the operator can scale an agent up or keep it warm
  while work remains
- Agent-authenticated work wait endpoint backed by Postgres `LISTEN/NOTIFY`
  for assigned task and ready inbox wake-ups, with the in-memory store polling
  as a development fallback

Next slice: artifact persistence.
