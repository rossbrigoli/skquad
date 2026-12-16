# skquad — Web App & UX Design

> **Status:** v1-era design document. The IA described below (Admin/Providers
> main-menu sections, squad-centric sidebar) reflects the **retired v1 app**.
> As of 2026-09-26 the only UI is the v2 app in `web/` — see
> [`UI-V2-PLAN.md`](archive/UI-V2-PLAN.md) and
> [`UI-REDESIGN-PROPOSAL.md`](archive/UI-REDESIGN-PROPOSAL.md) for the current IA
> (Dashboard · Inbox · Squads · Agents · Cost Management · Audit trail
> (admins) · Settings · About, slim breadcrumb top bar). Since S-397 the menu
> is flat: Squads opens the squad cards and Agents opens the Agents directory
> (every visible agent, grouped by squad, with search and status and squad
> filters). Since S-426 the Squads page has the same filter bar: a search
> box (name, mission or owner), an All / Active / Idle / Error toggle with
> counts (Error if any agent errored, Active if any is running, else Idle)
> and an owner picker. Both use one card grid (348 px columns, as many per row as fit),
> and the dashboard, squad Overview and Agents directory share one agent card.
> Platform-admin surfaces live under **Settings** (AI Models / Resources /
> Users / Permissions / Organization / Templates / Platform / Diagnostics /
> Notifications); see §4.9 for the current shape.
>
> The dashboard (S-399) opens with four cards: Users (admins only), Squads,
> Agents (with running and in-error counts) and Cost over a date range
> (presets: this month, which is the default, last month, last 30 days, year
> to date, or a custom range; the whole platform for admins). Since S-426
> the same range drives the Daily usage chart (its axis is the range,
> clipped to today) and the cost on each agent card. Daily usage
> lists every squad or agent in scope: series with no usage in the window are
> named under the chart, and past eight series the smallest fold into
> "Other". Chart colours are the `--series-1..8` tokens, a palette checked for
> colour-vision deficiency, muted in dark mode. Squad headings show the agent
> count; the Resources section is gone (Settings → Resources lists them).
>
> Cost management (S-400) shows money to 2 decimals. The daily cost chart
> lists every squad, agent, model or provider beside it, idle ones included.
> For platform admins, Resource usage is a heatmap of calls per agent (rows)
> and resource (columns), both with full names and resource types spelled
> out. A ranked table follows: calls, agents, billing and cost. Since S-426
> both follow the page's date range (`/metering/resources?since=&until=`). The Budget
> tab has `$` amount fields, a user table with each user's spend against their
> budget, and one Save for the whole tab: platform limits are written first,
> then user budgets.
>
> The web app is a **SPA** (React / Next.js) — the primary interface for users.
> It is optimised for **simplicity**: the onboarding path is a few clicks, and
> the **Kanban board** is the centre of daily use.
>
> First-pass workflows are implemented; richer browser UX remains in progress.
> See [`implementation-status.md`](implementation-status.md).

---

## 1. UX Principles

- **Minutes to first agent** — the onboarding flow is the north star; keep it
  to a handful of clicks.
- **Board-first** — the Kanban board is the primary surface; everything else
  supports it.
- **Role-aware** — the UI adapts to the user's role (platform admin vs. user)
  and ownership (owner vs. granted).
- **Visible progress** — users can always see what each agent is doing and the
  squad's overall state.
- **Safe by default** — destructive actions (delete squad/agent, revoke grants)
  are confirmed and audited.

---

## 2. Onboarding — the "Minutes" Flow

```
1. Login (OIDC)
2. "Create a squad" → name + mission + LLM provider and model
3. "Add an agent" → name + role (inherits the squad's LLM; pick one of its models)
   → one-click "Create agent identity"
4. Done → the squad board is ready
```

- Each step is a single screen with sensible defaults.
- The **LLM is chosen once, when the squad is created**, from the predefined
  providers a platform admin has registered (no key entry). The first active
  provider is preselected, so the common path needs no extra clicks.
- A **progress indicator** shows how close the user is to "done."
- After onboarding, the user lands on the **squad board**.

---

## 3. Layout & Navigation

```
┌──────────────────────────────────────────────────────────────┐
│ [sq] skquad   [Open tasks · N] [Mode · Dev] [API ●]     [👤] │
├──────────┬───────────────────────────────────────────────────┤
│ Inbox    │  Squad: <name>                                    │
│ Squads   │  [Overview] [Agents] [Tasks] [Access Grants]      │
│ Resources│  ┌──────────────────────────────────────────────┐ │
│  · Skills│  │ TODO │ IN-PROGRESS │ IN-REVIEW │ DONE │ BLOCK │ │
│  · Tools │  │ ┌───┐│  ┌───┐      │           │      │       │ │
│  · APIs  │  │ └───┘│  └───┘      │           │      │       │ │
│  · KBs   │  └──────────────────────────────────────────────┘ │
│ Admin*   │                                                   │
│ Providers*│                                                  │
└──────────┴───────────────────────────────────────────────────┘
```

- **Top navbar:** brand + title on the left; status pills (open tasks in the
  selected squad, auth mode, API connectivity) and the user profile avatar on
  the right. The avatar opens a dropdown with name, email, role, and the API
  token form.
- **Sidebar (main menu):** Inbox, Squads, Resources (with one subsection per
  resource type: Skills, Tools, APIs, Knowledge Bases, Project Workspaces),
  Providers, and Admin. Providers and Admin are shown only to `platform_admin`
  users; dev mode auto-promotes the dev principal to `platform_admin`, so they
  are visible in DEV deployments. The API routes behind Resources remain
  `/registry/*`.
- **Squad-centric IA:** Agents and Tasks are not top-level menu items. They are
  tabs inside the selected squad's detail view (Overview / Agents / Tasks /
  Access Grants), so agents are always created inside a squad and there are no
  orphaned agents.
- **LLMs belong to squads:** LLM providers are not a Resources subsection. A
  squad picks its LLM when it is created, and its agents inherit it.
- **Create actions open dialogs:** each list has a **+ New …** (or **+
  Register …**) button in its header, and the form opens in a modal dialog
  rather than sitting permanently beside the list, which gives lists and the
  task board the full width. A dialog closes only when the save succeeds; on
  an error it stays open with the message inside it and the user's input
  intact. Escape, Cancel and the close button dismiss it, a click on the
  backdrop does not, and drafts survive being dismissed. Below tablet width the
  dialog becomes a bottom sheet. Editing in place (squad settings) and the
  agent chat composer stay inline. Deleting a squad, agent or task asks for
  confirmation in the same kind of dialog, with a red confirm button, rather
  than the browser's pop-up.
- **Theme (UI v3, S-396):** one token set in `web/src/app/globals.css`
  drives both themes.
  - **Dark** follows skquad.ai: navy-slate surfaces, signal orange `#fb3a14`.
    Primary buttons use `#d9310e`, so white text passes WCAG AA.
  - **Light** is black and white. Primary buttons are black. Orange
    (`--accent`) marks only the brand, the active menu item, the selected tab
    and focus.
  - **Roles:** `--primary` fills buttons. `--selected` is the neutral fill for
    selected segments and menu items. Status colours are never orange.
  - **Type:** Geist and Geist Mono, vendored as woff2 under `web/src/app/fonts`
    (SIL OFL 1.1). Mono is for numbers, code and paths only.
  - **Radius:** `--radius-sm` 2 px (chips), `--radius-md` 4 px (controls),
    `--radius-lg` 6 px (cards, panels), `--radius-xl` 8 px (dialogs,
    popovers). `--radius-round` is only for dots, avatars and toggle tracks.
  - **Controls:** 32 px tall (28 px small). Selects stay native but draw the
    same chevron. A destructive button is outlined with red text; only the
    confirm step in a dialog is filled red.
  - **Design reference:** the UI v3 design canvas is linked from cards S-396
    to S-403.

---

## 4. Key Screens

### 4.1 Squad Board (primary)
- **Columns:** TODO, IN-PROGRESS, IN-REVIEW, DONE, BLOCKED.
- **Cards:** task title, assignee agent, status, age.
- **Interactions:** create task, drag between columns, assign to an agent, open
  task detail.
- **Task detail:** description, metadata, activity (who moved it when), assignee,
  (for agent-created tasks) the creating agent.
- **Live updates:** columns update as agents work (via polling or WebSocket).

Current implementation: users can create tasks, move them between statuses,
assign/reassign agents, and delete tasks. Rich task detail, activity, drag and
drop, and live updates remain follow-up work.

### 4.2 Agent Panel
- **List of agents** in the squad (name, role, state: idle/busy).
- **Agent detail:**
  - Role, and the **model** it uses — always one served by the squad's LLM
    provider.
  - **Identity** — status, "Create identity" / "Rotate" (owner).
  - **Permissions** — which resources the agent may use (grant/revoke). LLM
    access is not granted here: it comes from the squad's LLM.
  - **Browser** (S-375, per-agent browser mode only) — the agent's dedicated
    browser pod: Online, Starting, Asleep (scaled to zero with the agent) or
    Error, with a fixed reason such as "browser pod limit reached". Hidden
    when the agent has no browser grant or the platform does not run
    per-agent browser pods. See `docs/browser-per-agent.md`.
- **Chat** — open a 1:1 chat with the agent.

UI v3 layout (S-398):

- **Header:** initials, name, status, "role · squad", a Browser pill and a
  "Working on T-n" link. No metric tiles and no month-to-date spend (cost
  lives in Cost management).
- **Tabs:** Chat, Routines (scheduled jobs), Workspace, Memory, Settings.
- **Chat** takes the rest of the viewport. The composer is one box: a thin
  context bar (last turn's tokens against the bound model's window, amber
  above 75 %, red above 90 %), then attach, model name, thinking level and
  Send. While a reply is in progress (the turn is pending, or a reply is
  still streaming in), a word picked at random for the turn ("Pondering…")
  shows at the end of the thread, below any streamed text, and beside the
  thinking level with a spinner, until the turn's final reply. A sub-agent thread opens to the right of the chat; a drag handle
  resizes it (panel ≥ 320 px, chat ≥ 380 px, width remembered per browser).
  Task markers keep a Details button after the task is done.
  **Approval requests** (ADR-0028 D5, S-457) sit in the thread where the
  agent asked: "<agent> asks to run a command" (or push to a repository,
  or use a resource), what it would run, and Deny (with a reason) /
  Approve / Approve This and Future for whoever may answer. Approve This
  and Future on a command also picks "Only this exact command" or "Any
  `git push …` command" (no family for a one-word command). The same
  question is in the owner's Inbox; whichever is answered first wins, and
  the other shows the answer, who gave it and when. Answering a card the
  other place already answered reloads it with the winning answer. Other
  readers see what was asked and the outcome, not the command text, and
  who can answer ("Only Ross, the squad owner, can approve this.").
  Polled every 3 s while one waits, else every 10 s, with the last ETag
  (304 when nothing changed); hidden on a control plane without the route.
- **Routines** (S-442): one card per scheduled job with its name (the
  title, else the first line of the instructions), the schedule in words
  where it can ("Weekdays at 09:00", "Every 6 hours", "Once, <time>") with
  the cron expression and time zone beside it, an Active / Paused / Done /
  Missed / Stopped chip, next and last run, and who set it up. Edit, an
  Enabled switch (pause/resume) and Delete sit on each card (S-460). "New routine" opens one dialog for create and
  edit: name, instructions, and when it runs (Repeat every N minutes, hours
  or days; On a schedule, a cron expression with presets and a time zone;
  or Once, at a local date and time), with a "Runs:" preview. An edit sends
  only the changed fields and never pauses or resumes. Refusals are worded
  per error code (routines switched off, too many active routines, schedule
  not accepted).
  S-460: while a platform admin has scheduling (the cron built-in) switched
  off, nothing runs: a notice says so, enabled routines show "On hold" with
  "When scheduling is back on" as next run, New routine is disabled and a
  routine cannot be switched on (switching off still works). The scheduler
  skips due runs meanwhile, so turning scheduling back on resumes exactly
  the enabled routines at their next time, with no burst of late runs; a
  one-off whose time passed shows "Missed" and needs a new time.
- **Settings:** a section index (General, Model, Workspace, Agent prompt,
  Tools and access, Messages and activity, Danger zone) beside framed
  sections. General, Model, Workspace and the prompt save together through
  one save bar, which pins to the bottom of the view only while there are
  unsaved changes; tools, grants and identity act immediately. The message
  queue and recent activity are collapsibles under Messages and activity.
  **Command access** (ADR-0028, S-457; the squad owner changes it, under Built-in
  tools) sets how the exec tool runs commands: a Low / Medium / High
  switch with one line on what the chosen tier does, and the allowed
  commands, one per line (`go test *` allows further arguments). Tiers
  below the platform minimum are shown but cannot be picked, with a note
  on the minimum. Save sends the whole settings with the version last
  read; if someone saved in between, the latest version loads, the edits
  stay, and the owner saves again. The control plane's warnings (an empty
  list at Medium or High, interpreters and build tools that run any code)
  show in plain words under the form. A note says when the agent does not
  hold the exec tool. Hidden on a control plane without `/exec-settings`.
  A platform admin who does not own the squad sees Built-in tools,
  Command access, Resources and Effective tools read-only ("Read-only:
  only the squad owner can change this."): no switches, Save, Grant
  access, Edit or Revoke.
- **Memory:** a summary by source (tasks, chats, imported), search, a
  source filter, Add memories (squad owner only), and one card per memory.
  There are no review states in the UI. Delete (owner or platform admin)
  asks for a confirm that quotes the memory; the agent forgets it at once,
  and the audit log keeps the text, who deleted it and when (S-447).
  **Tidy up memory** (S-461, owner or platform admin, shown only when the
  memory list says `compaction_supported` and there are at least two
  memories) is a card under the summary. It has four states:
  - Idle: "Tidy up" asks first, because the tidy-up runs as a task with
    the agent's model.
  - Planning: the card checks back every 5 s, links the task, and offers
    Stop.
  - Ready: it shows the proposal and the token estimate, with Review and
    Discard. Review lists each change (remove, or merge with the new text
    and the memories it replaces) with a checkbox. A change whose memories
    changed since the plan was made cannot be ticked. Apply sends the
    unticked ones as `skip`, and the note reports what was removed, added
    and skipped.
  - Failed or expired: the card shows why for a day, with Try again and
    Dismiss.

  Merged entries show as "From a tidy-up", with a Tidied filter.
- **No raw ids:** a model the viewer cannot see is named from the admin
  model lookup or the agent's model name; prompt revisions show the saver's
  name (`saved_by_display`), not a user id or content hash.

Current implementation: users can create agents (choosing a model from the
squad's LLM provider), create/rotate their identities, select an agent, view
queued chat history, enqueue consult messages, and manage the selected agent's
resource permissions. An agent that is not on the squad's LLM — one created
before squads had an LLM, or after the squad's LLM changed, or one left with a
grant for another provider — shows an **Apply squad LLM** action. Apply grants
the squad's provider first, then switches the agent's provider and model, and
removes other provider grants last, so an interrupted Apply never leaves the
agent pointing at a provider it has no grant for; running it again finishes
the job. Per-agent metering panels remain follow-up work.

### 4.3 Chat (secondary)
- A 1:1 conversation with an agent (ad-hoc questions / steering).
- Distinct from tasks — does not reset the task context.
- Available to the owner + granted users.

### 4.4 Squad Settings
- **Mission** — what the squad is for.
- **LLM** — the provider and default model the squad's agents use. Chosen at
  creation and changeable later from the squad's Overview tab, where it can
  also be cleared ("No LLM provider"); a squad without an LLM cannot add agents
  until one is chosen again. A change applies
  to agents added afterwards; existing agents move over with **Apply squad
  LLM**, and an agent that already has an identity needs it rotated before the
  LLM gateway serves the new provider.
- **Operating model** — the role of each agent + how they collaborate (editable
  structured form).
- **Access grants** — grant/revoke other users (or other squads' agents) access
  to talk to the squad's agents.

Current implementation: mission and LLM are editable on the Overview tab. The
squad's LLM is stored in its `operating_model` as `llm.provider_id` and
`llm.model` until the control plane has a first-class field for it.

### 4.5 Metering
- **Per squad** — aggregate tokens + cost over time (charts).
- **Per agent** — tokens + cost.
- **Per provider/model** — breakdown.
- **Platform-wide** (admin) — across all squads.
- Cost shown only where the provider has pricing configured.

### 4.6 Resources (platform admin)
- **Subsections** by resource type: Skills, Tools, APIs, Knowledge Bases,
  Project Workspaces (sidebar sub-navigation). LLM providers are not listed
  here — see 4.8.
- **Register** a resource (definition + credential ref).
- **Deprecate** a resource.

Current implementation: platform admins can register and deprecate resources,
other users see a read-only catalog, and squad owners can grant/revoke selected
resources to the selected agent.

**Tools sub-tab (S-204):** the Tools tab is a unified surface — built-in
platform tools (exec, web_fetch, web_search, send_message) are listed
alongside registered tools because they are just tools the platform ships
pre-installed. There is no separate "Built-in Tools" screen. The page renders
a compact responsive grid of square tiles (logo — Skquad logo for built-ins,
placeholder glyph otherwise — plus name and short description) instead of
the old vertical list rows, and carries a search box that filters tiles by
tool name or description. Clicking a tile opens the tool's configuration
page (`/settings/resources/tools/{toolId}`) where its parameters are
edited. The exec page also sets the platform's **Minimum command access**
(None, Low, Medium or High; agents below it run at it) and the **Approval
wait** for High agents (0 to 3600 seconds, empty = 300) (ADR-0028). Built-in tools carry a "Built-in" badge and **cannot be deleted**;
registered tools keep the install/delete flow.

**Real routes (S-204 follow-up):** the Resources surface lives on real
routes so every breadcrumb level resolves — `/settings/resources` is a
category index (Skills, Tools, APIs, Knowledge bases, Project
workspaces), `/settings/resources/tools` is the canonical tile-grid
page, and `/settings/resources/tools/{toolId}` is the tool configuration
page with a "← Back to Tools" link. The other categories render the
classic registry list at `/settings/resources/{type}`; unknown types
404. The Settings "Resources" tab navigates to the index instead of
rendering an in-page panel (deep links and breadcrumbs work everywhere).

**One page (UI v3, S-401):** `/settings/resources` shows every type on one
page, replacing the category cards. The order is Tools, APIs, MCP servers,
Git repos, SSH hosts, Knowledge bases, Skills, Project workspaces.
- A sticky in-page index lists each type with its count, under a filter box
  that narrows every section by name, detail and summary.
- Each section has a heading, a one-line hint, and an Add button that opens the
  type's own form: REST, git or ssh, or the generic registry form.
- Rows are tables: name, one detail column (Base URL for APIs, Repositories
  for git, Hosts for ssh, Upstream for MCP, Description otherwise),
  "Granted to" (agent count from `?include=grants`), Billing (APIs only:
  "Not metered", "Free" or a per-call price), a status dot, and Edit and
  Delete for admins.
- Types with no entries are collected at the end as compact rows: the
  name, "None yet." plus the hint, and an Add button.
- Tools merges built-in and registered tools: name (a Configure link to
  `/settings/resources/tools/{toolId}`), what it does, granted to, and
  state. The list folds to six rows behind "Show all N tools".
- MCP servers have no Add (they are registered through the API). They show
  how many tools await review and link to the approval page.
- The old per-type URLs (`/settings/resources/{type}`) redirect to that
  type's section anchor (`#res-{type}`). `/settings/resources/tools` (the
  tile grid) and the MCP detail pages remain.
- Members see the same page read-only.

### 4.7 Audit (admin / owner)
- Queryable log: filter by actor, squad, action, time range.
- Shows who did what (user + agent actions).

Current implementation (UI v3, S-402; S-426): **Audit trail** is one page,
the audit log. The Resource metering tab was removed in S-426: Cost
management → Resource usage shows the same calls and cost for the chosen
date range.

- **Audit log:**
  - **Filter row:** a search box, Squad, Agent and Resource pickers, an All / Allowed / Denied / Pending toggle, and a time preset (Last hour, 24 hours (default), 7 days, 30 days, All time).
  - **Summary line:** the number of events loaded ("100+" when more exist), a removable chip per active filter, and Clear filters.
  - **Table columns:**
    - Timestamp: date over time with the zone.
    - Who: name over "agent · squad" or the user's role. System rows recorded for an agent show that agent.
    - What happened: a plain-language sentence, with names in medium weight and tools in mono.
    - On: the resource name over its kind.
    - Decision: "Allowed · standing grant", "Denied · by owner", "Awaiting owner", or "—" for a plain change.
  - **Deleted entities:** shown as "A deleted agent" (etc.) with a copy-ID action. No ids are printed.
  - **Detail drawer:** a row opens it on the right (Escape closes it), with the sentence, names, decision code, risk tier, action and the raw metadata behind a disclosure.
  - **Load older events:** fetches the next page by cursor and appends it.
  - **Data:** filtering and paging run on the control plane (`GET /audit?paged=1`, `GET /squads/{id}/audit?paged=1`). Against an older control plane, the page filters the latest 100 events in the browser and says so.
  - **Scope:** squad owners pick one of their squads first.

### 4.8 Providers (platform admin)
- **LLM providers** — register and deprecate the providers squads choose from:
  endpoint, models, and per-token pricing. Providers are not grantable
  resources: a squad picks one at creation and its agents inherit it, so
  provider management lives in its own main-menu section rather than under
  Resources or Admin.

Current implementation: platform admins register and deprecate LLM providers
here (`ProvidersSection`).

### 4.9 Settings (platform admin)

Current implementation (v2 app): the admin **Settings** page carries the
platform-admin surfaces as tabs:

- **AI Models** — LLM providers and their models (register, deprecate,
  pricing on models). UI v3 (S-401) lays it out as:
  - **Top row:** the model landscape card beside the provider cards.
  - **Model landscape:** one dot per active model. Output price per 1M runs
    across and context window up, both on log scales. Dot area is the
    number of agents bound to the model, and colour is the provider. Free
    models sit in a column left of the plot. Models without a context
    window or an output price are listed as "Not plotted". Hover or focus a
    dot for the details.
  - **Provider cards:** colour swatch, name, health badge with latency, API
    family and host, a summary ("3 models · 6 agents"), and Recheck, Edit,
    Deprecate and Delete. Health is the S-180 connection probe
    (`POST /registry/ai-providers/test` with `provider_id`: the provider's
    model list with its stored key, no tokens spent). It runs once per
    active provider when the tab opens, and again on Recheck. Saving an
    Edit that changes the key, base URL or kind updates the provider's
    models in the gateway at once (S-430). A notice says how many models
    now use the new settings, and names any that still use the old ones
    or are not set up, pointing to "Reconcile gateway models" under
    Platform. A model registered before S-437 whose gateway entry cannot
    be told apart from another one of the same name is named as not
    changed, pointing to the same reconcile, which gives it an entry of
    its own.
  - **Deprecating a model** also removes it from the gateway (S-437). The
    notice after Deprecate warns only when the model's gateway entry
    had to be left in place, with the reason and what will remove it.
    The Platform tab's "Reconcile gateway models" says that it also
    removes gateway entries left behind, and its result lists them.
  - **Models card:** one sub-header and table per provider (orphans under
    "Unassigned"): model, context window bar, "Price per 1M · in / out",
    supports ("Tools · Vision" or "Text only"), and "Used by" (agent names,
    fallback bindings marked). The data comes from
    `GET /ai-models?include=usage`.
  - Members see the provider cards read-only, with no probe.
- **Resources** — the registry (skills, tools, APIs, knowledge bases,
  project workspaces).
- **Users** (was Access; old `?tab=access` links still open it) —
  every user appears after their first
  OIDC sign-in. Per user: **Make admin / Demote** (explicit confirm
  dialog, `(you)` marker, server-side last-admin guard surfaced as a
  readable message; changes audited as `user.role_changed`) and
  **Manage models** (per-user AI model grants; removals in use by running
  agents require an explicit force retry).

- **Permissions** (S-426; replaces the Grant requests and Standing grants
  tabs, whose old links open it; members see it too) — three counters
  (waiting for you, active standing grants, expiring within 14 days), then
  **Access requests**: the owner and admin queues merged, newest first, with
  Waiting / Decided / All, Approve or Co-sign, Deny with an optional reason,
  and an expandable row with the checks and the requested scope. Then
  **Standing grants**: agent, resource and tool, expiry, who granted it and
  status, with Active / Ended / All and Revoke behind a confirm dialog.
  "Request access" and "New standing grant" open dialogs.
- **Organization** (was Prompt) — the platform prompt; more organization
  settings will land here.
- **Templates** (was Prompt templates).
- **Diagnostics** (S-426; was Dead letters) — undelivered messages between
  agents. Counters (undelivered, last 24 hours, agents affected, top cause),
  a cause breakdown that filters the list (each cause, such as "Provider
  rejected the API key", carries a hint), filters by text, squad, agent,
  message type and age, and a table with names, a plain cause over the raw
  reason (expandable), tries, and Replay / Delete singly or in bulk. With
  nothing undelivered it says so.
- **Notifications** — the per-user bell alerts, grouped as Tasks, Agents and
  Budgets, one switch per alert, saved through the shared save bar.

Activate/deactivate of users is **not implemented**; role is the only
per-user control. Platform config (OIDC, idle timeout) is operator-level
(Helm values / env), not an in-app screen.

---

## 5. Role-Aware Views

| Screen | platform_admin | squad owner | granted user |
|--------|:--------------:|:-----------:|:------------:|
| Squad board | ✅ | ✅ (own) | ✅ (`read` grant) |
| Agent panel (identity/permissions) | ✅ | ✅ (own) | — |
| Squad settings (mission/LLM/operating model) | ✅ | ✅ (own) | — |
| Access grants | ✅ | ✅ (own) | — |
| Chat with agent | ✅ | ✅ (own) | ✅ (`talk` grant) |
| Metering (squad) | ✅ | ✅ (own) | — |
| Resources | ✅ | read-only | read-only |
| LLM providers | ✅ | choose for own squads | — |
| Audit | ✅ (all) | ✅ (own) | — |
| User management | ✅ | — | — |

---

## 6. Real-Time Updates

- **Board updates** as agents move tasks — via **WebSocket** (preferred) or
  short **polling** (fallback).
- **Agent state** (idle/busy) updates live.
- **Chat** messages stream in real time.
- The backend exposes a subscription endpoint (or SSE) for live updates.

---

## 7. Accessibility & Polish

- Keyboard navigation for the board (create/assign/move tasks).
- Clear empty states ("No tasks yet — create one").
- Confirmation dialogs for destructive actions.
- Loading + error states for all async operations.
- Responsive layout (desktop-first; usable on tablet).

---

## 8. Tech Notes

- **Framework:** React / Next.js (TypeScript).
- **State:** client state (e.g. TanStack Query for server state + a store for UI).
- **Board:** a Kanban component (e.g. dnd-kit for drag-and-drop).
- **Auth:** OIDC redirect flow; store the JWT securely; attach to API calls.
- **Real-time:** WebSocket / SSE client for board + chat updates.
- **Charts:** a charting lib (e.g. Recharts) for metering.
- **Large artwork (S-403):** ship it pre-sized as static WebP at display
  width, 1x and 2x (`<img srcSet>`), not through `next/image`. The runtime
  optimiser converts the source on first request and caches per pod, so a
  cold pod took about 3 s for the About banner. Theme-specific artwork
  loads only the active theme's file (the About banner reads
  `data-theme`). Sources stay in `docs/images/logo/`.

---

## 9. Open Points

- **Multi-squad dashboard** — an overview across all of a user's squads (later).
- **Task templates** — quick-create from templates (later).
- **Notifications** — in-app + (optional) external notifications (later).
- **Theming / branding** — for self-hosted deployments (later).
- **i18n** — internationalisation (later).
