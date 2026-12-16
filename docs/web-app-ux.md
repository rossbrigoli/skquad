# Web App and UX

The web app is the console for skquad. It is a Next.js app (React,
TypeScript) in [`web/`](../web/README.md). People use it to run squads and
agents, follow work on the board, chat with agents, answer approvals, and
manage resources, cost, audit and platform settings. This document covers
the information architecture, the main screens, and the UX rules they
follow.

---

## 1. UX principles

- **Minutes to first agent.** A squad and its first agent take a handful of
  clicks.
- **Board first.** The Kanban board is where work happens; the rest supports
  it.
- **Role-aware.** The UI adapts to the user's role (platform admin or
  member) and to ownership (squad owner or granted user). What a user may
  not change is shown read-only, with a note on who can.
- **Visible progress.** Users can always see what each agent is doing.
- **Plain language.** Status words, causes and decisions are written for
  people. The UI shows names, never raw ids or platform internals.
- **Safe by default.** Destructive actions ask for confirmation and are
  audited.

---

## 2. Navigation

The app has a menu on the left and a slim breadcrumb bar on top.

| Menu item | Route | What it holds |
| --- | --- | --- |
| Dashboard | `/dashboard` | The platform at a glance (§3.1). |
| Inbox | `/inbox` | Approvals, access requests and messages for the user (§3.2). |
| Squads | `/squads` | Squad cards, and each squad's pages (§3.3). |
| Agents | `/agents` | Every agent the user can see, grouped by squad, with search, status and squad filters. |
| Cost management | `/costs` | Spend and usage (§3.6). |
| Audit trail | `/audit` | The audit log, for platform admins and squad owners (§3.7). |
| Settings | `/settings` | Platform settings and the resource registry (§3.8, §3.9). |

The bell in the top bar opens the user's notifications (`/notifications`).
The user menu holds About (`/about`: version and build).

The Squads page and the Agents directory share one filter bar:

- a search box (name, mission or owner);
- an All / Active / Idle / Error toggle with counts (Error if any agent
  errored, Active if any is running, else Idle);
- an owner picker.

Both use one card grid (348 px columns, as many per row as fit). The
dashboard, the squad Overview and the Agents directory share one agent card.

---

## 3. Screens

### 3.1 Dashboard

The dashboard opens with four cards: Users (admins only), Squads,
Agents (with running and in-error counts) and Cost over a date range
(presets: this month, which is the default, last month, last 30 days, year
to date, or a custom range; the whole platform for admins). The same range drives the Daily usage chart (its axis is the range,
clipped to today) and the cost on each agent card. Daily usage
lists every squad or agent in scope: series with no usage in the window are
named under the chart, and past eight series the smallest fold into
"Other". Chart colours are the `--series-1..8` tokens, a palette checked for
colour-vision deficiency, muted in dark mode. Squad headings show the agent
count; the Resources section is gone (Settings → Resources lists them).

Below the cards, the dashboard shows platform health
([ADR-0026](adr/0026-platform-health-surface.md)): items that need
attention, the platform services with their status, and storage (database
and agent memory).

### 3.2 Inbox

The Inbox holds what needs the user: approval requests from agents
(commands, Git pushes, gated tool calls), access requests, and messages.
The views are My inbox, All messages and Unread only. An approval can be
answered here or in the agent's chat (§3.4). Whichever is answered first
wins, and the other place shows the answer, who gave it and when.

### 3.3 Squads

A squad has four tabs:

- **Overview:** the mission, the squad's agents, and a count of stalled
  tasks.
- **Board:** the Kanban board. The columns are Backlog, To do, In progress,
  In review, Done and Blocked; a squad can rename, reorder and hide them.
  Tasks are created, assigned and moved by drag and drop. A task opens its
  page (`/squads/{id}/tasks/{tid}`) with its description, assignee,
  result, history and the thread of its run.
- **Cost:** the squad's spend over time, by agent and model.
- **Settings:** squad context, the board policy (leader capabilities per
  agent, daily reopen and unblock caps;
  [ADR-0016](adr/0016-agent-driven-board-transitions.md)), access grants for
  other users, and the danger zone.

The squad's layer of the layered prompt is edited at `/squads/{id}/prompt`
([ADR-0011](adr/0011-layered-prompt-system.md)).

### 3.4 Agent page

The agent page is at `/squads/{id}/agents/{agentId}`.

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
  **Approval requests**
  ([ADR-0028](adr/0028-exec-risk-tiers.md)) sit in the thread where the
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
- **Routines**: one card per scheduled job with its name (the
  title, else the first line of the instructions), the schedule in words
  where it can ("Weekdays at 09:00", "Every 6 hours", "Once, <time>") with
  the cron expression and time zone beside it, an Active / Paused / Done /
  Missed / Stopped chip, next and last run, and who set it up. Edit, an
  Enabled switch (pause/resume) and Delete sit on each card. "New routine" opens one dialog for create and
  edit: name, instructions, and when it runs (Repeat every N minutes, hours
  or days; On a schedule, a cron expression with presets and a time zone;
  or Once, at a local date and time), with a "Runs:" preview. An edit sends
  only the changed fields and never pauses or resumes. Refusals are worded
  per error code (routines switched off, too many active routines, schedule
  not accepted).
  While a platform admin has scheduling (the cron built-in) switched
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
  **Command access** (the squad owner changes it, under Built-in tools) sets how the exec tool runs commands: a Low / Medium / High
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
  and the audit log keeps the text, who deleted it and when.
  **Tidy up memory** (owner or platform admin, shown only when the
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

### 3.5 Creating squads and agents

1. **Create a squad:** a name and a mission.
2. **Add an agent:** a name, a role, and its AI model, with an optional
   fallback model ([ADR-0010](adr/0010-ai-model-binding.md)). The model list
   holds the models the user may use.
3. The agent's identity and gateway key are created with it. The agent is
   then ready for tasks and chat.

### 3.6 Cost management

Cost management shows money to 2 decimals. The daily cost chart
lists every squad, agent, model or provider beside it, idle ones included.
For platform admins, Resource usage is a heatmap of calls per agent (rows)
and resource (columns), both with full names and resource types spelled
out. A ranked table follows: calls, agents, billing and cost. Both follow the page's date range (`/metering/resources?since=&until=`). The Budget
tab has `$` amount fields, a user table with each user's spend against their
budget, and one Save for the whole tab: platform limits are written first,
then user budgets.

Cost appears only where a model or resource has pricing.

### 3.7 Audit trail

The audit trail is one page: the audit log. Platform admins see every
event. Squad owners pick one of their squads first.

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

### 3.8 Settings

Settings holds the platform-wide configuration. Most tabs are for platform
admins; members see some of them read-only.

- **AI Models** — AI providers and their models: register, deprecate, and
  pricing on models. The tab is laid out as:
  - **Top row:** the model landscape card beside the provider cards.
  - **Model landscape:** one dot per active model. Output price per 1M runs
    across and context window up, both on log scales. Dot area is the
    number of agents bound to the model, and colour is the provider. Free
    models sit in a column left of the plot. Models without a context
    window or an output price are listed as "Not plotted". Hover or focus a
    dot for the details.
  - **Provider cards:** colour swatch, name, health badge with latency, API
    family and host, a summary ("3 models · 6 agents"), and Recheck, Edit,
    Deprecate and Delete. Health is the provider connection probe
    (`POST /registry/ai-providers/test` with `provider_id`: the provider's
    model list with its stored key, no tokens spent). It runs once per
    active provider when the tab opens, and again on Recheck. Saving an
    Edit that changes the key, base URL or kind updates the provider's
    models in the gateway at once. A notice says how many models
    now use the new settings, and names any that still use the old ones
    or are not set up, pointing to "Reconcile gateway models" under
    Platform. A model whose gateway entry cannot be told apart from
    another one of the same name is named as not changed, pointing to the
    same reconcile, which gives it an entry of its own.
  - **Deprecating a model** also removes it from the gateway. The
    notice after Deprecate warns only when the model's gateway entry
    had to be left in place, with the reason and what will remove it.
    The Platform tab's "Reconcile gateway models" says that it also
    removes gateway entries left behind, and its result lists them.
  - **Models card:** one sub-header and table per provider (orphans under
    "Unassigned"): model, context window bar, "Price per 1M · in / out",
    supports ("Tools · Vision" or "Text only"), and "Used by" (agent names,
    fallback bindings marked). The data comes from
    `GET /ai-models?include=usage`.
  - Members get an **AI providers** tab instead: the provider cards,
    read-only, with no probe.
- **Resources** — the resource registry (§3.9).
- **Users** — every user appears after their first
  OIDC sign-in. Per user: **Make admin / Demote** (explicit confirm
  dialog, `(you)` marker, server-side last-admin guard surfaced as a
  readable message; changes audited as `user.role_changed`) and
  **Manage models** (per-user AI model grants; removals in use by running
  agents require an explicit force retry).
- **Permissions** (members see it too) — three counters
  (waiting for you, active standing grants, expiring within 14 days), then
  **Access requests**: the owner and admin queues merged, newest first, with
  Waiting / Decided / All, Approve or Co-sign, Deny with an optional reason,
  and an expandable row with the checks and the requested scope. Then
  **Standing grants**: agent, resource and tool, expiry, who granted it and
  status, with Active / Ended / All and Revoke behind a confirm dialog.
  "Request access" and "New standing grant" open dialogs.
- **Organization** — the organization prompt, the top layer of the layered
  prompt ([ADR-0011](adr/0011-layered-prompt-system.md)).
- **Templates** — prompt templates.
- **Diagnostics** — undelivered messages between
  agents. Counters (undelivered, last 24 hours, agents affected, top cause),
  a cause breakdown that filters the list (each cause, such as "Provider
  rejected the API key", carries a hint), filters by text, squad, agent,
  message type and age, and a table with names, a plain cause over the raw
  reason (expandable), tries, and Replay / Delete singly or in bulk. With
  nothing undelivered it says so.
- **Notifications** — the per-user bell alerts, grouped as Tasks, Agents and
  Budgets, one switch per alert, saved through the shared save bar.
- **Platform** — Scaling (agents sleep after so many minutes without
  activity), the embedder runtime, agent CPU and memory (requests and
  limits), and gateway convergence ("Reconcile gateway models").

Role is the only per-user control. Identity provider settings are set at
install time (Helm values), not in the app.

### 3.9 Resources

`/settings/resources` shows every resource type on one page, in this order:
Tools, APIs, MCP servers, Git repos, SSH hosts, Knowledge bases, Skills,
Project workspaces.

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

The Tools grid at `/settings/resources/tools` lists built-in
platform tools (exec, web_fetch, web_search, send_message) are listed
alongside registered tools because they are just tools the platform ships
pre-installed. The page renders
a compact responsive grid of square tiles (logo — Skquad logo for built-ins,
placeholder glyph otherwise — plus name and short description) and carries a search box that filters tiles by
tool name or description. Clicking a tile opens the tool's configuration
page (`/settings/resources/tools/{toolId}`) where its parameters are
edited. The exec page also sets the platform's **Minimum command access**
(None, Low, Medium or High; agents below it run at it) and the **Approval
wait** for High agents (0 to 3600 seconds, empty = 300) (ADR-0028). Built-in tools carry a "Built-in" badge and **cannot be deleted**;
registered tools keep the install/delete flow.

---

## 4. Role-aware views

| Screen | Platform admin | Squad owner | Granted user |
| --- | :---: | :---: | :---: |
| Squad board | ✅ | ✅ (own) | ✅ (`read` grant) |
| Agent chat | ✅ | ✅ (own) | ✅ (`talk` grant) |
| Agent settings, tools and grants | read-only | ✅ (own) | — |
| Squad settings and access grants | ✅ | ✅ (own) | — |
| Cost | ✅ (all) | ✅ (own) | — |
| Resources | ✅ | read-only | read-only |
| AI models and providers | ✅ | read-only | read-only |
| Audit trail | ✅ (all) | ✅ (own squads) | — |
| Users and roles | ✅ | — | — |

---

## 5. Live updates

- **Chat replies** can stream in as the model writes them. They arrive as
  Server-Sent Events through the web app's `/proxy`
  ([ADR-0031](adr/0031-streaming-chat-replies.md)). The stored reply is the
  record; without streaming, the page polls for it.
- **Other views poll** and send the last ETag, so an unchanged view costs a
  `304`. A pending approval is polled every 3 s; other views are polled less
  often.

---

## 6. Look and feel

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
- **Theme:** one token set in `web/src/app/globals.css`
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
- **Accessibility:** keyboard access, visible focus, clear empty states, and
  loading and error states for every async action. The layout works down to
  tablet width.

---

## 7. Implementation notes

- **Auth:** in OIDC mode the app runs the login, keeps the session in an
  encrypted cookie, and forwards every API call through its server-side
  `/proxy` route. See [`web/README.md`](../web/README.md).
- **Large artwork:** ship it pre-sized as static WebP at display
  width, 1x and 2x (`<img srcSet>`), not through `next/image`. The runtime
  optimiser converts the source on first request and caches per pod, so a
  cold pod took about 3 s for the About banner. Theme-specific artwork
  loads only the active theme's file (the About banner reads
  `data-theme`). Sources stay in `docs/images/logo/`.
