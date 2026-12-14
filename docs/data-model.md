# skquad — Data Model (Postgres)

> **Status:** Draft v1 · **Decision:** [ADR-0005](adr/0005-persistence.md)
>
> Single **Postgres** store (with **pgvector**) for domain data, agent
> long-term memory, audit log, metering, and the v1 message queue. This is the
> physical schema behind the [domain model](domain-model.md).
>
> The current schema is implemented as embedded numbered SQL migrations.
> Startup migration execution is serialized with a Postgres advisory lock and
> recorded in `schema_migrations` by filename and SHA-256 checksum.

---

## 1. Conventions

- Primary keys: `uuid` (default `gen_random_uuid()`).
- Timestamps: `timestamptz`.
- Soft deletes where noted (`status`); hard delete for cascaded squad resources.
- Credential values are **never** stored here — only **secret references**.
- `jsonb` for flexible/structured documents (operating model, permissions,
  metadata).

---

## 2. Identity & Users

```sql
CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    oidc_issuer   text,
    oidc_subject  text,
    email         text NOT NULL,
    email_verified boolean NOT NULL DEFAULT false,
    name          text NOT NULL DEFAULT '',
    role          text NOT NULL DEFAULT 'user'
                  CHECK (role IN ('platform_admin', 'user')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    -- 0080 (S-431, ADR-0026): last signed-in request, written at most every
    -- 5 minutes per user; NULL until the first request after 0080.
    last_seen_at  timestamptz NULL
);
CREATE UNIQUE INDEX idx_users_oidc_subject
    ON users(oidc_issuer, oidc_subject)
    WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL;
CREATE INDEX idx_users_email ON users(email);

CREATE TABLE schema_migrations (
    version    text PRIMARY KEY,        -- migration filename, e.g. 0001_init.sql
    checksum   text NOT NULL,           -- SHA-256 of embedded SQL bytes
    applied_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agent_identities (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id      uuid NOT NULL,        -- set when attached to an agent
    subject       text NOT NULL UNIQUE, -- stable agent principal
    credential_ref text,                -- K8s secret ref
    credential_hash text,               -- one-way runtime auth verifier
    virtual_key_ref text,               -- LLM gateway virtual key ref
    created_by    uuid NOT NULL REFERENCES users(id),
    status        text NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'rotated', 'revoked')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    rotated_at    timestamptz
);
```

---

## 3. Squads, Agents, Boards, Tasks

```sql
CREATE TABLE squads (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text NOT NULL,
    mission       text,
    operating_model jsonb,              -- roles + collaboration rules
    owner_id      uuid NOT NULL REFERENCES users(id),
    k8s_namespace text NOT NULL UNIQUE, -- squad-<id>
    status        text NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'archived')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agents (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text NOT NULL,
    squad_id      uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    role          text,                 -- from operating model
    system_prompt text NOT NULL DEFAULT '', -- optional persona for chat/tasks
    identity_id   uuid REFERENCES agent_identities(id),
    credentials_ref text,               -- K8s secret ref
    ai_model_id   uuid REFERENCES ai_models(id),          -- primary model binding (ADR-0010)
    fallback_ai_model_id uuid REFERENCES ai_models(id),   -- optional; must differ from primary
    status        text NOT NULL DEFAULT 'idle'
                  CHECK (status IN ('idle', 'busy', 'error', 'blocked')), -- 0066
    idle_timeout  interval NOT NULL DEFAULT '300s',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (squad_id, name)
);

CREATE TABLE kanban_boards (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    squad_id      uuid NOT NULL UNIQUE REFERENCES squads(id) ON DELETE CASCADE,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tasks (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    board_id      uuid NOT NULL REFERENCES kanban_boards(id) ON DELETE CASCADE,
    title         text NOT NULL,
    description   text NOT NULL DEFAULT '',
    status        text NOT NULL DEFAULT 'todo'
                  CHECK (status IN ('backlog','todo','in-progress','in-review','done','blocked')),
    assignee_agent_id uuid REFERENCES agents(id) ON DELETE SET NULL,
    created_by_type text NOT NULL CHECK (created_by_type IN ('user','agent')),
    created_by_id uuid NOT NULL,        -- user id or agent id (polymorphic)
    position      integer NOT NULL DEFAULT 0,
    metadata      jsonb NOT NULL DEFAULT '{}',
    version       integer NOT NULL DEFAULT 0,  -- optimistic concurrency
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_tasks_board_status ON tasks(board_id, status, position);
CREATE INDEX idx_tasks_assignee ON tasks(assignee_agent_id) WHERE status IN ('todo','in-progress');

CREATE TABLE task_executions (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id          uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    agent_id         uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    worker_id        text NOT NULL,          -- runtime pod/process instance
    fencing_token    text NOT NULL UNIQUE DEFAULT gen_random_uuid()::text,
    status           text NOT NULL DEFAULT 'active'
                     CHECK (status IN ('active','completed','blocked','expired')),
    lease_expires_at timestamptz NOT NULL,
    result_status    text CHECK (result_status IN ('in-review','done','blocked')),
    result_summary   text NOT NULL DEFAULT '',
    started_at       timestamptz NOT NULL DEFAULT now(),
    completed_at     timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_task_executions_task
    ON task_executions(task_id, status, lease_expires_at);
CREATE INDEX idx_task_executions_agent_active
    ON task_executions(agent_id, lease_expires_at)
    WHERE status = 'active';
```

`task_executions` is the durable runtime attempt/result table. The active row's
`fencing_token` must accompany complete/block calls; stale tokens are rejected.
Terminal updates store `result_status` and `result_summary` on the execution in
the same database transaction that moves the task to `in-review`, `done`, or
`blocked`.

### task_tool_events (migration 0078, ADR-0024)

In-pod tool-call events per task execution, as reported by the agent
runtime (claims by the pod, never verified). One row per event; no command
text, file content or URL path, only normalised names, sizes and a
per-tool `fields` allowlist.

```sql
CREATE TABLE task_tool_events (
    execution_id uuid NOT NULL REFERENCES task_executions(id) ON DELETE CASCADE,
    seq          integer NOT NULL CHECK (seq >= 0),
    kind         text NOT NULL CHECK (kind IN ('open','start','call','close')),
    tool, call_id, error_class text NOT NULL DEFAULT '',
    origin       text NOT NULL DEFAULT 'task',  -- task | task_subagent | spawn_subagent
    parent_seq, start_seq, duration_ms, args_bytes, result_bytes integer,
    started_at   timestamptz,                   -- runtime clock, display only
    ok           boolean,
    fields       jsonb NOT NULL DEFAULT '{}',
    received_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (execution_id, seq),
    CHECK ((kind = 'open') = (seq = 0))
);  -- plus a unique index: one close per execution
```

`task_executions` gains the gap check's verdict: `tool_events_status`
(`''` pending, `complete`, `gap`, `not_reported`; rows that existed before
0078 read `not_reported` and are never checked), `tool_events_last_seq`
and `tool_events_checked_at`, with a partial index on the pending ended
rows. Rows go with their task (cascade); a gap's `task.tool_events_gap`
audit row stays. At most 20,002 rows per execution (seq cap 20,000).

---

## 4. Resource Registry

```sql
-- Credential holder: one base_url + api_key_ref shared by N models
-- (renamed from llm_providers in 0011; legacy model columns dropped in 0014).
CREATE TABLE providers (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text NOT NULL UNIQUE,
    kind          text NOT NULL,        -- openai | anthropic | gemini | ollama | ...
    base_url      text NOT NULL,
    api_key_ref   text NOT NULL,        -- secret ref
    api_key_mask  text NOT NULL DEFAULT '', -- 0019
    status        text NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'deprecated')),
    registered_by uuid NOT NULL REFERENCES users(id),
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- The grantable unit (ADR-0010).
CREATE TABLE ai_models (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    provider_id         uuid NOT NULL REFERENCES providers(id) ON DELETE RESTRICT,
    display_name        text NOT NULL,
    model_name          text NOT NULL,   -- LiteLLM/gateway model name
    context_window      integer NOT NULL DEFAULT 0,
    supports_tools      boolean NOT NULL DEFAULT false,
    supports_vision     boolean NOT NULL DEFAULT false,   -- 0031
    pricing             jsonb NOT NULL DEFAULT '{}',      -- per-1M rates + tiering
    long_context_threshold_tokens integer NOT NULL DEFAULT 0,
    gateway_key_fingerprint text NOT NULL DEFAULT '',     -- 0068; key, model and base URL since S-430
    gateway_deployment_id text NOT NULL DEFAULT '',       -- 0083 (S-437); LiteLLM model_info.id of the model's own deployment; '' = not known yet
    status              text NOT NULL DEFAULT 'active'
                        CHECK (status IN ('active','deprecated')),
    registered_by       text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz,
    UNIQUE (provider_id, model_name)
);

-- User -> AI model grants (grants follow people, not squads).
CREATE TABLE user_model_grants (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    grantee_user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    ai_model_id     uuid NOT NULL REFERENCES ai_models(id) ON DELETE CASCADE,
    granted_by      uuid NOT NULL REFERENCES users(id),
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (grantee_user_id, ai_model_id)
);

-- Every other registry type lives in one generic table.
CREATE TABLE registry_resources (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    type          text NOT NULL
                  CHECK (type IN ('skill','tool','api','rest','web','mcp','git','ssh',
                                  'knowledge_base','project_workspace')),
    name          text NOT NULL,
    description   text NOT NULL DEFAULT '',
    endpoint      text NOT NULL DEFAULT '',
    auth_ref      text NOT NULL DEFAULT '',
    manifest      jsonb NOT NULL DEFAULT '{}',
    endpoint_config jsonb NOT NULL DEFAULT '{}',          -- tool gateway (0045)
    policy_ceiling  jsonb NOT NULL DEFAULT '{}',          -- 0045
    risk_tier     text NOT NULL DEFAULT 'low'
                  CHECK (risk_tier IN ('low','medium','high')),
    egress_class  text NOT NULL DEFAULT 'public'
                  CHECK (egress_class IN ('public','internal')),
    owner_user_id uuid REFERENCES users(id),               -- resource owner (0045)
    tools_snapshot jsonb,                                 -- MCP tool snapshot (0047)
    tools_hash    text NOT NULL DEFAULT '',
    tools_enumerated_at timestamptz,
    mcp_drift_pending jsonb,                              -- MCP drift (0048)
    mcp_drift_checked_at timestamptz,
    status        text NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active','deprecated')),
    registered_by uuid NOT NULL REFERENCES users(id),
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (type, name)
);
```

---

## 5. Permissions & Access Grants

```sql
-- Agent → registry resource grants (Layer 2 RBAC, squad-owner managed)
CREATE TABLE agent_permissions (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id      uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    resource_type text NOT NULL
                  CHECK (resource_type IN
                    ('llm_provider','skill','tool','api','rest','web','mcp','git','ssh','knowledge_base','project_workspace')),
    constraints   jsonb NOT NULL DEFAULT '{}',   -- per-grant constraints (TG, 0045)
    resource_id   uuid NOT NULL,
    granted_by    uuid NOT NULL REFERENCES users(id),
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent_id, resource_type, resource_id)
);
CREATE INDEX idx_agent_permissions_agent ON agent_permissions(agent_id);

-- Per-agent built-in tool grants (S-390, ADR-0023, migration 0076). One
-- row per granted built-in; browser is never stored (its Web Browser
-- resource grant governs it). No CHECK on tool_name: reads ignore unknown
-- names, writes validate in Go. granted_by NULL = platform-applied
-- (backfill / new-agent defaults). The system-web agent_permissions row
-- exists iff the agent holds web_fetch here. An AFTER INSERT ON agents
-- trigger (agents_builtin_grant_defaults) also inserts the new-agent
-- defaults, for agents created by a pre-0076 control plane (skew shim).
CREATE TABLE agent_builtin_grants (
    agent_id   uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    tool_name  text NOT NULL,
    granted_by uuid NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, tool_name)
);

-- Constraints of a system-web grant removed together with web_fetch,
-- restored on re-grant so an off/on toggle never widens the grant
-- (S-390, migration 0076). At most one row per agent.
CREATE TABLE agent_system_web_parked (
    agent_id    uuid PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    constraints jsonb NOT NULL,
    parked_at   timestamptz NOT NULL DEFAULT now()
);

-- Cross-user / cross-squad access grants (owner-issued)
CREATE TABLE access_grants (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    squad_id      uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    grantee_type  text NOT NULL CHECK (grantee_type IN ('user','agent')),
    grantee_id    uuid NOT NULL,        -- user id or agent id
    permissions   text NOT NULL DEFAULT 'talk',
    granted_by    uuid NOT NULL REFERENCES users(id),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_access_grants_squad ON access_grants(squad_id);
CREATE INDEX idx_access_grants_grantee ON access_grants(grantee_type, grantee_id);

-- Owner confirmations of gated tool calls (TG-8 slice C, migration 0050;
-- docs/tg8-grant-approvals-spec.md §C). One row per gated call, bound to
-- args_hash; the owner denies, approves once (15-min TTL from approved_at,
-- single use via consumed_at) or approves this and future (standing_grants).
CREATE TABLE pending_confirmations (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    resource_id      uuid NOT NULL REFERENCES registry_resources(id) ON DELETE CASCADE,
    agent_id         uuid NOT NULL,          -- no FK: survives agent deletion
    tool             text NOT NULL,          -- e.g. git_push#acme/api#refs/heads/main
    args_hash        text NOT NULL,
    state            text NOT NULL DEFAULT 'pending'
                     CHECK (state IN ('pending','approved_once','approved_standing','denied','expired')),
    inbox_message_id text NULL,
    requested_by     uuid NOT NULL REFERENCES users(id),  -- resource owner at request time
    denied_reason    text NOT NULL DEFAULT '',
    approved_at      timestamptz NULL,
    consumed_at      timestamptz NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    -- ADR-0025 D4.3, migration 0079: the owner-facing summary the caller
    -- sent with the check (the git push gate lists the gated refs).
    -- Control and format characters other than newline are replaced with a
    -- visible <U+XXXX> marker and it is capped at 2 KiB in Go; the CHECK is
    -- the backstop. NULL when none was sent.
    display          text NULL CHECK (display IS NULL OR octet_length(display) <= 2048)
);
CREATE INDEX idx_pending_confirmations_state ON pending_confirmations(state);
CREATE INDEX idx_pending_confirmations_call ON pending_confirmations(resource_id, tool, args_hash);
-- 0079: /confirmation/check reuses a pending row younger than 24 h for the
-- same (resource, agent, tool, args_hash) instead of opening a second one.
CREATE INDEX idx_pending_confirmations_dedup
    ON pending_confirmations(resource_id, agent_id, tool, args_hash, created_at DESC)
    WHERE state = 'pending';
```

Migration numbering: the runner records each file by name in
`schema_migrations` and applies every file it has not recorded, in name
order, so numbers may have gaps (0072) or arrive out of order: 0079 and
0078 (ADR-0024) touch different tables, and whichever of the two a database
lacks is applied on the next start.

---

## 6. Messaging (v1 queue)

```sql
CREATE TABLE messages (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    from_type     text NOT NULL CHECK (from_type IN ('agent','user')),
    from_id       uuid NOT NULL,
    to_agent_id   uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    squad_id      uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    type          text NOT NULL
                  CHECK (type IN ('consult','delegate','handoff','ping','reply')),
    payload       jsonb NOT NULL DEFAULT '{}',
    status        text NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending','delivered','expired','dead')),
    correlation_id uuid,                -- links a reply to its consult
    attempts      integer NOT NULL DEFAULT 0,
    max_attempts  integer NOT NULL DEFAULT 3,
    next_retry_at timestamptz NOT NULL DEFAULT now(),
    ttl           interval,
    expires_at    timestamptz NOT NULL DEFAULT now() + interval '24 hours',
    terminal_reason text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    delivered_at  timestamptz
);
CREATE INDEX idx_messages_inbox ON messages(to_agent_id, status, created_at)
    WHERE status = 'pending';
CREATE INDEX idx_messages_retry ON messages(to_agent_id, status, next_retry_at)
    WHERE status = 'pending';
CREATE INDEX idx_messages_squad ON messages(squad_id, created_at);
```

Current implementation note: the embedded migration creates this durable inbox
schema, and the control plane exposes enqueue, retry-due inbox listing,
acknowledgement, failure reporting, expiry, and dead-letter transitions.

### inbox_messages (owner notifications, migration 0006)

```sql
CREATE TABLE inbox_messages (
    id            uuid PRIMARY KEY,
    squad_id      uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    from_agent_id uuid REFERENCES agents(id) ON DELETE SET NULL,
    task_id       uuid REFERENCES tasks(id) ON DELETE SET NULL,
    kind          text CHECK (kind IN ('task_completed','action_required')),
    message       text NOT NULL DEFAULT '',
    read_at       timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now()
);
```

Rows are created server-side: automatically on task completion/blocking, or
when an agent calls `POST /agents/me/notify-owner`. They are visible only to
the addressed `user_id`.

---

## 7. Audit Log

```sql
CREATE TABLE audit_log (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_type    text NOT NULL CHECK (actor_type IN ('user','agent','system')),
    actor_id      uuid NOT NULL,
    action        text NOT NULL,        -- e.g. 'squad.create', 'task.assign'
    resource_type text,
    resource_id   uuid,
    squad_id      uuid,
    metadata      jsonb NOT NULL DEFAULT '{}',
    timestamp     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_audit_squad_time ON audit_log(squad_id, timestamp);
CREATE INDEX idx_audit_actor_time ON audit_log(actor_type, actor_id, timestamp);
-- Partition by month for retention (see below).
```

---

## 8. Metering

```sql
CREATE TABLE metering (
    id            bigint GENERATED ALWAYS AS IDENTITY,
    agent_id      uuid NOT NULL,
    squad_id      uuid NOT NULL,
    task_id       uuid REFERENCES tasks(id) ON DELETE SET NULL,
    model         text NOT NULL,
    provider      text NOT NULL,
    input_tokens  bigint NOT NULL DEFAULT 0,
    output_tokens bigint NOT NULL DEFAULT 0,
    cost          numeric(18,8),        -- null if no pricing configured
    currency      text,
    timestamp     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id, timestamp)
) PARTITION BY RANGE (timestamp);
-- Create monthly partitions; retain raw for N months, then aggregate + drop.
CREATE INDEX idx_metering_agent_time ON metering(agent_id, timestamp);
CREATE INDEX idx_metering_squad_time ON metering(squad_id, timestamp);
CREATE INDEX idx_metering_task ON metering(task_id, timestamp);
```

Current implementation note: LiteLLM success callbacks create metering rows
through the internal gateway callback endpoint. Failure callbacks are recorded
as best-effort system audit entries, not metering rows.

---

## 9. Kubernetes Outbox

```sql
CREATE TABLE kubernetes_outbox (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    aggregate_type  text NOT NULL,  -- squad | agent
    aggregate_id    uuid NOT NULL,
    operation       text NOT NULL,  -- upsert/delete squad/agent
    payload         jsonb NOT NULL DEFAULT '{}',
    status          text NOT NULL DEFAULT 'pending',
    attempts        integer NOT NULL DEFAULT 0,
    last_error      text NOT NULL DEFAULT '',
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    locked_until    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
```

- Squad and Agent mutations enqueue Kubernetes CR intents with the domain change
  so Postgres and the Kubernetes mirror request cannot diverge silently.
- Delete events include enough non-secret payload to delete CRs after the domain
  row is gone.
- Workers lease rows with `FOR UPDATE SKIP LOCKED`, apply idempotent Kubernetes
  writes/deletes, and record applied or failed state with retry scheduling.
- Enqueue coalesces: a new event for an aggregate marks its older
  pending/failed events `applied` ("coalesced: superseded…"). A delete is
  never superseded (S-377): ids are never reused, so anything enqueued
  after a delete is a stale upsert.
- An upsert is applied only while its squad/agent row exists (S-377). The
  worker checks before and after the CR write; if the row is gone it
  applies the delete instead (counter
  `outbox_stale_upserts_converted_total{aggregate}`). Events for one
  aggregate can be applied out of order (two API replicas, a batch, or a
  backlog), and server-side apply would otherwise recreate a deleted CR.
  Only "not found" counts as gone; a lookup error fails the event for
  retry.
- A failed apply revives an event coalesced while in flight only when
  its aggregate was deleted (a `delete_*` event exists), so the retry
  applies the delete. An event superseded by a newer upsert stays
  applied, so a stale payload is never re-applied over a newer one.
- `DeleteSquad` locks the squad row before listing its agents, so an agent
  created concurrently is either listed (and gets its `delete_agent`) or
  fails its FK check.
- Raw credential and virtual-key token values are not stored in the outbox.

---

## 10. Agent Long-Term Memory (pgvector)

```sql
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE agent_memory (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id      uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    squad_id      uuid REFERENCES squads(id) ON DELETE CASCADE,
    content       text NOT NULL,        -- bounded summary or durable fact
    raw_content   text NOT NULL DEFAULT '',
    trust_level   text NOT NULL DEFAULT 'raw_model_output',
    provenance    text NOT NULL DEFAULT 'legacy',
    review_status text NOT NULL DEFAULT 'pending_review',
    embedding     vector(1536),         -- dimension matches embedding model
    embedding_model text NOT NULL DEFAULT '',
    source_task_id uuid REFERENCES tasks(id) ON DELETE SET NULL,
    metadata      jsonb NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_memory_agent ON agent_memory(agent_id);
CREATE INDEX idx_memory_squad ON agent_memory(squad_id) WHERE squad_id IS NOT NULL;
CREATE INDEX idx_memory_embedding ON agent_memory
    USING ivfflat (embedding vector_cosine_ops);  -- tune lists for data size
```

- **Per-agent** memory by default; runtime reads always constrain by `agent_id`.
- `squad_id` scopes memories to a squad/task context. Shared squad memory is a
  later policy decision, not implied by setting `squad_id` alone.
- `trust_level` distinguishes raw model output from distilled or verified
  memory. Runtime completion summaries are stored as `raw_model_output` and
  `pending_review`; they are contextual evidence, not trusted instructions.
- Semantic search uses cosine distance on `embedding` only when a query vector
  is supplied. Without a query vector, retrieval falls back to bounded recency.

Current implementation note: the embedded migration creates the pgvector-backed
memory table and indexes. The control plane now persists trust/provenance/review
metadata, optional embedding vectors, scoped recency retrieval, and
embedding-aware storage ranking. Automatic embedding generation, explicit
approval/distillation workflows, and artifact storage are still follow-up
implementation slices.

---

## 11. Relationships (summary)

```
users 1—* squads (owner)
squads 1—1 kanban_boards
squads 1—* agents
agents *—1 agent_identities
agents *—1 ai_models (primary binding; optional fallback)
ai_models *—1 providers
users *—* ai_models via user_model_grants
agents *—* {registry resources} via agent_permissions
squads 1—* access_grants
kanban_boards 1—* tasks
tasks *—1 agents (assignee)
agents 1—* messages (inbox)
{squads,agents} 1—* kubernetes_outbox
agents 1—* agent_memory
agents 1—* metering
squads 1—* metering
```

---

## 12. Partitioning & Retention

| Table | Strategy |
|-------|----------|
| `metering` | Range-partition by `timestamp` (monthly). Retain raw N months; aggregate + drop older. |
| `audit_log` | Range-partition by `timestamp` (monthly). Retain longer (compliance). |
| `messages` | Prune `delivered`/`expired`/`dead` older than a retention window. |
| `kubernetes_outbox` | S-432: the API server prunes applied upserts older than `SKQUAD_OUTBOX_RETENTION_HOURS` (default 24) every `SKQUAD_OUTBOX_SWEEP_INTERVAL_SECONDS` (default 900). Pending and failed rows, every `delete_*` row and the newest applied upsert per aggregate are kept. An unchanged agent status (heartbeat) enqueues at most once per 10 minutes. |
| `agent_memory` | Retain per agent; optional pruning of low-value rows (later). |

---

## 13. Security Notes

- **No raw secrets** in this schema — only `*_ref` (K8s secret references).
- **Kubernetes outbox payloads** include only non-secret CR state and Secret
  references, never raw runtime credentials or gateway keys.
- **Least-privilege DB roles** — the API server, gateway, and operator each get
  a role scoped to the tables they need.
- **Row-level isolation** — squad-scoped queries always filter by `squad_id`
  (enforced in the API layer + RLS optionally).
- **Audit** — all significant writes are mirrored to `audit_log`.

---

## 14. Open Points

- **Embedding dimension** — set to match the chosen embedding model (1536 for
  OpenAI `text-embedding-3-small`; adjust as needed).
- **RLS** — whether to enable Postgres Row-Level Security for squad isolation
  (defense-in-depth; start with app-level enforcement).
- **Metering aggregation** — materialized views / rollups for fast dashboards
  (later).
- **Soft vs hard delete** — confirm per table (squads cascade hard; users/agents
  soft where noted).

## Metering `model_used` (2026-09-25, S-114 drill)

`metering.model` is the model the client requested; `metering.model_used` is the
model that actually served the turn. A fallback-served turn records
`model_used = <fallback model_name>` (verified live: failover →
`drill-fallback-model`, restored primary → `primary-model`).
This is the ADR-0010 Risk-3 mitigation — fallback turns are distinguishable
from primary turns in billing.
