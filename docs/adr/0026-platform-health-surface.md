# ADR-0026: Platform Health Surface on the Dashboard

**Status:** Accepted (2026-12-14, S-431; architecture reviewed by the platform reviewer before implementation)

## Context

The dashboard listed every squad with every agent tile. The Agents and Squads
pages already show that, and it does not scale to a platform with 100 agents.
The platform admin who will own skquad needs a different answer from the
landing page: is the platform itself healthy, and what needs attention?

The admin may not know Kubernetes. Nothing on the page may use Kubernetes
words (pods, replicas, deployments, namespaces).

## Decision

### D1. One endpoint: `GET /api/v1/dashboard/health`

Any signed-in user. It returns the platform services, storage, the Users card
(admins only), the server-side Needs attention counts, recent errors and the
caller's own budget. Blocked tasks and agents in error stay on
`GET /dashboard`, which the page already reads. The full contract is in
`docs/api-design.md`.

### D2. The contract is tool-neutral

Service fields are `id`, `status` (`healthy`, `degraded`, `down`, `stopped`,
`unknown`), `version`, `copies_ready`, `copies_desired`, `up_since`,
`restarts` and `last_restart_at`. Nothing is shaped after a Kubernetes
object. Kubernetes is one implementation; an install on another runtime can
serve the same endpoint from its own status source or from health probes.

### D3. Service status comes from the runtime, read by the API server

Today each service is a Deployment.
- **From the Deployment:** desired copies, ready copies, and the version (the first container's image tag).
- **From its pods, listed by the Deployment's selector:**
  - `up_since` is when the oldest ready copy's containers last started.
  - `restarts` is the container restart count of the current copies.
  - `last_restart_at` is the most recent of those restarts.

Restarts are deliberately not "restarts today". Kubernetes keeps a cumulative
count per container, reset when the pod is replaced, and storing a daily
baseline is not worth a table.

The list of services comes from the chart: `SKQUAD_PLATFORM_SERVICES`, as
`id=namespace/deployment,...` in display order. It includes only the services
the release installs:
- control plane
- LLM gateway
- tool gateway
- browser service (shared mode only)
- terminal service
- memory embedder
- platform operator

The browser service is listed only in shared mode. In per-agent mode it has no
Deployment of its own.

One platform-wide cache serves every caller. It holds one read for 15 s, serves a stale
result while one background read refreshes it, and concurrent first callers
share a single read (3 s timeout). A service that cannot be read is
`unknown`; one failure never hides the others.

HTTP health probes were considered as the primary source. They were rejected
for two reasons: they lose the version and restart information, and the
browser and terminal services have no endpoint the control plane can reach
without new mTLS plumbing. They remain the fallback for a non-Kubernetes
implementation.

### D4. RBAC is pinned by name; the quarantine namespaces get the minimum

- In the release namespace, `apps/deployments get` is pinned (resourceNames)
  to the listed services, and `deployments patch` to the LLM gateway alone
  (the S-GWREG reload). Both were unpinned before.
- The browser and terminal services run in quarantine namespaces (TG-6,
  TG-10). A Role + RoleBinding in each grants the api-server ServiceAccount
  `deployments get` on that one Deployment and `pods list`, nothing else.
  The quarantine is about executing untrusted content. Reading one
  Deployment's metadata there is a small, name-scoped widening.
- `pods list` cannot be pinned by name (Kubernetes RBAC semantics).

Chart/image skew: the chart reaches the cluster before the api-server image.
The new rules only narrow what an older image uses (it patches the gateway
alone) or grant reads it does not make, and it ignores the new env var.

### D5. Active users: `users.last_seen_at`, throttled

Migration 0080 adds `users.last_seen_at`. The OIDC and dev auth paths stamp it
at most once every 5 minutes per user:
- An in-memory throttle per replica keeps ordinary requests write-free (S-427 removed per-request user writes; this keeps that gain).
- The UPDATE's own guard (`last_seen_at <= now - 5 min`) holds across replicas.
- The write runs in the background.

"Active" means seen in the last 15 minutes. Existing rows start NULL: no
backfill from `created_at`, which would claim activity that never happened.
There is no Prometheus gauge for now; the endpoint computes the count on demand.

### D6. Storage

- `pg_database_size(current_database())`
- `pg_total_relation_size('agent_memory')`
- the planner's `reltuples` estimate for the memory count (no full `count(*)` on a large table); exact only for a never-analysed table.

Every signed-in user sees it. There is no growth history for now.

### D7. Recent errors are failures, not decisions

The audit actions counted as errors are:
- `llm.failure`
- `llm.upstream_auth_alert`
- `task.memory_persist_failed`
- `task.tool_events_gap`
- `agent.create_rollback`

`access.denied` is policy doing its job and very frequent, so it is not an
error. The table covers the last 24 hours, newest first: five rows, plus a
count capped at 50. Members see their own squads' rows; admins see every
squad.

### D8. Member visibility

| Section | Platform admin | Member |
|---|---|---|
| Platform services | yes | yes |
| Storage | yes | yes |
| Users card | yes | no (it would only count themselves) |
| Access requests waiting | owner and admin queues | owner queue |
| Undelivered messages, agent changes not applied | yes | no |
| Recent errors | every squad | their squads |
| Budget | platform limit and pace | their own budget and pace |

The provider model catalog stays behind its existing scoping. The dashboard
never returns it.

## Consequences

- The dashboard answers "is the platform healthy" in plain words for any
  signed-in user.
- The API server can read seven named Deployments and list pods in three
  namespaces. A new platform service needs a chart entry in
  `skquad.platformServices` (the RBAC follows the same list) and a label in
  the web UI.
- `scripts/check_platform_services_template.sh` (CI) asserts the env list and
  the pinned RBAC.
