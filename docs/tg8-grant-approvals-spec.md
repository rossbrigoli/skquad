# Risk Tiers, Approvals, Owner Inbox and Grant-Change Linter

This spec covers the approval side of [`tool-gateway.md`](tool-gateway.md)
§8–9, following the patterns of [ADR-0015](adr/0015-three-party-grant-model.md).
It pins the interfaces between the components.

## A. Grant linter — `control-plane/internal/grantlint/` (Go, standalone)

```go
type Finding struct {
    Code     string // "new_credentialed_reach" | "new_http_method" | "new_mcp_tool"
                  // | "metadata_path" | "cluster_internal_path" | "ceiling_widened"
    Severity string // "block" | "warn"
    Detail   string // human-readable, safe to show in Inbox UI
}

// LintChange compares before/after grant+ceiling snapshots. All determinism,
// no I/O. before==nil means a brand-new grant (treat empty baseline).
func LintChange(before, after *ChangeSnapshot) []Finding

type ChangeSnapshot struct {
    ResourceID   string
    RiskTier     string            // low|medium|high
    Hosts        []string          // reachable hosts (from config/ceiling)
    HTTPMethods  []string
    MCPTools     []string
    HasCredential bool            // credential attached/usable after this change
    NumericCaps  map[string]int  // e.g. max_pages, max_request_bytes, rate
    EgressClass  string          // public|internal
}
```

Rules (all `block` severity unless noted):
- **Absolute rule (fires regardless of before):** `metadata_path` — any host/IP
  matching 169.254.0.0/16, metadata.google.internal, *.metadata.goog,
  100.100.100.200 (Alibaba) in `after`.
- **Gained rules (need a baseline; for before==nil, gained = all of after):**
  `cluster_internal_path` — gained hosts in RFC1918/CGNAT/IPv6-ULA,
  *.svc(.cluster.local), *.cluster.local, *.internal; or EgressClass newly
  "internal". (Brand-new grants into private space ARE caught.)
- **Widening rules (only meaningful when before != nil; a brand-new grant has
  nothing to widen from — its review path is tier routing):**
  `new_credentialed_reach` (HasCredential && hosts gained), `new_http_method`
  (methods gained), `new_mcp_tool` (tools gained), `ceiling_widened` (any
  NumericCaps increased; added-cap-on-existing = `warn`).
- Pure shrink/narrow or identical snapshots → no findings. Metadata hosts are
  not double-reported under cluster_internal_path.

> Clarification (post-slice-A): the original draft listed the three
> cred/method/tool codes as plain gained rules, which would flag EVERY brand-new
> credentialed grant and break the BYO instant path. They are widening-only.
> Implemented + corpus-tested in internal/grantlint.
- No findings for identical snapshots.

Corpus tests: known-bad shapes (each code triggered), known-good (narrowing,
BYO self-grant of same shape), edge: rename host but same public reach (warn).

## B. Grant-request state machine + tier routing — CP

New table `grant_requests` (migration): id, resource_id, agent_id (nullable for
"grant to squad" requests), requester_user_id, tier, state, findings_json,
approved_by_owner_at, approved_by_admin_at, denied_reason, expiry, created/updated.

States: `pending_owner` → `pending_admin` → `approved` | `denied`
(BYO low/medium: requester == owner → immediate `approved` self-grant, no request row
unless linter findings; findings ALWAYS create a request row even for BYO).

Routing:
- tier low + BYO + no findings → auto-approve (materialize grant directly).
- tier medium + BYO + no findings → same self-grant path.
- tier medium shared → pending_owner.
- tier high (any) → pending_owner then pending_admin (admin co-sign = existing
  platform_admin role; owner attribute = resources.owner_user_id).
- Linter findings (block) on ANY path → force pending_owner with findings_json
  attached; auto-approval disabled for that request.

Notifications: on state entry, create Inbox message for the authority
(owner_user_id / platform_admins) via the EXISTING inbox/notification service
(grep inbox in control-plane — reuse, do not fork).

Endpoints (admin/owner-scoped):
- POST /api/v1/grant-requests  {resource_id, agent_id, requested_scope} → creates + routes
- POST /api/v1/grant-requests/{id}/approve-owner
- POST /api/v1/grant-requests/{id}/approve-admin  (platform_admin only)
- POST /api/v1/grant-requests/{id}/deny {reason}
- GET /api/v1/grant-requests?state=&mine=owner|admin

Approval materializes the actual grant row (existing grant objects) — requests
are workflow, grants remain the effective artifact (invariant 2).

Scope validation: `requested_scope` passes the same no-escalation
check as `PUT /agents/{id}/permissions`. Creation rejects a malformed or
escalating scope with 400 `grant_escalation` (no auto-approve, no request
row). Both approve steps re-check against the current ceiling and answer 409
`grant_scope_exceeds_ceiling` without a state change, so the request stays
pending and can be denied; materialization checks once more as defence in
depth.

## C. Confirmation gates + standing grants — CP + gateway touchpoints

- Gated operations (grant/ceiling flag `require_confirmation` for writes;
  default-on for high tier writes) produce a `pending_confirmation` Inbox
  message for the resource owner with EXACTLY 3 actions:
  - Deny → audit + agent notified (consume reply; git pushes also get a
    message, see below), call fails `denied_by_owner`.
  - Approve (one-shot) → releases the single pending call (approval token
    bound to the exact call hash; TTL 15 min).
  - Approve This and Future → upsert **standing_grants** row:
    (resource_id, tool/operation, agent_scope, expires_at default +90d,
    created_by owner). Gateway/CP auto-approve path checks standing_grants
    FIRST and logs `matched_standing_grant=<id>` in the audit event.
- Standing grants visible via GET /api/v1/standing-grants (owner sees own,
  admin sees all) + DELETE to revoke (effective ≤30s via gateway cache TTL).
- **Dedup (ADR-0025 D4.2, all tools).** `/confirmation/check` for a call that
  already has a `pending` row (same resource, agent, tool, args_hash, and the
  same owner) created in the last 24 hours returns that row's id: no new row,
  no second inbox message, audit `confirmation.deduplicated`. An older
  pending row is moved to `expired` and a new one opened, so an ignored ask
  reaches the owner again. Lookup and insert run under a per-call advisory
  lock, so concurrent retries share one row, and only the check that created
  the row sends the owner's inbox message. If that message never went out, a
  later check sends it, but only once the row has been untouched for 2
  minutes, and the same atomic step claims the re-send (it sets
  `updated_at`), so concurrent checks never send two.
- **Display (ADR-0025 D4.3).** The check takes an optional `display`, the
  owner-facing summary of the call (the git push gate sends one line per
  gated ref, push options and counts). The CP replaces control and format
  characters other than newline with a visible `<U+XXXX>` marker (so a ref
  with a zero-width character cannot pass for the real ref) and caps it at
  2 KiB (cut text ends in `[truncated]`), stores it in
  `pending_confirmations.display` (migration 0079), shows it in a code block
  in the inbox body, and returns it with `agent_name` from
  `GET /api/v1/confirmations`. The inbox body shows the agent's and the
  resource's names in code spans: the inbox renders markdown with GFM
  autolinks, and a name is chosen by its owner, who may be another user.
- **Agent message (ADR-0025 D4.5, R3; git pushes only).** When the owner
  denies, approves once or approves this and future a confirmation whose
  tool starts with `git_push#`, the CP posts a message to the requesting
  agent on the ordinary chat path (`from_type` `user`, type `consult`,
  pending), so the runtime answers it with the LLM and an idle,
  scaled-to-zero agent is woken (status `busy`, mirrored to the Agent CR).
  It carries the decision, the confirmation id and the retry command
  `git -c http.extraHeader="X-Skquad-Confirmation-Id: <id>" push origin
  <the refspecs the held push printed>`. The runtime reads a user message
  as an instruction from that user, so the sender must be allowed to talk to
  the agent, as on the chat path (the agent's squad owner, a platform admin,
  or a user with a `talk` access grant on the squad). Such a decider is the
  sender, and a denial quotes their reason on one line. A decider who owns
  the resource but may not talk to the agent (a grant across owners)
  is not: the message is sent as the squad owner, says the decision came
  from another user, and carries no reason and no resource name. The
  message never echoes text the agent chose (the stored `display`, its
  push options, the repo from the request path); the agent saw the held
  push in its `remote:` lines. Audit `confirmation.agent_notified` with
  `sent_as` (`decider` or `squad_owner`) and `from_user_id`. Other tools
  are not messaged; their callers learn the outcome through consume.

## D. Web UI (slice after B/C land)

- Inbox message card for confirmations: 3 buttons wired to the endpoints above,
  findings list rendered from findings_json (block=red, warn=amber).
- Standing grants panel in Grants UI: table (resource, tool, scope, expiry,
  created_by), revoke button.
- Grant-change diff view: before/after summary + findings when reviewing a
  linter-flagged request.

## Slice order & deps
- A (linter) — independent, spawn now.
- B (state machine) — spawn now against A's pinned LintChange signature.
- C (confirmation/standing) — after B merges in-branch.
- D (web) — after C.

## Non-goals (v1)
Formal verification (OpenShell-style prover) — linter is deterministic diff-based.
New RBAC roles — owner is attribute only.
