# ADR-0025: Owner Approval Gate for Git Pushes to Protected Refs

- **Status:** Accepted (2026-12-14); see [Decisions taken](#decisions-taken).
- **Date:** 2026-12-14
- **Implemented:** PR 0 web keeps git ceiling keys (#490), PR 1 gateway
  gate (#491), PR 2 control plane (#495), PR 3 web field, preset, warning
  and card display (S-420 PR 3). PR 4 (drill) is open.
- **Deciders:** Ross, the reviewer, Claude Code
- **Implements:** plan item 2.3 ("git push has no approval gate"). Card: S-420.
- **Code references** are to commit 90b091b; implementation re-checks them.
- **Migration number:** 0079 (ADR-0024 PR 1 takes 0078).
- **Extends:** [ADR-0009](0009-workspace-as-git.md) (git through the
  gateway), [ADR-0013](0013-tool-gateway.md) and the TG-8 confirmation
  spec (`docs/tg8-grant-approvals-spec.md`), S-345 (`push_refs_allow`).

## Context

An agent with a git grant that has `allow_push` can push any ref the
upstream token can write. The only ref control is S-345 `push_refs_allow`
(`tool-gateway/internal/drivers/git/pushgate.go`, `policy.go:101-131`).
It can allow or deny a ref, but it cannot ask the owner. An owner who wants
"agents may push `main`, but only after I say yes" has no setting for it.

The pieces exist but do not fit together for git:

- **The TG-8 gate cannot be turned on for git.** The CP's git key lists
  (`egresspolicy/validate.go:170-171`) have no `require_confirmation`, and
  unknown keys are rejected (`validate.go:38-50`).
- **The generic gate is the wrong shape anyway.** It runs in
  `handleGitProxy` (`server.go:929-938`) before the body is read, with tool
  identity `git` and a hash over the trailing path only. Refs are unknown
  at that point, fetches would be gated too, one "approve once" would
  release any pack to the repo for 15 minutes, and one standing grant
  would approve every push for 90 days. A push is also two requests
  (`GET info/refs`, `POST git-receive-pack`) with different hashes.
- **Git cannot show a 202 JSON reply,** only `ng` lines and side-band.
- **The S-345 parser failed open.** `scanPushCommands` stopped at the
  first pkt-line that was not a command. Shallow-clone, SHA-256, signed
  and non-gzip pushes read as zero refs and passed `push_refs_allow`.
  S-421 (#479) fixes this ahead of this ADR; D3 builds on that parser.
- **The web UI drops git ceiling keys.** `buildGitResourcePayload`
  (`web/src/lib/gitResources.ts:151-179`) rebuilds the ceiling from three
  keys, and PATCH replaces it whole, so editing a resource silently
  removes `push_refs_allow`. It also resets `risk_tier` and `egress_class`.

The precedent is the SSH driver's in-driver gate
(`drivers/ssh/driver.go:243-293`): after parsing, pattern-scoped tool
identity `ssh_exec#<host>#deny:<pattern>`, exact-payload hash, retry id
via `drivers.Request.ConfirmationID`. The git-native reply channel is the
S-342 renderer (`drivers/git/staleremote.go:82-140`).

How commits reach a remote today:

| Path | Credential | Through the gateway? |
|------|-----------|----------------------|
| Runtime workspace on a typed `git` grant (ADR-0009), finalize pushes `skquad/<agent>/<task>` | upstream PAT resolved per call at the gateway; pod holds only its gateway credential | yes |
| `exec` running `git push` or `curl` with the gateway credential file | same | yes |
| Legacy `project_workspace` grant | forge token mounted in the pod | no, needs squad `egress.allow` to the forge |
| `rest_call` / `mcp_call` / `ssh_exec` to a forge or a host with its own credentials | gateway-held or host-held | not as git |

## Decision

### D1. Configuration: `push_refs_confirm` on the git policy

A new optional key, `push_refs_confirm: ["<ref glob>", ...]`, is accepted
in the git **ceiling** and in git **grant constraints**. A push that
touches a ref matching any pattern needs owner approval. Unset or empty
means no gate, which is today's behaviour, so nothing changes for
existing resources.

- **Sticky union across layers.** Effective list = ceiling ∪
  constraints: a grant can add patterns, never drop the ceiling's (the
  `require_confirmation` rule, deliberately unlike `push_refs_allow`,
  where the grant's list wins). The CP subset validator treats an added
  pattern as narrowing, like `denyGrows`.
- **Allow list first.** A ref `push_refs_allow` denies is denied, never
  sent for approval.
- **CP validation, fail closed at write time.** Each pattern starts with
  `refs/`, has at most one `*` per segment, `**` only as the last segment,
  at most 256 bytes; at most 32 patterns. A `*` may not share a segment
  with other text when the pattern also ends in `**` (`refs/heads/a*/**`
  is rejected). Characters git forbids in ref names are rejected
  (`? [ \ ^ ~ :`, `..`, `@{`, a trailing `.`, a segment starting with `.`
  or ending in `.lock`). `main` is rejected with the hint
  `refs/heads/main`. This is exactly what the gateway matcher
  (`policy.go:180-219`) expresses, so no stored pattern matches nothing.
  A pattern the gateway still cannot parse is treated as match-all.
- **No default-branch token.** The gateway does not know the upstream
  default branch without another upstream call. The web UI offers a
  preset (`refs/heads/main`, `refs/heads/master`, `refs/heads/release/**`,
  `refs/tags/**`); there is no backfill.

Not `per_tool`: it is keyed by tool name, and the ref is an argument.
Fake tool names (`git_push:refs/heads/main`) would add a parsing
convention to a map S-386 already had to special-case. The new key sits
beside `push_refs_allow`, shares its glob grammar and `EffectivePolicy`.

### D2. Where the push is stopped: inside the gateway git driver

Every push with gateway-held credentials already passes the git driver,
so the gate goes in `ServeStream`, after `gatePushBody` parses the
commands (`driver.go:136-145`) and **before** rate limiting, credential
resolution and any upstream connection (`driver.go:155-164`). A held push
never reaches the forge and never fetches the token.

- Only `POST .../git-receive-pack` is gated; advertisements and fetches
  pass as today.
- The git route passes `X-Skquad-Confirmation-Id` through
  `drivers.Request.ConfirmationID` (as `sshroute.go:169`), and
  `cmd/gateway/main.go` gives the git driver the confirmation client.
- The generic `confirmationGate` on the git route is unchanged; the CP
  still refuses `require_confirmation` on git, so it never fires.
- **Scope is (host, repo), not the resource id.** The gateway builds the
  confirm list from every git grant the agent holds whose `base_url` host
  matches and whose `repos_allow` covers the repo, not only from the
  resource in the URL. This closes "push `main` through a second,
  ungated resource for the same repo" with data already in the policy
  snapshot. The confirmation is raised on the resource the push used.
- **Gated repos across all resources (PR 2).** The agent's snapshot holds
  only its own grants, so an agent granted *only* an ungated resource
  for a gated repo is not covered by the gateway alone. PR 2 has the CP
  add, to each agent's policy snapshot, the confirm patterns of every git
  resource (granted to that agent or not) serving the same (host, repo),
  and the gateway folds them into the union. Until PR 2 is live, every
  git resource for a gated repo must carry the key itself.
  Host and repo are normalised identically on both sides: hostname case
  and trailing dot, default ports compared as numbers (`0443` is 443),
  empty and `.`/`..` path segments resolved, trailing slash, `.git`
  suffix, and repo paths compared case-insensitively. A spelling difference must not reopen the
  bypass; PR 1 tests two resources whose `base_url`s differ only by
  `.git` or a trailing slash.
- The legacy `project_workspace` path is not intercepted. See D8.

### D3. Ref parsing and classification

The gate uses the S-421 parser, which already fails closed for both
`push_refs_allow` and `push_refs_confirm`: leading `shallow` lines are
skipped, SHA-1 and SHA-256 ids accepted, `push-cert` and unknown
encodings refused, and anything before the flush-pkt that is not a
command refused. A flush-only probe body has no commands and passes.

Commands are classified as **create** (old all zeros), **delete** (new
all zeros) or **update**. Fast-forward and force cannot be told apart
without the object graph, so every update to a gated ref is gated, and
deletes too. `refs/tags/**` gates tags, which matters because `v*.*.*`
tags trigger `images.yml`.

**Many refs in one push.** If any command matches a confirm pattern, the
whole POST is held, because forwarding only part of it would split a
non-atomic push. One confirmation covers the whole command list:

- `args_hash = ArgsHash(resource_id, "git_push", canonical)`, where
  `canonical` is JSON `{agent_id, repo, commands: [{ref, old, new}]}`
  with the commands sorted by ref. Approve-once therefore releases exactly
  these SHAs on exactly these refs for this agent. A new commit, an extra
  ref or another agent needs a new approval. Adding `agent_id` closes the
  cross-agent reuse of a leaked id, since consume binds only `(id, hash)`.
- `tool = "git_push#" + repo + "#" + join(sorted unique matched patterns, "|")`.
  For example `git_push#acme/api#refs/heads/main`. A standing grant
  covers one repo and one exact set of patterns, never "all of git".

### D4. Approval flow (reuses TG-8 confirmations)

1. **No header.** The driver calls `/internal/v1/confirmation/check`
   with `tool`, `args_hash` and a new optional `display` field.
   - `auto` (a live standing grant matches): proceed and audit the
     standing grant id.
   - `pending`: answer in-band (D5) and stop.
2. **CP dedup (new, all tools).** If a `pending` row already exists for
   the same `(resource, agent, tool, args_hash)`, check returns its id and
   sends no second inbox message. Today every retry without the header
   makes a new row and a new message.
3. **What the owner sees.** `display` goes into a new nullable column
   `pending_confirmations.display` (migration `0079`, capped at 2 KiB).
   The gateway builds it from the parsed commands only, one line per
   gated ref plus a count of the rest: `acme/api via "github-acme":
   update refs/heads/main 3f2a9c1..8b07d44 (matched refs/heads/main)`.
   The inbox body and `ConfirmationDecisionCard` show it with the agent
   name instead of the hash prefix. No commit subjects (the pack is never
   parsed). Refs cannot hold spaces or control characters, and the CP
   escapes the text when rendering.
4. **Owner decides** with the existing deny, approve once and approve
   standing actions. The 15-minute TTL starts at approval (unchanged).
   If the agent cannot retry in time, the TTL is the knob, not the retry
   path.
5. **Agent notified (R3).** On a decision about a `git_push#`
   confirmation, the CP posts the decision, the id and the retry command
   to the requesting agent's mailbox through the existing agent-message
   path (PR 2 confirms it wakes a scaled-to-zero agent). Without this the
   agent cannot learn of an approval before the TTL runs out.
6. **Retry** with `git -c http.extraHeader="X-Skquad-Confirmation-Id:
   <id>" push ...`. The driver recomputes the hash from the new body and
   calls consume. `allowed` proceeds; anything else is answered in-band
   (`confirmation_pending`, `denied_by_owner: <why>`, `approval_expired`,
   `denied_replayed`; a hash mismatch says "this push differs from the
   approved one; push without the header to ask again").

The request is never held open for the owner: one CP call, then an answer.

### D5. What the agent sees

A held push gets `200 application/x-git-receive-pack-result` with `unpack
ng` and an `ng <ref> <message>` line for every command, plus the same
text on side-band channel 2 so that git prints it as `remote: ...` lines:

```
remote: skquad: push to refs/heads/main on acme/api needs owner approval.
remote: Confirmation 7c1e... was sent to the owner's inbox. Do not retry in a loop;
remote: you will get a message when it is decided. Then run:
remote:   git -c http.extraHeader="X-Skquad-Confirmation-Id: 7c1e..." push origin +8b07d44...:refs/heads/main
 ! [remote rejected] main -> main (skquad: approval_pending 7c1e...)
```

`git push` exits non-zero. The renderer is generalised from
`RenderStaleError` and must wrap report-status in side-band channel 1
when the first command asked for `side-band-64k`; the S-342 renderer
writes it bare, which PR 1 checks against a real git client (unverified).
Every other gate refusal uses the same in-band form, never a bare 403.

The runtime is unchanged, so old agent images work. Finalize pushes only
`skquad/<agent>/<task>`, which the preset does not match; if a pattern
does match, finalize logs the failure and the task completes
(`workspace.py:374-379`). The UI warns on patterns covering
`refs/heads/skquad/**`.

### D6. Fail-closed rules

| Situation | Result |
|-----------|--------|
| Body uninspectable, push-cert, unknown encoding, zero commands, over the limits | refused, no confirmation |
| Confirm pattern unparseable at the gateway | treated as match-all |
| Git driver built without a confirmation client | `confirmation_unavailable`, refused |
| CP check or consume returns an error, non-200, unknown mode or a timeout | `confirmation_unavailable`, refused |
| Resource has no owner | refused (CP `no_owner`, as today) |
| Agent lost its grant between check and retry | `grant_revoked` on consume, refused |
| Header present, hash differs | refused; no new request is opened implicitly |

A refusal never resolves credentials or opens an upstream connection.

### D7. Audit

- **Gateway:** the `git_push` event gains `gate` (`none`, `pending`,
  `approved_once`, `standing`, `denied`, `unavailable`), `confirmation_id`,
  `matched_patterns` and the classified commands, beside the existing
  `refs_*` fields. Pending is logged as deny with status 202, as SSH does.
- **CP:** existing `confirmation.*` rows, plus `confirmation.deduplicated`
  and `confirmation.agent_notified`. Never pack content or credentials.

### D8. Bypass analysis

**Closed by this ADR:**

- A direct push, tag push, delete or force push to a gated ref through any
  gateway git resource. This includes `exec` with the gateway credential
  file and hand-built requests, because they still pass the driver.
- A second git resource for the same repo (D2): closed by the gateway
  while the agent also holds a grant on the gated resource, and in all
  cases once PR 2 publishes gated repos across all resources.
- Push options on a gated push, whichever command line announces them:
  they are bound into the approval hash and each is shown on the card; a
  push whose options cannot all be shown is refused.
- A grant dropping the ceiling's gate (D1, sticky union).
- Parser fail-open on shallow, SHA-256, signed and odd-encoding pushes
  (fixed by S-421, which this ADR depends on).
- A glob that silently matches nothing (D1 validation).
- The web UI dropping ceiling keys on edit (PR 0).
- Over-broad approvals: approve-once binds exact SHAs and the agent, and
  standing grants are scoped to repo and patterns (D3).

**Closed by existing controls, not by this ADR:**

- **Legacy `project_workspace`** (forge token in the pod) pushes straight
  to the forge, but only if the squad's `operatingModel.egress.allow`
  opens the forge's addresses; agent pods are default-deny
  (`squad_controller.go:282-429`). The docs state that a gated repo must
  not also be reachable through a `project_workspace` grant.
- **Broad squad `egress.allow`** (for example `0.0.0.0/0:443`) lets `exec`
  reach a forge with any credential found in the pod. Admin-only; the
  drill checks that it is unset.

**Not closed (follow-ups):**

- **F1** Retire `project_workspace`, or refuse it for repos a gated git
  resource serves.
- **F2** Forge REST and GraphQL via `rest_call` (ref updates, contents
  PUT, merges, PR merge, auto-merge, `createCommitOnBranch`). Until then,
  forge `rest` resources keep a narrow `path_allow` without those
  endpoints; deny lists are unsafe (case-sensitive matching,
  `/repositories/{id}` aliases). F2 allows `require_confirmation` on rest.
- **F3** Forge MCP tools (`push_files`, `merge_pull_request`): `per_tool`
  confirmation, once runtime `mcp_call` has a retry path.
- **F4** `ssh_exec` on hosts with their own git credentials, and CI
  workflows on an allowed branch that push `main` with the CI token. Only
  forge branch protection defends these.
- **F5** `argocd_app_sync` deploying an unmerged revision.
- **F2c** An upstream symbolic ref that aliases a gated ref (for example
  `refs/heads/master` pointing to `refs/heads/main`): a push to the alias
  moves the gated ref, and the v0 advertisement does not show symref
  targets. Patterns must cover every alias (gate `main` and `master`
  together), or the forge must have none. A UI preset doing that is a
  follow-up.
- **F2b** Forge-interpreted push options on an *ungated* ref (for example
  GitLab `merge_request.merge_when_pipeline_succeeds` targeting `main`):
  a forge-side merge, like F2.
- **F6** Fast-forward versus force, a default-branch token, commit
  subjects in the card.

The claim is narrow: **no gated ref moves through the gateway's git
transport without owner approval.** "Main cannot move without the owner"
also needs F2 and forge branch protection.

## Consequences

### Chart/image skew and rollout

No chart change and no chart default: the gate is per-resource data, off
until an owner sets it. The risk is reverse skew: an old gateway ignores
unknown git policy keys (`policy.go:31-36`), so a key that a new CP
accepts is **silently unenforced** by an old gateway. Order:

1. **PR 0 (web):** keep every ceiling key the form does not edit, and stop
   resetting `risk_tier` and `egress_class`. A live bug on its own.
2. **PR 1 (gateway image, after S-421):** the confirm gate,
   `ConfirmationID` on the git route, the confirmation client in the git
   driver, the in-band renderer, `display`. With the CP still old, no
   resource can hold the key, so the gate never fires. Live check:
   gateway pods run the PR 1 image.
3. **PR 2 (CP image), merged only after that check:** key validation
   (pattern rules, union subset), migration `0079`, gated repos in the policy snapshot, dedup, agent message,
   inbox body. During the CP's own rolling update, an old replica answers
   `display` with 400 (`decodeJSON` disallows unknown fields); the gateway
   refuses the push as `confirmation_unavailable`. Fail closed, brief.
4. **PR 3 (web image):** the confirm-patterns field and preset, `display`
   on `ConfirmationDecisionCard`. Until then the key is API-only.

Rollback: a gateway rollback while resources hold the key fails open, so
the runbook clears `push_refs_confirm` (or sets the git kill switch)
first. A CP rollback fails closed: gated pushes get
`confirmation_unavailable` until it rolls forward.

### Tests

- **Gateway unit:** classification (multi-ref, create, delete, tag;
  the parser itself is covered by S-421); union fold; match-all on
  a bad pattern; tool identity and hash (sorted, agent-bound, any SHA
  change differs); (host, repo) union over two grants; every consume
  outcome rendered in-band; zero credential resolves and dials on hold.
- **Gateway integration:** a real `git` client against an httptest
  upstream: held push (exit code, `remote:` lines, side-band on and off),
  header retry, approve-once replay refused, ungated branch passes.
- **CP:** validator rejects `main`, `refs/heads/a-*-*` and mid-pattern
  `**`; subset accepts an added pattern and rejects a removed one; dedup
  gives one id and one inbox row; `display` capped and escaped; agent
  message on decision.
- **Web:** edit round-trip keeps unknown ceiling keys; preset; card shows
  `display`; warning on `refs/heads/skquad/**`.

### Drill (k3s test cluster, after PR 3)

Scratch repo resource with `push_refs_confirm: [refs/heads/main,
refs/tags/**]`:

1. Agent pushes `main`: held, `remote:` text shown, card lists ref and
   SHAs. Approve once: agent is messaged, retries, push lands; replaying
   the id is refused.
2. New commit with the old id: hash mismatch. Deny with a reason: the
   agent sees it.
3. Standing approval: the next `main` push passes with no inbox item; a
   tag push is still held.
4. Bypasses: a shallow-clone push of `main` and a push via a second
   resource for the same repo are held; finalize's `skquad/*` push is
   untouched.
5. CP scaled to zero for one push: `confirmation_unavailable`, nothing
   upstream.
6. No squad sets `egress.allow` to forge ranges and no agent holds a
   `project_workspace` grant (not verifiable from code).

### PR breakdown

| PR | Scope | Depends on |
|----|-------|------------|
| 0 | web: keep ceiling keys on git resource edit | none |
| 1 | gateway: confirm gate, in-band renderer, `display` | S-421 (#479) |
| 2 | CP: key validation, `0079`, gated repos in the snapshot, dedup, agent message, inbox body, docs | PR 1 live |
| 3 | web: confirm-patterns field and preset, card `display` | PR 2 |
| 4 | drill, runbook, ADR to Accepted | PR 3 |

## Alternatives considered

- **The generic TG-8 gate on git.** Rejected: it fires before refs are
  known, gates fetches, and approvals cover the whole repo.
- **`per_tool` rules with ref-named tools.** Rejected in D1.
- **Gate at the credential endpoint.** Rejected: it does not see refs; the
  driver already parses them before resolving credentials.
- **Hold the request open until the owner decides.** Rejected: git and
  proxy timeouts, a held worker per push, a blocked agent.
- **A runtime `git_push` tool speaking 202 JSON.** Deferred: the in-band
  reply works with every git client and runtime image.
- **Forge branch protection only.** Stronger, but free private GitHub
  repos have none and it lives outside skquad. Recommended alongside.

## Decisions taken

**Architecture (the reviewer, 2026-12-14):**

- S1: a new `push_refs_confirm` key with sticky-union semantics, not
  `per_tool`.
- S2: scope is (host, repo) across the agent's git grants, with identical
  normalisation (D2).
- S3: dedup and `display` on `/confirmation/check` for all tools; the
  agent message on decision only for `git_push#`.

**Product (Ross, 2026-12-14):**

- R2: the card offers approve once (default button) and "approve this and
  future", scoped to one repo and one pattern set, 90-day default.
- R3: the agent is messaged with the decision and the retry command.
- R1 (the narrow promise: no gated ref moves through skquad's git
  transport without the owner; forge-API merges are F2) is taken as
  recommended.
