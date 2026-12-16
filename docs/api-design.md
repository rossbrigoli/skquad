# skquad — Control Plane API Design

> **Status:** Draft v1
>
> The **API server** exposes a **REST API** for the web app and external
> clients. It is the single entry point: it performs **authN** (OIDC JWT),
> **authZ** (user RBAC + access grants), and all domain CRUD. It also queues
> `Squad`/`Agent` CR intents that the Kubernetes outbox worker writes for the
> operator to reconcile.
>
> This document describes the target API shape. Implemented endpoints and
> deferred cross-cutting behavior are reconciled in
> [`implementation-status.md`](implementation-status.md).

---

## 1. Conventions

- **Base URL:** `/api/v1`
- **AuthN:** `Authorization: Bearer <JWT>` (OIDC-issued).
- **AuthZ:** enforced per endpoint (role + ownership + access grants).
- **Format:** JSON (request + response).
- **Errors:** consistent error envelope (see §10).
- **Pagination:** current list endpoints are unpaginated; `?cursor=` +
  `?limit=` is a future compatibility target for high-cardinality lists.
- **Idempotency:** current mutation endpoints do not persist
  `Idempotency-Key`; clients should retry only after checking resource state.
  Durable idempotency keys are tracked as a later hardening slice.
- **Versioning:** URI versioning (`/api/v1`); breaking changes bump the version.

---

## 2. Auth

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/auth/login` | Redirect to the OIDC IdP. |
| `GET` | `/api/v1/auth/callback` | OIDC callback; issues a JWT. |
| `GET` | `/api/v1/auth/me` | Current user (`id`, OIDC issuer/subject when present, email profile, `email_verified`, role). |
| `POST` | `/api/v1/auth/logout` | Invalidate the session. |

---

## 3. Users (platform admin)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/users` | List users (admin). |
| `PATCH` | `/api/v1/users/:id/role` | Promote/demote the platform role (admin). Body `{"role":"platform_admin"\|"user"}`. 400 invalid role · 404 unknown user · 409 `last_admin` when it would demote the only platform admin. Audited as `user.role_changed` (old/new role); rolled back if the audit write fails. |
| `GET` | `/api/v1/users/:id/models` | List AI models granted to a user (admin). |
| `PUT` | `/api/v1/users/:id/models` | Replace a user's model grant set (admin). Removals still used by running agents return 409 `in_use`; retry with `?force=true` to revoke and converge keys. |
| `DELETE` | `/api/v1/users/:id/models/:modelId` | Revoke one model grant (admin). |

---

## 4. Squads

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/squads` | Create a squad (owner = caller). Creates the `Squad` CR. `operating_model` must be a JSON object; an `egress` in it gets the `PUT /egress` checks with nothing stored (every direct grant private) → 400 `invalid_egress`. |
| `GET` | `/api/v1/squads` | List squads the caller owns / has access to. |
| `GET` | `/api/v1/squads/:id` | Get a squad (owner or granted). |
| `PATCH` | `/api/v1/squads/:id` | Update name / mission / operating model (owner). `operating_model` must be a JSON object and replaces the stored one, except `egress`: the stored `egress` is kept whatever the body says (ADR-0029; change it with `PUT /egress`). |
| `GET` | `/api/v1/squads/:id/egress` | The squad owner or a platform admin (ADR-0029). The squad's `hosts` (names its agents may reach through the shared `http-proxy`), `allow` (direct CIDR grants, `{cidr, except, ports, description}`), `warnings`, the `presets` (`npm`, `pypi`, `go`, `crates`, each with its hosts) and the `etag` (also the `ETag` header). |
| `PUT` | `/api/v1/squads/:id/egress` | Owner-only. Body `{"hosts":[...],"allow":[...]}`, the whole settings. **Requires `If-Match`** (428 when missing or `*`, 412 when stale). Hosts are lower-cased, a trailing dot dropped, duplicates removed; each is an exact public name or `*.suffix` with at least two labels after `*.` (subdomains only, as the proxy matches); a bare `*`, IP literals, a scheme, port or path, and internal names (`localhost`, `.local`, `.internal`, `.svc`, `.cluster.local`, ...) → 400 `invalid_egress`; at most 100. A new or changed direct grant must lie wholly inside 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 or fc00::/7 (containment: `0.0.0.0/0` is refused), with `except` inside it, ports 1–65535; at most 50. Accepted with `warnings`: a host that serves or accepts arbitrary content (GitHub, GitLab, pastebins, object stores, ...: a token the agent obtains reaches it directly), and a public grant already stored (kept until the release that stops rendering it, ADR-0029 D6). Stored as `operating_model.egress` (removed when both lists are empty) and mirrored to the Squad resource. Audited as `squad_egress.set` in the write's transaction; an unchanged PUT writes nothing. |
| `DELETE` | `/api/v1/squads/:id` | Delete a squad (owner). Enqueues deletion of the `Squad` CR; operator finalizer removes managed resources. |
| `POST` | `/api/v1/squads/:id/archive` | Archive a squad (owner). |

---

## 5. Agents

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/squads/:id/agents` | Create an agent in a squad (owner). Creates the `Agent` CR. |
| `GET` | `/api/v1/squads/:id/agents` | List agents in a squad. |
| `GET` | `/api/v1/agents/:id` | Get an agent (owner or granted). |
| `PATCH` | `/api/v1/agents/:id` | Update role / default model / idle timeout (owner). |
| `DELETE` | `/api/v1/agents/:id` | Delete an agent (owner). Enqueues deletion of the `Agent` CR. |
| `POST` | `/api/v1/agents/:id/identity` | **Create the agent identity** (one-click; owner). |
| `POST` | `/api/v1/agents/:id/identity/rotate` | Rotate the agent credential / virtual key (owner). |
| `POST` | `/api/v1/admin/gateway/keys/reconcile` | Re-converge every agent's LLM gateway virtual key with current grants; idempotent (platform admin). |
| `GET` | `/api/v1/agents/:id/permissions` | The squad owner or a platform admin (S-457: admins read, only the owner writes). List the agent's resource permissions. The `ETag` header is the set's version (S-385): a hash over each grant's type, resource and constraints, so rewriting an equal set keeps it. |
| `PUT` | `/api/v1/agents/:id/permissions` | Set the agent's resource permissions (owner). S-385: send `If-Match` with the `ETag` of the `GET` the body was built from; the check runs under the agent row lock in the write's transaction, and a changed set answers `412 precondition_failed` with nothing written and no audit entry (the `agent_permissions.set` audit is written in the same transaction; its metadata has `if_match: true` when the header was sent). `*` matches any set. Without `If-Match` the write goes through, unless `SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH=true` (then `428 precondition_required`). The answer carries the new set's `ETag`. The web re-reads and re-applies its change once on `412` or when a `PUT`'s outcome is unknown, and never resends the old body. Permissions do not touch the agent's LLM gateway virtual key: its allow-list is the agent's model binding (ADR-0010 D5). The system-web grant follows the agent's `web_fetch` built-in grant (ADR-0023 D6): a set that explicitly adds system-web grants `web_fetch` with it, one that explicitly drops it revokes `web_fetch` (same transaction; the `agent_permissions.set` audit metadata records `builtin_web_fetch: granted\|revoked`), and a set that leaves it as stored re-derives it from `web_fetch`. Its constraints are edited here; a dropped row's non-empty constraints are parked and restored on re-grant. |
| `GET` | `/api/v1/agents/:id/builtin-grants` | The squad owner or a platform admin (S-457; the PUT stays owner-only, as on `/permissions`). The agent's built-in tool grants by group (ADR-0023): `{agent_id, groups:[{key,label,tools:[{name,granted,enabled}]}], granted, etag}`; `enabled` is the platform flag. `etag` is in the body and in the `ETag` header (the web proxy forwards `ETag` since S-385). New agents hold every group but `web` and `shell`. |
| `PUT` | `/api/v1/agents/:id/builtin-grants` | Owner-only. Body `{"tools":[...]}`, the full granted set (`[]` revokes all). **Requires `If-Match`** with the etag from GET: missing (or `*`) → 428 `precondition_required`, stale → 412 `precondition_failed`. Unknown names → 400 `unknown_builtin_tool`; `browser` → 400 `builtin_not_grantable` (it follows the Web Browser resource grant). Granting/revoking `web_fetch` grants/revokes the system-web resource grant with it; on revoke, owner-narrowed system-web constraints are parked and the next re-grant restores them (never widened to `{}`). The system-web grant is live at the tool gateway only while the platform `web_fetch` flag is on (`GET /internal/v1/policy` leaves it out otherwise). A change writes the `agent_builtin_grants.set` audit entry (`{added, removed, granted}`, plus `system_web_constraints_parked`/`_restored` when that happens) in the same transaction; an unchanged set writes nothing. Returns the GET view. Revocation reaches the runtime at the agent's **next wake** (it fetches `GET /agents/me/tools` once per wake). |
| `GET` | `/api/v1/agents/:id/exec-settings` | The squad owner or a platform admin (S-457, ADR-0028; the PUT stays owner-only). The agent's `exec` tier (`low`, `medium`, `high`) and `allowed_commands`, the platform floor `min_tier` (the exec policy's `minTier`, `""` when unset), the `effective_tier` the runtime enforces (the tier raised to the floor), `exec_granted`, validation `warnings` and the `etag` (also the `ETag` header). An agent with no stored settings reads as tier `low` with no list. Settings are kept when `exec` is revoked and apply again on re-grant. |
| `PUT` | `/api/v1/agents/:id/exec-settings` | Owner-only. Body `{"tier":"medium","allowed_commands":["git status","go test *"]}`, the whole settings. **Requires `If-Match`** (428/412 as on `/builtin-grants`). Each command is plain words: a program name or absolute path first, `*` only as the last word (matches the rest of the arguments); quotes, shell operators, expansions, globs and relative paths → 400 `invalid_exec_settings`; at most 100 commands of 256 characters. A tier below the platform floor → 400 `below_platform_min_tier`. Accepted with `warnings`: interpreters (`python`, `bash`, `node`, ...), build and test runners that run workspace code (`npm`, `go`, `make`, `cargo`, ...), `<program> *` (any arguments), and an empty list at `medium`/`high`. Matching: without a trailing `*` the argv must equal the words; with it, the words before `*` are a prefix followed by zero or more arguments (`domain.ExecCommandMatches`). Audited as `agent_exec_settings.set` in the write's transaction; an unchanged PUT writes nothing. The runtime receives the effective tier and the list as `tier` and `allowedCommands` in the exec policy of `GET /agents/me/tools`; enforcement in the runtime is ADR-0028 PR 2, and runtimes before it ignore both keys. |
| `GET` | `/api/v1/agents/:id/tools` | The squad owner or a platform admin, read-only view of the tools the agent gets: every built-in with its platform flag, its built-in grant group (`group`, empty for browser), whether the agent holds its grant (`granted`, absent for browser) and whether this agent can use it (`reason` in precedence order: `disabled_by_platform`, then `not_granted`, then the tool's own gates — browser needs a Web Browser grant, web_fetch an active system-web grant when routed through the gateway (`needs_web_grant`, only when web_fetch is granted but the system-web resource is missing or inactive), leader-only board verbs need the squad board policy; `reason_kind` classifies it as `not_granted`, `disabled_by_platform`, `gated_by_other_grant`, `gateway_not_configured` or `squad_policy`), plus the grant-derived tools (`rest_call`, `mcp_list`/`mcp_call` for MCP grants that are not a browser (S-387), `ssh_exec`), with a note on `mcp_list`/`mcp_call` when an MCP grant has no `tools_allow` of its own (the runtime then lists no tools for it). Squad owners can read each built-in's platform-wide `enabled` flag here (until now only `GET /admin/tools` exposed it, ADR-0012), but never the policy bodies. Platform admins who do not own the squad may read it too, as on `/permissions` (S-457); squad members without ownership get 403. |

Agent-credential built-in endpoints (ADR-0012, amended by ADR-0023):

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/agents/me/exec/confirmations` | ADR-0028 D3. Body `{argv, program}`: the command an agent at effective tier `high` wants to run off its allowed list, and the absolute path it resolved. `200 {mode: "auto", matched_standing_grant_id}` (a live standing grant covers it), `{mode: "approved", confirmation_id}` (an unconsumed approval for the same argv), or `{mode: "pending", confirmation_id}` (the squad owner is asked; an identical pending ask is reused). `400 invalid_exec_argv` (non-printable characters, over 64 words, 1 KiB a word or 4 KiB in all, relative program), `403` without the `exec` built-in, `409 exec_tier_not_high`, `409 no_decider`, `429 too_many_pending` (10 pending per agent). |
| `POST` | `/api/v1/agents/me/exec/confirmations/:id/consume` | Body `{argv}`. `200 {allowed, mode?, reason?}` as the gateway consume: `once` (single use, 15 minutes from approval) or `standing`; refusals `args_hash_mismatch`, `confirmation_pending`, `denied_by_owner[: reason]`, `approval_expired`, `denied_replayed`, `standing_grant_not_live`, `exec_tier_changed`. Another agent's confirmation is 404. |
| `GET` | `/api/v1/agents/me/tools` | The calling agent's built-in config `{agent_id, tools:[{name,enabled,policy}]}` with ETag/If-None-Match. Per agent: `enabled` = platform flag AND the agent's built-in grant (`browser`: platform flag only). `Cache-Control: private, no-cache`. |
| `POST` | `/api/v1/tools/web_search` | Search proxy. 403 `tool_disabled` when the platform flag is off, then 403 `tool_not_granted` when the agent does not hold the `web_search` grant. |
| `POST` | `/api/v1/tools/web_fetch` | Fetch proxy (direct or through the gateway). 403 `tool_disabled` when the platform flag is off, then 403 `tool_not_granted` when the agent does not hold the `web_fetch` grant. |

> **TODO S-390 phase 2:** the other server-backed built-in endpoints do not
> check the built-in grant yet: `memory_search`, scheduled
> jobs (`cron`), `wait_for`, the `board.*` transitions, the sessions reads
> and the messaging endpoints under `/agents/me`. Until then a runtime that
> does not register a tool cannot call it through the model, but the agent
> credential can still reach the endpoint. The composed prompt's tool
> catalog also still lists the platform-enabled tools for every agent. See
> ADR-0023 "Phase 2".

Identity responses expose credential and virtual-key references only. Raw agent
credential and gateway virtual-key material is written to the configured Secret
backend and is not returned by the API. The control plane stores only the
one-way verifier hash for runtime authentication.

---

## 6. Boards & Tasks

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/squads/:id/board` | Get the squad's board (columns + tasks). |
| `POST` | `/api/v1/squads/:id/board/tasks` | Create a task on the board. |
| `GET` | `/api/v1/tasks/:id` | Get a task. |
| `PATCH` | `/api/v1/tasks/:id` | Update title / description / metadata. |
| `POST` | `/api/v1/tasks/:id/move` | Move a task to a column (`{ status }`). |
| `DELETE` | `/api/v1/tasks/:id` | Delete a task. |
| `GET` | `/api/v1/squads/:id/tasks/:tid/tool-events?execution_id=&after_seq=&limit=` | ADR-0024 D7. Squad owner or platform admin (shared-read users get 403). 404 unless the task is in that squad and `execution_id` (default: the latest) is one of its executions, however old; the task and execution ids must be the 36-character UUID form. Returns `executions[]` (the 20 newest) with each `status` (`pending` while unchecked, `complete`, `gap`, `not_reported`), the selected execution's `status`, `reasons`, `missing_ranges`, `received`, `calls`, `abandoned`, `invalid`, `events[]` by seq after `after_seq` (default -1, at most 2147483647, else 400; `limit` default 100, at most 500) and `next_after_seq` when the page is full. Events are claims by the agent pod. |

> **Agent-facing task endpoints** (used by the agent runtime, authenticated by
> the agent's identity):
>
> | Method | Path | Description |
> |--------|------|-------------|
> | `GET` | `/api/v1/agents/me/tasks` | Tasks assigned to this agent. |
> | `GET` | `/api/v1/agents/me/resources` | Active registry resources granted to this agent; secret refs are not returned. An mcp grant that is not a browser carries `mcp_tools: {tools[], patterns[]?}` (S-387): the tool names `mcp_call` can call through the gateway, drift-pending tools excluded; `patterns` only when the resource has no tools snapshot. |
> | `POST` | `/api/v1/agents/me/tasks/claim` | Claim the next assigned `todo` task or an assigned `in-progress` task whose prior execution lease has expired. Returns task fields plus `execution_id`, `worker_id`, `fencing_token`, and `lease_expires_at`. |
> | `GET` | `/api/v1/agents/me/tasks/:id/context` | Return task-scoped context for an assigned task: task metadata, granted active resource descriptors, recent scoped memory, and payload limits. |
> | `POST` | `/api/v1/agents/me/tasks/:id/start` | Mark a task `in-progress` (context reset). |
> | `POST` | `/api/v1/agents/me/tasks/:id/complete` | Mark a task done / in-review. Requires `{ execution_id, fencing_token }`; may include `{ summary, persist_memory }`. The summary is stored on the execution attempt atomically with the terminal task status; optional memory persistence is best-effort after that commit. |
> | `POST` | `/api/v1/agents/me/tasks/:id/block` | Mark a task `blocked`. Requires `{ execution_id, fencing_token }`; may include `{ summary }`. |
> | `GET` | `/api/v1/agents/me/peers/:id/chat` | S-395. A squad-mate's chat for the `sessions_history` built-in: the newest `limit` messages (default 50, max 200), oldest first, as `{agent_id, messages, total, limit}` (`total` counts the visible messages before the limit). Held task-thread messages are left out, as on the human route. `403 tool_disabled` (platform flag off), `403 tool_not_granted` (no `sessions_history` built-in grant); an unknown agent and one of another squad both get `404 not_found`, and access grants do not widen it. `Cache-Control: private, no-store`. |
> | `POST` | `/api/v1/agents/me/heartbeat` | Report `idle`, `busy`, or `error`. Busy heartbeats can include `{ execution_id, fencing_token }` to extend the active task lease. |
> | `POST` | `/api/v1/agents/me/tasks/:id/tool-events` | ADR-0024 D5. In-pod tool-call events of one execution: `{ v: 1, execution_id, fencing_token, events[] }`, at most 200 events and 256 KiB (`413 batch_too_large` / `body_too_large`); the only agent route whose decoder accepts unknown fields. Each event is validated and normalised on its own (a bad one is counted `invalid`, never fails the batch); inserts are idempotent (first write wins). `200 { stored[], duplicates[], invalid, capped, exec_mode }` (`exec_mode` `fail_closed`/`fail_open`; a `start` or `call` above seq 20,000 is counted in `capped` and listed in neither `stored` nor `duplicates`, so a fail-closed runtime refuses every `exec`/`process` call past the cap). Errors: `404 tool_events_disabled` (kill switch, body not read), `400` envelope, `408` slow body, `422 unsupported_version`, `404 execution_not_found` (unknown, other task or agent, or an `execution_id` not in the 36-character UUID form), `409 fence_mismatch`, `410 tool_events_closed` (ended and already checked), `503 store_unavailable`. No per-request audit row. |

**Built-in tool gates (S-390 phase 2, ADR-0023).** The agent endpoints that back exactly one built-in tool answer 403 `tool_disabled` when its platform flag is off, then 403 `tool_not_granted` when the agent does not hold its grant: `POST /notify-owner` (`notify_owner`), `POST /inbox` (`send_inbox`), `GET /memory/search` (`memory_search`), every `/scheduled-jobs` route (`cron`), every `/waits` route (`wait_for`), `POST /tasks` (`board.create_task`), `PATCH /tasks/:id/assignee` (`board.assign`), and `POST /tasks/:id/reopen`, `/unblock`, `/request-changes`, `/approve` (their `board.*` tool). `POST /messages` to another agent needs `send_message`, unless it is a `reply` whose `correlation_id` names a consult this agent received from that agent; a message to the agent itself needs no grant. The cron and `wait_for` handlers' own `cron_disabled` / `wait_for_disabled` answers are now reached only if the flag changes between the gate and the handler.

Task status values currently accepted by the API are `todo`, `in-progress`,
`in-review`, `done`, and `blocked`. User-driven move requests reject unknown
statuses with a `bad_request` error. Agent completion is narrower: agents may
complete to `in-review` or `done`; they must use the block endpoint for
`blocked`.

> **Agent status (S-300).** Agent-owned status is `idle`, `busy`, `error`, or
> `blocked`. The heartbeat endpoint still accepts only `idle`/`busy`/`error` —
> `blocked` is **derived by the control plane, never agent-reported**. An idle
> heartbeat is re-derived against the work the agent owns: reachable work (an
> in-progress task, a todo with no unsatisfied dependency, or an unread inbox
> message) resolves to `busy`; a todo whose upstream dependencies are all
> unfinished resolves to `blocked`; nothing resolves to `idle`. `blocked`
> behaves like `idle` for scaling (the `Agent` CR's `desiredActive` stays
> false) but stays wakeable — `POST /api/v1/agents/:id/wake` and inbound chat
> both move it back to `busy`, so a blocked agent is never unreachable.

Agent runtimes should send `X-Skquad-Worker-ID` on claim and follow-up calls.
The control plane rejects stale/missing execution fences on terminal updates
with `409 conflict` or `400 bad_request`, preventing duplicate pods from
completing the same task after a lease has moved on.

---

## 7. Chat (user ↔ agent)

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/agents/:id/chat` | Send a message to an agent (owner or `talk` grant). |
| `GET` | `/api/v1/agents/:id/chat` | Get the chat history with an agent (owner or `read` grant). |
| `POST` | `/api/v1/agents/:id/chat/cancel` | Stop the agent's in-flight chat turn (owner or `talk` grant). Marks the unanswered user message the agent is on `cancelled` (the oldest pending one; messages sent meanwhile wait in line). An optional body `{message_id}` cancels that queued message instead. Returns `{cancelled, message_id?}`. |
| `GET` | `/api/v1/agents/:id/chat/stream` | Server-Sent Events stream of the agent's chat turns (squad owner or platform admin; ADR-0031). 404 unless `chatStreaming.enabled`; 503 past the connection limits (256 per replica, 4 per agent per user). Events: `snapshot` (on connect, per running turn), `delta`, `tool`, `done` (`{turn, message_id, interim?}`, when the agent stores a reply), `ended` (`{turn, reason: cancelled\|reset}`), `gap` (this replica lost track; wait for `done`), and `ping` (`{}`) every 15 s. Closes after 15 min plus up to 3 min of jitter. |

> Chat is a **lightweight, non-task** interaction. It does not reset the task
> context. Enforced by scoped access grants for non-owners.
>
> Current implementation: `POST` enqueues a durable pending message; `GET`
> returns queued message history visible to the caller.

---

## 8. Messaging (agent ↔ agent)

> Agent-facing (authenticated by the agent's identity). The control plane
> enforces **access grants** for cross-squad messages.

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/agents/me/messages` | Send a message (`{ to_agent_id, type, payload, max_attempts?, ttl_seconds? }`). |
| `GET` | `/api/v1/agents/me/messages` | Get this agent's retry-due pending inbox. |
| `GET` | `/api/v1/agents/me/messages/history` | Full chat history for this agent (all statuses, oldest first). Used by the runtime to build LLM chat context. |
| `POST` | `/api/v1/agents/me/messages/:id/ack` | Acknowledge a delivered message. |
| `POST` | `/api/v1/agents/me/messages/:id/fail` | Report handler failure; schedules retry or dead-letters after attempts expire. |
| `POST` | `/api/v1/agents/me/chat/stream` | Publish a live chat turn's events (ADR-0031): `{ turn, events: [{seq, type: "delta", text?, reasoning?} \| {seq, type: "tool", step, name, call?, state: "started"\|"finished", ok?}] }`. `turn` is the user's chat message id and must be unanswered (409 otherwise); seqs are contiguous; at most 2,000 characters per delta and 256 events per call. Nothing is stored: the events go to the open chat streams through NOTIFY. 202 `{accepted}`; 404 when streaming is off; 429 past 20 calls a second per agent. |
| `GET` | `/api/v1/agents/me/messages/:id` | Fetch one message addressed to this agent (S-175: the runtime polls the status to notice user cancels). |
| `GET` | `/api/v1/agents/me/work/wait?timeout_seconds=N` | Long-poll for this agent's assigned task or ready inbox changes. Backed by Postgres `LISTEN/NOTIFY` through one listener connection per control-plane replica (S-438: a wait holds no pooled connection; after the listener reconnects every wait re-checks for work); returns `{ work_available }` and falls back to timeout. |

- **Cross-squad** messages are rejected (and audited) without an access grant:
  `talk` allows consult/reply, `ping` allows ping, and `add_task` allows
  delegate/handoff.
- **Delegation / handoff** create a task on the target board + a ping.

Current implementation covers durable message enqueue, retry-due inbox list,
acknowledgement, failure reporting, retry scheduling, TTL expiry,
dead-lettering, audit, and pending-message wake signals. Automatic task
creation for `delegate`/`handoff` is tracked as a later workflow slice.

---

## 8a. Inbox (owner notifications)

The inbox is owner-facing: it only contains notifications addressed to the
squad owner, not the full agent chat/message traffic.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/inbox?unread=true&limit=N` | List the caller's inbox messages, newest first (limit 1–200, default 100) |
| `POST` | `/inbox/{messageID}/read` | Mark a notification read (idempotent) |
| `POST` | `/agents/me/notify-owner` | Agent asks the squad owner for an action, e.g. approval to proceed (`{"message": "..."}`) |

Kinds: `task_completed` is emitted by the control plane when an agent completes a
task (moves it to `in-review`/`done`); `action_required` is emitted when a task
blocks and via `notify-owner`. Agents cannot forge `task_completed`.

---

## 8b. Dashboard (landing aggregation, S-116)

One aggregated read powering the web landing page, scoped by caller so the UI
never waterfalls per-squad calls.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/dashboard` | Squads (task counts, per-squad + per-agent cost, agent status), LLM provider health: the stored-key credential check, with `online` and a `health` reason (S-429), cached per provider for 60 s and refreshed in the background (S-427), resource overview |
| `GET` | `/dashboard/usage?days=30&from=&to=` | Daily token and cost series per squad and per agent, provider/model rollup, admin `platform` block (users, agents, costs), and `range`: the cost over `from`–`to` (inclusive UTC days, at most 366; both absent = the current month). With `from`/`to` the day axis, series and provider rollup cover that range, stopping at today (S-426); without them, the last `days` days |
| `GET` | `/dashboard/health` | Platform health ([ADR-0026](adr/0026-platform-health-surface.md), S-431), any signed-in user. `services`: `{id, status, version, copies_ready, copies_desired, up_since, restarts, last_restart_at}` in display order, `status` one of `healthy`, `degraded`, `down`, `stopped`, `unknown`; one platform-wide read every 15 s. `checked_at`: when that read ran. `storage` (omitted without a database): `database_bytes`, `memory_bytes`, `memories` (the planner's estimate, `memories_estimated: true`). `users` (platform admins only): `total`, `active` (seen in the last `window_minutes`, 15). `attention`: `access_requests` waiting for the caller (owner queue; admins also the admin queue), and for admins only `undelivered_messages` (dead letters, capped at 100). `recent_errors`: `{window_hours: 24, count, capped, items}`, failure audit rows (`llm.failure`, `llm.upstream_auth_alert`, `task.memory_persist_failed`, `task.tool_events_gap`, `agent.create_rollback`) in the caller's squads (all for admins), the newest 5 with `squad_name` and `agent_name`; `count` caps at 50. `budget`: the caller's own monthly budget status. `scope` is `all` for admins, else `personal` |
| `GET` | `/costs/summary?days=30&from=&to=` | Cost Management: total, month-to-date and running cost, daily series by squad, agent, model and provider, the caller's budget, `range` (the cost over `from`–`to`; both absent = the current month) and `last7_cost` (the last 7 days up to today). With `from`/`to` the daily series cover that range, ending at today at the latest; without them, the last `days` days |
| `GET` | `/metering/resources?since=&until=&type=&include=agents` | Platform admin. Per-resource calls and cost (`rows`) over `[since, until)` (RFC3339; either may be absent; `until` added in S-426); with `include=agents`, also `agents`: calls and cost per resource and calling agent, with agent and squad names (S-400, the Cost management heatmap). `agents` ignores `type` |
| `GET` | `/resources/{id}/metering?since=` | Platform admin. One resource's calls and cost; a zero row when it has no usage |

Usage series (S-399): both usage endpoints emit a series for **every** squad
and agent in the caller's scope, and `/costs/summary` also for every model and
provider in scope, zero-filled when there is no usage in the window. Models in
scope are, for platform admins, every active registry model; for everyone else,
the models (primary and fallback) bound to agents in scope. Providers are those
models' providers.

Scoping: platform admins get every squad (`"scope": "all"`); everyone else gets
owned squads **plus** squads granted to them with the `read` action (same grant
semantics as `GET /squads/{id}`). Provider health (S-429) is the credential
check Settings > AI Models runs: each **active** provider's model list with its
stored key (2s timeout; no tokens spent). `online` is true only when the provider
answers 2xx with a model list, and `health` names the outcome: `connected`,
`auth_failed` (HTTP 401/403), `timeout`, `unreachable` or `provider_error`.
Deprecated providers are reported inactive without a check. Results are cached
per provider for 60 s (S-427): a stale result is served while one background
check refreshes it, so a read waits only for a provider never checked, and
concurrent reads share that first check (at most one provider call per
provider per TTL). The `error` detail is one of a fixed set of texts (for
`provider_error`, at most the HTTP status code), never the provider's own
wording, since every signed-in user reads it. A
Settings recheck of the stored provider (`POST /registry/ai-providers/test`
with only `provider_id`) replaces the cached result, and editing, deprecating
or deleting a provider drops it.


### AI model list with usage (S-401)

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/ai-models?status=&include=usage` | Platform admin. The AI model registry. With `include=usage`, each model also carries `used_by`: the agents bound to it as `{agent_id, agent_name, squad_id, slot}`, where `slot` is `primary` or `fallback`. `used_by` is always present then, an empty list when no agent binds the model. Without `include` the response shape is unchanged |

The Settings → AI models tab uses it for the "Used by" column and the
landscape dot sizes. Provider health on that tab is the existing S-180
probe, `POST /registry/ai-providers/test` with `{provider_id}`.

### Resource lists with grant counts (S-401)

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/registry/{type}?include=grants` | Any authenticated user. The registry list for one type. With `include=grants`, each resource also carries `granted_agents`: the number of distinct agents holding a permission on it. Without `include` the response shape is unchanged |
| `GET` | `/admin/tools?include=grants` | Platform admin. The built-in tool configs. With `include=grants`, each tool also carries `granted_agents`: the number of agents whose canonical built-in grants include it |

Settings → Resources uses them for the "Granted to" column. Against an older
control plane the field is absent and the column shows "—".

---

## 9. Resource Registry

> The web UI presents this as **Resources**; API routes remain `/registry/*`.
> Listing is readable by every authenticated user, registration/update/
> deprecation are platform-admin only, and the UI hides write actions from
> non-admins (read-only catalog).
>
> LLM providers are the exception in the UI: they are managed under a
> dedicated **Providers** main menu (not Resources, not Admin), and each squad
> selects one provider and default model when it is created. The choice is
> stored in the squad's `operating_model` as
> `{"llm": {"provider_id": "...", "model": "..."}}`. Agents added to the squad
> inherit it through `default_provider_id` / `default_model` plus an
> `llm_provider` grant, which the gateway turns into the agent's allowed models.

> **Registration** is platform-admin only. **Granting** is squad-owner only.

### 9.1 LLM Providers
| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/registry/llm-providers` | Register a provider (admin). |
| `GET` | `/api/v1/registry/llm-providers` | List providers. |
| `GET` | `/api/v1/registry/llm-providers/:id` | Get a provider. |
| `PATCH` | `/api/v1/registry/llm-providers/:id` | Update (admin). |
| `POST` | `/api/v1/registry/llm-providers/:id/deprecate` | Deprecate (admin). |

Provider payloads distinguish registry identity from model routing:
`default_provider_id`/provider `id` is the registry UUID, while
`default_model` is the LiteLLM/gateway model alias sent by the runtime.

### 9.2 Skills / Tools / APIs / Knowledge Bases / Workspaces
The same CRUD pattern applies to each type:

| Type | Base path |
|------|-----------|
| Skills | `/api/v1/registry/skills` |
| Tools | `/api/v1/registry/tools` |
| APIs | `/api/v1/registry/apis` |
| Knowledge bases | `/api/v1/registry/knowledge-bases` |
| Project workspaces | `/api/v1/registry/project-workspaces` |

Each supports `POST` (register, admin), `GET` (list/get), `PATCH` (admin),
`POST /:id/deprecate` (admin).

Current list endpoints return full result sets. Pagination parameters are not
yet interpreted by the control plane.

---

## 10. Access Grants

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/api/v1/squads/:id/access-grants` | Grant scoped user/agent access (owner). Permissions are comma-separated `read`, `talk`, `ping`, `add_task`, `admin`, or `*`. |
| `GET` | `/api/v1/squads/:id/access-grants` | List grants for a squad. |
| `DELETE` | `/api/v1/access-grants/:id` | Revoke a grant (owner). |

### 10.1 Owner confirmations (TG-8 slice C, ADR-0025)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/confirmations?mine=true&state=pending` | Confirmations the caller decides (admins see all without `mine`). Each row carries `tool`, `args_hash`, `state`, `inbox_message_id` and, since ADR-0025, `display` (the caller's owner-facing summary, control and format characters shown as `<U+XXXX>`, at most 2 KiB; absent when none was sent) and `agent_name` (absent when the agent is gone). `inbox_message_id=<uuid>` narrows to the confirmation one inbox message asks about, in any state (ADR-0028 D5: the Inbox card shows an answer given in the chat). |
| `POST` | `/api/v1/confirmations/:id/approve-once` | Release the one bound call (15-min TTL from approval). |
| `POST` | `/api/v1/confirmations/:id/approve-standing` | Body `{expiry?, scope?}`; upsert a standing grant for (resource, agent, tool), default +90 days. `scope` is for `exec` confirmations only: `exact` (default, grant tool `exec=<argv>`) or `family` (`exec*<argv0> <arg1> *`; 400 `invalid_scope` for a one-word argv or on a non-exec confirmation). |
| `POST` | `/api/v1/confirmations/:id/deny` | Body `{reason?}`. |
| `GET` / `DELETE` | `/api/v1/standing-grants[/:id]` | List (owner: own resources, and `exec` grants of agents in their squads) / revoke. |

Since migration 0091 (ADR-0028 D5) every row also carries `decided_by`,
`decided_by_name` and `decided_at` once it is approved or denied
(`decided_at` falls back to `approved_at` for rows approved earlier;
expired rows have neither).

| `GET` | `/api/v1/agents/:id/confirmations` | ADR-0028 D5. The agent's confirmations for its chat: every resource, created after the chat's reset point, the newest 50, oldest first, as `{agent_id, confirmations[], etag}`. Anyone who can read the agent may call it. Each row has `id`, `resource_id`, `resource_name`, `tool`, `state`, `can_decide` (the caller passes the same authority check as the decision routes: squad owner for `exec`, resource owner or admin otherwise), `created_at`, `decided_at`, `decided_by_name`, `approver` (`squad_owner` or `resource_owner`) and `approver_name` (that owner's display name, so a reader who cannot decide sees who can); only rows the caller can decide also carry `display`, `exec_argv`, `args_hash` and `denied_reason`. `ETag` (also `etag` in the body) covers the caller and their body; `If-None-Match` → 304; `Cache-Control: private, no-cache`. |

`exec` confirmations (ADR-0028 D3) hang off the `system-exec` resource and
carry `exec_argv`. Only the owner of the agent's squad approves, denies or
revokes them; `platform_admin` gets 403.

Gateway side (internal listener only): `POST /internal/v1/confirmation/check`
takes `{resource_id, agent_id, tool, args_hash, display?}`. A check for a
call that already has a pending row younger than 24 hours (same resource,
agent, tool, args_hash and owner) returns that row's id with no new row and
no second inbox message (audit `confirmation.deduplicated`); an older pending
row is expired and a new one opened. Concurrent checks for one call send one
inbox message. A gateway that sends no `display` works as before. The
owner's inbox body names the agent and shows `display` in a code block.
When the owner decides a `git_push#…` confirmation, the agent gets a
message with the decision, the id and the retry command (audit
`confirmation.agent_notified`), sent as the decider when they may talk to
the agent and otherwise as the agent's squad owner without the decider's
reason; see `docs/tg8-grant-approvals-spec.md` §C.

Git resources (`/api/v1/registry/git`) accept `push_refs_confirm` (ref globs
under `refs/`, at most 32, each at most 256 bytes) in the ceiling and in grant
constraints; see `docs/tool-gateway.md` §6.5. A grant may add patterns but a
list it sets must keep the ceiling's (`confirm_dropped` otherwise; a `*`
segment does not keep a ceiling `**`). A git `endpoint_config.base_url`, when
set, must be an absolute http(s) URL with a host (`invalid_value`).

---

## 11. Metering

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/squads/:id/metering` | Squad metering (tokens + cost, time-range). |
| `GET` | `/api/v1/agents/:id/metering` | Agent metering (tokens + cost, time-range). |
| `GET` | `/api/v1/metering/summary` | Platform-wide summary (admin). |
| `POST` | `/api/v1/gateway/metering` | Internal LiteLLM gateway callback ingestion. Authenticated with `SKQUAD_GATEWAY_CALLBACK_TOKEN`, not user/session auth. |

Current read endpoints return aggregate totals. `?from=`, `?to=`, and
`?groupBy=agent|squad|provider|model` are future compatibility targets.

---

## 12. Audit

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/audit` | The audit log, newest first (platform admin). Plain form: `?squad_id=&limit=` (default 100, max 500) returns an array. Paged form below. |
| `GET` | `/api/v1/squads/:id/audit` | The audit log for one squad (owner or platform admin). Same two forms; the squad comes from the path. |

### Paged audit query (S-402)

With `paged=1` both routes filter on the server and return an envelope:

```json
{"entries": [ ... ], "next_cursor": "..."}
```

| Parameter | Meaning |
| --- | --- |
| `squad_id` | Platform route only. The entry's squad |
| `agent_id` | Rows by the agent, about it (`resource_type` agent), or recorded on its behalf (metadata `agent_id` or `agent`) |
| `resource_id` | The entry's resource |
| `task_id` | The task row, or metadata `task_id` |
| `since`, `until` | RFC 3339. `since <= timestamp < until` |
| `decision` | `allow`, `deny` or `pending` (see below) |
| `q` | Case-insensitive text in the action, the resource type or the metadata, or in the name of an agent, user, squad or registry resource the row references |
| `cursor` | `next_cursor` from the previous page |
| `limit` | Page size, default 100, max 200 |

- Order is `(timestamp DESC, id DESC)`; the cursor is that position, so pages never overlap or skip rows.
- `next_cursor` is absent on the last page.
- Malformed ids, times, decisions or cursors are a 400.
- With `decision`, the server reads at most 5000 rows per request. A sparse decision can return a short page with a `next_cursor` to continue from.

Each entry is the plain entry plus:

| Field | Meaning |
| --- | --- |
| `actor_display` | The actor's name (also on the plain squad route since S-235) |
| `actor_role` | A user actor's platform role |
| `agent_id`, `agent_name` | The agent the row is by or on behalf of (the actor, metadata `agent_id` / `agent`, or the agent a system metering row is recorded against) |
| `squad_name` | The row's squad, else that agent's squad |
| `resource_name` | The resource's name: agent, squad, user, task, AI model, AI provider, routine, or registry resource |
| `actor_deleted`, `agent_deleted`, `resource_deleted` | The referenced entity no longer exists. The UI shows a label and a copy-ID action, never the id |
| `decision` | `allow`, `deny`, `pending`, or `""` for a plain change with no gate |

`decision` follows the web's `deriveDecision` precedence (metadata `gate`, then confirmation actions and `credentials.access` outcome, then a stable `reason` code, then `*.denied` / `access.denied` actions), except that a plain change has no decision instead of `allow`.

Migration `0077` adds `idx_audit_time_id` on `audit_log ("timestamp" DESC, id DESC)`, so the window, the order and the cursor are index scans when no other filter applies.

---

## 13. Admin (platform config)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/api/v1/admin/config` | Get platform config (admin). |
| `PATCH` | `/api/v1/admin/config` | Update platform config (admin). |
| `GET` | `/api/v1/admin/health` | Platform health (all components). |

---

## 14. Error Model

```json
{
  "error": {
    "code": "forbidden",
    "message": "You do not have access to this squad.",
    "details": { "squad_id": "..." }
  }
}
```

| HTTP | Code | Meaning |
|------|------|---------|
| 400 | `bad_request` | Invalid input. |
| 401 | `unauthorized` | Missing/invalid JWT. |
| 401 | `dev_auth_loopback_only` | Dev auth mode, non-loopback caller, remote callers not allowed (S-361). |
| 401 | `agent_credentials_not_accepted` | Dev auth mode, the request presents agent credentials (the `X-Skquad-Agent-ID` header or an agent's bearer credential) on a human route (S-361). |
| 503 | `credentials_check_unavailable` | Dev auth mode, the API server could not check whether the bearer is an agent credential (S-361). |
| 403 | `forbidden` | Authenticated but not allowed (RBAC / access grant). |
| 404 | `not_found` | Resource does not exist. |
| 409 | `conflict` | Version conflict / duplicate. |
| 422 | `unprocessable` | Semantically invalid. |
| 429 | `rate_limited` | Too many requests. |
| 500 | `internal` | Unexpected error. |

---

## 15. AuthZ Matrix (summary)

| Action | platform_admin | squad owner | granted user | agent |
|--------|:--------------:|:-----------:|:------------:|:-----:|
| Manage users / registry | ✅ | — | — | — |
| Create / delete squad | ✅ | ✅ (own) | — | — |
| Manage squad agents | ✅ | ✅ (own) | — | — |
| Create / assign tasks | ✅ | ✅ (own) | — | ✅ (`add_task` grant for delegate/handoff) |
| Chat with agent | ✅ | ✅ (own) | ✅ (`talk` grant) | — |
| Cross-squad message | ✅ | ✅ (per grants) | — | ✅ (per grants) |
| View metering | ✅ (all) | ✅ (own) | — | — |
| View audit | ✅ (all) | ✅ (own) | — | — |

Platform admins may **edit or delete any squad/agent**, not only their own
(S-133, orphan cleanup). Owners are restricted to squads they own or hold
grants for.

---

## 16. Open Points

- **Webhooks** — notify external systems on task/agent events (later).
- **GraphQL** — whether to add a GraphQL layer (start REST).
- **Pagination/idempotency** — add persisted idempotency-key handling and
  cursor pagination when API traffic justifies the extra storage/indexing.
- **Rate limiting** — per-user and per-agent limits (the gateway handles LLM
  calls; the API server handles API calls).
- **OpenAPI spec** — generate and publish an OpenAPI 3 document (implementation).
