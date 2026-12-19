# Identity, Authentication and RBAC

skquad has **two kinds of principals**: **human users** (OIDC) and **agents**
(owner-created identities). Platform services authenticate to each other with
projected ServiceAccount tokens
([ADR-0021](adr/0021-cp-internal-workload-identity.md)). Authorization is
**two-layer RBAC**:

- **user RBAC**, managed by the platform admin;
- **agent permissions**, managed by the squad owner.

Significant actions are audited. Grant and agent-permission changes fail
closed when their audit event cannot be recorded first. Agent identity is
decided in [ADR-0007](adr/0007-agent-identity.md).

---

## 1. Principals

| Principal | Identity | Credential | Created by |
|-----------|----------|------------|------------|
| **Human user** | OIDC issuer + subject | OIDC session / JWT | OIDC IdP (first login) or platform admin |
| **Agent** | `AgentIdentity` (owner-created) | K8s secret (in squad namespace) + LLM gateway virtual key | Squad owner (platform-facilitated) |

---

## 2. Human Identity & AuthN (OIDC)

- Users authenticate via **OIDC** against a configured IdP (Keycloak, Okta,
  Azure AD, Google, …).
- On first login, the **API server** provisions a `User` record keyed by OIDC
  issuer + subject. Email, email verification, and display name are profile
  data and can change without changing the user's stable identity.
- If the token includes `email_verified=false`, authentication is rejected.
- The web app keeps the IdP-issued ID token in its HttpOnly session cookie
  and forwards it as a bearer through its `/proxy`. The cookie also holds the
  refresh token, so it is sealed: a JWE (`dir` + `A256GCM`) under a
  key from `SKQUAD_SESSION_KEYS`, with an 8-hour `exp`. Whoever sees the
  cookie (a log, a proxy, a copied browser profile) cannot read the tokens or
  change them. Without a key the web issues no session (sign-in answers 503)
  and treats every cookie as signed out; unsealed cookies from older web
  versions are refused, so users sign in again once. Key setup and rotation:
  [operator-runbook.md, Web Session Key](operator-runbook.md#web-session-key).
  The API server does not
  issue its own user tokens (break-glass excepted, §2.1). The token carries
  identity (issuer + subject, email, groups); the role is read from the user row.
- The API server validates the token on every request (authN) and then applies
  **user RBAC** (authZ).

```
Browser → IdP (OIDC login) → callback → API Server issues JWT
Browser → API Server (Bearer JWT) → authN (validate JWT) → authZ (RBAC)
```

### 2.1 Break-glass admin login (OIDC-independent)

A separate admin path that works when OIDC cannot be relied on (IdP down,
group bindings misconfigured, all admins accidentally demoted).

- **Endpoints:** `POST /api/v1/auth/breakglass/login` (username + password);
  `GET /api/v1/auth/breakglass/status` reports whether the path is live.
  Registered **outside** the human-auth middleware — it is the thing that has
  to work when that middleware cannot be satisfied.
- **Credential:** argon2id verifier hash (`SKQUAD_BREAKGLASS_PASSWORD_HASH`,
  PHC format), verified constant-time on both fields. Generated with
  `go run ./control-plane/cmd/breakglass-hash`.
- **Token:** locally signed HS256 JWT (`iss=skquad-breakglass`, `amr=breakglass`),
  default TTL 60m (`SKQUAD_BREAKGLASS_TOKEN_TTL`), keyed by
  `SKQUAD_BREAKGLASS_JWT_KEY`.
- **Identity:** a dedicated user row with `oidc_issuer='local'` and
  `oidc_subject='breakglass'` — reuses the existing unique index, no extra
  migration. The principal is `platform_admin`.
- **Network reachability: LAN/Tailscale only.** Any request carrying
  Cloudflare's `CF-Ray`/`CF-Connecting-IP` signals is refused (403) — a client
  can neither strip nor forge those headers — so the path is never reachable
  through the public hostname. The source IP must also fall inside
  `SKQUAD_BREAKGLASS_ALLOWED_CIDRS` (defaults: RFC1918 LAN + Tailscale CGNAT).
- **Rate limiting:** `SKQUAD_BREAKGLASS_MAX_ATTEMPTS` (default 5) per IP per
  `SKQUAD_BREAKGLASS_WINDOW` (default 15m) → 429.
- **Fail-closed:** disabled (default) → endpoints return 404. Enabled but
  missing the password hash or JWT key → the API server **panics at startup**
  rather than run with a half-configured admin door.
- **Guard order:** disabled → 404 · via Cloudflare → 403 · non-allowlisted
  source → 403 · rate-limited → 429 · bad credentials → 401.

### 2.2 Development auth mode (explicit opt-in)

`SKQUAD_AUTH_MODE=dev` skips login: the API server serves every human route as
a fixed dev principal and promotes it to `platform_admin`. It exists for local
development only, so it is opt-in and fenced:

- **No default.** `SKQUAD_AUTH_MODE` must be `oidc`, `token` or `dev`; unset or unknown
  values stop the API server at startup. The Helm chart has no default either:
  `apiServer.authMode` is required, and `dev` also needs
  `apiServer.devAuth.acknowledgeInsecure: true`.
- **Loopback only.** The dev principal goes only to callers whose TCP peer is
  `127.0.0.0/8` or `::1` (forwarding headers are never read). Others get
  `401 dev_auth_loopback_only`. `SKQUAD_DEV_AUTH_ALLOW_REMOTE=true` (chart:
  `apiServer.devAuth.allowRemote`) serves remote callers too and logs a WARN
  at startup.
- **Agent credentials are refused.** A request that presents agent
  credentials gets `401 agent_credentials_not_accepted` on human routes, with
  or without the remote flag. Agent credentials are the `X-Skquad-Agent-ID`
  header, or a bearer whose hash matches an agent identity's credential hash
  (so the runtime's credential is caught even without the header). A failed
  lookup gives `503 credentials_check_unavailable`, never the principal.
  Agent routes keep their own auth (§4).
- **What this does not stop.** An agent that sends no credentials at all is
  just another caller. The loopback limit keeps agent pods out of a default
  dev install. With the remote flag on, any pod that can reach the API,
  agent pods included, gets platform admin by sending nothing. The
  api-server's ingress NetworkPolicy (ADR-0021) does not close
  this: it leaves port 8080 open to every pod, because agents call
  `/api/v1/agents/me/*` there. Agents have an `exec` tool, so on a dev
  install with the remote flag every agent is effectively a platform admin.
- **Break-glass first.** The break-glass check (§2.1) runs before the auth-mode
  switch, so it behaves the same in dev and OIDC mode.

Guard order on a human route: break-glass token → agent credential present,
by header or by bearer hash (401) → non-loopback peer without the remote flag
(401) → dev principal.

### 2.3 Token auth mode

`SKQUAD_AUTH_MODE=token` signs people in with a Kubernetes ServiceAccount
token, without an identity provider
([ADR-0032](adr/0032-token-auth-mode.md)).

- The token must carry the console audience and pass a TokenReview, and its
  username must be listed in `SKQUAD_TOKEN_AUTH_ADMINS`. Listed users are
  `platform_admin`; there are no other roles.
- Guard order: break-glass token → agent credential present (401) → missing or
  invalid token (401) → TokenReview unavailable or throttled (503) → username
  not listed (403).
- There is no loopback rule: every caller must present a valid token.

---

## 3. User RBAC (Layer 1 — platform admin managed)

Roles for **human users**, managed by the **platform administrator**:

| Role | Capabilities |
|------|--------------|
| **platform_admin** | Manage users/roles, register **registry resources** (LLM providers, skills, tools, APIs, KBs, workspaces), configure the platform, view all squads/metering, manage the LLM gateway. |
| **user** | Create/own squads, add agents, manage their own squads (board, tasks, agent permissions, access grants), view their own metering. |

- Role assignment is a **platform-admin** action performed **inside skquad**
  (Access tab in the web UI, or `PATCH /api/v1/users/:id/role`). IdP group
  claims only bootstrap the role at first login — see §3.1.
- A `user` can only act on **squads they own** (or have been granted access to).
- Authorization checks are enforced **centrally in the API server** on every
  request.

### 3.1 Role lifecycle: group bootstrap + app-managed roles

The platform role lifecycle lives **inside skquad**. OIDC group claims only
**bootstrap** the role on a user's first login; after that the row is
owned by the admin API/UI.

- The IdP `groups` claim is parsed into the authenticated profile (trimmed,
  empty entries dropped, nil-safe).
- `SKQUAD_OIDC_ADMIN_GROUPS` (comma-separated) lists the IdP groups that map
  to **platform_admin**. Matching is case-insensitive on both sides. Helm
  value: `apiServer.oidc.adminGroups`. With Dex + GitHub, group names are
  org/team slugs such as `example-org:platform`.
- **Bootstrap-only:** the group claim decides the role when the user row is
  **INSERTed** (first login). Once the row exists, group claims never change
  the stored role — the per-request group→role reconcile that used to
  re-promote existing rows was removed deliberately.
- **App-managed thereafter:** promotions and demotions go through
  `PATCH /api/v1/users/:id/role` (Access tab). They stick across logins:
  a demoted user stays plain even while still in the bound IdP group, and a
  user added to the group after their first login is **not** auto-promoted.
- **Guards on role changes:**
  - Caller must be `platform_admin`.
  - Role must be `platform_admin` or `user` (400 otherwise).
  - **Last-admin guard:** the only `platform_admin` cannot be demoted
    (409 `last_admin`) — lockout prevention. Recovery with no usable admin
    is the break-glass path (§2.1).
- **Audited:** every actual change records a `user.role_changed` audit entry
  with old and new role. If the audit write fails, the role change is rolled
  back (fail closed).
- Empty `SKQUAD_OIDC_ADMIN_GROUPS` means nobody is group-bootstrapped (safe
  default; it never affects existing admins).

---

## 4. Agent Identity (owner-created)

- An **`AgentIdentity`** is a first-class entity, **created by the squad owner**
  (platform-facilitated via a one-click action — see ADR-0007).
- Creation generates:
  - An **identity** (a stable agent principal, e.g. a subject id).
  - A **credential** stored as a **K8s secret** in the squad namespace.
  - A **virtual key** for the **LLM gateway** (so the agent's LLM calls are
    attributable and permission-checked).
- The **owner owns** the identity: they can **rotate** the credential, **replace**
  it, or **delete** it (which revokes the agent's access).
- The agent's **permissions** (which registry resources it may use) are set
  **independently** of the identity (see §5).

```
Squad owner → "Create agent identity" (one-click)
  → platform generates AgentIdentity + credential (K8s secret) + virtual key
  → attached to the Agent
  → owner can rotate / replace / delete
```

---

## 5. Agent Permissions (Layer 2 — squad owner managed)

- Each agent has a **permission set**: which **registry resources** it may use.
- Managed by the **squad owner** (via the API / web app).
- Permission set includes:
  - **LLM providers / models** the agent may call (enforced at the LLM gateway).
  - **Tools** and **skills** the agent may load (enforced by the agent runtime's
    plugin loader).
  - **Knowledge bases** the agent may query (enforced by the RAG connector).
  - **Project workspaces** (git/Jira/Confluence) the agent may access (enforced
    by the resource connectors).
- Enforcement points:
  - **LLM gateway** — provider/model permissions.
  - **Agent runtime** — plugin loading (only permitted plugins).
  - **Resource connectors** — workspace/KB access.
- Changing an agent's permissions takes effect on the next authorization check
  (and, for the LLM gateway, on the next call).

---

## 6. Access Grants (cross-user / cross-squad)

- A **squad owner** can **grant** another **user** (or another squad's **agent**)
  the right to **talk to** the squad's agents.
- An **`AccessGrant`** records: `squad_id`, `grantee_type` (user/agent),
  `grantee_id`, `permissions` (e.g. `read`, `talk`, `add_task`, `ping`),
  `granted_by`, `created_at`.
- **Enforcement:**
  - **User → agent chat:** the API server checks the grant before allowing a
    user to message an agent they don't own.
  - **Agent → agent (cross-squad):** the control plane checks the grant before
    enqueuing a cross-squad message. Delegation and handoff require `add_task`
    so later task-materialization workflow can reuse the same grant boundary.
- Grants are **revocable**; revocation takes effect on the next check.

---

## 7. Credential Management

- **Human:** OIDC session / JWT (short-lived). No long-lived secrets on the
  client.
- **Agent:**
  - **Credential** — K8s secret in the squad namespace (scoped to the agent).
  - **Virtual key** — for the LLM gateway (attributable, revocable).
- **Rotation:** the owner can rotate an agent's credential / virtual key without
  re-creating the agent. The old key is revoked on rotation.
- **Storage:** secrets live in K8s (optionally backed by an external secrets
  manager). The control plane stores only a one-way verifier hash for the agent
  credential and stores references for both the agent credential and LLM gateway
  virtual key. It never returns raw secrets to clients.
- **Least privilege:** each agent's credential is scoped to that agent; the
  LLM gateway virtual key is scoped to the agent's permitted models.

---

## 8. Audit Logging

- An **append-only audit log** (Postgres) records **who did what**:
  - **User actions:** login, squad/agent create/delete, permission changes,
    access grants, task create/assign, registry changes, metering views.
  - **Agent actions:** task start/complete, LLM calls (via gateway), memory
    writes, messages sent, resource access.
- Each audit row: `actor_type` (user/agent/system), `actor_id`, `action`,
  `resource_type`, `resource_id`, `squad_id`, `metadata` (JSON), `timestamp`.
- **Ids are uuids; system actors use the nil uuid.** `actor_id`,
  `resource_id` and `squad_id` are `uuid` columns. Both stores normalise an
  entry that would not fit instead of losing it:
  - a non-uuid actor becomes the nil uuid, with the original in
    `metadata.actor_label` (e.g. `budget-enforcement`, `tool-gateway`);
  - a non-uuid resource or squad id goes to `metadata.resource_ref` /
    `squad_ref`;
  - an unknown actor type becomes `system`, kept as
    `metadata.actor_type_label`;
  - non-object metadata is wrapped as `original_metadata`.

  Each rewrite logs a warning so the call site gets fixed, and the row is
  still written.
- **When an audit write fails.** There are three cases:
  - **Same transaction.** A change stored in the database writes its audit
    entry in the same transaction, so the change and the entry commit
    together or not at all; a failed audit write fails the request. This
    covers squads, agents, tasks, messages, registry resources, AI models
    and providers, agent permissions and built-in grants, and
    access grants, user roles, user and platform budgets, confirmation
    decisions, standing grants, dead-letter replays and memory imports.
    When the handler cannot know a value in advance, the store adds it to
    the entry: `standing_grant_id` of an upserted grant,
    `clamped_user_budgets`, and `imported`/`skipped` of an import.
    Approving a confirmation with a standing grant moves the confirmation,
    upserts the grant and writes `confirmation.approve_standing` in one
    transaction.
  - **Audit first.** A change outside the database, or one made of several
    steps, writes its entry first and is refused when that fails: per-agent
    credential set and delete (the credential is a Kubernetes Secret;
    when the Secret write then fails, a `rest.credential.agent_set_failed`
    or `agent_delete_failed` entry follows), inbox deletes, dead-letter
    prunes, scheduled job pause/resume/delete and model grant sets.
  - **After the fact.** Denials (`access.denied`, `message.denied`),
    observations and events from outside (`llm.failure`, metering
    ingest, gateway reconciles, `credentials.access`, confirmation
    matches and notifications) are written after the request has done its
    work. A failure does not fail the request; it is logged and counted in
    `audit_write_failures_total{action}`.
- **In-pod tool calls (ADR-0024).** The tools an agent runs inside its own
  pod during a task (`exec`, `process`, file tools, plugins, gateway tools)
  are reported by the runtime to `POST /agents/me/tasks/{id}/tool-events`
  and kept per task execution in `task_tool_events`, not in `audit_log`.
  Each event is a **claim by the agent, never verified**: the pod holds the
  credential and the fence, so a subverted pod can omit calls or lie in
  fields. What the control plane checks is the shape of the sequence: two
  minutes after an execution ends, a reaper step marks it `complete`, `gap`
  or `not_reported`, and a gap writes one `task.tool_events_gap` row
  (actor `system`, nil uuid, `metadata.actor_label: tool-events-check`).
  No command text, file content or URL path is stored; tool names, paths
  and hosts are normalised and pattern-redacted, so an odd-format secret
  can still land there, visible to the squad owner and admins until the
  task is deleted. Credential shapes are checked on the whole value with
  `/`, `.`, `:` and invisible characters removed, before anything is
  replaced, so a secret split across segments or labels is still caught
  and redacts its whole token run (a path) or the whole value (`?` for a
  tool name, `argv0` or host). A run of 32 or more token characters counts
  as a secret only if it holds a digit and a letter, so long descriptive
  names stay readable. In a path it is joined across `/` only over
  segments that do not read as words (token fragments), so a split token
  redacts its whole token run while `.../migrations/0014_....sql` stays;
  a hit inside one segment replaces only that segment. The exact rule is
  in [agent-runtime.md](agent-runtime.md#11-error-handling--health).
  Paths carry no invisible, bidi or non-ASCII space characters, look-alike
  letters and `%XX` escapes do not split a token, and an IPv6 host has
  no zone.
- The audit log is **retained** even after a squad/agent is deleted.
- The **platform admin** can query the audit log (for compliance / forensics).

```
audit_log(
  id, actor_type, actor_id, action,
  resource_type, resource_id, squad_id,
  metadata jsonb, timestamp
)
```

---

## 9. Enforcement Summary

| Check | Where | Enforced by |
|-------|-------|-------------|
| Human authN | API server | OIDC JWT validation |
| User RBAC | API server | Role + ownership checks |
| Agent → provider/model | LLM gateway | Agent permission set |
| Agent → registry tool (rest/web/mcp/git/ssh/browser) | Tool gateway | Agent grant + ceiling + confirmation gate ([ADR-0013, tool gateway](adr/0013-tool-gateway.md), ADR-0015) |
| Agent → git push to a protected ref | Tool gateway git driver + control plane | `push_refs_confirm` (ceiling ∪ grant, across every git resource for the repo via the snapshot's `git_gated_repos`); owner approval through the confirmation flow (ADR-0025) |
| Agent → built-in tool | Control plane + runtime | Per-agent built-in grant (ADR-0023) |
| Agent → plugin (skill/tool) | Agent runtime | Plugin loader (permissions) |
| User → agent (chat) | API server | Access grant |
| Agent → agent (cross-squad) | Control plane / message queue | Access grant |
| Break-glass login | API server | argon2id + Cloudflare/CIDR guard + rate limit |
| Break-glass bearer | API server | Local HS256 verify (`amr=breakglass`) |
| All significant actions | Control plane | Audit log |

Current implementation note: when Kubernetes CR writing is enabled, the control
plane writes the generated agent credential and LLM gateway virtual key into
separate Kubernetes Secrets named by `credential_ref` and `virtual_key_ref`.
The Agent CR update that exposes those Secret names is delivered through the
Kubernetes outbox, and the operator mounts both Secrets into the agent pod once
the CR converges. This requires the API server service account to have Secret
write/delete access for squad namespaces. Raw token material is not written to
the outbox.

Agent bearer tokens are verified only against the stored `credential_hash`
(base64 SHA-256, constant-time compare), in both the API server and the tool
gateway. An identity without a hash never authenticates. Earlier
versions fell back to comparing the token with `credential_ref`, which is a
Secret reference returned in API responses rather than a secret. Legacy
identities created before hashing must be rotated
(`POST /api/v1/agents/{agentID}/identity/rotate`); the API server logs
`agent identity has no credential hash` when one is used.

---

## 10. Relationship to Other Components

- **API server** — authN (OIDC) + user RBAC + access-grant enforcement + audit.
- **LLM gateway** — agent provider/model permission enforcement + metering.
- **Agent runtime** — plugin loading per permissions.
- **Resource connectors** — KB/workspace access per permissions.
- **Postgres** — users, roles, agent identities, permissions, access grants,
  audit log.

---

## 11. Open Points

- **IdP choice** — which OIDC provider(s) to support out of the box (Keycloak
  as the default open-source option; Okta/Azure AD/Google via standard OIDC).
- **External secrets manager** — whether to integrate (e.g. Vault,
  ExternalSecrets) for agent credentials (later).
- **Session vs JWT** — confirm token strategy (stateless JWT recommended).
- **MFA / conditional access** — delegated to the IdP (out of scope for skquad
  core).

See [security-threat-model.md](security-threat-model.md) for the threat model
and mitigations.
