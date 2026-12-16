# ADR-0028: Risk Tiers and a Command Allowlist for `exec`

- **Status:** Accepted (Ross, 2026-12-15)
- **Date:** 2026-12-15
- **Deciders:** Ross, the reviewer, Claude Code
- **Implements:** remediation plan item 2.4 ("`exec` is one switch, on or
  off"). Card: S-457.
- **Extends:** [ADR-0012](0012-builtin-platform-tools.md) (built-in tools),
  [ADR-0023](0023-per-agent-builtin-tool-grants.md) (per-agent built-in
  grants), the TG-8 confirmation gate (`docs/tg8-grant-approvals-spec.md`)
  and [ADR-0024](0024-in-pod-tool-call-audit.md) (in-pod tool-call audit).
- **Code references** are to main at 72181abf.

## Context

Today `exec` has two switches and one filter:

- the platform flag (`builtin_tools_config.enabled` for `exec`);
- the agent's built-in grant (ADR-0023, `agent_builtin_grants`), on or off;
- a platform-wide regex **denylist** (`deniedPatterns`, default in
  `agent-runtime/skquad_runtime/builtin_tools.py:37`). The command runs as
  `/bin/sh -c <command>` (`builtin_tools.py:233`), so a denylist is easy to
  step around (`r\m -rf`, variables, `eval`).

Everything else the platform governs uses risk tiers (`docs/tool-gateway.md`
§9): low, medium, high, with owner approval and standing grants for the
risky end. An owner who wants "this agent may run the test suite and `git
status`, and asks me before anything else" has no setting for it.

What `exec` can reach is already bounded by the pod: default-deny egress,
no credentials beyond the gateway credential, workspace jail for the file
tools, optional sandbox runtime class (S-419, plan 2.6). Tiers are about
*what the agent does inside that box* (deleting the workspace, running
arbitrary binaries, pushing through the gateway credential).

## Decision

### D1. A tier on the agent's `exec` grant

Each agent gets `exec` settings, stored in a table of their own
(`agent_exec_settings`, one row per agent; no row means `low` with no
list). Not a column on the grant row: revoking `exec` deletes that row,
and a re-grant must not silently drop the agent back to `low` (the same
reason `agent_system_web_parked` exists). Settings apply only while the
agent holds the `exec` grant.

```json
{ "tier": "low" | "medium" | "high", "allowed_commands": ["git status", "go test *", "npm test"] }
```

| Tier | What runs without asking | Anything else |
|---|---|---|
| `low` (default; today's behaviour) | every command not matching the denylist | — |
| `medium` | commands matching `allowed_commands` | **refused** with a clear tool error |
| `high` | commands matching `allowed_commands` | **owner approval per call** through the TG-8 confirmation gate (Deny / Approve once / Approve this and future) |

- The platform default stays `low`, so nothing changes for existing agents.
- The platform admin can set a **floor** in the `exec` platform policy
  (`minTier`, shipped in PR 1, unset by default): an owner can raise an
  agent's tier but never set it below the floor (the same no-escalation
  rule as ADR-0015).
- Changing an agent's tier or allowlist is an owner action
  (`PUT /agents/:id/exec-settings`, If-Match), audited in the write's
  transaction (`agent_exec_settings.set`, S-86/S-456).

### D2. Matching is on parsed argv, never on the shell string

With an allowlist in force (`medium`, `high`), the runtime:

1. parses the command with POSIX shell-word rules (`shlex.split`);
2. **refuses** any command containing shell control syntax (`;`, `&&`,
   `||`, `|`, `&`, `` ` ``, `$(`, `>`, `<`, newlines) or a variable
   expansion: allowlisted commands run as a single argv;
3. runs the argv **without a shell** (`execve`), so what was matched is what
   runs;
4. matches each `allowed_commands` entry against the argv: without a
   trailing `*`, the argv must equal the entry's words (`go test` matches
   `go test` only); with a trailing `*`, the words before it must be the
   argv's first words, followed by zero or more arguments (`go test *`
   matches `go test` and `go test ./...`). `domain.ExecCommandMatches` in
   the control plane is the reference, and the runtime's matcher is tested
   against the same cases. The first word is resolved on the runtime's
   **own trusted `PATH`** (fixed in the runtime, never taken from the
   agent's environment or the command), passed through `realpath`, and
   compared with the `realpath` of the allowlisted command. An explicit
   path in the command must resolve to the same file (no `./git` or
   `/tmp/git` shadowing).

**Build and test runners run workspace code.** `npm test`, `go test`,
`make`, `cargo`, `pytest`, `mvn` and the like run code from files the agent
can write (package.json scripts, tests, Makefiles), so allowing one lets
the agent run anything it writes first. `medium` with such an entry stops
an agent from running an unlisted command directly, not from writing one
into a test. The API warns for these too, and for `<program> *` (any
arguments: `git -c core.pager=...` runs another program).

**Interpreters defeat the tier.** Allowlisting `python`, `node`, `perl`,
`ruby`, `sh`, `bash` (or anything that runs code from its arguments, such
as `python -c`, `node -e`, `make` with an agent-written Makefile) allows
arbitrary code. The control plane flags such entries when an owner saves
them (a warning in the API answer and the UI, not a refusal), and the
`medium` documentation says so plainly.

`low` keeps `/bin/sh -c` and the denylist, unchanged.

### D3. Approval round trip (`high`)

The runtime asks the control plane through a new agent route,
`POST /api/v1/agents/me/exec/confirmations` with the argv, getting back
`{mode: auto | pending, confirmation_id}`, and polls it like the gateway
does. The control plane stores it in `pending_confirmations` against a
system resource `system-exec` (one row, like `system-web`), tool identity
`exec#<argv0>`, args hash over the full argv. "Approve this and future"
creates a standing grant scoped to `exec#<argv0>` **and the exact argv** by
default. At approval time the owner may widen it to the **command family**:
`argv0` plus the first argument, e.g. `go test *`. The owner chooses this,
never the runtime, and `argv0`-only wildcards (which would approve every
use of `rm`) are not offered.

**Flooding.** A prompt-injected runtime could spam the route. The control
plane caps pending exec confirmations per agent (refused over the cap with
a tool error, audited) and deduplicates identical pending argv.

The owner sees the full command in the Inbox (display column, 2 KiB cap,
S-418 redaction applied).

### D4. Enforcement point and its limit

Enforcement is in the runtime, inside the agent pod, because that is where
`exec` runs. As ADR-0024 says of tool events, the pod holds the process: a
subverted runtime can skip the check. What the platform can verify:

- every `exec` call is reported as a tool event with `argv0`, `denied` and
  the tier (ADR-0024); a `high`-tier agent's run that executes a command
  with no matching confirmation is visible after the fact;
- the pod boundary (egress, credentials, sandbox runtime class) does not
  depend on the runtime's honesty.

Tiers reduce what a *prompt-injected but honest* runtime does; they do not
contain a compromised pod. That is the job of 2.6 (sandbox runtime class)
and the network policy.

### D5. The owner answers in the Inbox or in the chat (Ross, 2026-12-15)

A `high`-tier approval request reaches the owner in two places:

- the **Inbox**, as today for every TG-8 confirmation;
- the **chat** with the agent, as an options card under the agent's
  message (Deny / Approve once / Approve this and future), when the
  request comes from a chat run.

Both show the **same** pending confirmation (one row, one id), so the first
answer wins and the store refuses a second one (the existing
pending-only state move, S-456). Once it is answered:

- the place where the owner did **not** answer stops showing the options
  and shows the outcome instead, e.g. "Approved", "Approved, and future
  calls like it" or "Denied", with who answered and when;
- the place where the owner answered shows the same outcome.

The chat is the agent's single thread, so the chat key is the `agent_id`
already on every `pending_confirmations` row: the chat view loads that
agent's pending and answered confirmations created after the thread's
reset point (`agents.chat_reset_at`), and shows each card at the end of the
thread. No new column. (The runtime sends no run or conversation id with a
confirmation today; a `chat_run_id` column can be added later if a card
must sit under the exact message that caused it.) Confirmations raised
while the agent works on a task also show in the chat; the Inbox stays the
full list. D5 applies to every TG-8 confirmation, not only `exec`, and is
built for `exec` first. The pending-confirmation cap (D3) counts once per
confirmation, whichever place shows it. A
confirmation that expires shows "Expired" in both places. Approving in the
chat uses the same API, RBAC and audit as the Inbox; only the place differs.

### D6. `process` follows `exec`

`process` (S-280) only manages sessions `exec` started, so it needs no tier
of its own. `exec` with `background: true` goes through the same checks.

## Consequences

- Migrations (`agent_exec_settings`, `system-exec` resource), CP API and
  web form changes, a runtime change. Rough split: PR 1 CP storage/API +
  docs; PR 2 runtime enforcement (`medium`); PR 3 confirmation round trip
  (`high`); PR 4 web (grant form, and the approval card in the Inbox and the chat, D5); PR 5 security drill.
- Old runtimes ignore the settings and keep `low` behaviour; the control
  plane must not present a `medium`/`high` agent as protected until its
  runtime reports the tier in tool events (same skew rule as S-387).
- `medium` breaks agents whose work needs pipes or redirection. That is the
  point; owners choose it per agent.

## Drill (PR 5)

`scripts/security-drills/exec_tiers_drill.sh` runs on one machine like the
ADR-0024 drill: a throwaway Postgres container, the control plane and the
agent runtime built from the tree, and a scripted model stub. Run it with
`SRC=<tree>`; it needs PR 1 to 3, and scenario 5 needs a control plane
that accepts `approvalWaitSeconds`. Exit 0 means every check passed.

1. `medium`: a listed command runs; an unlisted one, a `;` chain, `$(…)`,
   a `PATH=` prefix, a workspace script named like the listed program and
   a symlink of that name to another program are all refused, none of
   them ran, and every call event carries `tier: medium`.
2. `high`, approve once: the owner sees the exact argv waiting and
   nothing runs before the answer. Approve once runs it once. The same
   command asks again; denied with a reason, it does not run, and the
   model sees the reason. Call events carry `approval: once` and `denied`.
3. `high`, standing family: approving `ls -a <path>` for the family
   stores an `exec*ls -a *` grant. Another `ls -a` path runs without
   asking (`approval: standing`); `ls -l` still asks.
4. Forged calls with the agent credential: consuming an approval with
   another argv (`args_hash_mismatch`), another agent consuming it (404),
   reusing a consumed approval (`denied_replayed`), consuming after the
   tier dropped to `medium` (`exec_tier_changed`), asking at `medium`
   (409), an argv with a bidi control (400), the 11th waiting command
   (429; asking again for one already waiting reuses it) and a grant
   request for `system-exec` (409) are all refused, and nothing ran.
5. Nobody answers: with `approvalWaitSeconds: 4` the call ends refused
   with "waiting for the owner's approval … nothing ran" within seconds.

First run, 2026-12-16: 42 checks passed. Preparing it found that the
control plane refused `approvalWaitSeconds` and that saving the exec page
dropped `minTier` (fixed in #602).

On the k3s test cluster, 2026-12-16, release 0.2.653 (a throwaway squad
with one agent on a small model):

- Every directory on the agent container's `PATH` is `root:root 755`, and
  the agent user (uid 65532) cannot write to `/bin` or `/usr/local/bin`
  even on a writable root filesystem (checked on the agent image).
- At `medium` with `ls`, `wc` and `echo` listed, `ls / | wc -l` from the
  chat is refused with the "no shell" text, and nothing runs.
- At `high` with only `ls` listed, `uname -a` asks for approval. The
  agent's chat list and the Inbox lookup by message show the same
  request. Approving it once from the chat's API shows up in the Inbox
  lookup as `approved_once` with who and when. A second answer gets 409
  (the card reloads), and the command runs with `approval: once`.
- Asking again asks again (once is not remembered). A denial with a
  reason reaches the agent as "the owner denied this command: <reason>;
  nothing ran".
- A repeat poll of the chat list with its ETag gets 304 through the web
  proxy.

## Review (reviewer, 2026-12-15)

Design approved in principle. Answers to the open questions:

1. **Keep `medium`.** It is the tier most agents will use (a CI-like agent
   with a fixed toolbox); `high` needs the owner online.
2. **Ship `minTier` now**, unset by default.
3. **Exact argv by default**, plus the owner-chosen command family (D3).

Amendments folded in above: interpreter warning (D2), trusted `PATH` and
`realpath` (D2), pending-confirmation cap and dedup (D3).

Ross accepted the ADR on 2026-12-15 and added D5 (answering in the chat
as well as the Inbox). The reviewer reviewed D5 the same day: the chat key is
`agent_id` with the `chat_reset_at` boundary (no new column), D5 covers all
TG-8 confirmations (`exec` first), task-originated confirmations show in the
chat too, and first-answer-wins needs nothing new (the S-456 pending-only
state move enforces it). Folded in above.

## Implementation notes

**PR 3a (control plane, S-457).** The D3 round trip as built, with the
reviewer's design review of 2026-12-15:

- Migration 0090 adds the `exec` resource type, the `system-exec` row
  (`736b7175-6164-4000-8000-000000000003`) and
  `pending_confirmations.exec_argv` (the argv the owner approves).
- `POST /agents/me/exec/confirmations {argv, program}` (agents holding the
  `exec` built-in) answers, in order: `auto` (a live standing grant covers
  the argv), `approved` (an unconsumed `approved_once` row for the same
  argv inside its 15-minute TTL, so an agent that stopped waiting uses the
  answer), or `pending` (created or reused, the owner notified once). It
  refuses an effective tier other than `high` (409), a squad with no owner
  that can be loaded (409), and an 11th pending ask (429, audited; an ask
  matching a pending row is reused, not counted).
- `POST /agents/me/exec/confirmations/{id}/consume {argv}` releases the
  agent's own row only (another agent's is 404). An approval is used only
  while the effective tier is still `high` (`exec_tier_changed`, the
  approval stays unclaimed).
- The decider is the owner of the agent's squad, read at decision time;
  `platform_admin` does not decide or revoke (the same owner-only rule as
  `exec-settings`). If the squad's owner changes, a pending row stays in
  the old owner's list, that owner is refused, and the row expires.
- Argv and program are checked before anything is stored: printable
  Unicode only (no control, format, bidi or line-separator characters),
  at most 64 words of 1 KiB and 4 KiB in all; the program is an absolute
  path of at most 1 KiB. The owner sees `Run: <shell-quoted argv>` and
  `Program: <resolved path>`.
- Standing grants keep their scope in the tool string:
  `exec=<shell-quoted argv>` (exact, the default) or
  `exec*<argv0> <arg1> *` (family, chosen by the owner with
  `approve-standing {"scope":"family"}`; not offered for a one-word argv).
  Encoding, matching and display share `domain/exec_confirm.go`.
- The gateway's internal check and consume refuse `system-exec` rows, and
  grant requests and direct grants on it are refused
  (`system_exec_not_grantable`; `exec` is not a grantable type).

**PR 3b (runtime, S-457).** `skquad_runtime/exec_approval.py`. At `high`
an unlisted command must still be plain words with a resolvable program;
the denylist runs first, so the owner is never asked about a command the
policy refuses. The runtime asks, then polls consume every 3 s for up to
`approvalWaitSeconds` (exec policy, default 300). No answer in time:
nothing runs, and the tool error names the confirmation so the agent can
run the same command later. Asks for one argv are serialised in the
runtime; a single-use approval another call consumed sends the call back
to ask again (bounded). The program is resolved again right before the
approved argv runs and must be the path the owner saw; for a path the
agent can write, the owner approves the path, not its contents. The wait
is outside `timeoutSeconds`. Call events carry `approval`.

**PR 4b-1 (control plane, S-457).** D5's data, to the design review:
migration 0091 adds `decided_by` (FK users, `ON DELETE SET NULL`) and
`decided_at` to `pending_confirmations`, written by approve-once,
approve-standing (inside the S-456 transaction) and deny; reads use
`COALESCE(decided_at, approved_at)`. An index on `(agent_id, created_at
DESC)` serves `GET /agents/{id}/confirmations`, the chat's list: the newest
50 after `chat_reset_at`, returned oldest first, with `can_decide` per row
(the exec answer is worked out once per request). Readers who cannot
decide get state, tool and outcome without the command text. The ETag
hashes the caller and the body they get, so a 304 never hands one reader
another's buttons. The web proxy forwards the response `ETag` but not a
browser `If-None-Match`; PR 4b-2 adds it to the proxy's request
allowlist. Exec decisions reach the runtime only by consume polling;
`notifyConfirmationAgent` stays git-push only.

**PR 4b-2 (web, S-457).** The chat shows each approval request where the
agent asked (before the first message created after it), with Deny /
Approve / Approve This and Future for whoever may answer, and the
outcome for everyone else. It polls every 3 s while one waits and
every 10 s otherwise, sending the last ETag (the body's etag when a
proxy drops the header); a 404 hides the cards. The Inbox card loads its
confirmation by `inbox_message_id` in any state, so an answer given in
the chat shows there as the outcome with who and when; a 409 from a race
reloads either card and shows the answer that won. Approve This and
Future on a command picks "Only this exact command" or "Any `<program>
<first argument> …` command"; a one-word command gets no family. The
proxy forwards `If-None-Match`. The chat card sits before the next
message by time, not under the exact message that caused it (no
`chat_run_id` yet).

After the first browser test (S-457): a reader who cannot decide is told
who can (`approver`, `approver_name` on the chat list: the squad owner
for a command, the resource owner or a platform admin otherwise), and
every exec text the model sees says "the squad owner" instead of "the
owner", which a model had read as "the platform owner".

After the 0.2.658 live check (S-457): the runtime's timeout text no
longer promises that a late denial is reported. A denial given after the
runtime stopped waiting closes that request only; asking again for the
same argv creates a new request, because the agent may need the command
for a different reason and the squad owner decides each ask. A late
approval is still used once inside its 15-minute TTL: it covers that
exact argv, which does the same thing whatever the reason. The wait
stays bounded (`approvalWaitSeconds`, default 300, at most 3600): a
waiting call holds the agent's turn, a restart ends it anyway, and a
command run hours after the conversation moved on would surprise the
squad owner.
