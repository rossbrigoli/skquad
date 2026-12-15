# ADR-0023: Per-Agent Built-in Tool Grants

- **Status:** Accepted (2026-12-13; Ross decided the product shape, the
  reviewer the architecture)
- **Date:** 2026-12-13
- **Deciders:** Ross, the reviewer, Claude Code
- **Implements:** card S-390 (PR A: control plane + docs; PR B: web; PR C:
  agent runtime)
- **Implemented:** PR A #446, PR B #449, PR C #448 (2026-12-13). Phase 2
  endpoint gates: S-390 phase 2 (2026-12-15). Filtering the prompt's tool
  catalog per agent is still open.
- **Amends:** [ADR-0012](0012-builtin-platform-tools.md). A built-in's
  platform flag is no longer the only gate: the agent must also hold the
  tool's grant.

## Context

ADR-0012 made built-in tools a platform-wide switch: a platform admin
enables `exec`, `web_fetch`, `read`, and so on, and every agent gets every
enabled tool. A squad owner cannot keep the shell away from one agent while
another agent in the same squad uses it, and cannot give one agent the web
without giving it to all.

Resource grants (`agent_permissions`, ADR-0015) are per agent, but they
point at registry resources. Built-ins are not resources. The one built-in
that already depended on a grant, `web_fetch` through the tool gateway, used
the seeded `system-web` resource (migrations 0046 and 0071). The 0071
trigger granted it to every new agent while the platform flag was on.

## Decision

### D1. Groups (domain constant)

Built-ins are granted per agent, shown in groups (`domain.BuiltinToolGroups`,
ordered):

| Key | Label | Tools |
|-----|-------|-------|
| `files` | File Permissions | read, write, edit, apply_patch |
| `memory` | Memory | memory_search |
| `scheduling` | Scheduling | cron, wait_for |
| `sessions` | Sessions | sessions_list, sessions_history, session_status |
| `board` | Kanban Board | board.create_task, board.assign, board.claim, board.complete, board.block, board.unblock, board.reopen, board.request_changes, board.approve |
| `messaging` | Messaging | send_message, send_inbox, notify_owner |
| `subagents` | Subagents | spawn_subagent |
| `web` | Web Permissions | web_fetch, web_search |
| `shell` | Shell | exec, process |

`browser` is in no group. The Web Browser resource grant (an `mcp` grant on
a `driver=browser` resource, ADR-0014/ADR-0022) still governs it. Every
other built-in is in exactly one group; a test enforces this.

**Group membership is privilege-bearing.** Grants are stored per tool, so
adding a tool to a group does not give it to existing agents. It reaches new
agents through the defaults (D3) when its group is a default group, and any
agent whose owner grants it. Handing it to existing agents needs a
migration that decides so explicitly. Moving a tool between groups changes
only the UI grouping.

### D2. Storage: one row per (agent, tool)

The UI grants per group with per-tool toggles, so storage is per tool. The
new table is `agent_builtin_grants` (migration 0076). It is separate from
`agent_permissions` because built-ins are not registry resources:

```sql
CREATE TABLE agent_builtin_grants (
    agent_id   uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    tool_name  text NOT NULL,
    granted_by uuid NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, tool_name)
);
```

- `tool_name` has no CHECK constraint (unlike `builtin_tools_config`). Reads
  ignore names this control plane does not know
  (`domain.CanonicalBuiltinGrants`) and never fail on them. Writes reject
  unknown names and `browser` with 400. A write keeps stored rows with
  unknown names, so a rollback or a newer replica never loses grants.
- `granted_by` is NULL for grants the platform applied (the 0076 backfill and
  the new-agent defaults), and the acting owner for
  `PUT /builtin-grants`. The store does not know who created an agent;
  the `agent.create` audit entry records that. A row that stays granted
  keeps its `granted_by` and `created_at`.
- The MemoryStore has the same behaviour (dev and handler tests).
- A second, small table `agent_system_web_parked (agent_id PK → agents ON
  DELETE CASCADE, constraints jsonb, parked_at)` keeps the system-web
  constraints across a `web_fetch` revoke (D6).

### D3. Defaults and backfill

- **New agents** get every group except `web` and `shell`.
  `CreateAgent` inserts them in the same transaction as the agent row (the
  MemoryStore does it under the same lock).
- **Skew shim:** 0076 also installs an `AFTER INSERT ON agents` trigger
  (`agents_builtin_grant_defaults`) that inserts the same default list
  `ON CONFLICT DO NOTHING`. An agent inserted by a control plane older than
  0076 (the other replica during the rolling update, or after an image
  rollback) would otherwise have no grant rows, and so no built-in tools at
  all on the new image, for good: 0076 never runs again. For the new image
  the trigger is a no-op (Go inserts the same rows in the same
  transaction). A test pins the trigger's list to
  `domain.DefaultNewAgentBuiltinGrants()`. The list holds no `web_fetch`, so
  the trigger derives no system-web. **Retired (S-392, migration 0086):**
  once every running control plane was past 0076 and no rollback past it
  was supported, 0086 dropped the trigger and its function. `CreateAgent`
  is now the only place new-agent defaults are decided, and changing them
  needs no migration. An agent row inserted without `CreateAgent` gets no
  grants.
- **Existing agents** (migration 0076) get every tool of every group, which
  is today's surface, with one exception for `web_fetch` (below). The
  backfill list must equal `domain.AllGrantableBuiltinTools()`; a test
  enforces this.
- **`web_fetch` in the backfill respects owner revocations.** Before S-390
  the system-web grant was the owner's switch for gateway `web_fetch`: the
  pre-S-390 agent page lists it with a Revoke button, and the 0071 trigger
  only fired on INSERT, so a revocation stuck. 0076 therefore backfills
  `web_fetch` only where it cannot undo an owner's decision:
  - the agent holds system-web today, or
  - the platform `web_fetch` flag is off. Then 0046/0071 never granted
    system-web to agents created meanwhile, so a missing row is not
    evidence of a revocation. The grant stays inert while the flag is off
    (D6).

  With the flag on, an agent without system-web was cut off by its owner,
  or was created before the flag was turned on (the S-324 gap). It gets
  every other tool, including `web_search`, which system-web never gated,
  but not `web_fetch`; its owner can grant it. The residual edge: an
  owner revoked system-web while the flag was on, the flag was later
  turned off, and 0076 ran then. That agent gets `web_fetch` back, inert
  until an admin turns the flag on again.

### D4. API

```
GET /api/v1/agents/{agentID}/builtin-grants          squad owner only
  -> 200 { "agent_id", "groups": [ {"key","label","tools":[{"name","granted","enabled"}]} ],
           "granted": [names, canonical], "etag": "<sha256 hex>" }
     ETag: "<sha256 hex>"   Cache-Control: private, no-cache

PUT /api/v1/agents/{agentID}/builtin-grants          squad owner only
  If-Match: "<etag>"        (required)
  body: { "tools": [names] }   # the full granted set; [] revokes all
  -> 200 same view | 400 bad_request / unknown_builtin_tool / builtin_not_grantable
     | 401 | 403 forbidden | 404 | 412 precondition_failed | 428 precondition_required
```

- Auth is `loadOwnedAgent`, as for `/permissions`: platform admins who do
  not own the squad get 403.
- `enabled` is the platform flag. A granted tool reaches the runtime only
  while it is also enabled.
- The ETag is `sha256("\n".join(canonical granted set))`. Both stores'
  compare-and-set uses the same function. If-Match accepts weak tags and
  comma lists. `*` is refused with 428, because the endpoint needs the
  version the client actually read.
- The body carries `etag` as well as the header. The web OIDC proxy
  (`web/src/app/proxy/[...path]/route.ts`) forwards only `Content-Type` and
  `X-Total-Count` back to the browser, and only `Authorization`, `Accept`
  and `Content-Type` upstream. **PR B must forward the `If-Match` request
  header** through the proxy.
- A change writes the audit entry `agent_builtin_grants.set` in the same
  transaction as the grant change (S-86), with metadata
  `{added, removed, granted}`, plus `system_web_constraints_parked` or
  `system_web_constraints_restored` when a `web_fetch` change parks or
  restores owner-narrowed system-web constraints (D6). An unchanged set
  returns 200 and writes nothing.

### D5. Enforcement (phase 1)

1. `GET /api/v1/agents/me/tools` is per agent:
   `enabled = platform flag AND granted`. `browser` keeps the platform flag
   alone. The runtime registers only enabled tools
   (`build_builtin_tools`), so the runtime needs no change to enforce this.
   The body adds `agent_id`, which the runtime ignores, so two agents with
   identical grants still get different ETags. The response is
   `Cache-Control: private, no-cache`. There is no shared cache in the path;
   the runtime cache is per process and per agent credential.
2. `POST /api/v1/tools/web_search` also requires the `web_search` grant:
   403 `{code: "tool_not_granted"}`. The platform-flag check stays first
   (403 `tool_disabled`).
3. `POST /api/v1/tools/web_fetch` requires the `web_fetch` grant on both
   paths: 403 `tool_not_granted`, after the platform-flag check. On the
   direct path (`SKQUAD_WEBFETCH_VIA_GATEWAY=false` or no gateway) this
   endpoint is the agent's only route to the internet, so it cannot wait
   for phase 2 (review of #446). Through the gateway, the agent is
   additionally gated by the system-web grant, which follows the
   `web_fetch` grant and is live only while the platform flag is on (D6).

**Revocation applies at the agent's next wake.** The runtime fetches
`/agents/me/tools` once per wake (with ETag) and keeps the tool list for
that wake. A wake in progress keeps the tools it started with.
Server-backed tools are gated immediately where phase 1 checks them
(`web_search` and `web_fetch`, on both paths).

### D6. The system-web invariant

An agent holds the system-web resource grant (`SystemWebResourceID`,
`agent_permissions` type `web`) **if and only if** it holds the `web_fetch`
built-in grant. The Go store is the only place that derives it, in both
directions:

- `CreateAgent` syncs it from the defaults (which do not include
  `web_fetch`, so new agents get no system-web).
- `SetAgentBuiltinGrants` inserts the row when `web_fetch` is granted and
  deletes it when `web_fetch` is revoked. An existing row keeps its
  constraints. A change re-syncs the Agent CR through the outbox, as any
  grant change does.
- `PUT /agents/{id}/permissions` (`SetAgentPermissions`) works the other
  way round. A set that explicitly **adds** system-web grants `web_fetch`
  with it (`granted_by` = the owner); one that explicitly **drops** it
  revokes `web_fetch`. Both happen in the same transaction as the
  permission write, and the `agent_permissions.set` audit metadata records
  `builtin_web_fetch: granted|revoked`. This keeps the pre-S-390 web UI
  (0.1.491), whose Grant access dialog and Revoke button go through
  `/permissions`, a working web switch until PR B ships. A set that leaves
  system-web as stored re-derives the row from `web_fetch`, so a skewed
  state never blocks an owner. Constraints on the system-web grant are
  edited here.
- Both writers take the agent row lock (`SELECT … FOR NO KEY UPDATE`). It
  serialises them per agent but does not block the `FOR KEY SHARE` lock
  that every FK insert referencing the agent takes. `FOR UPDATE` would
  deadlock against a concurrent grant-request approval
  (`GrantAgentPermission`) and stall the agent's message, task and
  metering inserts for the length of the transaction.
- Migration 0076 derives system-web from the `web_fetch` rows it just
  backfilled (D3), so it only adds the row where the flag was off. It also
  **drops the 0071 `agents_grant_system_web` trigger and its function**:
  with the trigger in place, a new agent would get system-web without
  `web_fetch` whenever the platform flag is on.
- Grant requests for system-web are refused (409
  `system_web_follows_web_fetch`): on creation, and on approval before any
  state change, which covers requests filed before S-390. An agent asks
  for the web through its owner, not through a resource request.

**Revoking never loses the owner's narrowing.** When the removed system-web
row has non-empty constraints (for example `deny_domains`), they are
parked in `agent_system_web_parked` (one row per agent, migration 0076).
A later re-grant of `web_fetch` restores them instead of inserting `{}`,
which would silently widen the grant to the resource ceiling. Parking
applies to every removal path (built-in revoke, an explicit drop through
`/permissions`, skew re-derivation). An explicit add through
`/permissions` uses the request's constraints and clears the parked copy.
The `agent_builtin_grants.set` audit metadata records
`system_web_constraints_parked` or `system_web_constraints_restored`.

**The platform flag still decides whether the grant is live.** 0046 and
0071 granted system-web only while the platform `web_fetch` flag was on.
Now an owner can grant `web_fetch`, and so system-web, whatever the flag
says, and the tool gateway's `/v1/web/fetch` checks only for a `web` grant
in the agent's policy snapshot. So the control plane applies the flag when
it builds that snapshot: `GET /internal/v1/policy` (and `activeGrantFor`,
used by the confirmation and credential checks) leaves the system-web
grant out while the flag is off. A missing flag row counts as off. The
gate is applied at read time, so toggling the flag needs no re-derivation
of stored grants and reaches the gateway within its policy TTL (default
30 s). The control plane also still checks the flag on
`POST /tools/web_fetch` and in `/agents/me/tools`. Owner-registered `web`
resources are explicit resource grants and are not gated by the built-in
flag (unchanged).

### D7. Owner tools view

`GET /api/v1/agents/{agentID}/tools` gains per built-in:

- `group`: the group key. Empty for `browser`.
- `granted`: a boolean. Absent for `browser`, which has no built-in grant.
- the new reason `not_granted`.
- `reason_kind`, one of `not_granted`, `disabled_by_platform`,
  `gated_by_other_grant`, `gateway_not_configured` or `squad_policy`.

Precedence is `disabled_by_platform`, then `not_granted`, then the tool's
own gates. The existing reason codes stay (`needs_browser_grant`,
`needs_web_grant`, `disabled_by_platform`, `gateway_not_configured`,
`requires_leader_capability`, `leader_approval_disabled`). Web 0.1.491
renders unknown codes by replacing `_` with spaces, so `not_granted` shows
as "not granted". An ungranted `web_fetch` reports `not_granted`.
`needs_web_grant` (kind `gated_by_other_grant`) remains only for a granted
`web_fetch` whose system-web resource is missing or inactive.

## Consequences

### Version skew (2 API replicas, rolling update)

- **Old replica during the rollout:** after 0076 has run, an agent created
  by an old replica gets the default grants from the skew-shim trigger
  (D3) and, like any new agent, no system-web. The old replica's own
  `/agents/me/tools` ignores grants, so the agent briefly sees the full
  platform set until a new replica answers.
- **Rolling the control-plane image back after 0076:** the old code
  neither writes nor reads built-in rows, and the trigger keeps giving new
  agents their defaults, so rolling forward again needs no repair. (Since
  0086, S-392, an image older than 0076 is no longer supported: the
  trigger is gone, so agents it created would get no built-in grants.) Two
  behaviours change while the old image runs: new agents get no system-web
  (the 0071 trigger is gone; S-324's web_fetch 502 for them), and the old
  `/permissions` handler neither flips `web_fetch` nor parks constraints.
  An agent whose system-web was changed under the old image is re-derived
  from `web_fetch` at its next `/permissions` or `/builtin-grants` write.
- **No gap between backfill and trigger.** 0076 runs in one transaction
  and first takes `LOCK TABLE agents IN ACCESS EXCLUSIVE MODE`, so an old
  replica cannot insert an agent after the backfill but before the
  trigger exists; its insert waits for 0076 to commit and then fires the
  trigger. Agent reads and writes pause for the length of the migration.
  A sanity check after the rollout (an owner who revoked everything also
  matches it):
  `SELECT a.id FROM agents a WHERE NOT EXISTS (SELECT 1 FROM agent_builtin_grants g WHERE g.agent_id = a.id) AND a.created_at >= (SELECT applied_at FROM schema_migrations WHERE version = '0076_agent_builtin_grants.sql');`
- **At PR A time: Web — deploy ordering.** The new fields are additive, so web 0.1.491
  renders the agent and tools views unchanged. It has no built-in grant
  UI, though. With PR A deployed and PR B not yet, an owner can still
  give or take a new agent's `web_fetch` through the old Grant access
  dialog and Revoke button (system-web through `/permissions`, D6). But
  there is no way to grant `web_search`, `exec` or `process` to agents
  created after the deploy, and no way to revoke any other built-in. Ship
  PR B with or right after PR A; the control-plane image should not sit
  on the k3s test cluster for long without it. PR B must also forward
  `If-Match` through the web proxy, or every `PUT /builtin-grants` is 428.
- **At PR A time: Runtime:** unchanged. It already registers only `enabled` tools and
  ignores `agent_id`.

### Phase 2: endpoint gates (S-390 phase 2)

Before phase 2, a runtime that did not register a tool could not call it
through the model, but the agent's credential could still reach the
endpoint directly. Phase 2 gates every `/agents/me` endpoint that backs
exactly one built-in, with the rule of D5.1 (`enabled = platform flag AND
granted`): 403 `tool_disabled` when the platform flag is off (checked
first), then 403 `tool_not_granted` without the grant. Revocation is
immediate for these endpoints, not "next wake". Denials are not audited,
as for `web_search`.

| Endpoint(s) under `/api/v1/agents/me` | Tool |
|---|---|
| `POST /notify-owner` | `notify_owner` |
| `POST /inbox` | `send_inbox` |
| `GET /memory/search` | `memory_search` |
| `/scheduled-jobs` (create, list, get, delete, pause, resume) | `cron` |
| `/waits` (create, list, get, delete) | `wait_for` |
| `POST /tasks` | `board.create_task` |
| `PATCH /tasks/:id/assignee` | `board.assign` |
| `POST /tasks/:id/reopen`, `/unblock`, `/request-changes`, `/approve` | `board.reopen`, `board.unblock`, `board.request_changes`, `board.approve` |

`GET /peers/:id/chat` (`sessions_history`, S-395) and the `web_search` and
`web_fetch` proxies were gated before.

Not gated, because the runtime's own loop calls them too: task claim,
start, complete and block (shared with `board.claim`, `board.complete`
and `board.block`), the reads `GET /tasks`, `/tasks/:id/context`,
`/messages`, `/messages/history` and `/peers` (shared with the sessions
tools and the `send_message` roster), and the plumbing (ack, fail,
heartbeat, uploads, model, prompt, tools, workspace, thread,
subagent-thread, tool-events, work/wait).

`POST /messages` carries both the runtime's chat replies and
`send_message`. It needs `send_message` for any message to another agent,
except a `reply` whose `correlation_id` names a consult that this agent
received from that same agent (by the consult's id or its correlation
id); the control plane looks the consult up, since the body is untrusted.
A message to the agent itself needs no grant. The correlation-chain
budget still bounds replies.

Still open after phase 2:

- The composed prompt's tool catalog (S-274) is still the full platform
  set. It is awareness only and is the same for every agent. Filtering it
  per agent would change every agent's prompt ETag and the promptcompo
  golden files, so it has its own card.
- The runtime's `spawn_subagent` grant handling shipped in PR C (#448). The
  runtime wires `spawn_subagent` only when `SKQUAD_SUBAGENT_ENABLED` is on
  and `/agents/me/tools` lists it enabled. It fails closed otherwise.

### Other

- Owners decide per agent which built-ins it has. Platform admins still
  decide which built-ins exist at all.
- One more table, read on every wake (`/agents/me/tools`) and on every
  `web_search` call. Both reads are single-row or single-index lookups.

## Alternatives considered

- **Built-in grants as rows in `agent_permissions`.** Rejected: that table
  points at registry resources (`resource_id uuid`, type CHECK, the gateway
  reads it). Built-ins are not resources, and mixing them would leak into
  the gateway's grant reads and the web's grant dialogs.
- **Per-group storage.** Rejected: the UI has per-tool toggles, and adding
  a tool to a group would silently widen every existing agent's grant.
- **Keeping the 0071 trigger and changing its condition.** Rejected: two
  places would derive the same grant (SQL and Go), and the trigger cannot
  see the request context (defaults, audit). (The D3 defaults trigger is a
  skew shim for old replicas only; it derives no system-web.)
- **Refusing an explicit system-web change on `/permissions` with 409.**
  The first draft of this PR did that. It left web 0.1.491 with no working
  web switch for new agents until PR B (its Grant access dialog offers
  system-web from `/registry/web`). Making the explicit change carry
  `web_fetch` with it keeps the invariant and keeps the old UI working.
- **Granting system-web only while the flag is on (the 0046/0071 rule)
  and re-deriving every agent when an admin toggles the flag.** Rejected:
  the stored grant would then mean "owner decision AND flag", the toggle
  would rewrite every agent's grants (and lose the owner's decision when
  turned off), and a re-derivation miss would leave a live grant behind.
  Gating at snapshot read time keeps the stored grant the owner's decision
  and the flag the admin's.
- **Dropping the constraints on revoke and documenting it.** Rejected:
  an off/on toggle would silently widen the grant to the resource
  ceiling, which the web UI elsewhere refuses to do
  (`GrantAlreadyHeldError`).

## Addendum (S-461, 2026-12-15): task-protocol tools

Some agent tools are not built-ins in the sense of this ADR: they exist
only inside a workflow the control plane starts, and they are authorized
by that workflow's state, not by a platform flag and a per-agent grant.
Call them **task-protocol tools**. The first is `memory_plan` (S-461,
memory tidy-up): the owner starts a tidy-up, the control plane opens a
plan and gives the agent a task, and the agent's runtime offers
`memory_plan` only on that task (the task context carries
`memory_compaction.plan_id`). Every call is checked plan → task → agent:
the plan must be this agent's and still planning, and its task must be
this agent's and in progress. `POST /agents/me/tasks/{id}/tool-events`
(ADR-0024) is the same kind of task-scoped agent route.

A task-protocol tool deliberately has no `builtin_tools_config` row, no
group in `BuiltinToolGroups` and no grant. Do not "fix" the missing
grant: a grant models a standing capability, and "this agent has a
tidy-up task running" is state, not identity. Task-scoped authorization
is narrower than any grant could be.
