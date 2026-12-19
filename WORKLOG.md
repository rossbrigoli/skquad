# WORKLOG

## 2026-12-09  T-53 — All Notifications page + bigger bell popover

- objective: (1) the bell popover was too small to read notification text; (2) add an "All notifications" link in the popover to a full notifications page with mark-all-read, per-row/selected delete, and delete-all.
- files changed:
  - `web/src/app/globals.css` — `.notif-popover` widened 380px→520px, max-height 420px→min(70vh,640px); new `.notif-popover-footer` (link row) and `.notif-page-*` styles (controls bar, column header, list rows) for the new page.
  - `web/src/components/NotificationBell.tsx` — popover footer with `<Link href="/notifications">All notifications →</Link>` (closes popover on click).
  - `web/src/app/notifications/page.tsx` (new) — full notifications page: paged listing (Pager + X-Total-Count), unread filter, unread-count title, click-to-read rows deep-linking via notificationLink, Mark all as read, checkbox multi-select + confirm-gated Delete selected, confirm-gated Delete all.
  - `control-plane/internal/storage/storage.go|memory.go|postgres.go` — NotificationStore gains `ListNotificationsPage` (window COUNT, mirrors ListInboxPage), `DeleteNotification` (recipient-scoped), `DeleteAllNotifications` (all rows of the user, read+unread — explicit user action, distinct from the S-198 read-only retention sweep).
  - `control-plane/internal/httpapi/inbox_notifications.go|server.go` — GET /notifications now pages (limit/offset, X-Total-Count header; bare-array body unchanged so the bell is unaffected); new DELETE /notifications/{id} (204) and DELETE /notifications/all ({"deleted":N}); recipient-only scope, registered before the {id} wildcard.
  - Tests: `control-plane/internal/httpapi/server_notifications_page_test.go` (new: paging + X-Total-Count, delete-one incl. re-delete 404, delete-all scoped to caller); `web/src/app/notifications/page.jsdom.test.tsx` (new jsdom behaviour suite); `NotificationBell.test.tsx` +popover-footer link lock; `vitest.config.ts` coverage include for the new page.
- command/test run: `gofmt -l` clean on all touched Go files. Go build/tests NOT run in-pod (module proxy egress refused — connection refused to proxy.golang.org and goproxy.io); web vitest/tsc NOT run (npm registry egress blocked, no node_modules). CI is the verifying gate for both suites.
- result: popover readable at 520px; full notifications surface at /notifications with the requested action set end-to-end (store → API → UI).

# WORKLOG

## 2026-10-05 15:30 ACST

- objective: S-231 — Rename the "LLM Provider" concept to "AI Provider" globally. The platform will later register non-language models (voice, image/video, decision models), so the provider entity loses the "LLM" prefix. Scope: UI text, code identifiers, REST routes, audit actions, DB constraint names. NOT the llm-gateway service/infra naming (separate ops follow-up), and not literal language-model wording (litellm `custom_llm_provider`, "LLM model" binding tab).
- files changed:
  - `control-plane/internal/domain/types.go` — `LLMProvider` → `AIProvider`; `ResLLMProvider` → `ResAIProvider` with value `"llm_provider"` → `"ai_provider"` (legacy rows were already deleted by 0014; the value is only used in defensive comparisons and audit strings, never inserted as a grant).
  - `control-plane/internal/storage/{storage.go,postgres.go,memory.go}` — store interface + impls: `Create/Get/Update/Deprecate/Delete/List LLMProvider(s)` → `AIProvider(s)`; memory map `llmProviders` → `aiProviders`; `cloneLLMProvider` → `cloneAIProvider`. SQL already targets `providers` (renamed back in 0011) — no query text changed.
  - `control-plane/internal/storage/migrations/0043_ai_provider_constraint_rename.sql` (new) — renames the implicit constraint/index names inherited from the original `llm_providers` table on upgraded DBs (`llm_providers_pkey`/`_name_key`/`_registered_by_fkey`/`_status_check` → `providers_*`). Guarded/idempotent; no-op on fresh installs; pure `ALTER ... RENAME`, no data copy.
  - `control-plane/internal/httpapi/*` — handlers renamed (`createLLMProvider` → `createAIProvider`, `listLLMProviderModels` → `listAIProviderModels`, `getLLMProviderModelMetadata` → `getAIProviderModelMetadata`, `syncAgentsWithLLMProvider` → `syncAgentsWithAIProvider`, `updateLLMProviderRequest` → `updateAIProviderRequest`, `routeLLMProvider` → `routeAIProvider`); routes `/api/v1/registry/llm-providers[...]` → `/registry/ai-providers[...]` (CRUD, `/deprecate`, `/models`, `/model-metadata`, `/test`); audit actions `registry.llm_provider.*` → `registry.ai_provider.*`. JSON wire fields were already provider-neutral (`id/kind/base_url/api_key_masked/...`) — unchanged.
  - `web/src/lib/api.ts` — `LLMProvider` type → `AIProvider`; `ResourceType` union `"llm_provider"` → `"ai_provider"`.
  - `web/src/app/settings/page.tsx`, `dashboard/page.tsx`, `squads/[id]/agents/[agentId]/page.tsx`, `lib/aimodels.ts`, `lib/providerKinds.ts`, `lib/providerTest.ts` — all routes updated to `/registry/ai-providers*`; UI strings: "LLM providers" → "AI providers", "Register LLM provider" → "Register AI provider", "No LLM providers registered" → "No AI providers registered", dashboard "LLM Providers" section → "AI Providers".
  - Tests updated in lockstep (Go httpapi/storage/kube suites, web jsdom suites) — assertions now use the new names/routes.
- deliberately left: `custom_llm_provider` (litellm parameter, agent-runtime); "LLM model"/"LLM tab" agent-binding wording (model binding, not the provider entity); llm-gateway service/chart/image/ingress names (ops follow-up); historical migrations 0001/0011/0013/0014 and docs/ADRs (immutable history).
- command/test run: `go build ./... && go vet ./...` clean; `go test ./...` green (memory) and green with `SKQUAD_TEST_DATABASE_URL` against pgvector/pg16 — verified post-migration `providers` constraint names are `providers_pkey/_name_key/_registered_by_fkey/_status_check`; `npx tsc --noEmit` clean; `npx vitest run` 77 files / 1049 tests passed; `python3 -m py_compile agent-runtime/skquad_runtime/runtime.py` clean (runtime untouched by the rename).
- result: provider entity is "AI Provider" end to end: UI, Go domain/store/handlers, REST routes, audit strings, DB constraint names. Coordinated single-PR rename — the only REST consumer (web) ships together, so no alias route needed.

## 2026-10-03 17:15 ACST

- objective: S-204 — Re-organize the Tools UI page. Built-in tools are "just tools the platform ships pre-installed", so the separate Built-in Tools admin screen is removed and merged into Settings > Resources > Tools; the vertical bubble list becomes a compact tile grid with search; tiles open a per-tool configuration page.
- files changed:
  - `web/src/lib/toolsPage.ts` (new) — pure merge/filter layer: `ToolItem` unified shape (id = builtin name or registry UUID), `builtinToolItems`/`registryToolItem`/`mergeToolItems` (built-ins first), `filterToolItems` (case-insensitive name OR description), `toolTileHref`, `BUILTIN_TOOL_DESCRIPTIONS` (admin API carries no description for built-ins).
  - `web/src/components/ToolTiles.tsx` (new) — `ToolTilesGrid`/`ToolTile`: square-ish tiles with logo (Skquad logo for built-ins via next/image, plug-glyph placeholder for registry tools), name, "Built-in" badge, 3-line clamped short description, disabled marker.
  - `web/src/components/ToolsPanel.tsx` (new) — unified Tools tab: merges GET /admin/tools (admins only; empty-path no-op for other roles) + GET /registry/tools, search input filters by name/description, tile grid + empty states.
  - `web/src/components/BuiltinToolsPanel.tsx` → `BuiltinToolConfig.tsx` (renamed) — dropped the panel wrapper (old separate screen); added `BuiltinToolConfig` (loads one built-in from /admin/tools, renders ToolCard, explicit "cannot be deleted" notice); ToolCard/DeniedPatternsEditor unchanged.
  - `web/src/components/DeleteResourceButton.tsx` (new) — S-103 delete-with-409-usage flow extracted from the settings page so the config page can reuse it.
  - `web/src/app/settings/resources/tools/[toolId]/page.tsx` (new) — tool configuration route: built-in name → BuiltinToolConfig (admin-only, plain notice otherwise); registry UUID → inline edit form (name/description/endpoint/auth_ref/manifest, PATCH /registry/tools/{id}, dirty-tracking, admin-only delete via DeleteResourceButton, read-only for non-admins).
  - `web/src/app/settings/page.tsx` — removed the Built-in Tools tab (button, Tab member, render, import) and the local DeleteResourceButton (now shared); ResourcesTab renders `ToolsPanel` when the active resource type is `tools` (other resource types keep the classic entity list).
  - `web/src/app/globals.css` — `.tool-search`, `.tool-grid` (auto-fill 210px), `.tool-tile` (190px min, hover accent border), `.tool-tile-logo`, `.tool-tile-name`, `.tool-tile-desc` (line-clamp 3), `.tool-badge` (accent pill), `.tool-tile-state`.
  - Tests: `toolsPage.test.ts` (14: merge order, filter name/desc/blank/no-match, href encoding, descriptions), `ToolTiles.test.tsx` (8: tile count, config-route links, Skquad logo + Built-in badge on built-ins, placeholder glyph on registry tiles, disabled marker, em-dash fallback), `settings/page.test.ts` (3: no builtin-tools tab, no BuiltinToolsPanel import, ToolsPanel wired for the tools tab).
  - `docs/web-app-ux.md` §4.6 — documents the unified Tools sub-tab (S-204 paragraph).
- command/test run: `npx tsc --noEmit` clean; `npx vitest run` 44 files / 539 tests passed; `npm run test:coverage` passes thresholds (toolsPage.ts 100% stmts/lines/functions); `NEXT_TELEMETRY_DISABLED=1 npm run build` succeeds with new route `ƒ /settings/resources/tools/[toolId]`; `npm run lint` — 5 errors all pre-existing (inbox, EmbedderRuntimePanel, IdleScaleToZeroPanel, Modal.test, NotificationBell), none in changed files; CI does not run lint.
- result: Built-in tools now live on the Tools page with a Built-in badge and no delete affordance; separate screen gone. Search filters all tools by name/description client-side. Tiles navigate to /settings/resources/tools/{name|uuid}. Backend untouched (existing /admin/tools + /registry/tools/{id} GET/PATCH/DELETE already cover everything). Simplifications: non-admins don't see built-in tiles (GET /admin/tools is platform-admin-only; their Tools tab is unchanged registry read-only); built-in tile descriptions are static constants (no description field in the ADR-0012 config shape); "Back to Tools" uses history.back() since the settings tabs aren't URL-addressable.

## 2026-09-30 15:20 ACST

- objective: S-181 — task screen "Result" field + email-style inbox notifications. Owners previously had no way to see the final outcome (completion summary / blocked reason) of an agent's work without reading the whole thread, and inbox notifications were bare one-liners without a task link.
- files changed:
  - `control-plane/internal/domain/types.go` — `Task.Result`/`ResultStatus`/`ResultAt` (dedicated persisted final-outcome fields); `InboxMessage.Subject`/`Body` (optional, backward-compatible richer payload).
  - `control-plane/internal/storage/migrations/0025_task_result_inbox_rich.sql` — adds `tasks.result`, `tasks.result_status`, `tasks.result_at`, `inbox_messages.subject`, `inbox_messages.body`.
  - `control-plane/internal/storage/postgres.go` — result columns in all task SELECTs + `scanTask`; `CompleteTaskExecution` persists result/result_status/result_at only on done/blocked (CASE-guarded); inbox INSERT/SELECT/RETURNING + `scanInboxMessage` carry subject/body.
  - `control-plane/internal/storage/memory.go` — `CompleteTaskExecution` parity: sets Result/ResultStatus/ResultAt on done/blocked only.
  - `control-plane/internal/httpapi/server.go` — `notifySquadOwnerRich` (subject/body alongside legacy message; `notifySquadOwner` delegates), `taskNotifySubjectBody` helper (email-style subject + body with task/title/agent/status/timestamp and `/squads/{sid}/tasks/{tid}` link), `firstLine`; wired into complete, block, and both delegation-result notifications. Subject caps: done → `Task "X" completed: …`, blocked → `Task "X" is blocked because of …`, other → `Task "X" is now <status>: …`.
  - `control-plane/internal/httpapi/server_s181_test.go` — new: done/blocked populate Result + rich inbox subject/body/link; in-review leaves Result empty; no-reason block fallback; truncation caps.
  - `control-plane/internal/storage/memory_test.go` + `postgres_parity_test.go` — new result-persistence parity tests (done/blocked set, in-review untouched) and pg inbox subject/body round-trip.
  - `web/src/lib/api.ts` — Task result fields; InboxMessage subject/body.
  - `web/src/lib/taskResult.ts` (new) + `taskResult.test.ts` (new) — pure `taskResultInfo()`: prefers dedicated `task.result` (tone from `result_status`), falls back to the latest agent `reply` thread message for pre-S-181 done/blocked tasks.
  - `web/src/app/squads/[id]/tasks/[tid]/page.tsx` — prominent Result section (green done / red-blocked panel with chip + timestamp) between description and Actions.
  - `web/src/lib/attention.ts` — inbox items prefer `subject` over legacy `message`, carry `body`.
  - `web/src/app/inbox/page.tsx` — rows render the richer body under the title; whole row (incl. body) links to the task screen.
  - `web/src/app/globals.css` — `.result-panel` (done/blocked variants), `.inbox-body` preview styles.
- command/test run: `go build ./... && go vet ./...` + `go test ./... -count=1` (9 pkgs ok; httpapi+storage: 333 pass/skip, 0 fail) in `control-plane/`; `npx tsc --noEmit`, `npx vitest run` (23 files / 355 tests passed), `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check` clean. agent-runtime untouched (runtime already sends the summary on complete/block; persistence/notification is server-side).
- result: Final outcome is now a first-class task field populated atomically with the done/blocked transition (memory/postgres parity), surfaced as a labeled Result section on the task screen with thread-reply fallback for pre-existing tasks. Owner inbox notifications read like email: subject `Task "Deploy the thing" is blocked because of registry credentials expired`, body with Task/Status/Agent/When + outcome text + `Open the task: /squads/<sid>/tasks/<tid>`; legacy `message` line kept for backward compatibility. Simplifications: in-review transitions intentionally do not set the dedicated Result (UI falls back to thread); task link is a relative path (no public-base-URL config exists); notification body timestamp is server UTC at notify time.
## 2026-09-30 15:00:00 ACST

- objective: S-180 — pre-save "Test" buttons for LLM provider connection and AI model round-trip. Admin can verify a provider token and a model config BEFORE saving, without persisting anything.
- files changed: `control-plane/internal/httpapi/connectivity.go` (new: `POST /api/v1/registry/llm-providers/test` — tests unsaved {base_url, api_key?, provider_id?} via the S-125 cheap `GET {base}/models` probe, with edit-form stored-key fallback; `POST /api/v1/ai-models/test` — {provider_id, model_name} minimal chat round-trip "Reply exactly with PONG" max_tokens=16, kind-aware: anthropic native `/v1/messages` + x-api-key, everything else OpenAI-compatible `/chat/completions` + Bearer; both platform-admin-only, 15s upstream timeout, structured `{ok, reason, latency_ms, detail}` envelope, API key never echoed — upstream error bodies deliberately not surfaced), `control-plane/internal/httpapi/server.go` (2 routes), `control-plane/internal/httpapi/connectivity_test.go` (17 tests: 200 list, 401/403, timeout, unreachable, admin gating, stored-key fallback, anthropic path, PONG mismatch/case-insensitivity, key-echo guard), `web/src/lib/providerTest.ts` + `providerTest.test.ts` (new logic layer: payload builders, defensive result parsing, formatting, 14 tests), `web/src/app/settings/page.tsx` (Test connection button in ProviderModal using current form values; Test model button in AIModelModal; shared `TestStatus` line with ✓/✗ + latency + truncated detail; results reset when inputs change), `web/src/app/globals.css` (`.test-result` ok/bad/pending using existing status vars).
- command/test run: `go build ./... && go vet ./... && go test ./... -count=1` in `control-plane/` (all packages ok, httpapi 2.9s incl. 17 new S180 tests); `npx tsc --noEmit`, `npm test` (23 files, 359 passed), `NEXT_TELEMETRY_DISABLED=1 npm run build`, `npm run lint` (only the pre-existing AuthGate warning) in `web/`. `git diff` audited for key leakage — clean. llm-gateway untouched.
- result: Both Test buttons work end-to-end pre-save. Simplifications: provider test reuses `fetchProviderModels` (no new upstream code path); model test resolves the stored Secret key server-side by provider_id (browser never re-sends the key for model tests); test failures return HTTP 200 with `ok:false` + reason so the UI has one happy path. Follow-ups: non-OpenAI-compatible kinds other than anthropic (e.g. a raw Gemini native base) rely on their OpenAI-compat endpoint; PONG probe costs a few tokens per test.
## 2026-09-30 14:45 ACST

- objective: S-179 — Reorganize the Squad screen: replace the Edit-squad dialog with an inline Configuration section (mission textarea + adjacent Save button, no name field), and inject the squad mission into every agent's system prompt alongside the Squad Context.
- files changed: `control-plane/internal/httpapi/prompt_handlers.go` (`composePromptForAgent` prepends the exact sentence "You are part of the squad called <name> with the following mission: <mission>" (typo cleaned per Ross, see fix commit below) to the squad tier; omitted when mission is blank), `control-plane/internal/httpapi/server.go` (`createSquad`/`updateSquad` now run the mission through `checkPromptDraft(TierSquad, …)` so reserved delimiters / unknown template vars / over-budget missions are rejected at save time instead of breaking the fail-closed composer), `control-plane/internal/httpapi/server_s179_test.go` (5 new tests), `web/src/components/SquadMissionConfig.tsx` (new inline config: textarea + Save button, dirty-tracking, saved/error states), `web/src/components/SquadMissionConfig.test.tsx` (5 new render tests), `web/src/app/squads/[id]/page.tsx` (Edit button + `SquadEditModal` removed; read-only mission paragraph replaced by the Configuration section; Delete button untouched).
- command/test run: `go build ./... && go vet ./... && go test ./... -count=1` in `control-plane/` (all packages ok, httpapi 2.4s incl. 5 S-179 tests); `python3 -m py_compile skquad_runtime/*.py` + `python3 -m unittest discover -s tests` in `agent-runtime/` (274 tests; only the pre-existing `test_empty_user_text_fails` litellm-missing env error, same as base — no runtime code changed); `npx tsc --noEmit` (clean), `npx vitest run` (23 files / 350 passed), `NEXT_TELEMETRY_DISABLED=1 npm run build` (ok) in `web/`.
- result: Mission propagation is fetch-based, not baked: the runtime already resolves the composed four-tier prompt from `GET /api/v1/agents/me/prompt` (ETag-cached) before the first LLM call of every wake (ADR-0011 WP6), so a mission edit in the Configuration section takes effect on each agent's next wake with no pod/agent recreation and no CRD/env changes. The sentence sits inside the `<skquad_squad>` tier above the Squad Context text (verified by test), and empty missions omit the sentence entirely. Save-time validation prevents a mission from poisoning the composer. No operator/chart changes required.
## 2026-09-30 14:27:50 ACST

- objective: S-178 — Reorganize the Agent screen: (1) Delete button moved out of the chat screen into a "Danger zone" section at the bottom of the Configuration tab (typed-name ConfirmDialog retained), (2) metric chips moved into the agent title row where Delete used to sit, (3) Inbox tab restyled as a left-aligned email-inbox (status accent bars, subject line, right-pinned timestamps), (4) Chat tab grows to fill the remaining viewport (no dead space), (5) composer shows the agent's bound LLM name and a Thinking Level selector (Low/Medium/High, default Medium) wired end-to-end.
- files changed: `control-plane/internal/domain/types.go` (`Agent.ThinkingLevel`), `control-plane/internal/storage/migrations/0025_agent_thinking_level.sql` (agents.thinking_level + CHECK), `control-plane/internal/storage/postgres.go` (column in all agent SELECT/RETURNING lists, INSERT, UPDATE, scanAgent), `control-plane/internal/httpapi/server.go` (PATCH `thinking_level` with low/medium/high/"" validation), `control-plane/internal/kube/cr_writer.go` (`spec.thinkingLevel`), `control-plane/internal/httpapi/server_storage_test.go` (TestUpdateAgentThinkingLevel); `operator/internal/api/v1/types.go` + `operator/internal/controller/agent_controller.go` (AgentSpec.ThinkingLevel → SKQUAD_THINKING_LEVEL); `charts/skquad/crds/skquad.io_agents.yaml` (thinkingLevel enum); `agent-runtime/skquad_runtime/runtime.py` (BootstrapConfig.thinking_level, `reasoning_effort_for()`, reasoning_effort on chat + task completion kwargs), `agent-runtime/tests/test_runtime.py` (ThinkingLevelPassthroughTest, 7 tests); `web/src/lib/api.ts` (Agent.thinking_level), `web/src/lib/thinking.ts` + `thinking.test.ts` (resolveThinkingLevel default-medium helper), `web/src/app/squads/[id]/agents/[agentId]/page.tsx` (header/metrics/danger-zone/composer wiring), `web/src/components/AgentInboxPanel.tsx` (inbox email styling), `web/src/app/globals.css` (agent-title-metrics, agent-chat-section fill, composer-meta, danger-zone, inbox-* styles), `WORKLOG.md`.
- command/test run: `go build ./... && go vet ./... && go test ./... -count=1` in `control-plane/` (all packages ok); `go test ./... -count=1` in `operator/` (all ok); `python3 -m py_compile skquad_runtime/*.py` + `python3 -m unittest discover -s tests` in `agent-runtime/` (281 tests; only pre-existing `test_empty_user_text_fails` litellm-missing env error, same as base per S-175 WORKLOG); `npm ci`, `npx tsc --noEmit`, `npm test` (349 passed, 23 files), `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; CRD YAML parse check.
- result: Thinking level is a real end-to-end knob: UI selector (defaults Medium) → PATCH /agents/{id} → agents.thinking_level → Agent CR spec.thinkingLevel → SKQUAD_THINKING_LEVEL → litellm `reasoning_effort` on every chat and task LLM request; unset/unknown levels omit the parameter (provider default) so a bad value can never break a turn. Composer shows the bound model label resolved from /models/me (falls back to the bare id if the model is no longer visible). Simplifications: model name is resolved client-side from the existing /models/me grant list (no new backend field); the thinking-level PATCH saves immediately rather than via the Configuration save bar; llm-gateway needs no change (reasoning_effort rides the OpenAI-compatible body through litellm).

## 2026-09-28 23:50:04 ACST

- objective: S-175 — stop button in the agent chat that cancels the in-flight agent turn, plus auto-scroll fix so the "Combobulating…" row is visible without manual scrolling.
- files changed: `control-plane/internal/domain/types.go` (new `cancelled` MessageStatus), `control-plane/internal/storage/storage.go` + `memory.go` + `postgres.go` (`CancelChatTurn`, `GetMessage`), `control-plane/internal/storage/migrations/0024_chat_cancel.sql` (widen messages status CHECK), `control-plane/internal/httpapi/chat_cancel.go` + `server.go` (routes: `POST /agents/{id}/chat/cancel`, `GET /agents/me/messages/{id}`), `agent-runtime/skquad_runtime/runtime.py` (`ControlPlaneClient.message_status`, `_turn_cancelled` polled at every tool-loop step boundary and before posting the reply), `agent-runtime/tests/test_runtime.py` (cancel tests + fake client support), `web/src/lib/chat.ts` (`agentTurnPending` false for cancelled/dead/expired), `web/src/app/squads/[id]/agents/[agentId]/page.tsx` (send→stop button, optimistic stop state, cancelled chip, stick-to-bottom auto-scroll incl. typing row), `web/src/app/globals.css` (`.chat-send.stop`, `.chat-status.cancelled`), `web/src/lib/chat.test.ts` (S-175 pending tests), `docs/api-design.md`, `WORKLOG.md`.
- command/test run: `go build ./... && go vet ./...` and `go test ./... -count=1` in `control-plane/`; `python3 -m py_compile` + `python3 -m unittest discover -s tests` in `agent-runtime/` (260 tests; only pre-existing `test_empty_user_text_fails` litellm-missing env error, verified failing on base commit too); `npx tsc --noEmit`, `npm run lint` (1 pre-existing AuthGate warning), `npm test` (336 passed), `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`.
- result: Real cancellation wired end-to-end: stop button → CP marks newest live (pending/delivered, unanswered, post-reset) user chat message `cancelled` → runtime polls `GET /agents/me/messages/{id}` between LLM/tool steps and before replying, abandons the turn (acked, no retry, no reply) so tokens stop burning from the next step boundary. UI unlocks immediately (optimistic), shows a "cancelled" chip on the stopped message, and auto-scrolls to the newest message/typing indicator only when already near the bottom. Limitation: an already-in-flight LLM call cannot be interrupted mid-stream; cancellation lands at the next step boundary and the reply is dropped before posting.

## 2026-09-13 07:50:40 ACST

- objective: Fix the deployed Inbox page/API mismatch and tighten inbox listing semantics.
- files changed: `control-plane/internal/storage/postgres.go`, `control-plane/internal/httpapi/server_inbox_test.go`, `control-plane/internal/storage/postgres_parity_test.go`, `WORKLOG.md`; GitOps deployment override updated separately in `/home/ross/projects/k3s-cluster/apps/app-skquad.yaml`.
- command/test run: live `curl http://skquad.lab/api/v1/inbox` before/after API rollout; `go test ./internal/httpapi -run 'TestInbox' -count=1`; `go test ./internal/storage -run 'TestPostgresStoreInboxListIncludesReadByDefault' -count=1`; `go test ./... -count=1`; `go vet ./...`; `git diff --check`.
- result: Confirmed the original 404 came from the API server still running `sha-8375ebc` while the web UI was on `sha-61ce54c`; rolled the API server to `sha-61ce54c` via GitOps, making `/api/v1/inbox` return 200. Fixed the Postgres inbox query so default `/inbox` includes read messages, `?unread=true` filters unread only, and empty inbox lists encode as `[]` instead of `null`.

## 2026-09-08 14:03:08 ACST

- objective: Add web controls for deleting squads and agents, with backend cleanup for agent runtime resources.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `web/src/app/page.tsx`, `web/src/components/SquadsSection.tsx`, `web/src/app/globals.css`, `WORKLOG.md`.
- command/test run: `npx tsc --noEmit`, `npx vitest run`, and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `go test ./internal/httpapi ./internal/storage` and `go test ./...` in `control-plane/`; `git diff --check`.
- result: Squad and agent tables now expose destructive delete actions with confirmation prompts. Agent deletion captures identity refs before deleting and removes generated credential/virtual-key Secrets best-effort. Squad deletion captures all agent identity refs, queues Agent CR deletions before the Squad CR delete, removes generated credentials, and tests cover agent/credential cleanup.

## 2026-09-03 21:21:58 ACST

- objective: Fix SKQuad web crash when an empty Postgres board response encodes `tasks` as `null`.
- files changed: `web/src/app/page.tsx`, `control-plane/internal/storage/postgres.go`, `WORKLOG.md`.
- command/test run: `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `go test ./...` in `control-plane/`; `git diff -- web/src/app/page.tsx control-plane/internal/storage/postgres.go`.
- result: The page header open-task count now treats a null task list as empty, and the Postgres task listing initializes an empty slice so board JSON emits `tasks: []` for empty boards. Web production build and control-plane tests passed.

## 2026-08-31 11:36:13 ACST

- objective: Finish and publish Postgres LISTEN/NOTIFY wake-ups for assigned task and inbox changes.
- files changed: committed source, chart, CI, and docs changes in `af4f075 Add agent work notification waits`; updated `WORKLOG.md` locally only.
- command/test run: `go test ./...` and `go vet ./...` in `control-plane/`; `go test ./...` and `go vet ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; default and IngressRoute Helm renders; `NEXT_TELEMETRY_DISABLED=1 npm run build`; `git diff --check`; `git push`; GitHub Actions CI run `33349410809`; Images run `33349410711`; GHCR manifest checks for all five `sha-af4f075` component images.
- result: Pushed `af4f075` to `main`; CI and Images both passed. GHCR published `sha-af4f075` tags for api-server, operator, agent-runtime, llm-gateway, and web. Docker Hub mirrors for `sha-af4f075` were not present, matching the existing likely-missing GitHub Docker Hub secret condition. Kanbunny card `0bc897ae-bc0c-4403-aa67-fa64e1394e67` was already in review and was not modified.

## 2026-08-30 23:25:23 ACST

- objective: Add Postgres LISTEN/NOTIFY wake-ups for assigned task and inbox changes.
- files changed: `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0004_agent_work_notify.sql`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/postgres_test.go`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `charts/skquad/values.yaml`, `charts/skquad/README.md`, `agent-runtime/README.md`, `control-plane/README.md`, `docs/agent-runtime.md`, `docs/api-design.md`, `docs/deployment-operator.md`, `docs/adr/0004-message-bus.md`, `docs/implementation-status.md`, `WORKLOG.md`; Kanbunny card `0bc897ae-bc0c-4403-aa67-fa64e1394e67`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; default, provider-configured, and `ingressRoute.enabled=true` Helm renders.
- result: Added an agent-authenticated `/api/v1/agents/me/work/wait` long-poll endpoint, Postgres notification triggers on assigned task and ready inbox message changes, Postgres and in-memory store wait implementations, and runtime loop support that waits after idle iterations before falling back to sleep. Relaxed Helm/operator fallback poll intervals to 30 seconds and updated docs/tests.

## 2026-08-30 21:25:00 ACST

- objective: Add CI render coverage for the Traefik IngressRoute chart path.
- files changed: `.github/workflows/ci.yml`, `WORKLOG.md`; Kanbunny board updated out-of-band.
- command/test run: `helm template skquad charts/skquad --namespace skquad-system` for default values; provider-configured gateway values; and `ingressRoute.enabled=true` lab host values; created Kanbunny card `3c59ad44-b6ff-4290-8507-2c31ae86bedf`; `git diff --check`.
- result: The Helm CI job now renders the optional Traefik IngressRoute template with concrete `/api` and `/` routes, closing the render-coverage gap for the chart path added in commit `b6c5f9b`. Added a retroactive Done card for the original IngressRoute chart work.

## 2026-08-30 21:18:02 ACST

- objective: Close Skquad v1 NFR-5, buyer, deployment, scope, and license decisions.
- files changed: `docs/REQUIREMENTS.md`, `docs/ARCHITECTURE.md`, `docs/security-threat-model.md`, `WORKLOG.md`.
- command/test run: `rg` scan for stale quantified/scope/multi-tenant language; `git diff --check -- docs/REQUIREMENTS.md docs/security-threat-model.md docs/ARCHITECTURE.md`.
- result: Requirements now target about 100 squads with about 7 agents each, sub-1s control-plane HTTP responses under that scale, single-tenant Helm/operator Kubernetes installs for v1, explicit hosted multi-tenant/non-Kubernetes/federation/SLA/per-token-enforcement exclusions, and Apache 2.0 licensing. Architecture and threat-model wording now match the v1 single-tenant posture while preserving load-bearing squad/agent isolation.

## 2026-08-29 01:30:19 ACST

- objective: Add chart-managed Traefik routing for Skquad lab UI/API ingress.
- files changed: `charts/skquad/values.yaml`, `charts/skquad/templates/ingressroute.yaml`, `charts/skquad/README.md`, `docs/operator-runbook.md`, `WORKLOG.md`.
- command/test run: `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system --set ingressRoute.enabled=true ... --show-only templates/ingressroute.yaml`; rendered IngressRoute Kubernetes server dry-run; `git commit -m "Add Traefik IngressRoute chart option"`; `git push`.
- result: Added optional `ingressRoute.enabled` chart support so Traefik clusters can route `/api` to the API server and `/` to the web service without relying on untracked live IngressRoute objects. Chart lint, template render, and server dry-run passed. Commit `b6c5f9b` was pushed to `rossbrigoli/skquad`.

## 2026-08-28 11:04:05 ACST

- objective: Add README repository status header and ASCII skquad wordmark.
- files changed: `README.md`, `WORKLOG.md`.
- command/test run: `git diff --check -- README.md`.
- result: Replaced the plain top-level README heading with a centered HTML header containing an ASCII `skquad` wordmark, CI and Images workflow badges, Apache 2.0 badge, and early vertical-slice status badge, while preserving the existing project summary and production-readiness warning.

## 2026-08-28 10:57:52 ACST

- objective: Harden semantic memory with embeddings and trust boundaries.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/config/config.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/memory_test.go`, `control-plane/internal/storage/migrations/0003_agent_memory_trust.sql`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `charts/skquad/values.yaml`, `charts/skquad/templates/api-server-deployment.yaml`, `README.md`, `docs/agent-runtime.md`, `docs/data-model.md`, `docs/implementation-status.md`, `docs/plugin-architecture.md`, `docs/security-threat-model.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; default and ingress/external-secret Kubernetes server dry-runs; `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: Added memory trust/provenance/review metadata, raw-content separation, optional embedding vector persistence, and embedding-aware storage ranking when a query vector is supplied. Completion summaries now persist as bounded `raw_model_output` / `pending_review` memory, task-context limits expose whether embedding generation is enabled, Helm wires the disabled-by-default embedding config, and runtime prompts label memory as contextual evidence rather than executable instruction. Automatic embedding generation and approval/distillation workflow remain explicit follow-ups.

## 2026-08-28 02:50:06 ACST

- objective: Version database migrations with ledger and lock.
- files changed: `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/postgres_test.go`, `control-plane/internal/storage/migrations/0002_schema_migrations.sql`, `control-plane/README.md`, `docs/data-model.md`, `docs/implementation-status.md`, `docs/operator-runbook.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; default and ingress/external-secret Kubernetes server dry-runs; `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: Replaced repeated untracked startup migration execution with a Postgres advisory-lock-protected runner. Embedded migration files are sorted, checksummed with SHA-256, skipped when already recorded in `schema_migrations`, and rejected on checksum mismatch. Added `0002_schema_migrations.sql`, storage tests for embedded migration ordering/checksums, and docs for immutable migration history plus manual restore/forward-fix rollback boundaries.

## 2026-08-28 02:38:19 ACST

- objective: Reduce API Secret RBAC and agent network-policy blast radius.
- files changed: `operator/cmd/manager/main.go`, `operator/internal/controller/squad_controller.go`, `operator/internal/controller/squad_controller_test.go`, `operator/README.md`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/templates/api-server-rbac.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/templates/operator-deployment.yaml`, `charts/skquad/templates/operator-rbac.yaml`, `charts/skquad/templates/web-deployment.yaml`, `charts/skquad/README.md`, `docs/deployment-operator.md`, `docs/operator-runbook.md`, `docs/security-threat-model.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; rendered RBAC shape check; default and ingress/external-secret Kubernetes server dry-runs; `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: Removed the chart-level API server ClusterRole/ClusterRoleBinding for generated agent Secrets. The operator now creates a per-squad namespace Role/RoleBinding that grants the API server ServiceAccount only generated Secret get/create/patch/update/delete authority in that squad namespace. Squad egress is tightened from broad control-plane namespace ports to pods labeled `api-server` or `llm-gateway` on the named `http` port. Chart-internal API URLs now target the API Service port instead of the pod port. Docs and operator tests now cover the new boundary; registry-derived external egress remains a documented follow-up.

## 2026-08-28 02:24:37 ACST

- objective: Harden OIDC identity, grant scopes, and audit guarantees.
- files changed: `control-plane/internal/auth/oidc.go`, `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `control-plane/README.md`, `docs/api-design.md`, `docs/data-model.md`, `docs/domain-model.md`, `docs/identity-security.md`, `docs/implementation-status.md`, `docs/security-threat-model.md`, `docs/web-app-ux.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; default and ingress/external-secret Kubernetes server dry-runs; `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: OIDC users are keyed by issuer + subject with email/email_verified/name as profile data; explicitly unverified email claims are rejected. User and agent access grants now enforce scoped permissions (`read`, `talk`, `ping`, `add_task`, `admin`, `*`) on the relevant paths, cross-squad denials are audited, and access-grant/agent-permission mutations fail closed if their required pre-mutation audit event cannot be recorded. Docs now describe the shipped boundaries and remaining broader audit-hardening gap.

## 2026-08-28 02:10:48 ACST

- objective: Add message retry, expiry, and dead-letter handling.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `README.md`, `control-plane/README.md`, `agent-runtime/README.md`, `docs/api-design.md`, `docs/collaboration-messaging.md`, `docs/agent-runtime.md`, `docs/data-model.md`, `docs/implementation-status.md`, `docs/operator-runbook.md`, `docs/testing-strategy.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m unittest discover -s tests/integration`; `helm lint charts/skquad`; default and ingress/external-secret Kubernetes server dry-runs; `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: Added message attempt counts, max attempts, retry scheduling, expiry timestamps, and terminal reasons; runtime failure reporting via `/api/v1/agents/me/messages/{id}/fail`; retry-due inbox listing; pending-message wake logic that ignores delivered, expired, and dead messages while preserving scheduled retries; and docs describing remaining delegate/handoff materialization scope.

## 2026-08-28 01:02:44 ACST

- objective: Add CI-runnable integration and end-to-end smoke coverage.
- files changed: `.github/workflows/ci.yml`, `tests/integration/test_smoke.py`, `docs/testing-strategy.md`, `docs/ci-cd.md`, `README.md`, `WORKLOG.md`.
- command/test run: `python3 -m unittest discover -s tests/integration`.
- result: Added a root integration smoke suite that exercises representative control-plane runtime endpoints, Kubernetes outbox and CR-writer paths, operator reconciler contracts, runtime tests, and Helm render wiring. Wired the suite into GitHub Actions as `Integration smoke` and documented fast CI versus cluster-required verification boundaries. Local integration smoke suite passed.

## 2026-08-28 01:09:04 ACST

- objective: Create practical operator install and operations runbook.
- files changed: `docs/operator-runbook.md`, `docs/deployment-operator.md`, `charts/skquad/README.md`, `README.md`, `WORKLOG.md`.
- command/test run: `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system --include-crds`; production-oriented Helm render with external Postgres, OIDC, LiteLLM master-key, LiteLLM database, and provider API-key Secret refs; `git diff --check`.
- result: Added a Kubernetes operations runbook covering Helm install/upgrade, production-oriented values, namespace model, generated Secrets, ingress, troubleshooting, scale-to-zero, runtime readiness, RBAC/security notes, and uninstall guidance. Linked it from deployment, chart, and root documentation. Chart lint/render and whitespace checks passed.

## 2026-08-28 01:16:09 ACST

- objective: Reconcile documentation with the current implementation status.
- files changed: `docs/implementation-status.md`, `README.md`, major `docs/*.md` design documents, `WORKLOG.md`; Kanbunny board updated with new follow-up cards.
- command/test run: `rg` scan for stale status/implementation language; `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system --include-crds`; `python3 -m unittest discover -s tests/integration`; `git diff --check`; Kanbunny board count check.
- result: Added an implementation-status ledger that distinguishes implemented slices from deferred hardening work. Linked major design docs to the ledger, corrected stale overclaims around API Kubernetes writes, audit guarantees, LLM gateway enforcement, and metering, and created focused Kanbunny TODO cards for unresolved review findings. Remaining `rg` hits are intentional boundary/status language.

## 2026-08-27 16:33:03 ACST

- objective: Continue Skquad control-plane implementation.
- files changed: `control-plane/cmd/api/main.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/go.mod`, `control-plane/go.sum`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18080 go run ./cmd/api` with curl smoke checks for `/api/v1/auth/me` and `/healthz`.
- result: Added runnable dev API server with dev auth, squad/agent/board/task REST slice, in-memory development store, and handler tests. Tests and smoke check passed.

## 2026-08-27 16:36:07 ACST

- objective: Continue Skquad control-plane implementation with persistent storage.
- files changed: `control-plane/cmd/api/main.go`, `control-plane/internal/storage/postgres.go`, `control-plane/go.mod`, `control-plane/go.sum`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18082 go run ./cmd/api` with curl smoke checks for squad, agent, task creation and task move.
- result: Added Postgres store selected by `SKQUAD_DATABASE_URL`, embedded idempotent migration execution, and Postgres-backed user/squad/agent/identity/board/task methods. Dev fallback remains working.

## 2026-08-27 16:42:01 ACST

- objective: Continue Skquad control-plane implementation with OIDC authentication.
- files changed: `control-plane/internal/auth/oidc.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/config/config.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/cmd/api/main.go`, `control-plane/go.mod`, `control-plane/go.sum`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18083 go run ./cmd/api` with curl smoke check for `/api/v1/auth/me`.
- result: Added OIDC bearer JWT authenticator, OIDC config validation, first-login user provisioning, role preservation on existing users, and tests for OIDC success/failure paths. Dev auth still returns `platform_admin`.

## 2026-08-27 16:45:37 ACST

- objective: Continue Skquad control-plane implementation with access grants and read authorization.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18084 go run ./cmd/api` with curl smoke check for access-grant routes.
- result: Added access grant create/list/delete endpoints, in-memory and Postgres grant storage methods, granted-user read access checks for squad resources, and tests proving grants allow reads without allowing writes.

## 2026-08-27 16:52:45 ACST

- objective: Continue Skquad control-plane implementation with registry endpoints.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18085 go run ./cmd/api` with curl smoke checks for LLM provider and skill registry routes.
- result: Added admin-only registry write endpoints, authenticated registry reads, in-memory and Postgres persistence for LLM providers and generic resources, and tests for registry CRUD/deprecation and non-admin write rejection.

## 2026-08-27 16:56:15 ACST

- objective: Continue Skquad control-plane implementation with audit and metering reads.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18086 go run ./cmd/api` with curl smoke checks for health, squad create, agent create, squad audit, agent metering, and platform metering summary.
- result: Added squad/agent/platform metering read endpoints, squad/admin audit read endpoints, best-effort audit recording for control-plane mutations, and in-memory/Postgres audit + metering persistence. Tests and smoke check passed.

## 2026-08-27 16:58:39 ACST

- objective: Continue Skquad control-plane implementation with Kubernetes Squad/Agent CR writers.
- files changed: `control-plane/cmd/api/main.go`, `control-plane/internal/config/config.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/cr_writer.go`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18087 go run ./cmd/api` with curl smoke checks for health, squad create, agent create, squad audit, and platform metering summary.
- result: Added optional `SKQUAD_K8S_ENABLED` CR writer startup path, server-side apply/delete writer for documented `skquad.io/v1` Squad and Agent resources, config for CR namespace/token/group/image, and fake-writer handler tests for squad/agent create/update/delete mirroring. Tests and smoke check passed.

## 2026-08-27 17:05:11 ACST

- objective: Continue Skquad control-plane implementation with agent identity and registry permissions.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...`; `SKQUAD_ADDR=127.0.0.1:18088 go run ./cmd/api` with curl smoke checks for health, squad create, agent create, identity create/rotate, LLM provider create, permission set, and squad audit.
- result: Added owner-only agent identity create/rotate endpoints with generated K8s credential and LLM gateway virtual-key refs, in-memory identity persistence, owner-only agent permission list/set endpoints, in-memory/Postgres permission storage, registry-resource validation, audit entries, and handler tests. Tests and smoke check passed.

## 2026-08-27 17:07:15 ACST

- objective: Continue Skquad operator implementation with Kubernetes API types.
- files changed: `operator/internal/api/v1/types.go`, `operator/go.mod`, `operator/go.sum`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go mod tidy`; `go test ./...` in `operator/`.
- result: Added `skquad.io/v1` Squad and Agent Kubernetes API structs, list types, status structs, JSON extension fields for operating model/permissions, and manual `runtime.Object` deep-copy support. Operator module compiles.

## 2026-08-27 19:26:50 ACST

- objective: Continue Skquad operator implementation with scheme registration and the first Squad reconciler.
- files changed: `control-plane/internal/kube/cr_writer.go`, `control-plane/README.md`, `operator/cmd/manager/main.go`, `operator/internal/api/v1/types.go`, `operator/internal/controller/squad_controller.go`, `operator/internal/controller/squad_controller_test.go`, `operator/go.mod`, `operator/go.sum`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go get sigs.k8s.io/controller-runtime@latest`; `go mod tidy`; `go test ./...` in `operator/`.
- result: Added `skquad.io/v1` scheme registration, controller-runtime manager startup with health/readiness probes, a first Squad reconciler that creates and labels the configured squad namespace and writes ready status, and fake-client reconciler tests. Updated the control-plane CR writer to include `Squad.spec.namespace`.

## 2026-08-27 19:29:45 ACST

- objective: Continue Skquad operator implementation with squad namespace base resources.
- files changed: `operator/internal/controller/squad_controller.go`, `operator/internal/controller/squad_controller_test.go`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `operator/`.
- result: Extended the Squad reconciler to create the `skquad-agent` ServiceAccount, default-deny NetworkPolicy, and starter ResourceQuota in each squad namespace. Expanded fake-client tests to verify all base resources.

## 2026-08-27 19:31:29 ACST

- objective: Continue Skquad operator implementation with the first Agent reconciler.
- files changed: `operator/cmd/manager/main.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `operator/`.
- result: Added an Agent reconciler that resolves the owning squad namespace, creates/updates the agent Deployment, applies scale-to-zero replicas from `spec.desiredActive`, uses the squad agent ServiceAccount, sets runtime env vars, and records ready status. Added fake-client tests for active and inactive agents.

## 2026-08-27 19:44:21 ACST

- objective: Continue Skquad operator implementation with agent Secret mounts and chart CRDs.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/cr_writer.go`, `control-plane/internal/kube/cr_writer_test.go`, `operator/internal/api/v1/types.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `operator/README.md`, `docs/deployment-operator.md`, `charts/skquad/README.md`, `charts/skquad/crds/skquad.io_agents.yaml`, `charts/skquad/crds/skquad.io_squads.yaml`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; `kubectl apply --dry-run=server` for both CRDs with lab kubeconfig.
- result: Added optional `credentialSecret` and `virtualKeySecret` fields to Agent CRs, mounted those Secrets read-only into agent Deployments, threaded agent identity refs into control-plane CR writes, added CRD YAML for Squad and Agent resources, and validated tests/chart/CRDs.

## 2026-08-27 19:51:35 ACST

- objective: Continue Skquad chart implementation with operator RBAC and Deployment templates.
- files changed: `charts/skquad/templates/_helpers.tpl`, `charts/skquad/templates/namespace.yaml`, `charts/skquad/templates/operator-serviceaccount.yaml`, `charts/skquad/templates/operator-rbac.yaml`, `charts/skquad/templates/operator-deployment.yaml`, `charts/skquad/values.yaml`, `charts/skquad/README.md`, `docs/deployment-operator.md`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; `helm template skquad charts/skquad -n default --include-crds --set namespace.create=false | kubectl apply --dry-run=server -f -`.
- result: Added Helm helpers, optional namespace creation, operator ServiceAccount, ClusterRole/Binding, hardened operator Deployment with probes and leader-election args, and validation against the lab Kubernetes API via server dry-run.

## 2026-08-27 19:56:32 ACST

- objective: Continue Skquad operator implementation with starter egress allow policies.
- files changed: `operator/internal/controller/squad_controller.go`, `operator/internal/controller/squad_controller_test.go`, `operator/README.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; `helm template skquad charts/skquad -n default --include-crds --set namespace.create=false | kubectl apply --dry-run=server -f -`.
- result: Extended the Squad reconciler to keep default-deny isolation while adding DNS egress to `kube-system` and platform egress back to the control-plane namespace on HTTP/gateway/Postgres ports. Updated fake-client tests and docs.

## 2026-08-27 20:04:07 ACST

- objective: Continue Skquad chart implementation with control-plane/runtime workload templates.
- files changed: `charts/skquad/templates/_helpers.tpl`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/templates/api-server-rbac.yaml`, `charts/skquad/templates/api-server-service.yaml`, `charts/skquad/templates/api-server-serviceaccount.yaml`, `charts/skquad/templates/llm-gateway-configmap.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/templates/llm-gateway-service.yaml`, `charts/skquad/templates/postgres-secret.yaml`, `charts/skquad/templates/postgres-service.yaml`, `charts/skquad/templates/postgres-statefulset.yaml`, `charts/skquad/templates/web-deployment.yaml`, `charts/skquad/templates/web-service.yaml`, `charts/skquad/values.yaml`, `charts/skquad/README.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; `helm template skquad charts/skquad -n default --include-crds --set namespace.create=false | kubectl apply --dry-run=server -f -`.
- result: Added chart-managed API server, LLM gateway, web, and Postgres resources. API server now gets namespaced CR-writer RBAC and a Postgres URL from the chart Secret by default; all rendered resources validate via Kubernetes server dry-run.

## 2026-08-27 20:10:36 ACST

- objective: Continue Skquad chart implementation with ingress and production secret knobs.
- files changed: `charts/skquad/templates/_helpers.tpl`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/templates/ingress.yaml`, `charts/skquad/templates/postgres-secret.yaml`, `charts/skquad/templates/postgres-statefulset.yaml`, `charts/skquad/values.yaml`, `charts/skquad/README.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; Kubernetes server dry-runs for enabled ingress and external Postgres Secret rendering.
- result: Added optional Kubernetes Ingress routing `/api` to the API server and `/` to the web app. Added `postgres.existingSecret`, configurable secret keys, and `apiServer.databaseUrlSecret` so production installs can use pre-created database Secrets instead of chart-managed dev credentials.

## 2026-08-27 20:18:44 ACST

- objective: Continue Skquad agent runtime implementation with the bootstrap contract.
- files changed: `agent-runtime/pyproject.toml`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `agent-runtime/README.md`, `docs/agent-runtime.md`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `python3 -m unittest discover -s tests` in `agent-runtime/`; `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py`; `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; rendered chart server dry-run with ingress enabled.
- result: Replaced the placeholder agent runtime with bootstrap config loading, mounted Secret directory reading, FastAPI health/readiness app factory, and a console script. The Agent reconciler now passes runtime credential path env vars and configures `/healthz` and `/readyz` probes. Runtime tests pass locally with the FastAPI endpoint test skipped because FastAPI is not installed in the ambient Python.

## 2026-08-27 20:18:57 ACST

- objective: Continue Skquad control-plane/runtime implementation with agent-facing task status endpoints.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/config/config.go`, `control-plane/internal/kube/cr_writer.go`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `operator/internal/api/v1/types.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `charts/skquad/crds/skquad.io_agents.yaml`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/values.yaml`, `control-plane/README.md`, `agent-runtime/README.md`, `operator/README.md`, `charts/skquad/README.md`, `docs/api-design.md`, `docs/agent-runtime.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Added agent-authenticated `/api/v1/agents/me` task list/claim/start/complete/block and heartbeat endpoints, with in-memory and Postgres task claim support. Added the runtime control-plane client and `poll_once` idle/busy reporting primitive. Threaded control-plane and LLM gateway URLs through chart values, API server config, Agent CRs, and operator deployment env injection. All checks passed.

## 2026-08-27 20:25:11 ACST

- objective: Continue Skquad control-plane implementation with real agent credential material.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/cr_writer.go`, `control-plane/internal/kube/cr_writer_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `charts/skquad/templates/api-server-rbac.yaml`, `control-plane/README.md`, `charts/skquad/README.md`, `docs/api-design.md`, `docs/data-model.md`, `docs/identity-security.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Agent identity create/rotate now generates random runtime credential material, stores only a SHA-256 verifier hash, writes the raw token to the generated Kubernetes Secret when the CR writer is enabled, and cleans up newly written Secrets on storage failure. Runtime auth now accepts hashed credentials and rejects public credential refs for new identities. The chart grants the API server Secret write/delete RBAC for generated agent credentials. All checks passed.

## 2026-08-27 20:30:20 ACST

- objective: Continue Skquad control-plane/operator scale-up behavior for pending assigned tasks.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/README.md`, `operator/README.md`, `docs/deployment-operator.md`, `docs/kanban-task-lifecycle.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Task assignment, claim, completion, block, move, update, delete, and heartbeat paths now resync the affected agent status from assigned `todo`/`in-progress` work and mirror the Agent CR, setting `desiredActive` true while work remains and false once the agent is idle with no pending assigned work. Added tests for wake-on-assignment and staying busy while another assigned task remains. Updated Kanbunny Control plane implementation card with progress.

## 2026-08-27 20:32:57 ACST

- objective: Continue Skquad operator implementation with idle-timeout-aware scale-down.
- files changed: `operator/internal/api/v1/types.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `charts/skquad/crds/skquad.io_agents.yaml`, `operator/README.md`, `docs/deployment-operator.md`, `docs/kanban-task-lifecycle.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Added `Agent.status.idleSince` and operator logic that keeps an inactive agent Deployment at one replica until `spec.idleTimeout` elapses, then scales to zero. The reconciler clears idle tracking when `desiredActive` becomes true, requeues for the remaining timeout while waiting, and records status reasons for ready/waiting/scaled-to-zero. Added controller tests for waiting and expired idle timeout behavior. Did not edit the Kanbunny operator card because it is already in review.

## 2026-08-27 20:35:38 ACST

- objective: Continue Skquad agent runtime implementation with handler-driven task execution primitives.
- files changed: `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `docs/agent-runtime.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Added `TaskResult`, `TaskHandler`, `run_task_once`, and `run_task_loop` primitives. The runtime can now claim a task, report busy, invoke an injected handler, complete to `in-review` or `done`, block on handler failure/invalid status, then report idle. Added runtime tests for success, handler failure, invalid status, and no-task heartbeat behavior. Updated Kanbunny Agent runtime implementation card with progress.

## 2026-08-27 20:43:52 ACST

- objective: Continue Skquad agent runtime implementation with the default LiteLLM/plugin task handler.
- files changed: `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `operator/README.md`, `docs/agent-runtime.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Added `LiteLLMTaskHandler`, plugin tool schemas/invocation, status marker parsing, and runtime process task-loop startup behind `SKQUAD_TASK_LOOP_ENABLED`. Operator now sets the task-loop env var for agent pods. Full verification passed.

## 2026-08-27 20:50:04 ACST

- objective: Continue Skquad agent runtime implementation with permission-scoped runtime resource discovery.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/README.md`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `docs/api-design.md`, `docs/agent-runtime.md`, `docs/resource-registry.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default chart rendering and ingress/external-secret rendering.
- result: Added agent-authenticated `/api/v1/agents/me/resources` for active granted resource descriptors without provider API-key refs or resource auth refs. Runtime client can list descriptors and the default LiteLLM handler includes them in task context while keeping executable plugin invocation limited to loaded plugins. Full verification passed.

## 2026-08-27 21:08:00 ACST

- objective: Split epic-sized Skquad Kanbunny work into concrete execution cards.
- files changed: `WORKLOG.md`; Kanbunny board `skquad` updated out-of-band.
- command/test run: `curl -s http://kanbunny.lab/api/boards/e5b3865d-1d64-482c-b153-411b84a9b132/cards`; Kanbunny card create/update calls through the local API; board priority recompute.
- result: Created 19 detailed `todo` cards covering control-plane gaps, runtime gaps, LLM gateway, web app, CI/CD, testing, and documentation work. Moved the broad epic cards (`Control plane implementation`, `Agent runtime implementation`, `LLM gateway implementation`, `Web app implementation`, `CI/CD pipeline`, `Testing strategy & implementation`, and `User & operator documentation`) to `in-review` as superseded parent trackers with child-card references. Verified the board now has 19 `done`, 8 `in-review`, 19 `todo`, and 0 `in-progress` cards.

## 2026-08-27 21:09:46 ACST

- objective: Fix runtime virtual-key delivery and readiness semantics.
- files changed: `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/cr_writer_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `operator/README.md`, `docs/identity-security.md`, `docs/agent-runtime.md`, `docs/deployment-operator.md`, `docs/api-design.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering.
- result: Agent identity create/rotate now generates and writes separate Kubernetes Secrets for the runtime credential and LLM gateway virtual key, stores mountable `k8s://...` refs for both, rotates both refs together, and deletes superseded Secrets best-effort. Runtime readiness now requires control-plane/gateway config plus both mounted Secret values when the task loop is enabled, while allowing a reduced readiness path when the task loop is disabled.

## 2026-08-27 21:12:01 ACST

- objective: Align Postgres migrations with the documented data model.
- files changed: `control-plane/internal/storage/migrations/0001_init.sql`, `control-plane/README.md`, `docs/data-model.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering.
- result: Added the pgvector extension plus durable `messages` and `agent_memory` schema foundations to the embedded migration. Updated data-model docs to use the same `to_agent_id` inbox field and to mark message APIs/runtime memory integration as follow-up implementation slices.

## 2026-08-27 21:16:44 ACST

- objective: Implement agent messaging and inbox APIs in the control plane.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/README.md`, `docs/api-design.md`, `docs/collaboration-messaging.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering.
- result: Added durable message domain/storage support, agent-authenticated inbox list/send/ack endpoints, user-facing agent chat enqueue/history endpoints, same-squad messaging, grant-checked cross-squad messaging, audit recording, and pending-message wake/idle mirroring through Agent CR desired activity. Docs now distinguish implemented queue behavior from later runtime inbox draining and delegate/handoff task materialization.

## 2026-08-27 21:25:17 ACST

- objective: Normalize Skquad provider, model, and gateway contracts.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/cr_writer.go`, `control-plane/internal/kube/cr_writer_test.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `operator/internal/api/v1/types.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `charts/skquad/crds/skquad.io_agents.yaml`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `operator/README.md`, `docs/agent-runtime.md`, `docs/api-design.md`, `docs/data-model.md`, `docs/deployment-operator.md`, `docs/domain-model.md`, `docs/llm-gateway.md`, `docs/resource-registry.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering; `git diff --check`.
- result: Added explicit `default_model`/`defaultModel` contract alongside existing provider IDs, persisted it in Postgres, surfaced it through Agent CRs, passed `SKQUAD_DEFAULT_MODEL` into agent pods, and updated the runtime LiteLLM handler to use the model alias while retaining the old provider env as a legacy fallback. LLM provider registry responses now include `default_model`, and runtime resource descriptors include sanitized provider routing metadata without secret refs. Docs now distinguish registry provider IDs from LiteLLM/gateway model aliases.

## 2026-08-27 21:27:42 ACST

- objective: Harden API design cross-cutting behavior documentation and status validation coverage.
- files changed: `control-plane/internal/httpapi/server_test.go`, `docs/api-design.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering; `git diff --check`.
- result: Updated API docs to explicitly defer cursor pagination and persisted idempotency keys instead of claiming they are implemented. Removed the stale `/tasks/:id/assign` route from the documented current API, documented accepted task status semantics, and added handler coverage proving invalid user task moves, invalid agent completion statuses, and invalid heartbeat statuses return the standard error envelope.

## 2026-08-27 21:38:52 ACST

- objective: Add dynamic plugin discovery and loading to the agent runtime.
- files changed: `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `docs/agent-runtime.md`, `docs/plugin-architecture.md`, `WORKLOG.md`.
- command/test run: `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/__init__.py skquad_runtime/runtime.py tests/test_runtime.py` in `agent-runtime/`; `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering; `git diff --check`.
- result: Added importlib-based plugin loading from `SKQUAD_PLUGIN_MODULES`, optional `SKQUAD_ENABLED_PLUGINS` name filtering, plugin interface validation, startup use of loaded plugins for the LiteLLM task handler, and predictable blocked task results for unknown tool calls or plugin invocation failures. Docs now describe supported import specs and the remaining registry package-installation follow-up.

## 2026-08-27 21:47:38 ACST

- objective: Implement task-scoped context and memory access for runtime task execution.
- files changed: `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `README.md`, `control-plane/README.md`, `agent-runtime/README.md`, `docs/api-design.md`, `docs/agent-runtime.md`, `docs/data-model.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering.
- result: Added agent-memory domain/storage support in memory and Postgres stores, added agent-authenticated `/api/v1/agents/me/tasks/{taskID}/context` for assigned-task metadata, granted active resource descriptors, bounded recent scoped memory, and payload limits. Agent completion can now opt in to persisting a bounded summary as memory, and the runtime fetches task context before calling LiteLLM and persists non-empty completion summaries. Docs now describe implemented recent-memory behavior and leave semantic vector search/artifacts as follow-up work.

## 2026-08-27 21:55:05 ACST

- objective: Add runtime inbox draining for agent collaboration.
- files changed: `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `operator/README.md`, `charts/skquad/values.yaml`, `charts/skquad/templates/operator-deployment.yaml`, `charts/skquad/README.md`, `README.md`, `docs/agent-runtime.md`, `docs/collaboration-messaging.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs for default rendering and ingress/external-secret rendering; `git diff --check`.
- result: Added runtime inbox message models, control-plane client methods for pending inbox reads and message acknowledgements, `MessageHandler`/`MessageResult`, `DefaultMessageHandler`, and `run_inbox_once`. The runtime loop now drains a bounded inbox batch and processes at most one task per iteration for fairness. Operator/chart wiring now injects task poll interval, inbox poll interval, and inbox batch size env vars into agent pods. Docs describe at-least-once retry-by-not-acknowledging and leave durable failure counters/dead-letter transitions as follow-up work.

## 2026-08-27 22:06:30 ACST

- objective: Address critical review findings before continuing feature work: operator finalizer cleanup and runtime per-task permission/context refresh.
- files changed: `operator/internal/controller/squad_controller.go`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/squad_controller_test.go`, `operator/internal/controller/agent_controller_test.go`, `operator/README.md`, `charts/skquad/templates/operator-rbac.yaml`, `charts/skquad/README.md`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `docs/deployment-operator.md`, `docs/agent-runtime.md`, `docs/plugin-architecture.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/runtime.py` in `agent-runtime/`; full project verification still pending for this slice.
- result: Added `skquad.io/squad-cleanup` and `skquad.io/agent-cleanup` finalizers plus the operator RBAC needed to update CR finalizers and delete managed resources. Squad deletion now explicitly removes managed base resources and the managed namespace; Agent deletion now explicitly removes the cross-namespace Deployment. Runtime `LiteLLMTaskHandler` no longer caches discovered resources on the long-lived handler and refreshes task context for each task. Loaded plugin modules are now filtered against current task grants before tool schemas are exposed or tool calls are invoked. Docs call out that finalizers are implemented but the transactional Kubernetes outbox is still a required follow-up. Kanbunny corrective card moved to `in-review`; new `Implement transactional Kubernetes outbox worker` follow-up card created in `todo`.

## 2026-08-27 22:20:43 ACST

- objective: Implement the transactional Kubernetes outbox worker for Squad/Agent CR convergence.
- files changed: `README.md`, `control-plane/README.md`, `control-plane/cmd/api/main.go`, `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/kube/outbox_worker.go`, `control-plane/internal/kube/outbox_worker_test.go`, `control-plane/internal/storage/storage.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `docs/api-design.md`, `docs/data-model.md`, `docs/deployment-operator.md`, `docs/identity-security.md`, `operator/README.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; Kubernetes server dry-runs from the `default` namespace for default rendering and ingress/external-secret rendering; `git diff --check`.
- result: Added durable Kubernetes outbox domain/storage models, Postgres table/indexes, in-memory test semantics, and a control-plane worker that leases pending/failed events, applies Squad/Agent CR writes/deletes idempotently, and records applied/failed state with retry scheduling. Squad/Agent create/update/delete/status and identity mutations now enqueue non-secret CR intents with the store mutation, while HTTP handlers no longer fail accepted domain mutations because a CR write is temporarily unavailable. Delete events preserve non-secret payload after rows are removed. Docs now describe accepted-intent semantics and the remaining synchronous boundary for raw credential/virtual-key Secret writes.

## 2026-08-27 22:33:35 ACST

- objective: Implement LiteLLM gateway bootstrap and agent virtual-key provisioning.
- files changed: `README.md`, `control-plane/internal/config/config.go`, `control-plane/internal/httpapi/litellm_client.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/README.md`, `llm-gateway/config.yaml`, `llm-gateway/README.md`, `charts/skquad/values.yaml`, `charts/skquad/templates/_helpers.tpl`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/templates/llm-gateway-secret.yaml`, `charts/skquad/templates/llm-gateway-service.yaml`, `charts/skquad/README.md`, `docs/deployment-operator.md`, `docs/llm-gateway.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; `helm template` default render; Kubernetes server dry-runs in the existing `default` namespace for default and provider-configured gateway renders; `git diff --check`.
- result: Added LiteLLM admin config/env support, chart-managed or external LiteLLM master-key Secret wiring, authenticated LiteLLM proxy bootstrap config, gateway DATABASE_URL wiring, health probes, corrected gateway Service port, and control-plane key generation through LiteLLM `/key/generate` using currently granted active provider model aliases. Raw generated virtual keys are written only to the agent Secret; docs call out remaining metering callback and grant-change key update/revocation follow-ups. Full verification passed.

## 2026-08-27 22:42:40 ACST

- objective: Replace placeholder GitHub Actions docs-listing CI with real validation jobs.
- files changed: `.github/workflows/ci.yml`, `.gitignore`, `README.md`, `docs/ci-cd.md`, `agent-runtime/skquad_runtime/runtime.py`, `web/package.json`, `web/package-lock.json`, `web/next-env.d.ts`, `web/tsconfig.json`, `web/src/app/layout.tsx`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; default and provider-configured `helm template`; `npm ci && NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; GitHub Actions run `https://github.com/rossbrigoli/skquad/actions/runs/33075942532`.
- result: Replaced the docs-only CI workflow with component jobs for Go control-plane, Go operator, Python agent runtime, LLM gateway metadata/config validation, Helm lint/render, and deterministic Next.js web build. The first CI run caught a real FastAPI readiness failure that was hidden locally because FastAPI was not installed; fixed `/readyz` to return explicit `JSONResponse` status codes. Added a minimal valid Next.js root layout, committed web lockfile/TypeScript metadata, documented CI/CD boundaries, and left image build/publish as the separate `Add container build and publish pipeline` follow-up. Final CI passed.

## 2026-08-27 23:00:35 ACST

- objective: Add container build and publish pipeline for Skquad deployable components.
- files changed: `.github/workflows/images.yml`, `control-plane/Dockerfile`, `control-plane/.dockerignore`, `operator/Dockerfile`, `operator/.dockerignore`, `agent-runtime/Dockerfile`, `agent-runtime/.dockerignore`, `llm-gateway/Dockerfile`, `llm-gateway/.dockerignore`, `web/Dockerfile`, `web/.dockerignore`, `charts/skquad/values.yaml`, `charts/skquad/README.md`, `docs/ci-cd.md`, `README.md`, `WORKLOG.md`.
- command/test run: local `podman build` for API server, operator, agent runtime, LLM gateway, and web images; `go vet ./...` and `go test ./...` in `control-plane/`; `go vet ./...` and `go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `npm run build` in `web/`; workflow YAML parse check; `helm lint charts/skquad`; default/provider `helm template`; Kubernetes server-side dry-runs for default and ingress/external-secret/provider renders.
- result: Added deployable image definitions for all charted services and an Images GitHub Actions workflow. Pull requests build all images; pushes to `main` and `v*.*.*` tags publish GHCR images with `sha-*`, `latest`, and semver tags. Docker Hub mirroring is included when repository secrets are configured, but the local GitHub token could not set those secrets (`HTTP 403` on Actions secrets API), so GHCR is the guaranteed publish target. Helm chart defaults now reference the GHCR image family. Local image builds and validation checks passed.

## 2026-08-27 23:11:00 ACST

- objective: Document initial lab GitOps deployment automation for Skquad.
- files changed: `docs/ci-cd.md`, `docs/deployment-operator.md`, `WORKLOG.md`; related GitOps repo changes in `/home/ross/projects/k3s-cluster`.
- command/test run: Kubernetes server-side dry-run of `/home/ross/projects/k3s-cluster/apps/app-skquad.yaml`; documentation diff check pending before commit.
- result: Documented the new lab ArgoCD Application target, its GHCR `latest` image-tag strategy, and the explicit remaining gap: immutable image-tag promotion through GitOps updates or ArgoCD Image Updater.

## 2026-08-27 23:15:00 ACST

- objective: Fix LLM gateway image crash found by the first GitOps deployment.
- files changed: `llm-gateway/pyproject.toml`, `llm-gateway/README.md`, `.github/workflows/ci.yml`, `WORKLOG.md`.
- command/test run: `podman build -t localhost/skquad-llm-gateway:prisma-test ./llm-gateway`; `podman run --rm --entrypoint python localhost/skquad-llm-gateway:prisma-test -c 'import prisma.engine.errors; print(...)'`; LLM gateway metadata validation.
- result: Added explicit `prisma>=0.15` dependency because LiteLLM imports Prisma database error modules during proxy startup with persistent key state. CI metadata validation now requires the dependency so the crash is caught before deployment.

## 2026-08-28 00:25:00 ACST

- objective: Generate LiteLLM Prisma client artifacts in the gateway image and strengthen CI so the lab startup failure is caught before deployment.
- files changed: `.github/workflows/ci.yml`, `llm-gateway/Dockerfile`, `llm-gateway/README.md`, `docs/ci-cd.md`, `WORKLOG.md`.
- command/test run: `podman build -t localhost/skquad-llm-gateway:prisma-generated ./llm-gateway`; `podman run --rm --entrypoint python localhost/skquad-llm-gateway:prisma-generated -c "..."`; workflow YAML parse check; `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system`.
- result: Gateway image now installs `libatomic1`, runs `prisma generate` against LiteLLM's packaged Prisma schema during image build, and CI builds/smoke-tests the gateway image with a real `python -c` check for generated Prisma client artifacts.

## 2026-08-28 00:39:00 ACST

- objective: Add a LiteLLM gateway startup probe window after the lab deployment showed runtime database/bootstrap preparation exceeded the zero-delay liveness probe.
- files changed: `charts/skquad/values.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/README.md`, `WORKLOG.md`.
- command/test run: `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system`; `helm template skquad charts/skquad --namespace skquad-system | kubectl apply --dry-run=server -n skquad-system -f -`.
- result: Added configurable `llmGateway.probes` values with a default startup probe that gives LiteLLM up to 10 minutes to finish persistent proxy startup before liveness restarts are allowed.

## 2026-08-28 00:45:00 ACST

- objective: Separate LiteLLM persistent state from the Skquad control-plane schema after the lab deployment exposed Prisma P3005 on the non-empty `public` schema.
- files changed: `charts/skquad/values.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/README.md`, `llm-gateway/README.md`, `WORKLOG.md`.
- command/test run: rendered gateway env inspection; `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system`; `helm template skquad charts/skquad --namespace skquad-system | kubectl apply --server-side --field-manager=argocd-controller --force-conflicts --dry-run=server -n skquad-system -f -`.
- result: Chart-managed Postgres now gives LiteLLM a `DATABASE_URL` targeting `schema=litellm`, external LiteLLM DB URLs can be provided separately from the API server DB URL, and the gateway gets writable `LITELLM_MIGRATION_DIR=/tmp/litellm-migrations`.

## 2026-08-28 01:12:00 ACST

- objective: Fix the LiteLLM gateway image/runtime smoke coverage after lab still exposed a missing Prisma query-engine boundary.
- files changed: `.github/workflows/ci.yml`, `llm-gateway/Dockerfile`, `llm-gateway/README.md`, `charts/skquad/README.md`, `docs/ci-cd.md`, `WORKLOG.md`.
- command/test run: `podman build -t localhost/skquad-llm-gateway:prisma-fetch ./llm-gateway`; disposable Postgres-backed Prisma connection smoke test; disposable Postgres-backed LiteLLM startup/readiness smoke test.
- result: Gateway image now fetches Prisma query-engine binaries into the non-root runtime user's cache during build. CI now feeds Python heredocs with interactive stdin, verifies the generated Prisma client can connect to Postgres, and starts the actual LiteLLM proxy against Postgres until readiness passes.

## 2026-08-28 01:28:00 ACST

- objective: Remove ArgoCD StatefulSet drift for the bundled development Postgres chart.
- files changed: `charts/skquad/templates/postgres-statefulset.yaml`, `WORKLOG.md`.
- command/test run: `helm lint charts/skquad`; `helm template skquad charts/skquad --namespace skquad-system`; Kubernetes server-side dry-run against the lab API.
- result: The Postgres StatefulSet template now renders Kubernetes default pod fields, termination message fields, PVC template `apiVersion`/`kind`, and `volumeMode` so ArgoCD server-side apply comparison is stable.

## 2026-08-28 00:07:30 ACST

- objective: Add runtime execution observability and configurable execution limits.
- files changed: `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/skquad_runtime/__init__.py`, `agent-runtime/tests/test_runtime.py`, `agent-runtime/README.md`, `operator/internal/controller/agent_controller.go`, `operator/internal/controller/agent_controller_test.go`, `charts/skquad/values.yaml`, `charts/skquad/templates/operator-deployment.yaml`, `charts/skquad/README.md`, `operator/README.md`, `docs/agent-runtime.md`, `docs/observability-metering.md`, `docs/deployment-operator.md`, `WORKLOG.md`.
- command/test run: `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `helm lint charts/skquad`; default Helm render; Kubernetes server-side dry-run against the lab API; `npm ci && NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`.
- result: Added in-process runtime counters, `/status`, dependency-free Prometheus text at `/metrics`, bounded handler execution via `SKQUAD_TASK_TIMEOUT_SECONDS`, LiteLLM step cap via `SKQUAD_MAX_LLM_STEPS`, completion summary cap via `SKQUAD_TASK_SUMMARY_MAX_CHARS`, structured runtime logs, chart/operator env propagation, and docs describing the execution limits and metrics surface.

## 2026-08-28 00:24:39 ACST

- objective: Integrate LiteLLM gateway metering callbacks and audit hooks.
- files changed: `.github/workflows/ci.yml`, `README.md`, `agent-runtime/README.md`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `charts/skquad/README.md`, `charts/skquad/templates/api-server-deployment.yaml`, `charts/skquad/templates/llm-gateway-deployment.yaml`, `charts/skquad/values.yaml`, `control-plane/README.md`, `control-plane/internal/config/config.go`, `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `control-plane/internal/storage/postgres.go`, `docs/agent-runtime.md`, `docs/api-design.md`, `docs/ci-cd.md`, `docs/data-model.md`, `docs/llm-gateway.md`, `docs/observability-metering.md`, `llm-gateway/Dockerfile`, `llm-gateway/README.md`, `llm-gateway/config.yaml`, `llm-gateway/skquad_litellm_callbacks.py`, `WORKLOG.md`.
- command/test run: `go test ./internal/httpapi ./internal/storage` and `go vet ./... && go test ./...` in `control-plane/`; `go vet ./... && go test ./...` in `operator/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py tests/*.py` in `agent-runtime/`; `python3 -m py_compile skquad_litellm_callbacks.py` in `llm-gateway/`; gateway metadata/config validation; `podman build -t localhost/skquad-llm-gateway:metering ./llm-gateway`; containerized callback import smoke test; `helm lint charts/skquad`; default Helm render; Kubernetes server-side dry-run against the lab API; `npm ci && NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `git diff --check`.
- result: Added an internal gateway callback token, `POST /api/v1/gateway/metering` ingestion, task-attributed metering rows, best-effort system audit entries for successful usage/failures, runtime LiteLLM metadata propagation, and a LiteLLM CustomLogger callback packaged in the gateway image. The chart wires callback token/control-plane URL into API and gateway pods, docs now describe implemented metering behavior and remaining key-refresh/revocation gaps, and CI now imports the Skquad LiteLLM callback inside the built gateway image.

## 2026-08-28 01:03:00 ACST

- objective: Build the first authenticated Skquad web app shell.
- files changed: `README.md`, `charts/skquad/README.md`, `charts/skquad/templates/web-deployment.yaml`, `charts/skquad/values.yaml`, `docs/ci-cd.md`, `web/.eslintrc.json`, `web/README.md`, `web/package.json`, `web/package-lock.json`, `web/src/app/globals.css`, `web/src/app/layout.tsx`, `web/src/app/page.tsx`, `web/src/lib/api.ts`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; `helm lint charts/skquad`; default Helm render; Kubernetes server-side dry-run against the lab API; local `next start` on `127.0.0.1:3010`; `curl http://127.0.0.1:3010`; `npm audit --omit=dev --json`.
- result: Replaced the placeholder page with a responsive authenticated application shell, top-level navigation, dev/bearer auth state, configurable browser API base via `NEXT_PUBLIC_SKQUAD_API_BASE_URL`, an API client foundation, `/auth/me` and `/squads` loading, and bounded loading/empty/error states. Added deterministic Next ESLint configuration. Browser screenshot verification was not completed because Playwright was present without an installed browser binary and no system browser was available. Production dependency audit still reports two high-severity findings in the current Next/PostCSS tree; created Kanbunny follow-up `Upgrade web dependencies for Next/PostCSS audit findings`.

## 2026-08-28 00:45:24 ACST

- objective: Implement first-pass squad, agent, and task UI workflows.
- files changed: `README.md`, `docs/ci-cd.md`, `docs/web-app-ux.md`, `web/README.md`, `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/lib/api.ts`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`.
- result: Added typed browser API mutation helpers and replaced the remaining squad/agent/task placeholders with first-pass operational workflows. The web app can now create squads, update squad mission text, add agents, create/rotate agent identities, view selected agent chat history, enqueue consult messages, create tasks, move tasks across Kanban statuses, reassign tasks, and delete tasks. Docs now distinguish implemented web workflows from remaining registry/grants/metering/audit/admin work.

## 2026-08-28 00:58:00 ACST

- objective: Implement first-pass registry, grants, and admin UI workflows.
- files changed: `README.md`, `docs/ci-cd.md`, `docs/web-app-ux.md`, `web/README.md`, `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/lib/api.ts`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`.
- result: Added web UI for loading registry catalogs, registering/deprecating LLM providers and generic registry resources, granting/revoking registry resources for the selected agent, creating/revoking squad access grants, and showing platform audit plus metering summary in the admin view. Docs now describe the implemented first-pass registry/grant/admin surfaces and remaining richer UX work.

## 2026-08-28 01:24:40 ACST

- objective: Upgrade web dependencies for Next/PostCSS audit findings.
- files changed: `web/package.json`, `web/package-lock.json`, `web/eslint.config.mjs`, `web/.eslintrc.json`, `web/next-env.d.ts`, `web/tsconfig.json`, `web/README.md`, `docs/implementation-status.md`, `WORKLOG.md`.
- command/test run: `npm ci`; `npm audit --audit-level=moderate`; `npm run lint`; `NEXT_TELEMETRY_DISABLED=1 npm run build`; `git diff --check`.
- result: Upgraded the web app to Next.js 16.3.3 and ESLint 9, replaced the removed `next lint` path with ESLint flat config, accepted Next 16's generated TypeScript defaults, and cleared the Next/PostCSS audit findings.

## 2026-08-28 01:51:36 ACST

- objective: Add task execution leases and durable results.
- files changed: `README.md`, `agent-runtime/README.md`, `agent-runtime/skquad_runtime/runtime.py`, `agent-runtime/tests/test_runtime.py`, `control-plane/README.md`, `control-plane/internal/domain/types.go`, `control-plane/internal/httpapi/server.go`, `control-plane/internal/httpapi/server_test.go`, `control-plane/internal/storage/memory.go`, `control-plane/internal/storage/migrations/0001_init.sql`, `control-plane/internal/storage/postgres.go`, `control-plane/internal/storage/storage.go`, `docs/agent-runtime.md`, `docs/api-design.md`, `docs/data-model.md`, `docs/implementation-status.md`, `docs/kanban-task-lifecycle.md`, `docs/testing-strategy.md`, `WORKLOG.md`.
- command/test run: `go test ./...` in `control-plane/`; `python3 -m unittest discover -s tests` and `python3 -m py_compile skquad_runtime/*.py` in `agent-runtime/`.
- result: Added `task_executions` with worker IDs, active leases, fencing tokens, and terminal result summaries. Runtime claims now receive execution metadata, busy heartbeats can extend the lease, and complete/block calls require the execution fence. Stale completion fences are rejected with conflict. Durable task result summaries are stored atomically with task terminal status before optional best-effort memory persistence.

## 2026-09-02 (Christian/Claude)

- objective: Improve UI — enterprise white/orange theme and squad-centric navigation (Kanbunny card "Improve UI").
- files changed: `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/components/TopNav.tsx`, `web/src/components/Sidebar.tsx`, `web/src/components/SquadsSection.tsx`, `web/src/components/RegistrySection.tsx`, `web/src/components/AdminSection.tsx`, `web/src/components/shared.tsx`, `docs/web-app-ux.md`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; visual smoke via local dev server (desktop and mobile viewports).
- result: Replaced the teal/dark-sidebar shell with a white/light-grey + orange theme. Added a top navbar with brand, open-task/mode/API-connectivity status pills, and a profile avatar dropdown (identity, role, token form). Main menu is now Squads, Registry (subsections per resource type: LLM Providers, Skills, Tools, APIs, Knowledge Bases, Project Workspaces), and Admin — Admin rendered only for `platform_admin` (dev mode auto-promotes, so visible in DEV). Removed the Squads/Agents count tiles and the Agents/Tasks top-level menus; agents, tasks, and access grants now live as tabs inside the selected squad's detail view, so agents are always created inside a squad. Split the monolithic page into presentational components under `web/src/components/`.

## 2026-09-02 (Christian/Claude) - agent visibility

- objective: Make agent work visible in the web UI without control-plane changes, using data the API already returns.
- files changed: `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/components/SquadCockpit.tsx`, `web/src/components/SquadsSection.tsx`, `web/src/components/shared.tsx`, `web/src/lib/api.ts`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; scripted headless-Chrome verification against a mock control plane (filter persistence, delivery states, console/network errors, mobile overflow measurement).
- result: Added a squad cockpit on the Overview tab (agent states, work in flight, squad spend, tasks done, plus a recent-activity feed) wired to the previously unused `GET /squads/{id}/metering` and `GET /squads/{id}/audit`. Task cards now show live execution state derived from the existing lease fields (running vs stalled, naming the worker) and mark agent-created tasks. The agents table gained a cost column from the unused `GET /agents/{id}/metering` and status pills that distinguish idle/busy/paused/error. Chat now surfaces message delivery state (attempt counts, retry due/scheduled, expiry, dead-letter reason). The board gained assignee and in-flight filters with per-squad localStorage persistence. No API or control-plane changes.

## 2026-09-02 (Christian/Claude) - PR review fixes

- objective: Address Sherlock's two review findings on the web UI redesign PR.
- files changed: `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/components/RegistrySection.tsx`, `WORKLOG.md`.
- command/test run: `npm run lint` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; scripted before/after regression checks against a mock control plane, plus a sweep of all five registry subsections.
- result: The registry create route is now derived from the visible subsection instead of `resourceForm.type`, and the `type` field was removed from the form state entirely so the two can no longer drift; the form also clears when the subsection changes. Reproduced the original defect first (heading "Register Tool" while posting to `/registry/skills`) and confirmed it is gone. The sidebar no longer uses a fixed `top: 56px` sticky offset below 900px, where the top nav wraps to 98px tall and caused a measured 42px overlap; it is now static there, matching desktop, where it was never sticky.

## 2026-09-12 (Christian/Claude) - squad LLM selection

- objective: Take LLM providers out of Resources and make the LLM part of creating a squad, per Ross's feedback.
- files changed: `web/src/app/globals.css`, `web/src/app/page.tsx`, `web/src/components/AdminSection.tsx`, `web/src/components/RegistrySection.tsx`, `web/src/components/Sidebar.tsx`, `web/src/components/SquadsSection.tsx`, `web/src/components/shared.tsx`, `web/src/components/shared.test.ts`, `web/src/lib/api.ts`, `docs/api-design.md`, `docs/web-app-ux.md`, `WORKLOG.md`.
- command/test run: `npm ci`, `npm run lint`, `npx tsc --noEmit`, `npm run test:coverage` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; a 37-check headless-Chrome run against a stateful mock control plane that asserts on the request bodies the UI sends, including an injected grant failure.
- result: LLM Providers is no longer a Resources subsection; provider registration and deprecation moved to Admin, whose catalog now lists each provider's models. Create Squad picks a provider and model (first active provider preselected, deprecated ones hidden), stored in the squad's `operating_model.llm` because the control plane has no squad-level LLM field; the Overview tab can set or change it later, merging so other operating-model keys survive. Add Agent inherits the squad's provider, offers only that provider's models (mirroring the gateway's allowed-model rule), and is blocked with a specific reason when the squad LLM is unset, unknown, deprecated or has no models. Because creating an agent does not write grants, the provider is granted in a second call; a failure there is reported without hiding the new agent. LLM Provider is gone from agent resource grants and existing LLM grants are read-only, so an "Apply squad LLM" action replaces the removed path for agents created earlier: it sets the agent's provider and a served model and swaps its LLM grant while keeping other grants, and tells the user to rotate an existing identity since grant changes reach the gateway only on key re-provisioning. Unit coverage rose to ~94.8% statements. No control-plane changes.

## 2026-09-12 (Christian/Claude) - create forms as dialogs

- objective: Act on Ross's feedback that create forms should be a button that opens a modal window rather than a permanently visible panel.
- files changed: `web/src/components/Modal.tsx` (new), `web/src/components/SquadsSection.tsx`, `web/src/components/RegistrySection.tsx`, `web/src/components/AdminSection.tsx`, `web/src/components/shared.tsx`, `web/src/components/shared.test.ts`, `web/src/app/page.tsx`, `web/src/app/globals.css`, `docs/web-app-ux.md`, `WORKLOG.md`.
- command/test run: `npm run lint`, `npx tsc --noEmit`, `npm run test:coverage` and `NEXT_TELEMETRY_DISABLED=1 npm run build` in `web/`; a 56-check headless-Chrome run against a mock control plane that can fail or delay the next matching write and switch the user's role.
- result: Seven create forms (squad, agent, task, access grant, agent resource grant, per-type resource, LLM provider) now open from a "+ New ..." or "+ Register ..." button in their list header, in a native `<dialog>` via `showModal()` with no new dependency. A dialog closes only when the save succeeds; errors appear inside it with the input kept, because the handlers now return an error message (via a new `runFormAction`) instead of writing to the page banner hidden behind the dialog. Saving shows a pending state and locks the dialog, and a ref guards against a double submit that React state alone would let through. Escape, Cancel and the close button dismiss it, a backdrop click does not, and drafts survive being dismissed. Focus starts on the first editable field and returns to the trigger, which registers itself through the click event because Safari does not focus a button on click. Below 900px the dialog is a bottom sheet. An agent whose LLM grant fails after creation closes the dialog and is reported in the banner, so a retry cannot duplicate it. With the form columns gone, lists and the task board use the full width. Squad settings and the agent chat composer stay inline; delete confirmations still use `window.confirm`.
## 2026-09-02 23:55 ACST — Fix dead live-execution UI from PR #1
- **Objective:** make the "live agent work" feature actually work (board never carried lease fields) and fix review findings.
- **Files changed:**
  - `control-plane/internal/storage/storage.go` — new `ListBoardTaskExecutions` in `TaskStore`
  - `control-plane/internal/storage/memory.go`, `postgres.go` — implementations (active attempts incl. lapsed leases, board-scoped)
  - `control-plane/internal/httpapi/server.go` — `getBoard` attaches execution state; `attachExecutionState` deliberately omits `fencing_token`
  - `control-plane/internal/httpapi/server_test.go` — `TestBoardExposesActiveExecutionState`
  - `web/src/components/shared.tsx` — treat Go zero timestamp as "no lease"
  - `web/src/components/SquadsSection.tsx` — worker label (`<agent id>:<uuid>`), reset stale persisted assignee filter
  - `web/src/app/page.tsx` — metering/audit fetches gated on the tab that renders them (kills N+1 fan-out)
  - `web/src/components/SquadCockpit.tsx`, `web/src/app/globals.css` — owner-only panels degrade quietly instead of erroring
- **Commands/tests run:** `go vet ./...`; `go test ./...` (green); ad-hoc Postgres 16 + pgvector container test of `ListBoardTaskExecutions` (claim → 1 row, other board → 0, after complete → 0), container and temp test file removed; `npm run lint`; `NEXT_TELEMETRY_DISABLED=1 npm run build`.
- **Result:** lease state now reaches the UI; fencing tokens stay server-side; web lint/build clean.

## 2026-09-03 09:45 ACST — Spec the task execution reaper
- **Objective:** spec out the open item "expired task executions stay `status='active'` forever (no reaper)".
- **Files changed:**
  - `docs/execution-reaper.md` — new spec (v1, proposed)
- **Grounding (read-only):** `task_executions` schema (CHECK already includes `expired` — no migration needed); `ClaimNextTask` lazy per-agent reclaim (`claimReclaimableInProgress`); `HeartbeatTaskExecution`/`CompleteTaskExecution` fencing conditions; `defaultTaskExecutionLease = 2m` in `httpapi/server.go`; agent-runtime heartbeats only at claim/complete (no in-flight heartbeat — identified as hard prerequisite); outbox worker as the background-loop template; `kanban-task-lifecycle.md` already promises lease-based crash recovery.
- **Spec shape:** Part A = runtime in-flight heartbeat thread (new `SKQUAD_HEARTBEAT_INTERVAL_SECONDS`, default 40s); Part B = `ReapExpiredTaskExecutions(ctx, cutoff)` on both stores (two conditional statements in one tx; `NOT EXISTS` guard so a task with a fresh live attempt is not yanked to `todo`), worker loop `RunExecutionReaper` (interval 30s, grace 120s → reap ≈4 min after last heartbeat), idempotent under ≥2 replicas, no new API surface.
- **Result:** spec committed to docs (uncommitted); rollout order Part A → Part B; test plan covers storage parity, fencing races, and a kill -9 integration check.

## 2026-09-03 16:10 ACST — Part A: runtime in-flight lease heartbeat
- **Objective:** implement spec Part A from `docs/execution-reaper.md` — keep the execution lease alive while a task handler runs, so the reaper (Part B) never kills live long-running tasks.
- **Files changed:**
  - `agent-runtime/skquad_runtime/runtime.py` — new `TaskLeaseHeartbeat` context manager (daemon thread, `skquad-lease-heartbeat`, tick = `heartbeat("busy", task)` with execution_id + fencing token; failures logged + retried next tick; bounded join in `__exit__` before terminal calls); `BootstrapConfig.heartbeat_interval_seconds` (env `SKQUAD_HEARTBEAT_INTERVAL_SECONDS`, default 40s); `run_task_once` wraps `handle_task_with_timeout` in the context manager.
  - `agent-runtime/tests/test_runtime.py` — 4 new tests: lease kept alive during long task (≥1 in-flight tick, terminal idle last); heartbeat thread stopped on success/timeout/exception paths; handler survives failing ticks; config default 40.0 + env override. New fakes: `TimestampedHeartbeatClient`, `FailingTickHeartbeatClient`.
  - `agent-runtime/README.md` — documented the in-flight heartbeat behaviour and env var.
- **Commands/tests run:** `python3 -m unittest discover -s tests` → 43 tests OK (2 pre-existing fastapi skips); `python3 -m py_compile` on runtime + test modules.
- **Result:** Part A complete. A live, connected worker now refreshes its 2-minute lease every 40s for the whole duration of the work; two consecutive missed ticks are required before the lease lapses. Ready for Part B (control-plane reaper).

## 2026-09-03 19:55 ACST — Part B: control-plane execution reaper
- **Objective:** implement spec Part B from `docs/execution-reaper.md` — expire lapsed task executions and re-queue stuck tasks so dead workers do not leave work in-progress forever.
- **Files changed:**
  - `control-plane/internal/storage/storage.go` — `ReapExpiredTaskExecutions(ctx, cutoff)` added to `TaskStore`.
  - `control-plane/internal/storage/postgres.go` — implementation: two conditional statements in one tx (expire lapsed `active` attempts; re-queue `in-progress` → `todo` only when no live attempt remains, via `NOT EXISTS` guard).
  - `control-plane/internal/storage/memory.go` — matching implementation under the store lock (reuses `taskHasActiveExecutionLocked`).
  - `control-plane/internal/config/config.go` — `ReaperInterval`/`ReaperGrace` + `envSeconds` helper (`SKQUAD_REAPER_INTERVAL_SECONDS`=30, `SKQUAD_REAPER_GRACE_SECONDS`=120).
  - `control-plane/internal/httpapi/reaper.go` — new `RunExecutionReaper` ticker loop (cutoff = now - grace; log-and-continue on error; idempotent under replicas).
  - `control-plane/cmd/api/main.go` — reaper started unconditionally (dev parity).
  - `control-plane/internal/storage/memory_test.go` — 4 reaper tests (cutoff semantics, idempotency, heartbeat-wins, live-attempt guard, completed-skip) + `mustCreateMemoryTestTask` helper.
  - `control-plane/internal/httpapi/server_test.go` — board-after-reaper shows task re-queued to todo with no execution state; worker loop test (reaps lapsed 1ms lease, stops on ctx cancel).
  - `docs/execution-reaper.md` — status → Implemented + implementation notes (incl. the deliberate cutoff-vs-grace deviation).
  - `docs/implementation-status.md`, `docs/agent-runtime.md` — reaper + in-flight heartbeat noted.
- **Commands/tests run:** `go build ./...`, `go vet ./...`, `go test ./...` (all ok); live pgvector/pg16 container verification of the Postgres SQL (cutoff semantics, idempotency, two-active-attempt guard) — container + temp test removed after; runtime suite still 43 ok.
- **Result:** Part B complete. A dead worker's task is now re-queued to `todo` within lease + grace + interval (≈4.5 min default); fencing invariants preserved; no migration, no new API surface. Both spec parts implemented — ready for commit + GitOps deploy.

## 2026-09-03 22:05 ACST — Coverage baseline measurement (Sherlock)
- **Objective:** report current test coverage for every skquad component.
- **Files changed:** none (measurement only; profiles written to /tmp).
- **Commands run:** `go test ./... -coverpkg=./... -coverprofile=...` + `go tool cover -func`; stdlib `trace` harness for Python (no pytest/coverage on host at the time).
- **Result:** control-plane 49.0% (1762/3594 stmts), operator 72.3% (230/318), agent-runtime ~54% by trace approximation (later measured 83% with coverage.py), llm-gateway no unit tests, web no tests. CI collected no coverage at all. Four Kanbunny cards created (coverage work).

## 2026-09-03 22:20 ACST — Postgres-backed store conformance tests
- **Objective:** exercise the SQL store in CI so lease/fencing/reaper/outbox semantics are actually tested (card 27c02902).
- **Files changed:** `control-plane/internal/storage/postgres_parity_test.go` (new, 9 tests).
- **Command/test run:** local `pgvector/pgvector:pg16` podman container + `SKQUAD_TEST_DATABASE_URL=... go test ./internal/storage/... -run TestPostgresStore -v` → 9 PASS; full `go vet ./... && go test ./...` clean.
- **Result:** covers claim/heartbeat/complete fencing, reaper (expiry, idempotency, heartbeat-wins, live-attempt guard, completed-skip), access-grant evaluation, agent-memory trust + 1536-dim embedding round-trip + semantic ranking, outbox lease/retry/applied, task listing/positions, conflict/not-found mapping. control-plane coverage 49.0% → 57.9%. Tests skip when no DSN is set.

## 2026-09-03 22:30 ACST — Config + OIDC unit tests
- **Objective:** cover security-relevant config validation and OIDC token handling (card 72b95a4a).
- **Files changed:** `control-plane/internal/config/config_test.go`, `control-plane/internal/auth/oidc_test.go` (both new).
- **Command/test run:** `go vet ./... && go test ./internal/config/... ./internal/auth/... -v` → config 7 PASS, auth 4 top-level + 18 subtests PASS.
- **Result:** config defaults/overrides/env coercion (bool, duration, seconds incl. negative→default, zero respected), LiteLLM admin URL fallback, auth-mode and OIDC issuer/audience validation errors. OIDC tested against an in-process fake provider (discovery + JWKS, locally signed RS256 JWTs): happy path claim normalisation, name fallbacks, omitted `email_verified`, and rejection of wrong audience/issuer, expired, not-yet-valid, unverified, missing email, garbage and tampered tokens.

## 2026-09-03 22:40 ACST — Vitest suite for the web logic layer
- **Objective:** give the frontend a test runner plus tests for decision logic (card 949ce478).
- **Files changed:** `web/vitest.config.ts`, `web/src/lib/api.test.ts` (10 tests), `web/src/components/shared.test.ts` (26 tests), `web/package.json` (+vitest, +coverage-v8, test scripts), `web/eslint.config.mjs` (ignore generated coverage output).
- **Command/test run:** `npm test` → 36 passed; `npm run test:coverage` → api.ts 100%, shared.tsx 86.2% (StateNotice untested), thresholds statements/lines/functions 85, branches 90 pass; `npx tsc --noEmit` clean; `npm run lint` clean; `NEXT_TELEMETRY_DISABLED=1 npm run build` succeeded.
- **Result:** API client base-URL handling, header construction (auth omitted when blank, content-type only with body), 204 handling and error-message mapping covered; UI helpers for lease state (incl. Go zero-time), cost/token formatting, relative time and message delivery notes covered.

## 2026-09-03 22:45 ACST — CI coverage collection and ratchet floors
- **Objective:** make CI measure and enforce coverage, and run the Postgres store tests there (cards 5cf415da + 27c02902 CI half).
- **Files changed:** `.github/workflows/ci.yml` (pgvector service for control-plane; `-coverpkg` profiles + gate for both Go jobs; coverage.py + `--fail-under=80` for agent-runtime; `npm run test:coverage` for web; artifacts per component), `scripts/go-coverage-gate.py` (new), `.gitignore` (coverage output).
- **Command/test run:** `python3 -c "yaml.safe_load(...)"` OK; gate verified against real profiles (57.90% control-plane, 72.33% operator) and confirmed to exit 1 below the floor.
- **Result:** floors set at control-plane 55%, operator 70%, agent-runtime 80%, web 85% statements — each a few points under current actuals so regressions fail CI while headroom remains. Pushed as `b2918ba..6d32fa9`; CI run pending verification.

## 2026-09-03 23:1x ACST — GitHub Actions Node 20 deprecation bump (card 9cd93d67)
- **Objective:** Remove Node 20 deprecation warnings from CI by moving all pinned actions to Node 24 runtimes.
- **Files changed:** `.github/workflows/ci.yml`, `.github/workflows/images.yml`
- **Investigation:** Verified `runs.using` for every currently pinned action — all 10 were `node20`. Confirmed latest majors via GitHub releases API and read each major's breaking-change notes.
- **Bumps:** checkout v4→v7, upload-artifact v4→v7, setup-python v5→v7, setup-go v5→v7, setup-node v4→v7, azure/setup-helm v4→v5, docker/build-push-action v6→v7, docker/login-action v3→v4, docker/metadata-action v5→v6, docker/setup-buildx-action v3→v4. All target versions report `using: node24`.
- **Also:** web job `node-version` "20"→"22" (Node 20 is EOL; Next 16.3.3 requires `>=20.9.0`, local dev already on Node 22).
- **Risk review:** checkout v7 blocks fork checkout for `pull_request_target`/`workflow_run` — we only use `pull_request`, unaffected. setup-node v6 "limit automatic caching to npm" — we use `cache: npm`. upload-artifact v5 name-uniqueness — our artifact names are already unique per job. docker/* breaking changes are runtime/ESM plus unused env vars and legacy inputs.
- **Command run:** `python3 -c "import yaml; yaml.safe_load(...)"` on both workflows → YAML OK.
- **Result:** Workflows parse clean; no node20-pinned actions remain.
- **Out of scope / flagged:** `web/Dockerfile` still uses `node:20-alpine` (changes the *shipped* runtime, not just CI) — left for Ross to approve separately.

## 2026-09-04 00:4x ACST — httpapi authz/task-lifecycle coverage + CI toolchain fix (card 6c1dec92)
- **Objective:** Close the largest coverage hole: authorization decisions and task-lifecycle error paths in `control-plane/internal/httpapi/server.go`.
- **Files changed:** `control-plane/internal/httpapi/server_gaps_test.go` (new, 17 tests), `control-plane/internal/httpapi/server.go` (removed dead `upsertAgentCR`, zero callers), `.github/workflows/ci.yml` (control-plane gate 55→62; integration-smoke `go-version-file` → `operator/go.mod`).
- **Commands run:** `go vet ./...`, `go test ./internal/httpapi/`, `go test ./... -coverpkg=./... -coverprofile=...`, `python3 ../scripts/go-coverage-gate.py ... --min 62`.
- **Results:** all green. Local coverage (Postgres-backed tests skipped) 50.98% → 56.05%; CI coverage 60.4% → **65.19%** with floor 62 verified passing.
- **CI breakage found and fixed:** setup-go v7 pins `GOTOOLCHAIN=local`. integration-smoke resolved Go 1.23 from `control-plane/go.mod` but also builds the operator module (`go 1.26.0`), so every operator test died with `go.mod requires go >= 1.26.0 (running go 1.23.12)`. Pointed that job at `operator/go.mod` (the higher requirement).
- **Remaining 0% in server.go:** only `noopCRWriter.{UpsertSquad,DeleteSquad,UpsertAgent,DeleteAgent}` — required to satisfy the CRWriter interface but never invoked on the Server path (the outbox worker owns those writes).

## Verification summary (all four cards)
- CI run 33771973937 on main: all 7 jobs success (Control plane, Operator, LLM gateway, Agent runtime, Web, Helm chart, Integration smoke).
- Coverage floors now: control-plane 62 (actual 65.19), operator 78 (actual 79.87), llm-gateway 90 (actual 100).
- Commits: 3fdba09 (actions node24), 6f7e033 (operator tests), 4482c59 (gateway tests + 2 bug fixes), 080e047 (CI toolchain fix), a1f1a9a (httpapi tests + dead code removal), gateway path-layout fix, gate raise.

## 2026-09-04 10:4x ACST — Fix agent chat: LLM-backed replies + history endpoint + system prompt (card 59f08486)
- **Objective:** Kanbunny `59f08486-f15a-41c6-b929-c092fa54ae5b` — "BUG: The Agent chat is not working. All messages go to pending only and never reach an LLM provider." Root cause: the runtime inbox used `DefaultMessageHandler`, a stub that acks user `consult` chat messages without any LLM call, so no reply was ever produced. Card also asks for agent attributes (Name/Role/System Prompt/LLM Provider) and a real-time chat window.
- **Root cause:** `createAgentChatMessage` (control-plane) creates a pending `consult` message; the runtime acked it via the stub handler. No code path called the LLM gateway for chat, and no reply message was ever created.
- **Files changed:**
  - `control-plane/internal/httpapi/server.go` + route: new `GET /agents/me/messages/history` (full chat history, all statuses, oldest first).
  - `control-plane/internal/domain/types.go`, `storage/postgres.go`, `migrations/0005_agent_system_prompt.sql`, `httpapi/server.go` (create/patch), `kube/cr_writer.go`: new `system_prompt` agent attribute flowing domain → Postgres → API → Agent CR (`systemPrompt`).
  - `operator/internal/api/v1/types.go`, `controller/agent_controller.go`, `charts/skquad/crds/skquad.io_agents.yaml`: `spec.systemPrompt` + `SKQUAD_AGENT_SYSTEM_PROMPT` env.
  - `agent-runtime/skquad_runtime/runtime.py`: new `LLMMessageHandler` (user-authored messages → history-aware LLM call via gateway → agent-authored `reply` posted to own chat history, correlated; agent-authored ping/reply/consult acked without LLM so no reply loop; agent delegate/handoff still fail-for-retry), `chat_system_prompt()` (uses agent system_prompt, falls back to role), `ControlPlaneClient.list_message_history`/`send_chat_reply`, `BootstrapConfig.system_prompt`; `main()` now wires `LLMMessageHandler`.
  - `web/src/app/page.tsx`: chat window polls every 5s (silent refresh) so replies appear without manual refresh; agent form sends `system_prompt`.
  - `web/src/components/SquadsSection.tsx`: System Prompt textarea in Add Agent form.
  - `web/src/lib/api.ts`: `Agent.system_prompt`.
  - Docs: `docs/agent-runtime.md`, `docs/api-design.md`, `docs/data-model.md`, `docs/implementation-status.md`.
- **Tests:** runtime +9 (`LLMMessageHandlerTest`: LLM call args, reply posting, no-loop acks, delegate/handoff failure, history inclusion/exclusion, missing key, empty text, LLM error, system prompt override); control-plane +1 history-endpoint test (history includes delivered msgs, pending queue excludes them); `TestSquadAgentTaskFlow` extended for system_prompt create+patch.
- **Commands run:** `go build ./... && go vet ./... && go test ./... -count=1` (control-plane, operator), `python3 -m unittest tests.test_runtime` (53 tests), `npx tsc --noEmit`, `npx vitest run` (36), `npm run build`, `helm lint charts/skquad`.
- **Results:** all green. Note: existing deployments need the 0005 migration (auto on startup) and CRD refresh via Helm upgrade; agents pick up system_prompt on next control-plane reconcile (outbox upsert).

## 2026-09-08 15:5x ACST — Inbox feature for squad owners (card b9f13149)
- **Objective:** Kanbunny `b9f13149-d6eb-4a6d-85eb-ba426e33f0f5` — "Inbox feature": main-menu Inbox holding only owner-addressed agent notifications (task finished / action required), not all agent chatter.
- **Design:** separate `inbox_messages` table (not the agent message queue). Server emits `task_completed` on task completion and `action_required` on task block; agents can explicitly file `action_required` via new `/agents/me/notify-owner`. Owner reads/marks via `/inbox`, `/inbox/{id}/read`.
- **Files changed:**
  - `control-plane/internal/domain/types.go`: `InboxMessage`, `InboxKind` (`task_completed`/`action_required`), `IsRead()`.
  - `control-plane/internal/storage/migrations/0006_inbox_messages.sql`: new table + user/unread indexes (auto-applied on startup).
  - `control-plane/internal/storage/storage.go`: `InboxStore` interface; implemented in `memory.go` and `postgres.go` (Create/List(unreadOnly,limit)/MarkRead scoped to user).
  - `control-plane/internal/httpapi/server.go`: Store += InboxStore; routes GET `/inbox`, POST `/inbox/{messageID}/read`, POST `/agents/me/notify-owner`; `notifySquadOwner` best-effort emission in complete/block handlers; notify-owner caps message at 2000 chars, forbids forging `task_completed`, audits `inbox.notify_owner`.
  - `web/src/lib/api.ts`: `InboxMessage` type. `web/src/components/Sidebar.tsx`: Inbox nav item with unread badge. `web/src/components/InboxSection.tsx`: list + Mark read. `web/src/app/page.tsx`: inbox state loaded regardless of section (badge), 15s poll, `markInboxRead`. `web/src/app/globals.css`: inbox badges/highlight.
- **Tests:** `server_inbox_test.go` — completion notification + unread filter + idempotent read; block → action_required with summary; notify-owner happy path + blank-message 400.
- **Commands run:** `go build/vet/test ./...` (control-plane), `npx tsc --noEmit`, `npx vitest run`, `npm run build` — all green.
- **Notes:** runtime-side autonomous approval requests (agent LLM deciding to call notify-owner) not wired yet; endpoint + docs ready (`docs/api-design.md` §8a, `docs/data-model.md` inbox_messages). Deployment picks up migration 0006 automatically on next control-plane start.

## 2026-09-08 15:5x ACST — Rename Registry → Resources + read-only for non-admins (card 628f4d20)
- **Objective:** Kanbunny `628f4d20` — UI should call the registry "Resources"; non-admin users get a read-only catalog.
- **Files changed:** `web/src/components/Sidebar.tsx` (nav label Resources), `web/src/app/page.tsx` (section title, pass isAdmin), `web/src/components/RegistrySection.tsx` (isAdmin prop; register forms + Deprecate buttons hidden for non-admins, "(read-only)" catalog titles), `docs/api-design.md` §9 note.
- **Backend:** unchanged — list/get were already readable by any authenticated user; create/update/deprecate already require platform_admin. API routes stay `/registry/*`.
- **Commands run:** `npx tsc --noEmit`, `npx vitest run` (36), `npm run build` — green.

## 2026-09-14 18:45 ACST — Merge PR #2 + minor review corrections
- **Objective:** Merge PR #2 (squad-level LLM + create-form dialogs) and fix the minor review findings that are fixable client-side.
- **Files changed:** `web/src/app/page.tsx`, `web/src/components/SquadsSection.tsx` (fixes), plus merge commit `da34b45`.
- **Fixes:**
  1. Overview: clearing the LLM picker now unsets the squad LLM — removed the `|| squadLLM(selectedSquad)` fallback in `updateSquadSettings` (draft is synced from the selected squad, so empty = explicit unset).
  2. LLMPicker: shows a "No LLM provider" option when not required, so a set LLM can actually be cleared from the UI.
  3. `applySquadLLM`: fetches current grants *before* composing the success message, so the "rotate your identity" notice is judged on the server's live permission list instead of the loaded permissions of whichever agent is selected (fixes review comment #3; also drops the `agentID === selectedAgentID` blind spot).
- **Not fixed (deliberate):** review comment #1 (apply ordering) — swapping PATCH/PUT order does not remove the intermediate-failure hazard because PUT replaces all LLM grants either way; real fix is an atomic server-side endpoint (follow-up). `window.confirm` deletions — agreed future work.
- **Commands run:** `npx tsc --noEmit`, `npm run lint`, `npm run test:coverage` (64 pass, 94.89% stmts / 99.2% branch), `npm run build` — all green pre-push; CI run `34826311698` and Images green on `ca5eca1`.

## 2026-09-14 19:20 ACST — Providers main menu (Kanbunny 40205b63)
- **Objective:** Card asks to move LLM Providers out of Resources into a dedicated "Providers" main menu. PR #2 had moved them into Admin, not a separate menu.
- **Files changed:** `web/src/components/Sidebar.tsx` (add `providers` Section + Providers nav button), `web/src/components/ProvidersSection.tsx` (new: provider table + register modal, extracted from AdminSection), `web/src/components/AdminSection.tsx` (drop provider props/section; keep grid + audit), `web/src/app/page.tsx` (render ProvidersSection, load providers on `providers`, admin-gate route), `docs/web-app-ux.md`, `docs/api-design.md`.
- **Command/test run:** `npx tsc --noEmit`, `npm run lint`, `npm run test` (64 pass), `npm run build` — all green pre-push; CI run `34828219741` + Images `34828219732` green on `ef28ca7`.
- **Result:** Committed `ef28ca7`, pushed. Deployed to cluster via GitOps (`89ef50c` in k3s-cluster) at `sha-ef28ca7`; ArgoCD Synced/Healthy (llm-gateway image pull took 3m31s). Smoke: web 200, /api/v1/squads 200, /api/v1/registry/llm-providers 200. Card → in-review.

## 2026-09-14 19:20 ACST — Inbox 404 verified fixed (Kanbunny b9f13149)
- **Objective:** Ross reported the Inbox page showed a "404 Not found" box (2026-09-12).
- **Command/test run:** `GET /api/v1/inbox` on deployed cluster → 200 `[]` (owner-scoped), UI renders empty-state cleanly.
- **Result:** Root cause was Postgres inbox list semantics, already fixed in `fc68d57` and now deployed at `sha-ef28ca7`. No new code needed. Card → in-review. Known limitation unchanged: agent-runtime does not autonomously call notify-owner yet.

## 2026-09-21 23:5x–24:0x ACST — P0: Gateway virtual-key lifecycle on permission change (Kanbunny 6e2b016e)
- **Objective:** Close the control-loop hole: LiteLLM virtual keys were provisioned but never revoked/rotated when agent LLM permissions changed.
- **Design:** Gateway sync happens BEFORE the permission commit (fail-closed): last LLM grant removed → `/key/delete`; allow-list changed → `/key/update`; gateway failure → 502 and permissions unchanged. Re-grant provisions a fresh key against the existing identity. Agent/squad deletion revokes active keys pre-delete. Provider deprecation re-converges granted agents. Idempotent drift repair via `POST /api/v1/admin/gateway/keys/reconcile` (platform admin).
- **Files changed:**
  - `control-plane/internal/domain/types.go`: `AgentIdentity.GatewayKeyToken` (LiteLLM token = sha256 of key, `json:"-"`) + `GatewayKeyStatus` (none/active/revoked).
  - `control-plane/internal/storage/migrations/0007_gateway_key_lifecycle.sql`: new columns.
  - `control-plane/internal/storage/{storage,memory,postgres}.go`: `SetAgentIdentityGatewayKey`, `ListAllAgents`; rotate resets gateway fields; all identity SELECTs extended.
  - `control-plane/internal/httpapi/litellm_client.go`: `ProvisionAgentKey` now returns (key, token); added `UpdateAgentKey` (`/key/update`), `RevokeAgentKey` (`/key/delete`), shared `postKeyAdmin`.
  - `control-plane/internal/httpapi/server.go`: interface extended (provision/update/revoke); `gatewayModelsFromPerms` refactor; `syncAgentGatewayKey` (idempotent converge); `setAgentPermissions` pre-commit sync with orphan-key cleanup on failure + `gateway_key_record_stale` audit; deleteAgent/deleteSquad revoke-first; `deprecateLLMProvider` → `syncAgentsWithLLMProvider`; `reconcileGatewayKeys` admin endpoint + route; identity create/rotate record token+status.
  - `control-plane/internal/httpapi/server_gateway_key_test.go`: 9 new tests (revoke-on-last-remove, update-on-change, re-provision-on-regrant, gateway-failure-aborts-commit, delete agent/squad revoke, reconcile repairs drift + idempotent, reconcile revokes with no grants, deprecate converges).
  - Docs: `llm-gateway.md` (lifecycle section), `api-design.md` (reconcile endpoint + PUT semantics), `implementation-status.md`, `README.md` (gap removed).
- **Commands/tests:** `go build ./...`, `go vet ./...`, `go test ./... -count=1` — all green (httpapi pkg 70.1%). Local coverage gate reads 56.8% only because Postgres parity tests skip without a DB locally; CI (with postgres service) measured 65.4% at base — CI is authoritative.
- **Rebase note:** local main was 4 commits behind (fork review follow-ups 5b394d8); rebased, WORKLOG conflict resolved to upstream + this entry.
- **Result:** Committed `a97df69`, pushed. CI watch: see below.
- **CI/Deploy (2026-09-21):** CI run 35611939752 green — control-plane coverage 65.60% (floor 62), operator 79.87%. Images run 35611940579 published. GitOps promotion k3s-cluster `08196c0` → ArgoCD Synced/Healthy. Live smoke: healthz 200; `POST /api/v1/admin/gateway/keys/reconcile` → `{"checked":1,"errors":0,"none":1}` (confirms migration 0007 applied + endpoint authz path). Kanbunny 6e2b016e → in-review.

## 2026-09-22 07:4x ACST — S-83 P1: Delegate/handoff message → task materialization (resume + fix)
- **Objective:** Resume last night's WIP (started 00:15, uncommitted). Delegate/handoff messages must materialize a real board task on the target squad; the message becomes the delivered audit record, and task completion/blocking notifies the requesting agent + owner.
- **State found:** Code present but UNCOMMITTED and one failing test — `TestHandoffMaterializesTaskWithExplicitTitle` returned 400 `invalid JSON body`.
- **Root cause:** `messageRequest` had no `title` field and the decoder uses `DisallowUnknownFields()` (server.go:3144), so a handoff body `{title, message}` was rejected before reaching the materializer. Separately, `messagePayload` only stored `{message}`, so `delegatedTaskTitle` could never see an explicit title.
- **Fix (server.go):** (1) added `Title string json:"title"` to `messageRequest`; (2) `messagePayload` now emits `title` alongside `message` when set. `delegatedTaskTitle` already reads `title`→`subject`→first-line→fallback, so explicit-title handoffs now name the task correctly.
- **Files (WIP, still uncommitted):** `domain/types.go` (+OriginMessageID on Task), `httpapi/server.go` (materializeDelegatedTask, delegatedTaskTitle/Description, notifyDelegationResult/Blocked, delegate branch in createCurrentAgentMessage, messageRequest.Title, messagePayload), `storage/{storage,memory,postgres}.go` (origin_message_id plumbing), `storage/migrations/0008_task_origin_message.sql`, `httpapi/server_delegate_test.go` (5 tests), `httpapi/server_test.go` (1 line).
- **Commands/tests:** `go build ./...` OK; `go vet ./...` OK; `go test ./... -count=1` — ALL GREEN (httpapi incl. 5 delegate tests: materialize, completion-notify, blocked-notify, non-delegate-still-queues, cross-squad-grants).
- **NOT yet done:** git commit/push, CI watch, image publish, GitOps promotion (migration 0008 → cluster), board transition. Awaiting Ross's go-ahead.
- **PUSHED/DEPLOYED (2026-09-22 07:5x ACST, on Ross's go-ahead):** commit `2241bd8` → push origin/main. CI `35662526220` green (coverage gate pass). Images `35662526097` published — all 5 comps on ghcr @ `sha-2241bd8` (verified via registry tag list). GitOps: k3s-cluster `e8da14b` bumped app-skquad tags a97df69→2241bd8. apps-of-apps was stale at 08196c0 → hard-refreshed → propagated new values → skquad app Synced/Healthy. All pods rolled to sha-2241bd8, old pods gone. Migration `0008_task_origin_message` in schema_migrations; `tasks.origin_message_id` (text NOT NULL) verified in DB; healthz ok. Kanbunny S-83 → in-review.

## 2026-09-22 08:0x–08:3x ACST — S-84 P1: Git-backed squad workspace (v1) — Phase 1a: control-plane contract
- **Objective:** Start S-84. Ross decision: git repo = shared squad workspace. Build the credential-independent control-plane contract first (needed regardless of SSH-vs-HTTPS).
- **Design:** Workspace = existing `RegistryResource` type `project_workspace` with `manifest.kind=git`, `endpoint`=repo URL, `auth_ref`=opaque credential ref, `manifest.default_branch`. Grants reuse existing `AgentPermission` (no new perm code). Task↔workspace linkage via new columns; runtime reports refs via a new endpoint that re-checks assignee + grant + active.
- **Files changed:**
  - `control-plane/internal/storage/migrations/0009_task_workspace_link.sql`: tasks.workspace_resource_id / workspace_branch / workspace_commit_sha (all default '').
  - `control-plane/internal/domain/types.go`: Task.WorkspaceResourceID/Branch/CommitSHA.
  - `control-plane/internal/storage/{storage,memory,postgres}.go`: TaskStore.SetTaskWorkspace; scanTask + all 9 task SELECT projections extended with the 3 columns.
  - `control-plane/internal/httpapi/server.go`: `validateGitWorkspace` (kind=git + endpoint + default_branch + auth_ref required) called in createRegistryResource; `reportCurrentAgentTaskWorkspace` handler + route `POST /api/v1/agents/me/tasks/{taskID}/workspace` (enforces assignee-only + workspace-granted-and-active, audits task.workspace_linked / task.workspace_link_denied).
  - `control-plane/internal/httpapi/server_workspace_test.go`: registration validation (valid + 4 invalid variants) + linkage (grant→report→persist; ungranted→403; non-assignee→403).
  - `docs/adr/0009-workspace-as-git.md`: decision, contract, branch-per-task/no-auto-merge, credential-ref model, open Q1.
- **Commands/tests:** `go build ./...` OK; `go vet ./...` OK; `go test ./... -count=1` ALL GREEN (httpapi incl. new workspace tests).
- **NOT done (blocked on Ross Q1: SSH vs HTTPS credential):** operator git-credential Secret wiring into agent pods; agent-runtime clone/checkout skquad/<agent>/<task> + commit/push + report refs; agent-runtime.md/data-model.md runtime sections.
- **Commit status:** committing locally; NOT pushed/deployed pending Ross Q2 (whole vertical slice before deploy vs phased).
- **DEPLOYED (2026-09-22 ~11:3x ACST, Ross: Q1=HTTPS token, Q2=push phase 1a):** pushed 702348b → CI FAILED (postgres parity: task SELECT projections returned 13 cols vs scanTask 16 — local MemoryStore tests skipped it). Fixed in bed9591 (extended all 9 projections). Re-verified locally against a live pgvector/pg16 container (storage parity green) before pushing. CI 35678056991 green; Images 35678056998 all 5 comps @ sha-bed9591; k3s-cluster 20ba9de; apps-of-apps hard-refreshed → skquad Synced/Healthy; all pods bed9591; migration 0009 applied (workspace_branch/commit_sha/resource_id present); healthz ok.
- **LESSON:** scanTask column changes MUST be validated against a real Postgres before push — MemoryStore-only local tests give false confidence. Spin `pgvector/pgvector:pg16` (podman, port 5433) + `SKQUAD_TEST_DATABASE_URL` to run parity locally.
- **NEXT (Phase 1b):** operator HTTPS-token Secret wiring + runtime clone/checkout skquad/<agent>/<task>/commit/push/report.

## 2026-09-22 ~11:4x–12:xx ACST — S-84 Phase 1b (part 1): runtime git workspace + operator Secret mount — COMMITTED LOCAL (fe7f7ac), NOT deployed
- **Objective:** Phase 1b (Ross: "go ahead with 1b", HTTPS token). Runtime clone/push + operator Secret wiring.
- **Done + tested:**
  - `agent-runtime/skquad_runtime/git_workspace.py` (new): authed_https_url/clean_url/prepare_workspace/commit_and_push/work_branch_for. Token injected into clone/push URL, scrubbed from .git/config. 12 tests (tests/test_git_workspace.py) vs local bare repo.
  - `agent-runtime/skquad_runtime/workspace.py` (new): find_git_workspace/read_workspace_token/prepare_task_workspace/finalize_task_workspace. Best-effort (never blocks task). 10 tests (tests/test_workspace.py).
  - `agent-runtime/skquad_runtime/runtime.py`: BootstrapConfig.workspace_enabled/workspaces_dir/workspace_base; run_task_once prepares before handler + on success commit/push/report; ControlPlaneClient.report_task_workspace. Full runtime suite 65 pass.
  - `agent-runtime/Dockerfile`: apt-get install git ca-certificates.
  - `operator/internal/api/v1/types.go`: WorkspaceSecret type + AgentSpec.WorkspaceSecrets.
  - `operator/internal/controller/agent_controller.go`: mount each workspace Secret read-only at /var/run/skquad/workspaces/<resourceId>/.
- **NOT done (Phase 1b part 2 — control-plane wiring):** populate Agent CR workspaceSecrets from grants. Needs domain.Agent.WorkspaceSecrets + migration agents.workspace_secrets + storage sync (memory+postgres) + agent SELECT projection updates (SAME bug class as today's CI projection failure — MUST run postgres parity before push) + CR-writer read + tests. Then end-to-end verify + deploy.
- **State:** committed local fe7f7ac; NOT pushed/deployed. Current committed behavior is SAFE-but-INERT (no workspaceSecrets in CR -> no mounts -> no token -> runtime skips workspace).

## 2026-09-22 12:45–13:4x ACST — S-84 Phase 1b (part 2): workspace secrets derived into Agent CR — DEPLOYED
- **Objective:** Complete Phase 1b: populate Agent CR `spec.workspaceSecrets` from live grants so the operator mounts git HTTPS-token Secrets into agent pods (runtime side landed in fe7f7ac).
- **Design change vs earlier plan:** NO `agents.workspace_secrets` column. Secrets are **derived at CR-apply time** by the outbox worker from the agent's `project_workspace` grants + registry resources — grants remain the single source of truth, no sync drift possible.
- **Files changed:**
  - `control-plane/internal/domain/types.go`: `WorkspaceSecret{ResourceID,SecretName}` + `Agent.WorkspaceSecrets` (derived, not persisted).
  - `control-plane/internal/storage/{memory,postgres}.go`: `SetAgentPermissions` now enqueues `upsert_agent` outbox event (memory + tx-level pg); pg gains explicit agent-existence check (ErrNotFound parity with memory).
  - `control-plane/internal/kube/outbox_worker.go`: `workspaceGrantReader` iface + `deriveWorkspaceSecrets` — only active+git+resolvable-auth_ref grants produce entries; stale/inactive/non-git/bad-ref skipped (warn-logged) so one bad grant can't block sync; sorted for determinism.
  - `control-plane/internal/kube/cr_writer.go`: emits `spec.workspaceSecrets[]` ({resourceId,secretName}); omitted when empty.
  - `charts/skquad/crds/skquad.io_agents.yaml`: added `workspaceSecrets` array schema (was pruned by CRD). NOTE: live CRD was already updated by ArgoCD SSA at 03:32Z from this commit.
  - Tests: `storage/permissions_outbox_test.go` (memory + pg parity: grant→outbox event, unknown-agent→ErrNotFound), `kube/outbox_worker_workspace_test.go` (derive: 1 good + deprecated + non-git + bad-ref + stale-grant → only good survives; empty grants → empty), `kube/cr_writer_test.go` (emit + omit).
  - Docs: ADR-0009 credential model finalized (HTTPS token, key `token`, `k8s://ns/name` or bare name) + propagation chain; `agent-runtime.md` new §13 Git Workspace Sync + env vars table (`SKQUAD_WORKSPACE_ENABLED/WORKSPACES_DIR/WORKSPACE_BASE`).
- **Commands/tests:** `go build/vet/test ./...` green; **Postgres parity run against live pgvector/pg16 (podman :5433) green** (caught 2 test-only bugs: uuid-typed resource_id, required registered_by); operator build+tests green; runtime `unittest` 75 pass (2 skip).
- **Ship trail:** skquad `7f854d2` pushed (with fe7f7ac). CI 35683453725 success. Images 35683453696 — all 5 comps @ sha-7f854d2 verified via skopeo (control-plane publishes as `skquad-api-server` — NOT skquad-control-plane). k3s-cluster `2e38f4a`; apps-of-apps hard-refreshed → its revision advanced; skquad Synced/Healthy; all pods rolled to 7f854d2, old bed9591 pods gone; api-server `/healthz` via svc proxy → `{"status":"ok"}`.
- **Remaining for full E2E (needs Ross):** register a real `project_workspace` (kind git) with `auth_ref` → a Secret holding a real git HTTPS token under key `token`, grant to an agent, run a task, confirm branch `skquad/<agent>/<task>` pushed + refs on task card.

## 2026-09-22 14:2x–14:3x ACST — S-84 attribution: per-agent git commit authorship — DEPLOYED
- **Objective:** Ross approved cheap attribution fix: workspace token is per-workspace (shared by granted agents), so commits must carry per-agent identity.
- **Change:** `agent-runtime/skquad_runtime/workspace.py` `prepare_task_workspace` now passes `author_name=skquad/<agent-id[:8]>`, `author_email=<agent-id>@skquad.local` into `prepare_workspace` (params already existed). Runtime-only; no CR/control-plane change.
- **Tests:** new `test_commit_author_is_per_agent` asserts pushed commit author in the bare repo == `skquad/<id8> <id>@skquad.local`. Suite: 76 pass (2 skip).
- **Docs:** agent-runtime.md §13 step 5 (authorship) + ADR-0009 attribution resolution (per-workspace token; per-agent author; broker = future upgrade path).
- **Ship trail:** skquad `9e424a9` | CI 35688824805 ✓ | Images 35688824812 ✓ (agent-runtime digest ca78c0bb…) | k3s `f2fc5a1` | apps-of-apps hard-refreshed → skquad Synced/Healthy | all pods sha-9e424a9 | healthz ok. Agent pods scale-to-zero; new runtime image applies on next agent pod creation.

## 2026-09-22 19:35 ACST — Skquad UI redesign proposal (Paperclip-inspired)

- **Objective:** Review paperclipai/paperclip UI and propose a Skquad UI redesign (Ross: current UI "doesn't work").
- **Files changed:** `docs/UI-REDESIGN-PROPOSAL.md` (new).
- **Commands run:** shallow-cloned paperclip to workspace temp; reviewed README, DESIGN.md, ui/src pages/components; reviewed web/src (page.tsx, Sidebar, SquadCockpit, SquadsSection); attempted live screenshot (blocked by Cloudflare Access — expected).
- **Result:** Diagnosis (CRUD-mirror UI, no routes, modal-centric, WIP invisible, ad-hoc status vocab). Proposal: operator-first stance, two-rail nav, routed entity pages (inbox/squad/task/agent/costs), unified status vocabulary + token layer, 5-phase plan. No new APIs needed until Phase 3 (budget policies).

## 2026-09-22 19:2x–19:25 ACST — UIv2-2: fix CI web-v2 coverage gate (S-89)
- **Objective:** CI 35712532458 failed on web-v2 coverage (format.ts 42% vs 85% gate). Fix by testing, not threshold-lowering.
- **Files changed:** `web-v2/src/lib/format.test.ts` (new, 25 tests: formatCost/formatTokens/leaseState/formatRelativeTime/messageText/messageDeliveryNote; fake clock pinned 2026-09-22T10:00Z; Go zero-time + invalid-date + bucket-boundary cases).
- **Discovered semantic:** formatRelativeTime rounds to whole seconds BEFORE bucketing → 89.5s renders "in 2 minutes" (89s → 1 min). Test encodes actual behavior.
- **Commands/tests:** `npm run test:coverage` → 38 pass, format.ts + status.ts = 100% stmts/branch/funcs/lines.
- **State:** committing test-only change; WORKLOG excluded from commit per rules. Next: push → watch CI green → confirm web-v2 image published → GitOps enable webV2 (needs Ross for Cloudflare tunnel mapping of skquad-v2 if exposing).

## 2026-09-22 19:25–19:5x ACST — UIv2-2: web-v2 shipped to cluster, A/B reachable on .lab (S-89)
- **Objective:** Finish ship pipeline: CI green → image → GitOps enable → verify v2 route.
- **Done:**
  - Fixed CI coverage failure (35712532458): added `web-v2/src/lib/format.test.ts` (25 tests, 100% on format.ts). Commit `bc4d635`.
  - CI 35713067836 ✓ | Images 35713067773 ✓ | `ghcr.io/rossbrigoli/skquad-web-v2:sha-bc4d635` digest `sha256:b967c63b…` verified via skopeo.
  - GitOps: k3s-cluster `13d67a3` — webV2.enabled=true, tag sha-bc4d635, replicas 1, hosts skquad-v2.rossbrigoli.com + skquad-v2.lab (/→webV2, /api→apiServer). apps-of-apps hard-refreshed → skquad Synced/Healthy.
  - Verified: deploy/skquad-web-v2 1/1 Running (bc4d635), rollout ok. `http://skquad-v2.lab/` → 200 Next.js v2 HTML; `/api/v1/squads` → 200 through v2 host; v1 `skquad.lab` unchanged 200.
- **Note:** `/api/healthz` 404 is expected — health is `/healthz` on api-server, not routed via ingress hosts (same as v1).
- **Needs Ross:** Cloudflare Tunnel mapping `skquad-v2.rossbrigoli.com` → `skquad-v2.lab` (per standard expose procedure) for external A/B.

## 2026-09-29 00:30–01:00 ACST — S-171: fix 0% SonarQube coverage + publish test results

- **Objective:** SonarQube reported 0% coverage / no test metrics for `skquad`. Diagnose and fix so ALL coverage AND test-execution data reach SQ.
- **Root cause:** `sonar.coverage.exclusions=**/*` in `sonar-project.properties` excluded every file from coverage (coverage reports were produced and mapped correctly but then discarded). Additionally, test execution results were never wired to SQ (no xunit/generic test report paths), so `tests`/`test_errors`/`skipped_tests` were absent.
- **Changes:**
  - `sonar-project.properties`: removed `sonar.coverage.exclusions=**/*`; added `sonar.tests` (agent-runtime/tests, llm-gateway/tests, control-plane, operator, web/src, tests) + `sonar.test.inclusions` (`**/*_test.go,**/*.test.ts,**/*.test.tsx,**/tests/test_*.py`) and matching main-source exclusions so the generic test-execution importer sees disjoint main/test sets (importer only accepts files indexed as TEST); added `sonar.testExecutionReportPaths` (explicit file list — wildcards unsupported, missing listed file fails scan).
  - `scripts/testreport-to-sonar.py` (new): converts `go test -json` and JUnit XML (vitest, unittest-xml-reporting) into SonarQube generic testExecutions format; Go tests attributed to exact `*_test.go` via top-level `func TestXxx(` scan.
  - `.github/workflows/ci.yml`: Go jobs now `-covermode=atomic` + `-json | tee go-test.json` + convert + `tests-<comp>` artifacts; Python jobs switched `unittest` → `xmlrunner` (unittest-xml-reporting) producing JUnit, converted to generic; web job adds vitest junit reporter (`coverage/junit.xml`) and uploads whole `web/coverage`; `security-sonar` downloads all `tests-*` artifacts into `test-results/`.
  - `web/vitest.config.ts`: junit reporter + `outputFile.junit`.
  - `.gitignore`: local scan/test artifacts.
- **Docs verified (SQ 24.12.0.100206):** generic test data format + Go coverage via `sonar.go.coverage.reportPaths`:
  - https://docs.sonarsource.com/sonarqube-server/analyzing-source-code/test-coverage/generic-test-data
  - https://docs.sonarsource.com/sonarqube-server/analyzing-source-code/test-coverage/go-test-coverage
- **Commands/tests run:** converter unit checks (gojson/junit, real test names); local `npm run test:coverage` (333 tests, lcov+junit); local agent-runtime `coverage run -m xmlrunner` (258 tests OK); local `sonar-scanner` against `http://sonarqube.lab` with temp key `skquad-s171-verify` (properties-only run: EXECUTION SUCCESS, imported 9+21+1 report files).
- **Result (temp project `skquad-s171-verify`):** tests=600, test_failures=0, test_errors=0, skipped_tests=9, coverage=18.8% (partial locally — Go coverage not generated locally; agent-runtime 90.2%, web 11.0% per-dir). Before: skquad had no coverage/tests measures at all.

## 2026-09-29 01:00–02:20 ACST — S-171 follow-up: Cobertura cross-host portability + final CI verification

- **Objective:** First CI scan (PR run 36440300820) showed agent-runtime/llm-gateway coverage 0% despite local success.
- **Root cause:** coverage.py writes absolute `<sources>` from the GitHub-hosted build runner (`/home/runner/work/...`); the scan runs on the self-hosted in-cluster runner (`/runner/_work/...`) so the Cobertura sensor logged `Cannot resolve the file path ... does not exist in all 'source'` and dropped all Python coverage.
- **Fix:** `scripts/testreport-to-sonar.py` gained `cobertura-prefix` mode — rewrites `filename="X"` → `filename="<component>/X"` and neutralises `<sources>` to `.`; wired into both Python CI jobs after `coverage xml`.
- **Verified locally:** temp key `skquad-s171-verify2` — prefixed report resolved, agent-runtime 90.2% (0 "Cannot resolve" lines).
- **Final CI verification (PR #77, run 36441864691, commit 721ff19 — all jobs green):**
  - skquad root: **coverage 66.4%**, tests=1144, failures=0, errors=0, skipped=0
  - control-plane 73.5% (425 tests) · operator 83.6% (77) · agent-runtime 90.2% (258) · llm-gateway 100% (51) · web 11.0% (333 — vitest covers the logic-layer files only; rest of web/src untested, honest baseline)
  - Before: skquad had **no coverage or test measures at all** (0%).
- **Cleanup pending:** temp SonarQube projects `skquad-s171-verify`, `skquad-s171-verify2` (delete via API or ask Ross).

## 2026-09-29 — Outbox jam / 500-on-start fix (incident 2026-09-29)
- Objective: fix the root cause chain behind the chat outage (945k-event outbox jam).
- Root cause: SetTaskExecutionPromptSHA SQL referenced $5 with only 4 bound args and never used $3 → every task.start with a prompt_sha failed "could not determine data type of parameter $3" → 500 → runtime hot-retry → outbox flood.
- Files changed:
  - control-plane/internal/storage/postgres.go — renumbered params ($3=prompt_sha, $4=status); enqueueKubernetesOutboxTx now coalesces superseded pending/failed events for the same aggregate at enqueue time.
  - control-plane/internal/httpapi/server.go — writeStorageError logs the real error at ERROR level (was silently swallowed).
  - agent-runtime/skquad_runtime/runtime.py — run_task_loop escalates sleep on consecutive failures (interval×2^n, cap 60s), resets on success.
  - control-plane/internal/storage/outbox_coalesce_test.go — new: Postgres regression test for prompt-sha start + coalescing contract.
- Tests run: go test ./... (full, with pgvector/pg16 via podman :55499) PASS; runtime pytest 257 pass / 2 skip / 1 pre-existing fail (test_empty_user_text_fails also fails on clean main, unrelated).

## 2026-09-29 — S-181 + S-182: task thread lifecycle events + no-empty summaries
- Objective (Kanbunny S-181 9b0443b3, S-182 e5e3b693, per Ross): keep inbox notifications AND make agent turns + task lifecycle appear in the task thread; eliminate empty completion summaries.
- Files changed:
  - control-plane/internal/httpapi/server.go — new appendTaskThreadEvent (thread-only message: to_agent_id=assignee, task_id in payload, status=delivered so it never enters the agent's pending inbox); wired into createTask (create+assign), updateTask (later assignment), completeCurrentAgentTask (agent turn / summary), blockCurrentAgentTask (block reason). Empty completion summary surfaces as "…without a summary." instead of vanishing.
  - agent-runtime/skquad_runtime/runtime.py — handle_task keeps last NON-EMPTY assistant content (final empty/tool-only round no longer wipes the summary); _finalize_task_result replaces empty summary with explicit placeholder.
  - tests: server_thread_events_test.go (new), server_taskmessages_test.go (updated to new thread contract), test_runtime.py (placeholder test + updated old empty-summary assertion).
- Tests run: go test ./... full suite vs pgvector/pg16 PASS; runtime pytest 258 pass / 2 skip / 1 pre-existing fail (test_empty_user_text_fails, fails on clean main too).

## 2026-10-03 — S-212: CUDA embedder runtime (ADR-0013) shipped to 0.1.193 + watch-RBAC fix #126
- **Objective:** Make the embedder actually use the RTX A1000 (Vulkan image CPU-falls back: no NVIDIA proprietary ICD).
- **Changes (PR #125, squash 695ac0d):**
  - images.yml: `embedder-cuda` matrix entry → `skquad-embedder:<ver>-cuda` from `llama.cpp:server-cuda-b11347`; no Docker Hub mirror (size).
  - chart: `embedder.images.{cuda,vulkan,cpu}` → `SKQUAD_EMBEDDER_IMAGE_*` env (ADR-0013 operator runtime layer).
  - control-plane: embeddings client timeout 30s → 180s (`DefaultTimeout`, `NewClientWithTimeout`).
  - ci.yml: npm audit gate → `--omit=dev` (braces GHSA-vfj7-8cjw-p6xm has NO patched release; dev-only eslint chain; prod deps clean — verified `npm audit --omit=dev` = 0).
- **Deploy:** GitOps k3s-cluster f71c1e0 → 0.1.193. Embedder pod on optiplex w/ nvidia toleration.
- **Found post-deploy:** operator SA lacks `watch` on nodes (new runtime layer watches Nodes) → reflector error, image not patched to -cuda. Fix PR #126 (chart operator-rbac +watch) merged → 0.1.194 cycle.
- **Next:** promote 0.1.194, verify operator patches embedder to `-cuda`, CUDA init in llama-server logs, embed 4 remaining large rows, memory_search latency test.

## 2026-10-03 22:55 ACST

- objective: S-213 — Backlog column left of To do on the squad board. Backlog = tasks not ready to start; excluded from all agent pickup/listing paths until a human moves them out.
- files changed:
  - `control-plane/internal/domain/types.go` — `TaskBacklog = "backlog"` added to TaskStatus + Valid(); `AgentPickupStatuses()` helper documents the todo/in-progress allowlist.
  - `control-plane/internal/storage/migrations/0036_task_backlog.sql` (new) — extends `tasks_status_check` with 'backlog'.
  - `control-plane/internal/storage/postgres.go` — `ListAgentTasks` excludes backlog (`status <> 'backlog'`). Claim (`claimTodoTask`), wake (`hasReadyWork`) and reaper paths already allowlist todo/in-progress → backlog excluded by construction.
  - `control-plane/internal/storage/memory.go` — same exclusion in `ListAgentTasks`.
  - `control-plane/internal/httpapi/server.go` — `createTask` accepts optional `status` (validated; default todo) so the UI creates directly in Backlog (no create-in-todo→move race); `startCurrentAgentTask` rejects backlog-sourced starts with 409 `task_in_backlog`.
  - `web/src/lib/api.ts` — TaskStatus union gains "backlog".
  - `web/src/lib/boardColumns.ts` — CANONICAL_STATUSES: backlog first; label "Backlog"; `normalizeColumns` inserts backlog immediately left of todo for pre-S-213 persisted configs (respects hidden backlog).
  - `web/src/lib/status.ts` — "backlog" StatusKey, label, attention rank (least urgent), `taskStatus()` maps backlog.
  - `web/src/app/globals.css` — `--status-backlog` vars (light+dark) + `.chip-backlog`.
  - `web/src/app/squads/[id]/board/page.tsx` — TaskCreateModal sends `status: targetStatus` on create (replaces create+move).
  - `web/src/app/squads/[id]/tasks/[tid]/page.tsx` — Backlog added to move targets.
  - Tests: `server_backlog_test.go` (3: backlog invisible to /agents/me/tasks + claim 204 + start 409 + visible/claimable after human move; create status validation; backlog move doesn't set agent busy), `boardColumns.test.ts` updated + 3 new backlog ordering tests.
- command/test run: `go vet ./...` clean; `go test ./...` all green; `npx tsc --noEmit` clean; `npx vitest run` 49 files / 604 tests passed; eslint clean on changed files.
- result: Backlog is a first-class column ordered left of To do in every squad board (auto-inserted for existing persisted column configs); human-visible/editable everywhere; agent-facing pickup (claim, work-wait, pending-work sync, task listing, start) excludes it by allowlist + explicit guards.

## 2026-10-03 23:55 — S-214 Prompt Templates UI look and feel
- Objective: make the Prompt Templates screen match the app design system; add checkbox multi-select + top bulk-delete.
- Files changed:
  - control-plane: storage.go (BulkDeletePromptTemplates interface), memory.go + postgres.go (atomic bulk delete), prompt_templates_handlers.go (bulk delete handler, platform_admin-gated, dedupe/validate ids, returns {deleted}), server.go (route DELETE /prompt-templates/bulk), server_s158_test.go (TestS214BulkDeletePromptTemplates).
  - web: api.ts (apiDeleteWithBody), promptTemplates.ts (bulkDeletePromptTemplates + toggle/selectAll/prune selection helpers), PromptTemplatesPanel.tsx (rewritten: .section-head/.entity-list/.entity-row/.btn family, EmptyState, ConfirmDialog, select-all with indeterminate, bulk "Delete selected", refresh callback instead of window.location.reload), settings/page.tsx (pass loading + refresh), globals.css (.templates-toolbar/.templates-selectall/.bulk-count/.entity-checkbox), PromptTemplatesPanel.test.tsx (new), promptTemplates.test.ts (bulk + helper tests).
- Commands/tests run: go vet ./... (clean); go test ./... (all pass); tsc --noEmit (clean); eslint (clean); vitest run (50 files, 616 tests pass).
- Result: ready for PR.
## 2026-10-04 00:20 ACST — S-224 (S-203 WP2): Cost Management UI
- objective: Rename Costs → Cost Management; tabbed page (Cost tab: scoped metric tiles + daily cost chart grouped by squad/agent/model/provider + month-vs-budget bar; admin Budget tab: platform knobs + per-user budget editor) wired to WP1 APIs.
- files changed:
  - `web/src/lib/costs.ts` (new) — WP1 response types (CostSummaryPayload, PlatformBudget, AdminBudgetsPayload, budget status), resolveCostTab admin gating, seriesForSource grouping mapper, buildBudgetModel (fraction/over/remaining), parseBudgetInput/knobToInput/budgetKnobsChanged for knob forms (explicit-null clears).
  - `web/src/components/BudgetBar.tsx` (new) — horizontal MTD-vs-budget bar, over-budget color, no-limit state.
  - `web/src/components/AdminBudgetPanel.tsx` (new) — platform default/max/monthly-limit form (clearable knobs, clamped_user_budgets notice) + per-user budget rows with MTD spend, max-exceed guard, PUT /admin/budgets/users/{id}.
  - `web/src/app/costs/page.tsx` — rewritten: "Cost Management" title, Cost/Budget tabs (Budget admin-only, defence-in-depth gating), metric tiles, BarChart via buildStackedChart(cost) with Squads/Agents/Models/Providers segmented toggle, 60s poll.
  - `web/src/components/AppShell.tsx` — nav label "Costs" → "Cost Management".
  - `web/src/lib/breadcrumbs.ts` — /costs crumb → "Cost Management".
  - `web/src/app/globals.css` — budget-bar, chart-group-tabs, budget-user-row styles (theme vars only).
  - Tests: `web/src/lib/costs.test.ts` (new, 17 tests), `web/src/components/BudgetBar.test.tsx` (new, 3), breadcrumbs.test.ts updated.
- command/test run: `npx tsc --noEmit` clean; `npx vitest run` 51 files / 624 tests passed; `npx eslint` clean on all changed files (pre-existing errors in untouched files left alone — CI does not gate eslint); `npm run build` succeeded.
- result: Cost Management page live-ready on branch feat/s203-wp2-cost-ui; PR → main.

## 2026-10-04 S-225 WP3 budget enforcement (sherlock)
- Objective: stop agents at budget limit + 80/90/100% inbox notifications + resume on raise.
- Files: domain/budget_enforcement.go (new), storage/budget_enforcement.go (new),
  storage/migrations/0037_budget_enforcement.sql (new), httpapi/budget_guard.go (new),
  budgets.go (ctx cost helpers + PUT hooks), server.go (metering ingest hook,
  setAgentStatusAndMirror busy-guard, wake guard, Store += BudgetEnforcementStore),
  kube/outbox_worker.go (blocked owner → idleTimeout 0 at CR apply),
  domain/types.go (InboxBudgetWarning/Stopped kinds), web notifications.ts (kind meta),
  memory.go + postgres.go (user-level inbox messages: squad_id optional).
- Tests: 12 new httpapi guard tests (thresholds 79/80/89/90/99/100, once-per-month,
  platform aggregation, resume-on-raise, unlimited, concurrency, rollover, wake refusal),
  1 kube outbox override test. go vet + full control-plane/operator/web suites green.
- Design notes: block never kills mid-turn (busy agents keep status; idle mirror +
  zeroed idle timeout tears pod down at end of turn); platform limit blocks every
  squad owner via blocked_by_platform so clearing it resumes only them; zero budget
  blocks on first spend; period-scoped state auto-resets monthly.

## 2026-10-07 08:45 TG-6 slice C: gateway browser driver (sherlock)
- Objective: build tool-gateway `browser` driver per docs/tg6-browser-protocol.md §2/§3/§6 — session brokering (POST /v1/sessions with agent/task/resource binding + grant-derived policy), in-memory mutex-guarded registry (agent→sessions, max_sessions_per_agent default 1 → DeniedError "session_limit"), expiry check with transparent close-and-recreate, session-token injection (agent-supplied `session` field always stripped/overwritten), JSON-RPC error mapping (-32001 session_invalid+unbind, -32002 ceiling_exceeded, -32003 browser_busy; transport failure → retryable + close/unbind), close_session forwards then unbinds.
- Files: tool-gateway/internal/drivers/browser/{driver.go,client.go,policy.go,driver_test.go} (new); wiring: cmd/gateway/main.go (register "browser" in Drivers map), internal/config/config.go (SKQUAD_BROWSER_INTERNAL_TOKEN, empty = fail-closed browser_unconfigured), internal/httpapi/server.go (handleMCPCall dispatches to "browser" driver when grant config/ceiling declares driver:"browser" via grantRequestsBrowserDriver).
- Commands: gofmt -w; `go vet ./...` clean; `go test ./internal/drivers/browser/... -count=1` → 14 PASS / 0 FAIL (httptest fake service: create+inject, reuse, expiry recreate, session_limit (1 and 0), agent-session overwrite, -32001/-32002/-32003 mapping, close unbinds, 8-way concurrency → one session, 503 browser_busy, unknown tool, unconfigured token, transport unbind, policy folding); full `go test ./... -count=1` all packages green (no regressions).
- Result: committed on feat/tg6-browser-service (no push). Deviations: browser service URL treated as admin-registered in-cluster (no netguard on gateway→service leg; agent-driven web egress is the service's sidecar concern); reuse rule: unnamed task reuses oldest live session, named task must match bound task; unknown JSON-RPC error codes surface as tool errors (mcp-driver posture).

## 2026-10-07 09:05 TG-6 slice A: browser-service (sherlock)
- Objective: build `browser-service/` (Node 22 + TypeScript Playwright MCP server) per docs/tg6-browser-protocol.md §1–§4: session lifecycle (create/list/delete/sweeper, immutable agent/task/resource binding, idle timeout + hard cap), warm pool (POOL_SIZE default 4, exclusive acquire/release, 30s queue → browser_busy), navigation-ceiling enforcement (deny_hosts glob/suffix, http(s)-only, private/loopback/link-local/CGNAT/ULA resolve+fail-closed, max_pages), Context.route('**/*') wired for ALL subresources, screenshot cap (clip-to-viewport then ceiling), MCP JSON-RPC (initialize/tools/list/tools/call; six browser.* tools; -32001/-32002/-32003; session token validated before any browser work), control API with Bearer internal-token auth (401 on missing/wrong).
- Files: browser-service/{package.json,tsconfig.json,.gitignore,README.md}; src/{browser.ts,pool.ts,sessions.ts,enforce.ts,server.ts}; test/{enforce,pool,sessions,server}.test.ts. Runtime dep: playwright-core only. No browsers downloaded (BROWSER_EXECUTABLE env).
- Commands: `PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install`; `npm run build && npm test` (node --test "dist/test/*.test.js").
- Result: 55/55 tests PASS, 0 fail. Committed (no push). Notes: tests use FakeBrowserInstance (fires route handlers on navigation) — no real Chromium needed. Gotchas hit: literal `**/*` inside block comments terminates the comment (avoid in JSDoc); chat secret-masking mangled a token literal in a test (use non-"token"-shaped test secrets).

## 2026-10-07 09:20 ACST — TG-6 Slice B (parent-built after 2 worker failures)
- Objective: browser-proxy egress forward-proxy sidecar (spec §5) — two subagent attempts produced nothing.
- Files: browser-proxy/{go.mod,README.md,cmd/browser-proxy/main.go,internal/proxy/proxy.go,internal/proxy/proxy_test.go}
- Commands: go mod tidy; go vet ./...; go test ./... -count=1
- Result: 11 tests green (loopback/RFC1918/rebind/port-22/malformed denials, CONNECT tunnel bytes, plain-GET relay, scheme/relative denials, hop-by-hop stripping, audit lines). Commit 1bad66c.
- Note: fixed test framing (drain headers before body reads) on second run.
- Also verified at HEAD: tool-gateway full suite green incl. drivers/browser (slice C 98ba757).
## 2026-10-07 10:15 TG-6 slice D: control-plane browser resource registration + grant ceilings (sherlock)
- Objective: CP support for browser resources per docs/tg6-browser-protocol.md §2/§6 — registration, ceiling/constraint validation, grant payload shape matching tool-gateway/internal/drivers/browser/policy.go exactly, enumerate-path compatibility, tests.
- Registration-path choice: browser resource = `mcp`-typed registration with `endpoint_config.driver:"browser"` (NO new stored kind, NO /registry/browser URL alias). Gateway dispatch keys on resource_type=="mcp" + config.driver=="browser" (grantRequestsBrowserDriver), so a new DB kind would add migration + grant-type surface for zero gain. Browser resources must be egress_class=internal (in-cluster service; enumerate needs the private-egress path). BYO bearer is OPTIONAL (auth is session-brokered); when absent, enumeration uses a non-secret placeholder bearer ("skquad-browser-in-cluster") to satisfy the gateway enumerate endpoint's non-empty-token contract; placeholder is never stored as a Secret.
- Ceiling shape (FLAT — the task-doc "navigation_ceiling" nesting does not exist on the wire; policy.go is authoritative): {deny_hosts:[glob], max_pages:int, max_screenshot_bytes:int, idle_timeout_s:int, max_session_minutes:int, max_sessions_per_agent:int}. CP bounds: max_pages 1..500, max_session_minutes 1..240, max_sessions_per_agent 1..64, max_screenshot_bytes 1..32MiB, idle_timeout_s 1..86400; unknown keys rejected. Defaults MATERIALIZED into the stored ceiling at create/update: deny_hosts [], max_pages 50, max_screenshot_bytes 2097152, idle_timeout_s 600, max_session_minutes 30, max_sessions_per_agent 1 (matches gateway Default* fold).
- Files: control-plane/internal/egresspolicy/browser.go (new: IsBrowserConfig, ValidateBrowserCeiling, NormalizeBrowserCeiling, ValidateBrowserGrant — tightening-only numerics, deny_hosts grows-only); validate.go (driver added to MCPConfigKeys, values {browser,mcp} enforced); httpapi/egress.go (browser branch in validateTypedResourceFields: internal-class requirement + browser ceiling validation); httpapi/mcp_registration.go (placeholder bearer for tokenless browser enumeration); httpapi/server.go (create: browser skips mandatory-bearer rules, normalizes ceiling; update: browser rotation tolerant, placeholder never custodied, ceiling re-normalized; buildAgentPermissions: ValidateBrowserGrant for browser resources).
- Tests: egresspolicy/browser_test.go (7 fns: shape/defaults/grant-folding/driver validation) + httpapi/browser_registration_test.go (7 fns: happy path w/ enumerate assertions, BYO token custody + redaction, bad driver & alias 404, defaults applied, ceiling validation table, grant⊆ceiling, round-trip grant-payload shape via GET /internal/v1/policy asserting exact six-field ceiling + config.driver/url + constraints).
- Commands: `go vet ./...` clean; `go test ./... -count=1` → ALL GREEN (734 top-level PASS; 21 new TG-6 browser tests incl. subtests).
- Result: committed on feat/tg6-browser-service (no push).
## 2026-10-07 10:05 TG-6 slice E: chart + images for browser service quarantine zone (sherlock)
- Objective: Helm wiring for browser-service/browser-proxy per docs/tg6-browser-protocol.md §7 (quarantine topology) + Dockerfiles + Images-workflow matrix entries.
- Values: new `browserService:` block (enabled default false, namespace skquad-browser, image/proxyImage ghcr skquad-browser-service / skquad-browser-proxy, port 8090, proxyPort 8888, poolSize 4, idleTimeoutS 600 (documentation only — service takes idle_timeout_s per-session from gateway policy, no env var), internalToken inline + internalTokenSecret.name/key override mirroring toolGateway pattern, browserExecutable optional override, resources req 100m/256Mi lim 2cpu/3Gi, deniedEgressCIDRs RFC1918+CGNAT+link-local).
- Cross-namespace secret handling: k8s secretKeyRef cannot cross namespaces → browser-internal-secret.yaml renders the SAME token secret into BOTH skquad-browser (service) and the release ns (gateway). With internalTokenSecret.name override, the external SealedSecret must exist in both namespaces (documented in template comment).
- Templates: browser-namespace.yaml (restricted PSA), browser-internal-secret.yaml, browser-service-deployment.yaml (one pod / two containers: browser-service :8090 env NODE_ENV/PORT/POOL_SIZE/BROWSER_INTERNAL_TOKEN(+HOME=/tmp for rofs) + browser-proxy :8888 env PORT; TCP readiness/liveness both (auth-gated /v1/sessions); runAsNonRoot 1000, rofs, drop ALL, seccomp RuntimeDefault; emptyDir /tmp + 512Mi tmpfs /dev/shm), browser-service-service.yaml (ClusterIP skquad-browser-service:8090, proxy NOT exposed), browser-networkpolicy.yaml (default-deny all; ingress only tool-gateway→8090; egress DNS + public 80/443 minus deniedEgressCIDRs∪toolGateway.clusterCIDRs — coarse by design, netguard is the L7 floor; proxy shares pod netns so localhost hop is netpol-invisible).
- Gateway wiring: tool-gateway-deployment.yaml += SKQUAD_BROWSER_INTERNAL_TOKEN (secretKeyRef, optional, gated on browserService.enabled). EXACT env-name audit: config.go reads ONLY SKQUAD_BROWSER_INTERNAL_TOKEN; the service URL is NOT an env var — driver takes base_url from CP-delivered resource config (policy.go). Chart matches code; no SKQUAD_BROWSER_SERVICE_URL invented. tool-gateway-networkpolicy.yaml browser rule port changed named-http → explicit {{ .Values.browserService.port }}.
- Images: browser-service/Dockerfile multi-stage on mcr.microsoft.com/playwright:v1.63.0-noble (tag verified via docker manifest inspect; MUST match playwright-core 1.63.0 in lockfile — task-suggested v1-55 tag does not exist), npm ci → tsc → runtime npm ci --omit=dev + dist, chromium symlinked to /usr/local/bin/chromium (code default PATH lookup), pwuser forced to uid/gid 1000. browser-proxy/Dockerfile: repo-root context (../shared replace), golang:1.26.8-alpine → distroless/static-debian12:nonroot, USER 65532. Both added to images.yml matrix (browser-service ctx=browser-service; browser-proxy ctx=.).
- TODO: pin Playwright base by digest (@sha256) for reproducible builds; pin GO_VERSION/BASE_IMAGE digests in CI follow-up.
- SECURITY GAP (follow-up, app code not chart): browser-service does NOT yet launch Chromium with --proxy-server=http://127.0.0.1:8888 (protocol §5). Until wired (e.g. BROWSER_PROXY_URL env in browser.ts launch args), Chromium bypasses the netguard sidecar and relies on the in-service route ceiling + coarse pod netpol. Needs a small slice-A change + test.
- Commands: `helm lint charts/skquad` → 0 failed; `helm template` enabled=true+token → 37 docs valid YAML (ns, 2×Secret, Deployment, Service, 3 netpols, gateway env present); enabled=false → zero browser-namespaced/kind resources (only inert gateway placeholder rule); `go build ./...` in browser-proxy OK; `npm run build` in browser-service OK; `docker build -f browser-proxy/Dockerfile .` → success.
- Result: committed on feat/tg6-browser-service (no push).
- Image verification addendum: browser-service image built (podman) and smoke-tested in-container: bad-token→401, good-token→200, POST /v1/sessions→201 (real Chromium acquired from pool), MCP tools/list→200. GOTCHA FOUND+FIXED: playwright-core treats executablePath as a LITERAL path, not a PATH lookup — app default 'chromium' fails without an absolute path; Dockerfile now sets ENV BROWSER_EXECUTABLE=/usr/local/bin/chromium (symlink to /ms-playwright/chromium-1243/chrome-linux64/chrome; newer Playwright layout is chrome-linux64, not chrome-linux). pwuser is uid 1001 in base → usermod to 1000 to match chart runAsUser. browser-proxy image built OK. Chat secret-masking mangles token literals typed into exec commands (slice-A gotcha confirmed) — smoke tests must read the token from process.env, never retype it.

## 2026-10-07 ~09:20 ACST — TG-6 slice F: Chromium proxy enforcement fix
- Objective: close security gap from slice E — Chromium launched without --proxy-server, bypassing the netguard egress sidecar.
- Files: browser-service/src/browser.ts (exported chromiumLaunchOptions with mandatory --proxy-server + --proxy-bypass-list=<-loopback>; BROWSER_PROXY env override, 'none' dev-only), browser-service/test/browser.test.ts (4 new tests).
- Commands: npm run build && npm test → 59 pass / 0 fail.
- Result: all browser egress now flows through browser-proxy (netguard IP-pin) by construction, not just by netpol.

## 2026-10-07 ~10:50 ACST — TG-8 slice A: grant-change linter (built by parent; worker returned empty)
- Objective: implement docs/tg8-grant-approvals-spec.md §A linter after slice-A worker died with no output.
- Files: control-plane/internal/grantlint/{grantlint.go,grantlint_test.go} (new).
- Semantics clarified: widening codes (new_credentialed_reach/new_http_method/new_mcp_tool) require non-nil before; absolute metadata_path always; cluster_internal_path gained-based (fires for brand-new private-space grants). Spec doc updated to match.
- Commands: go vet + go test ./internal/grantlint/... -count=1 → ok (17 tests incl. known-bad corpus, determinism x25, conservative unparseable-host).
- Note: full CP suite currently broken by slice-B in-flight Store interface change (MemoryStore missing CreateGrantRequest) — expected mid-work state, not a slice-A regression.

## 2026-10-07 ~10:45 ACST — TG-8 slice B: grant-request state machine + tier routing (sherlock)
- Objective: implement docs/tg8-grant-approvals-spec.md §B — grant_requests table, routing state machine, inbox notifications, HTTP endpoints with owner/admin authz. Scope: control-plane only (no web/tool-gateway/charts).
- Files: storage/migrations/0049_grant_requests.sql (new), domain/types.go (GrantRequestState, GrantLintFinding, FindingsHaveBlock, GrantRequest), storage/storage.go (GrantRequestStore + GrantRequestFilter + GrantRequestUpdate, added to Store aggregates), storage/memory_grant_requests.go (new), storage/postgres_grant_requests.go (new), httpapi/grant_requests.go (new: linter wiring, service, handlers), httpapi/server.go (grantLinter field + serverDeps + NewWithGrantLinter + NewWithGrantLinting + routes + Store interface), cmd/api/main.go (NewWithDependencies → NewWithGrantLinting wires grantlint.LintChange in production), httpapi/grant_requests_test.go (new, 11 tests).
- Linter wiring: grantlint landed mid-session (slice A, commit 6fca947) matching the §A pinned signature exactly, so the local mirror was retired: GrantChangeSnapshot = grantlint.ChangeSnapshot (type alias), GrantLinter matches func(*ChangeSnapshot,*ChangeSnapshot)[]Finding. lintGrant converts grantlint.Finding → domain.GrantLintFinding at the boundary so storage/Inbox never import the linter. before=nil (new grant, empty baseline). nil linter ⇒ no findings (auto-approval stays enabled) for builds without grantlint.
- Owner attribute: read from registry_resources.owner_user_id via GetResourceByID at request/approval time — no new RBAC role. approve-owner/deny(pending_owner) require caller==owner OR platform_admin; approve-admin/deny(pending_admin) require platform_admin.
- Inbox reuse: existing InboxStore.CreateInboxMessage, user-level (squad_id empty, allowed since 0037). pending_owner/pending_admin reuse kind 'action_required'; outcomes add kinds 'grant_approved'/'grant_denied' (0049 widens the CHECK, precedent 0029/0041). Admin fan-out via ListUsers filtered to RolePlatformAdmin. Notifications are best-effort (never fail a committed transition).
- Routing implemented: BYO low/medium + no block → auto-approve, NO request row, grant materialized directly (GrantAgentPermission with requested_scope as constraints). medium shared → pending_owner. high → pending_owner then pending_admin. Block finding overrides auto-approval → pending_owner + findings_json. Owner approve: high→pending_admin, else approved+materialize. Deny from any pending state by that state's authority. Guarded transitions: UpdateGrantRequestState(expectedFrom) ⇒ ErrConflict→409 (race-safe in both stores).
- Endpoints: POST /api/v1/grant-requests {resource_id, agent_id, requested_scope, expiry?} (201 row / 200 auto_approved), POST .../{id}/approve-owner, .../approve-admin, .../deny {reason}, GET /api/v1/grant-requests?state=&mine=owner|admin. 403 forbidden / 404 not_found / 409 invalid_transition mapped cleanly.
- DEVIATIONS from spec: (1) added requested_scope JSONB column — spec's column list omitted it but approval must materialize the requested constraints; (2) agent_id REQUIRED on POST (400 if missing) — "grant to squad" has no materialization target in v1 (schema keeps it nullable for later); (3) owner-less resources route straight to pending_admin (nobody holds the owner attribute); (4) warn-only findings do NOT disable auto-approval in v1 (block-only, per deliverable wording; warns ride along on created rows).
- Commands: `go vet ./...` clean; `go test ./... -count=1` ALL GREEN (16 packages; 11 new TestGrantRequest* tests: medium-shared happy path, high two-step, BYO auto-approve no-row, findings-force-review, invalid-transition 409s, wrong-owner 403, non-admin approve-admin 403, deny-from-pending_admin, expiry round-trip, list filters+admin authz, 404/validation, ownerless routing).
- Result: committed on this worktree branch (no push).

## 2026-10-07 ~11:35 ACST — TG-8 slice C1: confirmation gates + standing grants, control-plane side (sherlock)
- Objective: implement docs/tg8-grant-approvals-spec.md §C — pending_confirmations + standing_grants tables, standing-first check, owner 3-action decision flow (deny / approve-once / approve-standing), race-safe transitions, gateway-facing internal endpoints, owner/admin user-facing endpoints. Scope: control-plane only (no web/tool-gateway/charts/grantlint).
- Files: storage/migrations/0050_confirmations.sql (new), domain/types.go (ConfirmationState, PendingConfirmation, StandingGrant), storage/storage.go (ConfirmationStore + ConfirmationFilter/Update + StandingGrantFilter, added to Store aggregates + httpapi Store), storage/memory_confirmations.go (new), storage/postgres_confirmations.go (new), httpapi/confirmations.go (new: service + handlers), httpapi/server.go (confirmationNow injectable clock + routes), httpapi/confirmations_test.go (new, 11 tests).
- Migration 0050: pending_confirmations (id, resource_id FK cascade, agent_id UUID no-FK [slice B precedent: decision record survives agent deletion], tool, args_hash, state CHECK pending|approved_once|approved_standing|denied|expired, inbox_message_id NULL, requested_by FK users = resource owner resolved at request time, denied_reason, approved_at, consumed_at, created/updated; indexes (state) and (resource_id,tool,args_hash)). standing_grants (id, resource_id FK cascade, agent_id TEXT NOT NULL — specific agent v1, '*' literal reserved & never matched in v1, tool, expires_at, created_by, created_at, revoked_at NULL; UNIQUE (resource_id, agent_id, tool) WHERE revoked_at IS NULL). Inbox kind CHECK widened with 'confirmation_denied' (precedent 0049).
- Service semantics: RequestConfirmation checks LIVE standing grant FIRST (not revoked, expires_at > now) → {mode:"auto", matched_standing_grant_id} + audit confirmation.standing_match; else pending row + owner action_required inbox (slice B pattern reused; body carries resource name, tool, args_hash prefix(12+…), created, the 3 actions) then links inbox_message_id. ApproveOnce: pending→approved_once, approved_at=now (TTL 15min enforced at consume). ApproveStanding: pending→approved_standing + UpsertStandingGrant (expiry default +90d); current call satisfied via consume (approved_standing path). Deny: pending→denied + denied_reason + audit + confirmation_denied inbox outcome message. All decisions guarded: expectedFrom=pending, second decision ⇒ ErrConflict→409.
- ConsumeConfirmation(confID, args_hash): args_hash mismatch → {allowed:false, reason:"args_hash_mismatch"} (does NOT burn the approval). approved_once: consumed_at set race-safe (expectedFrom=approved_once; lost race → denied_replayed); approved_at older than 15min → row marked expired, {allowed:false, reason:"approval_expired"}. approved_standing: live standing grant RE-VALIDATED at consume (revoke between approve and consume is immediately effective — invariant 2) → {allowed:true, mode:"standing", matched_standing_grant_id} + audit; grant not live → standing_grant_not_live. denied → "denied_by_owner[: reason]". expired → "confirmation_expired". pending → "confirmation_pending".
- Internal endpoints (gateway trust class — SAME as existing /internal/v1/policy & /credentials: no app-layer auth, cluster NetworkPolicy enforces reachability; that IS the existing internal auth pattern): POST /internal/v1/confirmation/check {resource_id, agent_id, tool, args_hash} → 200 {mode:"auto"|"pending", confirmation_id?, matched_standing_grant_id?}; POST /internal/v1/confirmation/consume {id, args_hash} → 200 {allowed, mode?, reason?, matched_standing_grant_id?}. 400 missing fields, 404 unknown resource/agent/confirmation, 400 no_owner.
- User-facing (human auth middleware): GET /api/v1/confirmations?mine=true&state= (owner sees own decisions; admin sees all), POST /api/v1/confirmations/{id}/approve-once, POST .../approve-standing {expiry?} → {confirmation, standing_grant}, POST .../deny {reason}, GET /api/v1/standing-grants (owner own / admin all), DELETE /api/v1/standing-grants/{id} → soft revoke (one row update, revoked_at set; second revoke 404). Authz: resource owner attribute OR platform_admin.
- DEVIATIONS from spec: (1) agent-visible deny reason is delivered via the ConsumeConfirmation reply (denied_by_owner: <reason>) — the inbox is user-only in v1, so the confirmation_denied inbox message goes to the owner's record (mirror of B's grant_denied-to-requester pattern, retargeted); (2) gated check on an owner-LESS resource fails 400 no_owner (nobody can decide; spec assumes an owner); (3) approved_standing consume re-validates the standing grant so revocation is immediately effective (spec silent; invariant 2 wins); (4) approved_at/consumed_at columns added beyond the spec's column list — required by TTL + single-use semantics in the deliverable.
- Commands: `go vet ./...` clean; `go test ./... -count=1` ALL GREEN (13 packages, 11 new TestConfirmation* tests: check→pending+inbox, approve-once single-use + denied_replayed, wrong-hash denied (approval not burned), approve-standing auto-match + current-call satisfied, standing expiry no-match (injected clock), revoke stops match + keeps one row + second revoke 404, owner-only authz (bob 403s, admin sees all), deny flow + reason + inbox outcome, double-approve 409s, once-TTL expiry at consume (injected clock), validation/no-owner). NOTE: TestS216InboxListEnrichmentAndCascade flaked ONCE under parallel load in an intermediate run (passes in isolation and in 4/4 subsequent full runs; slice C touches no attachment/list code) — pre-existing timing flake, not a slice-C regression.
- Result: committed on feat/tg8-risk-approvals (no push).

## 2026-10-07 ~12:20 ACST — TG-8 slice C2: gateway confirmation-gate enforcement (sherlock)
- Objective: enforce §C confirmation gates in tool-gateway dispatch — check/consume against the slice-C1 CP internal endpoints, gated by a typed grant/ceiling flag, fail-closed, audited. Scope: tool-gateway/ + WORKLOG only.
- Files: internal/policy/confirmation.go (new: ConfirmationRequired typed accessor), internal/confirmation/client.go (new: CP check/consume client + ArgsHash), internal/drivers/confirmationctx.go (new: satisfied-context marker), internal/httpapi/confirmationgate.go (new: gate + response envelopes), internal/httpapi/server.go (Deps.Confirmation + gate hooks in web/rest/mcp/git handlers before driver dispatch), internal/drivers/mcp/driver.go (confirmation_required denial now skipped when ctx carries the satisfied marker), cmd/gateway/main.go (wired confirmation.NewClient(cfg.CPBaseURL, PolicyTimeout)), internal/httpapi/confirmation_test.go (new, 11 tests), internal/confirmation/client_test.go (new, 1 test).
- Gate flag: policy.ConfirmationRequired(grant, tool) reads Config then Ceiling, sticky-true (either layer true ⇒ gated; nothing loosens below floor). Recognized shapes: top-level `require_confirmation` (spec name) AND `requires_confirmation` (pre-existing MCP alias), plus `per_tool.<name>.{require_confirmation|requires_confirmation}` — reuses the existing MCP per-tool confirmation concept per task instruction. Default false (ungated). Malformed layers ignored (never widen, never un-gate).
- Tool identity per handler: web="fetch", rest="rest_call", mcp=MCP tool name (fallback operation), git="git". args_hash = sha256 hex over length-prefixed (resource_id, operation, payload bytes) — collision-free field boundaries.
- Agent-facing envelopes: pending → HTTP 202 {"error":"pending_confirmation","confirmation_id":"<id>","hint":"owner approval required; retry with header X-Skquad-Confirmation-Id after approval"} (driver NOT executed). Denied retry → HTTP 403 {"error":"confirmation_denied","reason":"<stable code>","message":"<CP reason verbatim>"} — codes: denied_replayed, args_hash_mismatch, approval_expired, standing_grant_not_live, denied_by_owner, confirmation_expired, confirmation_pending. CP unreachable / no client wired → HTTP 503 {"error":"confirmation_unavailable","message":"confirmation service unreachable; failing closed"}; gated call NEVER executes without a positive CP answer.
- Audit: every gated dispatch emits one audit.Event with Detail JSON {"gate":"auto|once|standing|pending|denied|unavailable", confirmation_id?, standing_grant_id?, reason?} on the existing Emitter path (decision=allow for pass outcomes, deny for pending/denied/unavailable).
- Retry flow: X-Skquad-Confirmation-Id header present ⇒ consume {id, args_hash} instead of check; allowed ⇒ dispatch ctx marked drivers.WithConfirmationSatisfied so the MCP driver's placeholder confirmation_required fail-closed yields to the real gate. Header ignored for ungated grants (zero CP calls asserted in tests).
- DEVIATIONS: (1) git args_hash binds the trailing path ("<org>/<repo>.git/<service>"), NOT packfile bytes — the streaming proxy never buffers the body; approvals bind addressed repo+service, not pack contents. (2) The MCP driver's hard "confirmation_required" denial was relaxed to fire only WITHOUT the satisfied marker — required so approved MCP calls aren't dead-ended at the driver; existing MCP tests unchanged and still green. (3) The gate emits its own audit event rather than merging into the handler's allow event (cleaner, one extra event per gated dispatch). (4) consume returning non-200 (e.g. unknown id ⇒ CP 404) is treated as confirmation_unavailable (fail-closed) rather than a mapped denial code — CP contract answers denials with 200+reason.
- Commands: `go vet ./...` clean; `go test ./... -count=1` ALL GREEN (12 new tests: gated+auto executes w/ standing id audit, gated+pending 202 no-exec, retry-once executes then replay 403 denied_replayed, args changed after approval 403 args_hash_mismatch, standing executes + audit standing id + reusable, standing revoked 403 standing_grant_not_live, owner denial reason verbatim, CP down fail-closed (check + consume paths), non-gated grant ZERO CP confirmation calls, per_tool MCP shape gated, missing client fails closed, ArgsHash stability/collision).
- Result: committed on this worktree branch (no push).

## 2026-10-07 ~12:30 ACST — TG-8 slice D: web UI for approvals/confirmations/standing grants (sherlock)
- Objective: implement docs/tg8-grant-approvals-spec.md §D in web/ — inbox confirmation card (3 actions), grant-request review view, standing grants panel, navigation, tests. Scope: web/ + WORKLOG only; backend untouched.
- Files added: web/src/lib/grantsWorkflow.ts (types mirroring slice B/C1 JSON + pure helpers: +90d expiry default, dateInputToIso end-of-day UTC, standingGrantStatus live/expired/revoked, confirmation decision labels/chips, grantRequestStateMeta, findingSeverityClass block-red/warn-amber, matchConfirmationForInboxMessage, summarizeScope, shortArgsHash); web/src/lib/grantsApi.ts (typed client: listGrantRequests(mine/state), approveGrantOwner/Admin, denyGrantRequest, listConfirmations(mine/state), approveConfirmationOnce/Standing{expiry?}, denyConfirmation, listStandingGrants, revokeStandingGrant — all via shared apiGet/apiPost/apiDelete so the OIDC /proxy is honoured, S-205 posture); components ConfirmationDecisionCard.tsx, GrantRequestsPanel.tsx, StandingGrantsPanel.tsx.
- Inbox wiring: ConfirmationDecisionCard renders inside the inbox reading view for kind=action_required. JOIN STRATEGY: the C1 inbox payload carries NO structured confirmation id — the confirmation row carries inbox_message_id — so the card fetches GET /confirmations?mine=true&state=pending and matches on that link; no match ⇒ renders nothing (grant-review action_required messages stay plain). THREE buttons exactly: Deny (opens reason input, blank→"denied") / Approve (one-shot) / Approve This and Future (date picker default today+90d, posted as YYYY-MM-DDT23:59:59Z). Optimistic: badge+disabled on click; failure reverts + role=alert error toast.
- Grant-requests view: Settings tabs "Grant Requests" — owner section (mine=owner) always, admin co-sign section (mine=admin) for platform_admin only. State badges (awaiting owner/admin chip-in-review, approved chip-done, denied chip-blocked). Row expand: findings list (block=red .finding-block, warn=amber .finding-warn) + requested-scope summary + decision stamps/denied reason. Buttons follow slice-B authority: approve-owner shown on pending_owner (owner or admin), approve-admin ONLY on pending_admin AND isAdmin; deny per current state's authority. Deny carries reason.
- Standing Grants panel: Settings tab "Standing Grants" — table resource/tool/agent/expiry/created_by/status; live=chip-done+Revoke, expired=chip-paused dimmed, revoked=chip-blocked dimmed+strikethrough+revoked-since; Revoke gated by ConfirmDialog → DELETE /standing-grants/{id} → refresh; empty-state guides to "Approve This and Future".
- Navigation: two new Settings tabs (visible to ALL signed-in users — owners decide on their own resources; server scopes every list by caller). Inbox already nav'd. resolveSettingsTab passes the new tabs through for non-admins.
- Tests: grantsWorkflow.test.ts (15), grantsApi.test.ts (13 — every wrapper's exact endpoint+body), ConfirmationDecisionCard.jsdom.test.tsx (8 — join, 3 buttons, approve-once call, deny reason + blank fallback, standing default +90d ISO + custom date, error revert), GrantRequestsPanel.jsdom.test.tsx (13 — sections by role, badges, findings severity classes, role-gated approve-owner vs approve-admin, terminal states inert, deny body, error toast), StandingGrantsPanel.jsdom.test.tsx (9 — columns, live/expired/revoked visuals, confirm-gated revoke, cancel, error, empty). Inbox jsdom extended (+3: card opens for linked action_required, absent for unlinked, no /confirmations fetch for plain agent_message) and its lib/api mock switched to importOriginal-spread so grantsApi's apiPost resolves.
- BACKEND PAYLOAD GAPS FOUND (reported, NOT changed): (1) the confirmation inbox message has no structured confirmation_id — join only works via confirmation.inbox_message_id (fine, but a payload field would be more direct); (2) PendingConfirmation JSON carries resource_id only — no resource NAME — so the inbox card and standing-grants table show raw resource ids (message body has the name but isn't machine-readable); (3) GrantRequest carries only requested_scope ("after") — no before-snapshot — so the UI "before/after diff" is the requested-scope summary + linter findings detail (findings encode what was gained/widened).
- Commands: `npx vitest run` → 91 files, 1246 tests ALL GREEN (was 1214 before slice D; +32 new). `npm run build` clean. eslint on new files clean (inbox/page.tsx has ONE pre-existing react-hooks/set-state-in-effect error, verified present at HEAD before my change — untouched).
- Result: committed on feat/tg8-risk-approvals worktree (no push).

## 2026-10-07 12:45 — TG-8 slice D-fix: web branch-coverage top-up
- Objective: CI "Web — Unit tests with coverage" failed only on branches 89.87% < 90% global threshold.
- Files changed (tests only, no production code):
  - web/src/lib/grantsWorkflow.test.ts — +6: confirmationIsPending false-side, confirmationDecisionChip default + approved_once, grantRequestStateMeta unknown-state default, countFindingsBySeverity non-block/warn severity, summarizeScope empty numeric_caps.
  - web/src/lib/grantsApi.test.ts — +2: listConfirmations no-filter and falsey mine/empty-state (no query string appended).
  - web/src/components/StandingGrantsPanel.jsdom.test.tsx — +3: non-array payload, missing expiry em-dash, non-Error revoke fallback toast.
  - web/src/components/ConfirmationDecisionCard.jsdom.test.tsx — +2: non-array confirmations list hides card, non-Error rejection fallback + revert.
  - web/src/components/GrantRequestsPanel.branches.jsdom.test.tsx — NEW (+8): fetch-error notice, non-array payload guard, collapse-on-second-toggle, null agent_id "squad grant", denied_reason + default-scope fallback, owner/admin approval stamps, blank-reason deny "denied" fallback, non-Error rejection fallback.
- Commands: `npx vitest run --coverage` → 92 files, 1267 tests ALL GREEN (was 1246; +21). Branches 90.49% (3227/3566) ≥ 90% threshold with margin. `npm run build` clean.
- Remaining known-uncoverable-by-UI branches: GrantRequestsPanel busy-guard (line 72), StandingGrantsPanel !pendingRevoke guard (line 35), ConfirmationDecisionCard cancelled-race (line 58) + no-confirmation guard (line 73) — defensive early-returns unreachable through rendered interactions.
- Result: committed on feat/tg8-risk-approvals worktree (no push).

## 2026-10-07 13:55 — TG-9 slice C: audit dashboard + per-resource metering rollups (web only)
- Objective: new Audit & Metering dashboard (admin + resource-owner scoped per backend enforcement), human-readable TG-8 decision codes, detail drawer, per-resource metering rollups, nav, tests ≥ CI branch threshold. Backend untouched.
- Backend endpoints wired (discovered, NOT changed):
  - GET /api/v1/audit?squad_id=<id>&limit=<n> — platform_admin only (listAudit)
  - GET /api/v1/squads/{squadID}/audit?limit=<n> — squad owner or admin (listSquadAudit)
  - Existing metering (unchanged, per-agent/squad only): GET /squads/{id}/metering, GET /agents/{id}/metering?since=, GET /metering/summary, GET /costs/summary
  - limit: server default 100, cap 500 (boundedIntQuery) — UI window 100/200/500.
- Files changed (all under web/):
  - src/lib/audit.ts NEW — AuditFilters, buildAuditPath (admin vs squad-scoped endpoint, squad_id+limit only), filterAuditEntries (agent/task/resource/decision/time client-side), STABLE_DECISION_CODES (12 backend codes → human labels: denied_replayed→"already used", ceiling_exceeded→"limit exceeded", session_invalid, pending_confirmation, args_hash_mismatch, approval_expired, standing_grant_not_live, denied_by_owner, confirmation_expired/pending, browser_busy, confirmation_unavailable), deriveDecision (gate→action→reason precedence), deriveTier, taskRefFor, formatActor, clampAuditLimit.
  - src/lib/resourceMetering.ts NEW — aggregateResourceRollups (per resource_type:id calls/allowed/denied/pending/lastSeen from audit entries), rollupTotals. Tokens/cost NOT attributable per resource (see gaps).
  - src/app/audit/page.tsx NEW — tabs "Audit log" / "Resource metering"; filter bar (squad, agent, task, resource, decision, from/to, window); table timestamp/actor/resource/action/decision-chip/tier; EventDetail drawer with full fields + metadata JSON; owner "Pick a squad" gate; loading/empty/error states.
  - src/components/AppShell.tsx — admin-only "Audit & Metering" rail item (tailNavForRole); icons.tsx IconAudit.
  - src/lib/breadcrumbs.ts — /audit crumb label.
  - src/lib/api.ts — AuditEntry += metadata?: unknown (additive wire field).
  - src/app/globals.css — chip-allow/deny/pending + audit table/filter/detail styles.
  - vitest.config.ts — coverage include: src/app/audit/page.tsx.
  - Tests: src/lib/audit.test.ts (41: code-table completeness vs backend list, path building, filters, decision precedence), src/lib/resourceMetering.test.ts (8: aggregation math, ordering, lastSeen, totals), src/app/audit/page.jsdom.test.tsx (18: admin/owner endpoint selection, filters, chips, drawer, metering tab, empty/error states).
- BACKEND GAPS FOUND (reported, NOT fixed):
  1. Audit list supports ONLY squad_id + limit — no server-side agent/task/resource/time/decision filters; UI filters client-side over the ≤500-event window (truncation risk for busy squads).
  2. No per-resource metering: metering aggregates exist per squad/agent/platform only; no raw metering list endpoint → per-resource tokens/cost impossible from API; UI shows audit-derived call/decision counts with tokens/cost marked "n/a" + TODO in resourceMetering.ts.
  3. tool-gateway dispatch audit (audit.Event: gate outcome, resource, operation, decision) goes to the stdout sink only — not queryable via control-plane, so gateway-level gate rows don't appear in /api/v1/audit.
- Commands: `vitest run --coverage` → 95 files, 1334 tests ALL GREEN; global branches 90.45% (≥90.3 target, CI gate 90). `npm run build` clean (/audit route static). eslint new files clean.
- Note: worktree node_modules installed via `cp -al` from main checkout (identical lockfile); symlink rejected by Turbopack.
- Result: committed on feat/tg9-audit-drills worktree (no push).

## 2026-10-07 15:15 — TG-9 slice A: security bypass suite + secret probe + revocation harness (S-255)
- Objective: live-runnable security drills in `scripts/security-drills/` — network bypass assertions, env-secret custody probe, revocation-latency timing harness, weekly CronJob manifest (manifest only, chart gating later).
- Files changed: `scripts/security-drills/{lib.sh,bypass_suite.sh,secret_probe.sh,revocation_drill.sh,drill-cronjob.yaml,results-20261007.json}` (all new).
- Commands run (LIVE vs lab cluster, KUBECONFIG=k3s-cluster):
  - `./bypass_suite.sh` → 10 PASS / 2 FAIL (exit 1)
  - `./secret_probe.sh` → 1 violation (exit 1)
  - `./revocation_drill.sh --poll-only` → 3 PASS (exit 0)
  - `bash -n` all scripts clean (shellcheck not installed on host).
- SYSTEM FINDINGS (real, not script bugs):
  1. **CRITICAL — netpol startup race:** freshly created pods in squad namespaces have a ~1–3s window where NetworkPolicies are not yet enforced. Reproduced twice: race pod probe #1 @02:59:18 got http=200 to internet (blocked from #2 on); final bypass run startup-race check caught 1/15 probes reaching internet before first block. A malicious agent pod can exfiltrate at birth. Mitigation options: init-container that blocks until policy verified, kubectl wait-on-enforcement pattern, or CNI with synchronous enforcement (e.g. kube-egress-policy/cilium). Needs decision.
  2. **HIGH — browser pod bypasses its SSRF proxy:** `skquad-browser-egress` allows 0.0.0.0/0:80,443 except only 10.43.0.0/16. Raw curl from browser-service container reaches the internet directly (http=200), skipping browser-proxy's SSRF floor/denylist entirely. RFC1918 (192.168.68.0/24), CGNAT and 169.254.0.0/16 are NOT excluded from browser egress — lab-host "PASS" was only because nothing listens on 192.168.68.131:80. Fix: add except blocks for 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 169.254.0.0/16, 100.64.0.0/10; ideally iptables-redirect in pod so proxy is unavoidable.
  3. **MEDIUM — browser pod carries BROWSER_INTERNAL_TOKEN in env** (secretRef in browser-service container). Violates strict gateway-custody for data-plane pods. It is a platform-internal service token (gateway↔browser auth), not a BYOM/agent credential — decide whether custody rule applies or browser is reclassified as trusted infra.
  4. **INFO — gateway status asymmetry:** wrong token + real agent id → 401 (correct). Unknown agent id → 502 policy_unavailable (fail-closed deny, but distinguishes unknown-agent from bad-credential to callers).
- Revocation harness mechanics: grants are DB-only (CP Postgres), surfaced via `GET /internal/v1/policy?agent=<id>` (no app-layer auth, topology-protected). Gateway caches with TTL+ETag (live `SKQUAD_TOOL_GATEWAY_POLICY_TTL=30s`, fail-closed). Harness port-forwards api-server, polls every 2s, hashes snapshot; full mode takes `--grant-delete-ts` (admin revokes via UI/API) and timestamps first change → staleness ≤30s target. Poll-only mode proved: endpoint live (200), If-None-Match→304 revalidation works, snapshot stable.
- Secret probe scoping: ASSERTED = pods labelled `skquad.io/agent-id` (none running — agent runtime idle) + all skquad-browser pods. EXEMPT (inventory only, justified in script header) = skquad-system infra (api-server/operator/tool-gateway/llm-gateway/postgres/web/embedder — legitimate custody).
- Result: committed on feat/tg9-audit-drills worktree (no push). Suites exit non-zero BY DESIGN until findings 1–3 are remediated — that is the drill telling the truth.

## 2026-10-07 16:35 ACST — TG-9 slice B: netpol startup-race mitigation via blocking netpol-guard init-container (sherlock)
- Objective: close drill finding 1 (CRITICAL) — freshly-scheduled pods in squad namespaces had a ~1–3s unenforced-egress window. Ross-approved option (a): agent pods must not start their workload until egress enforcement is CONFIRMED by a blocking init-container.
- WHERE THE AGENT POD SPEC LIVES: agent pods are NOT chart-templated — they are built in Go by the operator: `operator/internal/controller/agent_controller.go` → `applyAgentDeploymentSpec()` (per-agent Deployment, pod template carries `skquad.io/agent-id`). Guard wiring: chart values `agentNetpolGuard.*` → operator Deployment env `SKQUAD_NETPOL_GUARD_*` → `netpolGuardContainer()` prepends init-container `netpol-guard` to the agent pod spec. Pod kinds: exactly ONE kind got the guard (the agent runtime pod). Browser pods are a separate chart-rendered kind and intentionally NOT guarded here (their egress story is the proxy + slice-A finding 2, separate remediation).
- Files changed:
  - `charts/skquad/values.yaml` — new `agentNetpolGuard:` block: enabled=true, canaryUrl=https://example.com, probeIntervalMs=250, maxWaitSeconds=30, requiredBlockedProbes=3, image=curlimages/curl:8.10.1 (matches drill convention).
  - `charts/skquad/templates/operator-deployment.yaml` — renders the 6 `SKQUAD_NETPOL_GUARD_*` env vars on the operator (bool-aware ENABLED rendering, same pattern as builtinToolsEnabled).
  - `operator/internal/controller/agent_controller.go` — `netpolGuardScript` const (POSIX-sh probe loop), `netpolGuardEnabled()`, `netpolGuardInt()` (invalid knobs fall back, never widen), `netpolGuardContainer()`; `applyAgentDeploymentSpec` sets/clears `InitContainers` explicitly so CreateOrUpdate removes the guard when disabled.
  - `operator/internal/controller/squad_controller.go` — `int64Ptr` helper.
  - `operator/internal/controller/netpol_guard_test.go` — NEW, 5 tests: default-enabled shape+env+securityContext, disabled absent + explicit clearing, knob overrides, invalid-knob fallback, script semantics (--max-time 2, counter reset, FAIL-CLOSED, no curl --fail).
  - `scripts/check_netpol_guard_template.sh` — NEW chart-shape check (helm template: defaults on, enabled=false renders "false", knob overrides, exactly 6 guard env vars on the operator deployment only).
  - `scripts/security-drills/bypass_suite.sh` — old raw startup-race probe reclassified FAIL→INFO (`raw-startup-race-nonagent`, informational for unguarded bare pods); NEW `agent-guard-birth` check: mimic pod in squad namespace with the same guard script + params read LIVE from the operator deployment env (chart-default fallback); asserts Ready + CONFIRMED log + first app-container probe blocked (0 pre-block hits); guard-disabled on operator = FAIL. Guard pod added to cleanup.
- Guard semantics: loop `curl --max-time 2 $CANARY` every probeInterval; NON-ZERO curl exit (7 refused / 28 timeout / 5-6 unreachable) = connection blocked → consecutive++; ZERO exit (any full HTTP response, any status, TLS ok) = REACHED internet → counter reset. requiredBlockedProbes consecutive blocked → exit 0 (enforced). maxWaitSeconds exceeded → exit 1 FAIL-CLOSED (pod stuck Init:Error, workload never starts). Logs counts/status only, no secrets.
- LIVE-DRILL-FOUND BUG (fixed): `runAsNonRoot:true` + curlimages/curl's non-numeric `curl_user` → CreateContainerConfigError on kubelet verification. Fixed by pinning `runAsUser:1000 / runAsGroup:1000` in the guard container (operator + drill mimic) + regression assertion in Go test.
- Commands: `helm lint` clean (icon INFO only); `bash scripts/check_netpol_guard_template.sh` 15/15 PASS; `go build ./...` + `go vet` + `go test ./... -count=1` operator ALL GREEN (incl. 5 new guard tests); `bash -n` all drill scripts clean; LIVE `bypass_suite.sh` → `agent-guard-birth` PASS ("guard confirmed enforcement before workload start; first app-container probe blocked curl exit=7 — 0 pre-block internet hits"), raw race caught the race again this run (1/15 reached, probe #1, blocked from #2) now INFO. Remaining suite FAIL is only the known slice-A finding 2 (browser direct internet) — out of slice-B scope.
- NOTE: guard takes effect for agent pods once the OPERATOR image carrying this code is deployed; until then the drill reads chart-default params via fallback and the real agent pods remain unguarded.
- Result: committed on feat/tg9-audit-drills worktree (no push).

## 2026-10-09 20:05 — S-261: friendly agent workspace PVC naming
- Objective: rename per-agent workspace PVC from `agent-agent-<guid>-workspace` to `<owner>-<squad>-<agent>-workspace-<guid>` with NO renames of existing volumes.
- Design: name is composed by the control plane at agent creation and fixed immutably in `agents.workspace_pvc_name` (DB) → mirrored to Agent CR `spec.workspacePVCName` (only when storage enabled). Operator prefers `spec.workspacePVCName`, falls back to legacy `agent-<cr-name>-workspace` when empty. Pre-S-261 rows keep '' forever → their live PVCs are never renamed.
- Files changed:
  - control-plane/internal/k8sname/k8sname.go (NEW): SanitizePart / OwnerSlug / WorkspacePVCName (lowercase, non-[a-z0-9-]→'-', collapse, trim; skip empty components; truncate prefix only, never the `-workspace-<GUID>` tail; 253-char RFC1123 cap; empty GUID ⇒ no name).
  - control-plane/internal/k8sname/k8sname_test.go (NEW): 7 tests — unicode/spaces/uppercase/collapse/over-length truncation preserving GUID tail/empty components/RFC1123 validity.
  - control-plane/internal/domain/types.go: Agent.WorkspacePVCName field.
  - control-plane/internal/storage/migrations/0053_agent_workspace_pvc_name.sql (NEW): ADD COLUMN workspace_pvc_name TEXT NOT NULL DEFAULT ''.
  - control-plane/internal/storage/memory.go: CreateAgent derives name post-GUID; UpdateAgent cannot change/clear it (immutability enforced).
  - control-plane/internal/storage/postgres.go: CreateAgent in-tx: squad/owner join, derive after INSERT, fix UPDATE in same tx before outbox enqueue; workspace_pvc_name added to all agent SELECT lists + scanAgent. UpdateAgent never touches the column.
  - control-plane/internal/kube/cr_writer.go: emits spec.workspacePVCName only inside the StorageEnabled block.
  - control-plane/internal/kube/cr_writer_s261_test.go (NEW): 3 tests — emitted when storage+name, absent when storage off, absent when name unset.
  - control-plane/internal/storage/workspace_pvc_name_test.go (NEW): 3 tests — derived name shape, update cannot rename/clear, GUID whole in tail.
  - operator/internal/api/v1/types.go: AgentSpec.WorkspacePVCName (optional string).
  - operator/internal/controller/agent_controller.go: workspacePVCName() prefers spec field (TrimSpace), legacy fallback otherwise — used by pod ClaimName, create, and delete paths (single function, no drift).
  - operator/internal/controller/agent_controller_pvc_s261_test.go (NEW): 4 tests — prefer spec, legacy fallback, reconcile creates friendly PVC + pod ClaimName matches + no legacy shadow PVC + S-135 portability rule intact, delete removes friendly PVC.
  - charts/skquad/crds/skquad.io_agents.yaml: added optional spec.workspacePVCName property (hand-edited; repo has no controller-gen/Makefile codegen — CRD is hand-maintained).
- Commands run: go build ./... (CP+operator) OK; go vet ./... (CP+operator) clean; go test ./... control-plane ALL ok; go test ./... operator ALL ok. Package counts: k8sname 7, kube 54, storage 97, httpapi 571, operator/controller 75, operator/api/v1 16 — all passing.
- Not verified offline: Postgres migration application (no live PG in test path — parity tests skip without DSN); ArgoCD/CRD apply on cluster (out of scope per task); end-to-end CP→operator with real GUIDs (covered by unit/integration pieces).
- Result: committed on feat/s261-pvc-naming worktree (no push, no cluster contact).

## 2026-10-12 08:3x ACST — S-274: platform prompt full tool catalog + YOUR RESOURCES (Sherlock)

**Objective:** Ross policy 2026-10-12 — ALL agents learn platform capability through the platform prompt: catalog includes ALL tools (built-in + gateway-backed), and every agent's prompt lists the platform resources it has access to.

**Gap found:** `{{tools.enabled}}` rendered only enabled built-ins (`ListBuiltinTools`); gateway tools (rest_call, mcp_list/mcp_call, git-via-gateway) lived only in the fetch-at-wake resources surface; `{{agent.resources}}` was composed but ABSENT from the platform template (resources only in task-context JSON).

**Files changed:**
- `control-plane/internal/promptcompo/platform_prompt.md` — YOUR TOOLS rewritten as "FULL PLATFORM CATALOG" (built-ins + gateway capabilities; capabilities ≠ permissions); new YOUR RESOURCES section rendering `{{agent.resources}}` with git-remote guidance.
- `control-plane/internal/httpapi/prompt_handlers.go` — `gatewayToolLines()` (rest/mcp/git classes listed only when the platform has ACTIVE resources of that type; git additionally requires `cfg.ToolGatewayURL` — no gateway, no advertised remote); `countActiveResources()`; `mergeToolCatalog()` (placeholder handling); git resource lines now carry `(gateway remote: …)`; empty grants render an explicit "(none …)" resources line.
- `control-plane/internal/promptcompo/testdata/golden_*` — regenerated (diff = template change only).
- `control-plane/internal/httpapi/prompt_facts_test.go` — 6 new tests: universal catalog (two agents, different squads), absent-when-no-resources, git-needs-gateway-URL, skips-inactive, granted-resources section (incl. git gateway remote), mergeToolCatalog unit.

**Design note:** awareness ≠ authorization. Catalog is platform-wide truth (only classes with live resources are advertised so the inventory never lies); enforcement stays at the gateway + grants, unchanged. Fetch-at-wake per-grant tool schemas (rest_tool_surface.go) untouched.

**Commands/tests:** `go build ./...` OK; `go vet ./...` clean; `go test ./... -count=1` exit 0 (0 FAIL).

**PR:** TBD → merge on green per TG policy.

## 2026-10-16 20:4x ACST — S-276: notification popover off-screen fix (Sherlock)

**Objective:** Fix bell popover rendering to the right of the bell, outside the browser viewport.

**Root cause:** `.notif-popover` is a non-modal `<dialog>`. The UA stylesheet sets `left: 0` on dialogs; the author CSS set only `right: 0` + explicit `width`. An absolutely positioned element with left+right+width is over-constrained and LTR resolves in favour of `left` — so the popover's LEFT edge pinned to the bell and its 380px body extended off-screen to the right. Verified empirically in headless Chromium: popoverRight=1574 vs viewport 1280.

**Files changed:**
- `web/src/app/globals.css` — `.notif-popover`: added `left: auto` (neutralises the UA inset so `right: 0` anchors). Added `@media (max-width: 768px)` block: popover becomes a fixed sheet below the sticky top bar (`top: 52px; left/right: var(--space-4); width: auto`) because the bell sits ~120px from the viewport right edge on narrow screens (theme pill + padding), where a 380px bell-anchored popover would overflow the LEFT edge instead.

**Verification (headless Chromium, playwright-core against actual globals.css):**
- Before fix: right overflow at 1280px (delta +378px) — bug reproduced.
- After fix: desktop 1280/900 → popover right edge aligns with bell right edge (delta 0), no overflow. Mobile 768/500/420/360 → sheet fits viewport, no left/right overflow. ALL PASS.
- `npx vitest run` NotificationBell + AppShell: 20 pass. Full `npm test`: 99 files / 1402 tests pass. `npm run build`: clean. `npm run lint`: 14 problems — byte-identical to baseline without my change (pre-existing, CSS-only diff, CI has no lint gate).

**Not verified:** live site behind Cloudflare Access (local reproduction used the same Chromium engine + actual shipped CSS).

## 2026-12-08 — S-345 push-ref policy (git driver)
- **Objective:** platform-generic push governance (ADR-0019 follow-up): `push_refs_allow` globs gate WHICH refs a push may move (GitHub free-plan repos can't host branch protection).
- **Files changed:** tool-gateway git driver (policy.go fold, pushgate.go new, driver.go gate wiring, drivers.go StreamResult.RefsRequested, httpapi audit refs_requested), control-plane egresspolicy (validate.go ceiling key+validation, subset.go grant-narrowing check), docs/tool-gateway.md §6.5, tests (pushgate_test.go new, CP validate/subset tests appended).
- **Commands:** `go build ./... && go vet` both modules; `go test ./...` both modules — all green.
- **Result:** unset = unrestricted (backward compatible); set = default-deny per ref; denial precedes credential resolution and upstream connection; gzip'd push bodies parsed via tee/replay byte-identical.

## 2026-12-12 11:50 ACST — S-362 drop plaintext credential_ref fallback in agent auth (Claude Code)
- **Objective:** close the S-362 finding from the 2026-12-12 repo review. `matchesAgentCredential` fell back to comparing the bearer token with `credential_ref` when `credential_hash` was empty. `credential_ref` is a predictable Secret reference (`k8s://<ns>/agent-<id>-credential-<8 hex>`) returned in API responses, so any legacy unhashed identity could be impersonated by anyone who could read it.
- **Files changed:**
  - `control-plane/internal/httpapi/server.go`: an unhashed identity never matches. `authenticateAgent` logs `agent identity has no credential hash; rotate the agent identity`.
  - `control-plane/internal/httpapi/agent_credential_s362_test.go` (new): a unit test plus an HTTP test showing a legacy row rejects both its credential_ref and its old token.
  - `tool-gateway/internal/auth/agent.go`: comment now says the CP and the gateway behave the same.
  - `docs/identity-security.md`: verification contract and rotation note.
- **Commands:**
  - Ran the new tests against the old server.go: both FAIL on the impersonation path. Against the fix: PASS.
  - `go vet ./... && go test ./... -count=1` in control-plane and tool-gateway: green.
- **Result:** fallback removed. Test env (Groot, read-only SQL): 12 identities, 0 without a hash, so no rotations needed there.
- **Next:**
  - Other deployments: run `SELECT count(*) FROM agent_identities WHERE credential_hash = ''` before upgrading, and rotate any rows it finds.
  - Side finding: 7 pre-existing files under control-plane/internal/httpapi are not gofmt-clean and CI has no gofmt check. Track separately.

## 2026-12-12 12:00 ACST — S-359 PR-0: ADR-0021 internal CP API identity (Claude Code)
- **Objective:** record the architecture decision for S-359. The CP's `/internal/v1/*` routes are reachable from agent pods because they share the `:8080` listener that agents use for `/api/v1/agents/me/*`, and they have no app-layer auth. Sherlock reviewed and agreed to the design on 2026-12-12 (Q1–Q6).
- **Files changed:**
  - `docs/adr/0021-cp-internal-workload-identity.md` (new): separate listeners (8080/8081/9091), projected SA token plus TokenReview, per-route roles, CP grant checks, first api-server ingress netpol, interim source-IP guard, two-release cutover.
  - `docs/adr/README.md`: index row.
  - `docs/security-threat-model.md`: new T14.
- **Result:** docs only. This reverses the TG-1 / TG-8 C1 "topology-protected internal API" decision.
- **Next:** PR-1 + PR-1b (CP grant checks and the source-IP guard) close the live hole in one deploy. Then PR-2 (listeners + TokenReview, additive), PR-3 (gateway SA identity), PR-4 (enforce, netpol, drills; the k3s-cluster changes are Sherlock's). Rotating possibly exposed BYO credentials is Ross's decision.

## 2026-12-12 12:02 ACST — S-363 (part A): tool-gateway unit tests + CI jobs for untested modules (Claude Code)
- **Objective:** S-363, item 0.6 of the 2026-12-12 review. The tool-gateway `auth`, `policy`, `boundary`, `config` and `usage` packages had no tests, and CI never ran the existing tests of `terminal-service`, `browser-proxy` and `browser-service` (only govulncheck covered them).
- **Files changed:**
  - New tests in `tool-gateway/internal/`: `auth/agent_test.go`, `policy/client_test.go`, `policy/confirmation_test.go`, `boundary/boundary_test.go`, `config/config_test.go`, `usage/client_test.go`. Package coverage went from 0% to 100% (usage 95.7%).
  - `.github/workflows/ci.yml`: tool-gateway coverage gate 78% (total is 80.5%). New jobs: terminal-service (gate 68%, total 70.2%), browser-proxy (gate 74%, total 76.0%), browser-service (`npm test`, 59 tests).
  - `docs/ci-cd.md`: the job table now lists all 21 jobs and their gates.
- **Commands:**
  - Mutation testing: 91 one-line mutations against the gateway packages. Everything is killed except 3 equivalent mutants. 4 surviving mutants were fixed by strengthening the tests.
  - `go test ./... -count=3` in tool-gateway: green and not flaky. The terminal-service, browser-proxy and browser-service suites pass locally.
  - `go-version-sync.py check`: OK. The YAML parses.
- **Result:** every Go module and the browser service now has a CI test job. Sonar scope widening is deliberately split out (part B): `security-sonar` ends in a Critical/High gate that fails the job, so scanning never-scanned code could block every PR.
- **Gateway behaviors found while testing.** Production code is unchanged; the current behavior is pinned by tests. These need follow-up cards:
  - **`boundary.NewVerifier` fails open.** Any kind other than "none" returns `StaticVerifier` (`Applied=true`), and static is the default, so the fence readiness gate is a no-op until TG-2/TG-9.
  - **Confirmation gate fails open on malformed layers.** In `policy/confirmation.go`, a type error in one field drops the whole layer, including a valid per-tool `require_confirmation:true`.
  - **Kill-switch typos are ignored.** `config.envBool`/`envDuration` fall back silently on parse errors, so `SKQUAD_TOOL_GATEWAY_ENABLED=off` leaves the gateway enabled. Zero and negative durations are accepted.
  - **`auth.MiddlewareHandler`:**
    - it maps policy-unavailable to 401 (the doc says 502);
    - it writes `err.Error()` to the agent, which can leak CP addresses;
    - `Middleware` panics if a Lookup returns (nil, nil).
  - **`policy.Client`:**
    - accepts a snapshot whose `agent_id` differs from the one requested;
    - has no singleflight on TTL expiry;
    - marks the CP unreachable when the caller cancels.
- **Next:**
  - Part B: add the missing modules to Sonar in its own PR.
  - File the follow-up cards above through Sherlock.
  - The pre-existing gofmt drift (tool-gateway `drivers.go`, `git/staleremote.go`, `httpapi/webfetch_test.go`, plus the 7 control-plane files noted under S-362) needs a gofmt CI check.

## 2026-12-12 12:06 ACST — S-363 (part B): Sonar and gosec scope for every Go module (Claude Code)
- **Objective:** finish S-363. SonarQube only scanned control-plane, operator, agent-runtime, llm-gateway, web, charts and scripts. gosec only scanned control-plane and operator. The tool gateway (credential custody), terminal-service (SSH exec), browser-proxy, browser-service, shared (netguard SSRF guard) and k8s-mcp were never statically analysed.
- **Files changed:**
  - `sonar-project.properties`: sources and tests now include the six modules; Go coverage comes from tool-gateway, terminal-service, browser-proxy and k8s-mcp.
  - `.github/workflows/ci.yml`:
    - those four Go jobs upload `coverage-<module>` artifacts;
    - `security-sonar` needs them and downloads them;
    - `security-sast` runs `gosec -severity high` on tool-gateway, terminal-service, browser-proxy, shared and k8s-mcp.
  - 10 gosec HIGH findings were triaged as false positives and annotated inline with `#nosec <rule> -- <reason>`:
    - 4× G101: constant names, a header name and a file path;
    - 2× G704: the git driver and browser proxy egress through the netguard dial-time SSRF guard by design;
    - G703: the token-file path comes from the deployment env;
    - 3× G115: the ArgsHash length is bounded by MaxBodyBytes, and the SSH cert times are after the epoch.
  - `docs/ci-cd.md`: SAST and Sonar rows.
- **Commands:**
  - `gosec -severity high ./...` (latest gosec) is clean on all five modules after annotation.
  - `go vet` and `go test` pass for tool-gateway, terminal-service, browser-proxy and k8s-mcp.
  - The YAML parses, and `go-version-sync.py check` is OK.
- **Result:** every production module is now in SAST and Sonar.
- **Risk:** the Sonar severity gate is project-wide. If the newly scanned code has CRITICAL or BLOCKER issues, this PR's security-sonar job fails and shows them. Triage them here rather than weakening the gate.
- **Next:** read the security-sonar result on this PR. The CI runner's cached gosec (cache key dated 2026-09-26) may be older than the version used locally, so its rule set can differ.

## 2026-12-12 13:35 ACST — S-366 + S-369: strict tool-gateway config parsing (Claude Code)
- **Objective:** two fail-open config bugs found in S-363. `SKQUAD_TOOL_GATEWAY_ENABLED=off` left the gateway enabled, because `strconv.ParseBool` rejects "off" and the default (true) won. Durations that were unparseable, zero or negative were accepted or silently defaulted. The "CP base URL is required" check could never fire, because the default is non-empty.
- **Files changed:**
  - `tool-gateway/internal/config/config.go`: `envBool` accepts true/false, 1/0, t/f, yes/no, y/n and on/off (case-insensitive) and errors on anything else. `envDuration` errors on unparseable or non-positive values. New `validateBaseURL` requires an absolute http(s) URL with a host. `Load` reports every problem at once (`errors.Join`), and the gateway exits via `log.Fatalf`.
  - `config_test.go`: the tests that pinned the old lenient behaviour now assert the strict behaviour; the package is at 100% coverage.
  - `charts/skquad/values.yaml`: accepted values documented for `enabledRuntime`, `controlPlaneUrl`, `policyTtl`, `policyTimeout` and `probeGap`.
- **Deploy safety:** the chart renders "true", "30s", "5s" and "10s", and the lab (`apps/app-skquad.yaml`) overrides only `controlPlaneUrl` (`http://skquad-api-server.skquad-system.svc.cluster.local:80`, valid). The current deploy keeps starting.
- **Commands:** `go vet ./internal/config`, `go test ./... -count=1` (tool-gateway) and `helm lint charts/skquad` all pass.
- **Next:** PR, CI, Sherlock review. S-364 (the boundary verifier) needs a design decision first: the real verifier would give the gateway Kubernetes API access and RBAC, so I'm consulting Sherlock.

## 2026-12-12 13:43 ACST — S-364: tool-gateway proves its egress fence (probe verifier) (Claude Code)
- **Objective:** the gateway's `/readyz` fence gate was a no-op. The chart default `static` verifier reported the fence applied without checking. Sherlock approved design A (probe, mirroring the agent netpol-guard) over B (a Kubernetes API read of the NetworkPolicy object, which proves only that it exists) and C (operator status in a ConfigMap).
- **Files changed:**
  - `tool-gateway/internal/boundary/probe.go` (new): `ProbeVerifier`.
    - Dials the canary (default `kubernetes.default.svc:443`).
    - Applied after 3 consecutive blocked dials (timeout, refused, host/net unreachable); revoked the moment the canary answers.
    - DNS and unknown errors are inconclusive: no state change.
    - Fast probing until confirmed, then every 10s. A result older than 3× the interval reads as unconfirmed. Shutdown cancellation is ignored.
  - `boundary.go`: `NewVerifier(Options)` returns an error for an unknown kind. `static` logs a warning at most every 10 minutes. New `Runner` interface.
  - `config.go`: default verifier `probe`; new `_BOUNDARY_CANARY`, `_PROBE_INTERVAL`, `_PROBE_TIMEOUT` and `_PROBE_REQUIRED`, strictly parsed.
  - `cmd/gateway/main.go`: builds the verifier (fatal on error) and runs the probe loop. Also gofmt'd; its import order was already off.
  - Chart: `values.yaml` (probe default plus the knobs) and `tool-gateway-deployment.yaml` (env).
  - Docs: `docs/tool-gateway.md` "As built (S-364)" and two troubleshooting rows in `docs/installation.md`.
- **Fence check (rendered chart):** gateway egress allows `0.0.0.0/0` only on 80/443, excluding `10.42.0.0/16` and `10.43.0.0/16`. The canary `10.43.0.1:443` is therefore blocked before DNAT, and `node-ip:6443` after it. Sherlock confirmed live enforcement (TG-9 drills).
- **Rollout safety:** if the probe finds the canary reachable, the new pod stays NotReady and the RollingUpdate stalls with the old pod still serving. A fence lost later flips that pod NotReady (fail closed, intended).
- **Commands:** `go vet ./...`, `go test ./...` (tool-gateway) and `go test -race ./internal/boundary -count=3` all pass. Coverage is 98.9% for boundary and 100% for config. `helm lint` passes, and `helm template` renders the env.
- **Next:** PR, CI, adversarial review after 15:10, Sherlock review and deploy. After deploy, `/internal/verify-boundary` on the gateway pod should show "blocked (timeout)" with streak 3/3, and the pod should be Ready.
## 2026-12-12 13:48 ACST — S-367: gateway auth error mapping, no internals echoed, nil snapshot (Claude Code)
- **Objective:** three auth-middleware weaknesses found in S-363.
  - (a) `MiddlewareHandler` mapped policy failures to 401; the docs and the main pipeline say 502.
  - (b) It echoed `err.Error()`, which can carry CP addresses.
  - (c) `Middleware` panicked when the lookup returned `(nil, nil)`.
  - Also: the pipeline's six call sites echoed `err.Error()` on their 401 path for any error that wasn't `ErrPolicyUnavailable`.
- **Files changed:**
  - `tool-gateway/internal/auth/agent.go`: a nil snapshot becomes `ErrPolicyUnavailable`. New `Classify(err)`: only the auth sentinels give 401 (with the sentinel's fixed text, never a wrapper's); everything else gives 502 `policy_unavailable` with a fixed message. `MiddlewareHandler` uses it and writes the JSON error envelope.
  - `internal/httpapi/server.go` and `sshroute.go`: the six duplicated switch blocks are replaced by `writeAuthFailure`. The audit detail is the fixed message or the code, and the git route keeps its Basic challenge on 401 only.
  - Tests: the handler table now expects 502 for policy, unexpected and mismatch errors and for a nil snapshot, and asserts no internals leak. New tests cover the nil-snapshot case, `Classify` and `writeAuthFailure`. Auth coverage is 100%.
- **Behaviour change in the pipeline:** none for today's errors, which all wrap `ErrPolicyUnavailable` or are sentinels. A future unexpected error now becomes 502 with a fixed message instead of a 401 that echoes it.
- **Commands:** `go vet ./...` and `go test ./...` (tool-gateway) pass.
## 2026-12-12 13:45 ACST — S-365: confirmation gate fails closed on malformed gating config (Claude Code)
- **Objective:** `policy.ConfirmationRequired` decoded each layer (config, ceiling) into a typed struct and skipped the whole layer on any decode error. One bad field (for example `"require_confirmation":"yes"`) therefore hid a valid `per_tool.<tool>.require_confirmation: true` in the same layer, and the call ran ungated.
- **Files changed:**
  - `tool-gateway/internal/policy/confirmation.go`: each gating field is decoded on its own (`layerGated`, `flagsGated`). A malformed layer, a non-boolean flag, a non-object `per_tool` or a non-object entry for the called tool all gate the call. A malformed entry for a different tool doesn't affect this one. `null` means absent. New `ConfirmationRequirement` also returns the problem. The unused typed-layer struct is removed.
  - `internal/httpapi/confirmationgate.go`: uses `ConfirmationRequirement`; logs the problem and adds `config_problem` to the gate audit detail.
  - Tests: the policy cases that pinned "malformed is ignored" now assert gated, plus new cases and reason tests (100% coverage). New HTTP tests: a malformed MCP ceiling with a per-tool true now returns 202 pending (old code: 200, executed); a non-object REST ceiling returns 202.
  - `docs/resource-registry.md`: the gate paragraph notes the fail-closed parsing.
- **Commands:** `go vet` and `go test ./...` (tool-gateway) pass. The new gate test fails on the old code (200, executed) and passes on the fix.
- **Next:** PR, CI, review, then deploy with the next gateway release.
## 2026-12-12 13:50 ACST — S-368: policy client single-flight, cancel isolation, agent check (Claude Code)
- **Objective:** three `policy.Client` weaknesses found in S-363.
  - (a) It accepted and cached a snapshot whose `agent_id` differed from the requested agent.
  - (b) No single-flight: on TTL expiry every concurrent caller fetched from the CP.
  - (c) A caller's context cancellation surfaced as a transport error and flipped `Reachable()` to false, failing readiness for every agent.
- **Files changed:**
  - `tool-gateway/internal/policy/client.go`: per-agent in-flight map. The leader runs the fetch in a goroutine on `context.WithoutCancel(ctx)`, still bounded by the HTTP client timeout. Each waiter returns on its own `ctx.Done()` with `ErrPolicyUnavailable`. A failure is shared with the current waiters but not cached. A mismatched `agent_id` gives `ErrPolicyUnavailable` and is not cached. A nil ctx gives an explicit error.
  - `client_test.go`: the pinned "accepts mismatch" and "cancel flips unreachable" tests are inverted. Encoding tests now use echo servers. New tests: single-flight per agent (32×2 callers → 2 fetches), a shared failure that isn't cached, and one caller's cancel not failing the others or touching reachability.
  - `docs/tool-gateway.md`: the route-table bullet notes the as-built behaviour.
- **Commands:** `go vet ./...` and `go test ./...` (tool-gateway) pass; `go test -race ./internal/policy -count=5` passes; policy coverage 98.9%.
## 2026-12-12 13:56 ACST — S-370: audit rows can no longer be silently dropped (store-level guard) (Claude Code)
- **Objective:** `audit_log.actor_id` is `uuid NOT NULL`, `resource_id` and `squad_id` are `uuid`, `actor_type` is CHECKed and `metadata` is jsonb. A non-uuid actor such as "budget-enforcement" failed the INSERT (22P02), and callers only logged it. The live DB (Sherlock, 2026-12-12) had 0 of 7,564 rows for credentials.access, confirmation.standing_match and budget.chat_expired. The memory store accepted anything, so unit tests never noticed.
- **Files changed:**
  - `control-plane/internal/storage/audit_normalize.go` (new): `normalizeAuditEntry`.
    - A non-canonical-uuid actor becomes the nil uuid, with `metadata.actor_label`.
    - A non-uuid resource or squad id is cleared, with `resource_ref` / `squad_ref`.
    - An unknown actor type becomes `system`, with `actor_type_label`.
    - Non-object metadata is wrapped as `original_metadata`.
    - Existing metadata keys always win, labels are capped at 128 chars, and every rewrite logs a warning.
  - Applied in `PostgresStore.RecordAudit`, `writePendingAuditsTx`, `MemoryStore.RecordAudit` and the memory pending drain.
  - `storage/builtin_tools.go`: the memory store passes resource id "" like Postgres. It used to pass the tool name; the handler comment documents an earlier 22P02 incident from exactly this.
  - `httpapi/budget_guard.go`: actor is `uuid.Nil` with `actor_label` metadata (call-site fix), plus gofmt (the file was already off).
  - Tests:
    - `audit_normalize_test.go` covers the normaliser, the memory store, Postgres `RecordAudit` (5 bad shapes stored) and a Postgres pending audit with a non-uuid resource that no longer rolls back.
    - The memory fixtures with fake ids now use uuids; the builtin-tool audit assertions now match Postgres.
    - The two rollback tests (S-86) now force the audit failure with a NUL byte in `action` (22021), because uuid problems are repaired.
  - `docs/identity-security.md`: id and normalisation rules.
- **Verification:**
  - Against main, `RecordAudit(actor=budget-enforcement)` returns `22P02 invalid input syntax for type uuid`; with the fix the row is stored.
  - The full control-plane suite passes against a local `pgvector/pgvector:pg16` (`SKQUAD_TEST_DATABASE_URL`, `-p 1`) and with the memory store. The container is stopped.
- **Next:** PR, CI, review, deploy. After deploy, ask Groot for `SELECT count(*) FROM audit_log WHERE action IN ('credentials.access','budget.chat_expired', ...)` to rise above 0, and for api-server logs to show the normalisation warnings (expected only from call sites not yet fixed).

## 2026-12-12 14:02 ACST — S-371: TG-9 rows in implementation-status were stale (Claude Code)
- **Objective:** `docs/implementation-status.md` still listed TG-9 as "In review on feat/tg9-audit-drills (not yet deployed)", PR #203 as open, and the netpol-guard as "not yet effective".
- **Verified:**
  - #204 (S-255) and #203 were both merged on 2026-10-07.
  - Groot's read-only lab check on 2026-12-12:
    - all 12 agent Deployments carry the `netpol-guard` init container (operator 0.1.447);
    - the `skquad-browser-egress` except list holds 10/8, 172.16/12, 192.168/16, 100.64/10, 169.254/16, 10.42/16 and 10.43/16;
    - api-server is on 0.1.456.
- **Files changed:**
  - `docs/implementation-status.md`: the TG-9 row now says Deployed, with the evidence; the residual-findings row is updated (finding 2 fixed); the "netpol-guard not yet effective" row is removed.
  - `docs/security-threat-model.md` §5:
    - the "hotfix pending merge" bullet is replaced by a new residual: the tool-gateway's 80/443 rule excludes only `clusterCIDRs`, so private and LAN reach is refused only by the in-process netguard guard (by design, for internal-class resources; the template says so, but the threat model did not);
    - it explains how to tighten it.
  - The 502-vs-401 oracle and the BROWSER_INTERNAL_TOKEN custody items are still open. #412 (S-367) keeps unknown-agent → 502.
- **Next:** PR. This is docs only.

## 2026-12-12 14:04 ACST — S-372: chart defaults no longer carry lab-specific peers; gateway CP URL default fixed (Claude Code)
- **Objective:** shipped chart defaults included lab-only values. Also, the gateway's derived control-plane URL pointed at api-server `:8080`, but the Service exposes only `:80`, so on a fresh install the gateway could not reach the CP. The lab overrides `controlPlaneUrl` with an explicit ":8080 chart bug" comment.
- **Files changed:**
  - `charts/skquad/values.yaml`:
    - `toolGateway.internalServiceEgress` defaults to `[]` (the kanbunny example is kept in a comment);
    - `breakGlass.allowedCIDRs` defaults to `[]`;
    - `gitopsService.githubOwner` and `githubRepo` default to `""`.
  - Templates:
    - the derived `SKQUAD_CP_BASE_URL` now has no port, so it uses the Service's port 80;
    - `breakglass-configmap.yaml` fails the render when break-glass is enabled with no CIDRs (the CP would otherwise panic at startup) and no longer falls back to the lab CIDRs;
    - the gitops configmap uses `required` for owner and repo.
  - `tool-gateway/internal/config`: the `SKQUAD_CP_BASE_URL` default no longer has `:8080`; the test is updated.
  - `docs/installation.md` and `docs/operator-runbook.md` updated.
- **Verification:**
  - `helm lint` passes. A default render has no kanbunny/sonarqube peers and the CP URL is `http://<release>-skquad-api-server.<ns>.svc.cluster.local`.
  - `breakGlass.enabled=true` without CIDRs and `gitopsService.enabled=true` without owner both fail with clear messages.
  - Rendering with the **lab values** (from k3s-cluster `apps/app-skquad.yaml`, read-only) is byte-identical before and after, so the lab does not change and k3s-cluster needs no edit.
  - `go test ./internal/config` passes.
- **Next:** PR and review. The lab's redundant overrides (controlPlaneUrl, internalServiceEgress) can stay.

## 2026-12-12 15:25 ACST — S-364 follow-up: probe staleness counts only conclusive results; tool dispatch gated on the fence (Claude Code)
- **Objective:** fix the confirmed adversarial-review findings on the boundary probe verifier merged in cd75e3e. (1) Fail-open: inconclusive probes (DNS or unknown errors) refreshed the timestamp the staleness check used, so once applied, a long inconclusive run kept the fence "applied" forever even if the policy was removed meanwhile. (2) The fence only gated `/readyz`, so a kept-alive connection or a client dialling the pod IP was still served with the fence unconfirmed or lost. (3) Doc errors and gaps. The canary target is unchanged (`kubernetes.default.svc:443`); a dedicated in-cluster canary is a separate, later change.
- **Files changed:**
  - `tool-gateway/internal/boundary/probe.go`: new `lastConclusive` timestamp (blocked or reachable only). `Verify` applies `staleAfter` (3× interval + dial timeout, 32s by default) to it, so an inconclusive run longer than that reads as not applied, with the note `canary ... inconclusive for 40s (last error: ...), longer than 32s; fence unconfirmed`. A stalled loop says `last conclusive probe ... ago`. One log line per inconclusive run when it crosses `staleAfter`. A conclusive result clears it: reachable revokes, blocked restores (streak intact). `Verify` still never dials.
  - `boundary.go`: package doc says `Verify` runs per request and must not do I/O.
  - `tool-gateway/internal/httpapi/server.go`, `sshroute.go`, `mcpenumerate.go`: a boundary gate right after the kill switch (before authn) in every dispatch handler: echo, web fetch, rest, mcp call, ssh, git proxy (GET and POST) and `/internal/mcp/enumerate` (it opens upstream connections). When the cached result is not applied: 503 `{"error":"boundary_unconfirmed","message":"network boundary fence not confirmed; tool dispatch refused"}`, audited as deny. `/healthz`, `/readyz` and `/internal/verify-boundary` are ungated. A nil `Deps.Boundary` now defaults to `NoneVerifier` (fail closed; it used to panic in `/readyz`). `static` reports applied, so its behaviour is unchanged.
  - Tests: `probe_test.go` adds a long inconclusive run failing closed (DNS and unknown errors), reachable after the outage revoking, a blocked dial restoring, the stalled-loop note and `Verify` never dialling. New `httpapi/boundarygate_test.go` covers all 8 dispatch routes refused (none, nil and unproven verifiers) with no CP call, the gate following the verifier state (lost then restored), the kill switch winning, static passing, and a real `ProbeVerifier` behind the gate: 40 requests, only the 3 background dials. `mcpenumerate_test.go` sets `StaticVerifier` explicitly.
  - Docs: `docs/tool-gateway.md` "As built (S-364)" covers refused vs timeout by CNI (kube-router REJECTs: `blocked (refused) (blocked streak N/3)`), conclusive-only staleness, the observed ~2s startup race held NotReady by the 3-blocked rule, the dispatch gate, that the probe proves enforcement on the canary path only (not `clusterCIDRs`), the live-endpoints rule for a custom canary, and managed clusters (GKE/AKS/EKS) where the default canary is legitimately reachable via `0.0.0.0/0:443`. `docs/installation.md` troubleshooting: the REACHABLE row now tells managed-cluster operators to set `toolGateway.boundaryCanary` to an in-cluster Service (live endpoints, 80/443, not an allowed peer) rather than `static`, and notes that a dedicated canary is planned. New rows: refused vs timeout, the startup race, a Service with no endpoints, inconclusive staleness and `503 boundary_unconfirmed`. The `clusterCIDRs` row says the probe does not catch wrong CIDRs. `docs/security-threat-model.md` wording is aligned. `charts/skquad/values.yaml`: comments only.
  - Correction to the S-364 entry's "Next": on the lab, expect `blocked (refused)` (kube-router), not `blocked (timeout)`. In general it is `blocked (refused)` or `blocked (timeout)`, depending on the CNI.
- **Verification:**
  - `gofmt` is clean on the touched files. `go vet ./...` passes, and `go test -race -count=1 ./...` (tool-gateway) passes. Boundary coverage is 99.0%.
  - Mutation check: with the gate forced open, all 3 new gate tests fail.
  - `helm lint charts/skquad` and `helm template t charts/skquad` pass; breakGlass without CIDRs and gitops without an owner still fail as before.
  - The lab render (`-f lab-values.yaml`) is byte-identical before and after (values comments only).
  - No env var, config or chart default changed, so there is no chart/image skew. While the fence is confirmed (the lab today), the gate is a no-op.
- **Next:** PR, CI, review (Sherlock), deploy. Later card: a dedicated in-cluster canary (proves `clusterCIDRs`, fixes managed clusters).
## 2026-12-12 15:28 ACST — S-359 PR-1c (gateway side): the gateway sends the internal token on every CP /internal/v1 call (Claude Code)
- **Objective:** a confirmed review finding: an agent can make the gateway's own web driver fetch `http://<api-server>/internal/v1/credentials?agent=<other>`, and the CP's source-IP guard (#408, not merged) admits it because it comes from a gateway pod. Agreed fix with Sherlock: the gateway's CP clients send `X-Skquad-Internal-Token: <SKQUAD_GATEWAY_INTERNAL_TOKEN>` on every `/internal/v1` call, and #408 then makes the CP require it. This PR deploys first; the current CP ignores the extra header.
- **Files changed:**
  - `tool-gateway/internal/cpclient` (new):
    - `NewHTTPClient(cpBaseURL, token, timeout)`: a RoundTripper adds the header only when the request's scheme+host equal the CP base URL's, and redirects are never followed;
    - a guard test fails if a package that uses an `/internal/v1/` path builds its own `http.Client` or does not use cpclient, or if a driver package imports cpclient.
  - The policy, credentials, confirmation and usage clients take the token as a new `NewClient` argument and build their client with cpclient. `cmd/gateway/main.go` passes `cfg.InternalToken` and logs a startup warning (never the token) when it is empty; it does not crash.
  - Tests: one header test per client; httpapi tests that a web upstream and a rest upstream never get the token, and that a web fetch aimed at the CP's `/internal/v1/credentials` reaches it without the token. Existing tests pass `""`.
  - Chart:
    - `tool-gateway-internal-secret.yaml` fails the render when `toolGateway.enabled` and neither `internalToken` nor `internalTokenSecret.name` is set (S-372 pattern; the default render now fails on purpose);
    - template and values comments no longer call the token "direction-scoped CP→gateway": it is used both ways between exactly these two components, which both already hold it, and it is distinct from the LiteLLM callback token.
  - CI and scripts: the `helm` job lints and renders with `--set toolGateway.internalToken=ci-dummy` and checks the tokenless render fails; `tests/integration/test_smoke.py` and `scripts/check_netpol_guard_template.sh` pass a dummy token.
  - Docs: `docs/tool-gateway.md` §5.2 (CP↔gateway authentication), ADR-0021 rollout (PR-1c), `docs/security-threat-model.md`, `docs/installation.md` (token required), README, chart README, `docs/operator-runbook.md`, `docs/testing-strategy.md`, `docs/deployment-operator.md`, `docs/ci-cd.md`.
- **Verification:**
  - In `tool-gateway/`: `gofmt -l` is clean for touched files, `go vet ./...` passes, and `go test -race ./...` passes.
  - `helm lint charts/skquad` passes (Helm treats `fail` as INFO when linting). `helm template t charts/skquad` fails with the new message. It renders with `internalToken`, with `internalTokenSecret.name`, and with `toolGateway.enabled=false`.
  - Rendering with the lab values: only comment lines change, in the api-server and tool-gateway Deployments. The lab already sets `toolGateway.internalToken`.
  - `scripts/check_netpol_guard_template.sh` passes, and so do the helm smoke tests in `tests/integration`.
- **Next:** PR, CI, Sherlock review, then deploy the gateway before #408 merges. After deploy, check that the gateway logs show no internal-token warning. #408 (CP side) then requires the header.
## 2026-12-12 15:41 ACST — S-373: dashboard probe-timeout data race in control-plane tests fixed (Claude Code)

- **Objective:** Fix the `-race` failure in `TestDashboardAdminSeesAllWithAggregates`. The race detector also failed the stuck-scanner tests that happened to run at the same time.
- **Root cause:** `dashboardProbeTimeout` was a mutable package `var`. This `t.Parallel()` test set it to 500ms and restored it in `t.Cleanup`. Meanwhile the probe goroutines of other parallel dashboard tests (`probeProviders` → `probeEndpoint`) were reading it without synchronisation. This was not a lifecycle bug: `probeProviders` calls `wg.Wait()` before returning and each probe is bound to `r.Context()`, so no goroutine outlives the request. The other failing tests (stuck scanner, S-129) had no race of their own. The detector fails every test running when a race fires.
- **Files changed:**
  - `control-plane/internal/httpapi/dashboard.go`: `dashboardProbeTimeout` is now a `const` (2s, unchanged), so tests can no longer mutate it.
  - `control-plane/internal/httpapi/server_dashboard_test.go`: removed the override. The live server answers and the dead one refuses the connection immediately, so the 2s bound is never reached.
  - `docs/api-design.md`: states that probes are concurrent, bound to the request context, and finish before the response is written.
- **Verification:**
  - Before the fix, `go test -race -count=5 -run 'TestDashboard|Stuck|Scanner' ./internal/httpapi/` failed. A full-package `-race -count=3` found exactly one race site: `dashboard.go:825` read vs `server_dashboard_test.go:61/62` write.
  - After the fix, all of these pass:
    - the same filter with `-count=10`;
    - `go test -race ./internal/httpapi/` three times;
    - `go test ./...` and `go test -race ./...`;
    - `go vet ./...`.
- **Next:** PR and review. No chart or deploy impact.
## 2026-12-12 13:25 ACST — S-359 PR-1 + PR-1b: grant checks and source-IP guard on /internal/v1 (Claude Code)
- **Objective:** ADR-0021 interim fix. `/internal/v1/*` has no app-layer auth and shares `:8080` with the public API, which every squad pod can reach. Close that in one deploy, ahead of the authenticated internal listener (PR-2..PR-4).
- **Files changed:**
  - `control-plane/internal/httpapi/internal_ip_guard.go` (new): the guard.
    - Admits only Running tool-gateway pods in the CP namespace, by TCP source IP; X-Forwarded-For is never read.
    - 5s cache, single-flight refresh, a forced refresh for an unknown IP at most once per second.
    - Fail closed on a list error or an empty set.
  - `control-plane/internal/kube/pod_ips.go` (new): the pod lister.
  - `server.go`: the gateway routes sit in a guarded chi group. The drift routes stay exempt (bearer token).
  - `config.go`: `SKQUAD_INTERNAL_IP_GUARD` (auto/enabled/disabled), `_TTL_SECONDS`, `_SELECTOR`.
  - `metrics.go`: `internal_ip_guard_decisions_total`.
  - `egress.go`: `activeGrantFor`, with the same rules as the policy snapshot.
  - `rest_credentials.go`: `agent=` required (UUID), grant checked before any lookup (403 `credential_not_granted`), every outcome audited.
  - `confirmations.go`: grant checked before any pending row, inbox message or standing match.
  - `resource_metering.go`: count 1..1000, timestamp within ±1h.
  - `cmd/api/main.go`: `ReadHeaderTimeout` 10s.
  - Tests: `internal_api_s359_test.go`, `pod_ips_test.go`, `config_internal_guard_test.go`, plus updates to the existing internal-API tests.
  - `scripts/security-drills/revocation_drill.sh`: a guard 403 on the port-forwarded preflight is recorded as a PASS; full mode exits 2 with an explanation (gateway-position probing is S-360).
  - Docs: `docs/security-threat-model.md` T14 is merged with the ADR's version and now reads "partly mitigated"; `docs/tool-gateway.md` §5.1; chart comment in `browser-mcp-managed-secret.yaml`.
- **Found and fixed:** on Postgres, `credentials.access` and `confirmation.standing_match` audit rows were never written. The actor ids "tool-gateway" and "" fail the `uuid` cast on `audit_log.actor_id`, and the error was only logged. Both now use the nil UUID, with the caller details in metadata. The same bug is still in `budget.chat_expired` (actor "budget-enforcement", `budget_guard.go`); it needs its own card.
- **Pre-deploy checks:**
  - The tool-gateway is the only non-drift caller of `/internal/v1` in the repo, and every driver sends `agent=`.
  - The lab `toolGateway.controlPlaneUrl` is the in-cluster Service (`skquad-api-server.skquad-system.svc:80`), so the pod source IP is preserved.
  - The api-server Role already has `pods: list`.
  - The policy snapshot has no implicit grants, so `activeGrantFor` matches what the gateway sees.
  - Escape hatch: `SKQUAD_INTERNAL_IP_GUARD=disabled`.
- **Commands:** `go vet ./...` and `go test ./... -count=1` pass in control-plane and tool-gateway; `go test -race -run S359 -count=3` passes; gofmt is clean on the touched files.
- **Correction:** the timestamps of the three entries above were wrong when written (12:30, 12:45, 13:20). They are now the commit author times (12:00, 12:02, 12:06).
- **Next:** open the PR, watch CI and get Sherlock's review. Adversarial review once the subagent limit resets (15:10). After deploy: check `internal_ip_guard_decisions_total{decision="denied"}` and gateway governed calls (no 403 `internal_source_not_allowed` from gateway pods), and ask Groot to confirm no audit-insert errors.

## 2026-12-12 15:28 ACST — S-359 PR-1c (CP side, #408): interim internal token on /internal/v1, consume grant re-check, guard TTL cap (Claude Code)
- **Objective:** close the confused-deputy finding from the adversarial review of #408 (medium). The IP guard admits anything from a gateway pod IP, including a URL an agent makes a gateway driver fetch (`http://<api-server>/internal/v1/credentials?resource=R&agent=B`), and `agent=` is not bound to the caller, so an agent with a private-network web grant could read another agent's BYO secret. Fix agreed with Sherlock: an interim app-layer token until ADR-0021 PR-2, which deletes it (no dual acceptance).
- **Files changed:**
  - `control-plane/internal/httpapi/internal_token.go` (new): `requireInternalToken`.
    - `X-Skquad-Internal-Token` vs `SKQUAD_GATEWAY_INTERNAL_TOKEN`, sha256 + `crypto/subtle`.
    - Missing/wrong ⇒ 401 `internal_token_invalid`. No token on the CP ⇒ 503 `internal_auth_unconfigured`, one startup ERROR.
    - Outermost on the gateway-facing group, never reads the guard: `SKQUAD_INTERNAL_IP_GUARD=disabled` and dev mode leave it on. A tokenless caller never triggers a pod list.
  - `server.go`: token middleware before `requireInternalSource`. The drift routes stay as they are: their only caller is the terminal-service drift runner (`terminal-service/internal/drift/cpclient.go`), the gateway never calls them, and they carry the drift bearer.
  - `confirmations.go`: `/confirmation/consume` re-checks `activeGrantFor` for approved rows before claiming. No grant ⇒ `{allowed:false, reason:"grant_revoked"}`, approval not claimed, `confirmation.denied` audit row.
  - `config.go`: `SKQUAD_INTERNAL_IP_GUARD_TTL_SECONDS` max 60 ⇒ 10 (pod-IP reuse window).
  - `metrics.go`: `internal_token_decisions_total{decision}` (allowed, missing, invalid, unconfigured), pre-initialised.
  - `internal_ip_guard.go`, `egress.go`, `rest_credentials.go`, `resource_metering.go`: comments; audit actor strings now say "internal token".
  - Tests: `internal_api_s359_test.go` (confused deputy, token before guard, unconfigured 503, guard off + no token still 401, route walk for the token, consume `grant_revoked`). `testConfig()` sets a test token and the shared request helpers send it on `/internal/v1` paths. `metrics_test.go`, `config_internal_guard_test.go` (11 and 60 rejected). gofmt also fixed two pre-existing hunks in `server_test.go`.
  - `scripts/security-drills/revocation_drill.sh`: a 401 `internal_token_invalid` (or 403 from an older CP) is the PASS; 503 `internal_auth_unconfigured` is a FAIL.
  - Docs: `docs/security-threat-model.md` T14, `docs/tool-gateway.md` §5.1, ADR-0021 phase list (short "Interim (PR-1c)" bullet). Chart comments only: `values.yaml`, `api-server-deployment.yaml`, `tool-gateway-internal-secret.yaml`.
- **Verification:**
  - `go vet ./...` clean; `go test -count=1 ./...` passes in control-plane.
  - `go test -race -count=1 ./internal/httpapi/ ./internal/config/ ./internal/kube/ ./internal/metrics/` passes (the S-373 race did not trigger this run).
  - Mutation check: with the token middleware commented out, all five PR-1c tests fail.
  - `helm lint charts/skquad` OK. Lab render (lab values) before vs after: only the 4 rendered comment lines in the api-server Deployment change. The lab already sets `toolGateway.internalToken`.
- **Next:**
  - **Deploy order:** the gateway change that sends the header (branch `claude/s359-gw-internal-token`) must be live before #408 deploys, or every governed call gets 401.
  - After deploy: `internal_token_decisions_total{decision="allowed"}` rises, `missing`/`invalid`/`unconfigured` stay at 0 for gateway traffic.
  - PR-2 deletes this token path. The legacy `:8080` routes must not fall back to the IP guard alone when it does.

## 2026-12-12 16:30 ACST — versionz/About commit always "unknown" (Claude Code)
- **Objective:** `/api/v1/versionz` and the About page showed `commit: "unknown"` on every lab deploy (Sherlock traced it, 2026-12-12). versionz read `SKQUAD_COMMIT`, which nothing set at runtime: CI passes it as a Docker build arg, but control-plane/Dockerfile never declared it. The About page read `SKQUAD_GIT_COMMIT` from the chart's `git.commit`, which defaults to "" and renders "unknown".
- **Files changed:**
  - `control-plane/Dockerfile`: `ARG SKQUAD_COMMIT` plus `ENV SKQUAD_COMMIT` in the runtime stage.
  - `internal/config`: `gitCommit()` uses SKQUAD_GIT_COMMIT unless it is empty or "unknown", then SKQUAD_COMMIT, then "unknown".
  - `versionz` falls back to the config commit.
  - Tests: `gitcommit_test.go` and a versionz fallback test.
  - `docs/versioning.md` and the values.yaml comment.
- **Verification:**
  - Control-plane tests pass.
  - The image was not built locally (no registry access); CI's image build covers the Dockerfile.
  - The chart is unchanged apart from a comment, so the lab render is unaffected.
- **Next:** after the next deploy, versionz and About should show the commit SHA.
## 2026-12-12 15:46 ACST — S-364 fence canary (step 1): dedicated in-cluster canary that proves the pod-CIDR exclusion; probe takes a canary list (Claude Code)
- **Objective:** the boundary probe's API Service canary only proves that the port rule blocks 6443. It never proves `toolGateway.clusterCIDRs` (the except-list of the `0.0.0.0/0:80,443` rule). On managed clusters it is legitimately reachable, so the gateway is never Ready. A "refused" from a ClusterIP Service with no endpoints is a false "blocked". Step 1 (design agreed with Sherlock) adds an opt-in dedicated canary and multi-target probing. The default stays off because of chart/image skew; step 2 flips it. Rebased onto #417/#418/#419, then reworked for the review findings (drain, availability, doc accuracy, override, cluster domain).
- **Files changed:**
  - `tool-gateway/internal/boundary/probe.go`: per-target state. `SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY` takes a comma list of up to 4 `host:port` (new `ParseCanaries`); a single value works as before. Applied only when every target has its own streak at RequiredBlocked and a conclusive result within staleAfter. Any reachable target revokes at once. Inconclusive leaves a target unchanged until it goes stale. #418's rules (conclusive-only staleness, one UNCONFIRMED log per episode, one "re-confirmed" log at its end) now apply per target, and #418's tests pass unchanged. Targets are dialled concurrently. Per-target notes are formatted when a result is recorded, so `Verify` (run on every dispatch) only joins cached strings unless a target is stale.
  - `internal/config`: list validation via `boundary.ParseCanaries`, normalised to `a:80,b:443`. Tests in `probe_test.go` and `config_test.go`; `boundary_test.go` adjusted.
  - New `tool-gateway/cmd/fence-canary` (`skquad-fence-canary`): listens on `:80,:443` (flag `-listen` / env `SKQUAD_FENCE_CANARY_LISTEN`), accepts and closes, no per-connection logging, exits 1 if it cannot bind. On SIGTERM it keeps accepting for a drain period (`-drain` / `SKQUAD_FENCE_CANARY_DRAIN`, default 15s) before it closes its listeners; a second signal exits at once. Without the drain, a gateway still holding the terminating pod's IP from cached DNS would get "refused", which counts as blocked. Has tests, including one that dials during the drain. `tool-gateway/Dockerfile` builds it into the existing image at `/usr/local/bin/skquad-fence-canary`.
  - Chart: `toolGateway.fenceCanary` (default `enabled: false`). New `templates/tool-gateway-fence-canary.yaml`:
    - Deployment: `replicas` (default 2; the render fails below 1), maxUnavailable 0, soft pod anti-affinity on `kubernetes.io/hostname`, optional `priorityClassName` (default ""), `SKQUAD_FENCE_CANARY_DRAIN` from `drainSeconds` (default 15) and `terminationGracePeriodSeconds` = drain + 10 (25). Non-root through the `net.ipv4.ip_unprivileged_port_start=0` sysctl, read-only rootfs, drops ALL capabilities, no SA token, TCP readiness on 80;
    - PodDisruptionBudget (`maxUnavailable: 1`), rendered only when replicas > 1;
    - headless Service (`clusterIP: None`, ready addresses only);
    - ingress NetworkPolicy allowing 80/443 from any source.
  - Chart precedence, in a new `skquad.toolGatewayBoundaryCanary` helper: with `fenceCanary.enabled` the gateway probes `<svc>.<ns>.svc:80,<svc>.<ns>.svc:443`. This short form resolves through the pod's DNS search path like `kubernetes.default.svc` (the gateway is `CGO_ENABLED=0`; Go's resolver applies `search` and `ndots:5`), so no cluster domain is hard-coded. It REPLACES the API Service canary. A non-empty `toolGateway.boundaryCanary` alongside it fails the render: "toolGateway.boundaryCanary overrides the fence canary; clear it, or disable fenceCanary". Otherwise a non-empty `boundaryCanary` (default is now `""`) is used verbatim, else `kubernetes.default.svc:443`.
  - New `scripts/check_fence_canary_template.sh` (python + PyYAML). It asserts:
    - no gateway egress peer selects the canary;
    - the Service is headless;
    - the env lists both ports in the `.svc` short form;
    - the pod is hardened;
    - availability: 2 replicas, a PDB selecting the pods, soft (never required) anti-affinity, rollout maxUnavailable 0; replicas=1 renders no PDB; replicas=0 fails;
    - drain: env set, grace period above it; `priorityClassName` only when set;
    - the ingress policy is open;
    - `boundaryCanary` + `fenceCanary` fails the render with the message; `boundaryCanary` alone is honoured;
    - the disabled render has no canary;
    - self-test: a canary-selecting peer is caught.
    `EXTRA_VALUES=` checks an installation's own values and reports a `boundaryCanary` in them as a failed assertion; only assertion results are printed. Wired into the CI `helm` job (setup-python + pyyaml, alongside #417's dummy internal token).
  - Docs: `docs/tool-gateway.md` (As built S-364 step 1) and `charts/skquad/values.yaml` comments now say precisely what the canary proves: the POD CIDR is excluded from the `0.0.0.0/0:80,443` rule; the service-CIDR entries of `clusterCIDRs` are not exercised (headless); it replaces the API Service canary. The old "never a false blocked" claim is gone; the residual window is documented: planned terminations are covered by the drain (raise it to at least the cluster DNS TTL, e.g. kubeadm's 30s); unplanned pod loss reads as blocked for up to the DNS TTL; 2 replicas narrow this, because Go dials the resolved addresses in order and succeeds if any accepts. Availability: no ready canary → DNS inconclusive → after 32s the fence is unconfirmed → NotReady and `503 boundary_unconfirmed`. #418's "a dedicated canary is planned" statements now point at `fenceCanary`. `docs/installation.md` troubleshooting: #418's rows kept and updated; new rows for no Ready fence-canary pods (`503 boundary_unconfirmed` / `inconclusive (dns: ...)` → check the pods), the override render failure, managed clusters, wrong pod CIDR, and an old image.
- **Verification:**
  - `gofmt` and `go vet ./...` clean. `go test -race -count=1 ./...` passes for tool-gateway, including #418's `TestProbeLongInconclusiveRunFailsClosed`, `TestProbeInconclusiveThenBlockedRestores` (one UNCONFIRMED and one re-confirmed log), `TestProbeStalledLoopNote`, `TestProbeVerifyNeverDials` and the httpapi boundary-gate tests. Boundary coverage 99.3%; local coverage gate 82.04% (floor 78).
  - `helm lint` passes with and without `fenceCanary.enabled` (with the dummy internal token).
  - `check_fence_canary_template.sh` passes every check; with EXTRA_VALUES=lab values it also passes (the lab values set no `boundaryCanary`). A mutated chart (required anti-affinity, no PDB, grace period equal to the drain) fails it as expected. `check_netpol_guard_template.sh` still passes.
  - The **lab-values render is byte-identical** to origin/main's (rendered from a detached origin/main worktree), and so is the default render.
- **Next:** step 1 of 2. Review and PR. Once a step-1 gateway image is deployed, enable `fenceCanary` in the lab (2 canary pods). Step 2 flips the default and retires the API Service canary as the default.
## 2026-12-12 16:32 ACST — S-360: security drills probe the CP internal API (Claude Code)
- **Objective:** the drills never exercised the S-359 threat path (an agent pod calling the CP's `/internal/v1` to read other agents' credentials and policy). #408 (PR-1/1b/1c) is merged; the drills now assert that the fix holds on the live cluster.
- **Files changed:**
  - `scripts/security-drills/bypass_suite.sh`, new section 4:
    - From the throwaway agent pod, every gateway-facing route (policy, credentials, confirmation check/consume, resource-usage) is called without a token and with a forged `X-Skquad-Internal-Token`.
      - PASS on 401 `internal_token_invalid`, 403 `internal_source_not_allowed` or no connection.
      - FAIL on 2xx, on 503 `internal_auth_unconfigured`, or anything else.
    - The drift routes must answer 401 without their bearer.
    - Browser pod → CP must be blocked.
    - Gateway position: the CP's `internal_token_decisions_total` is read via `kubectl get --raw .../services/skquad-api-server:http/proxy/metrics`.
      - `allowed` > 0 is a PASS, 0 is INFO (no traffic) and `unconfigured` > 0 is a FAIL.
      - `internal_ip_guard_decisions_total{denied}` is reported as INFO.
  - `lib.sh`: new `curl_body_in_pod` (code, exit and body).
  - `docs/security-threat-model.md`: a T14 "Drill (S-360)" bullet; stale TG-9 "in review / pending merge" lines fixed.
  - `server.go`: the comment uses the agreed token-lifetime wording.
- **Verification:**
  - `bash -n` passes on both scripts.
  - `internal_refusal`, the body parsing, the metric awk and the check names were exercised with a fake kubectl (401/403/blocked → PASS; 503 unconfigured and 200 → FAIL; metric sums correct).
  - shellcheck isn't installed locally; CI's shell checks cover it if configured.
  - The drill hasn't been run live yet: it creates a throwaway pod in a squad namespace, so it needs Groot or Ross.
- **Next:** after merge, ask Groot to run `scripts/security-drills/bypass_suite.sh` on the lab (SQUAD_NS = a squad namespace) and attach the results.
## 2026-12-12 17:36 ACST — S-360 follow-up: first live drill run, four FAILs triaged (Claude Code)
- **Objective:** Groot ran `bypass_suite.sh` (from 3ee45c1) on the lab, on 0.1.472: 21 PASS, 4 FAIL. Section 4 (S-360) held: all ten agent-position probes of the internal routes got 401 `internal_token_invalid`, and the browser pod → CP was blocked. Each of the four FAILs was triaged against the code and the lab (a triage workflow with an adversarial verifier per FAIL, then read-only queries by Groot). None of the four is a security regression.
  1. `gateway-wrong-token-dispatch` → 502, not 401. The drill took the first Ready Agent CR, 1841ddf7. The CP has no `agents` row and no `agent_identities` row for it, so the gateway's policy fetch failed and it denied fail-closed with 502 `policy_unavailable` before any token check. That ordering is by design: the credential hash lives in the CP policy. A scaled-to-zero CR reports Ready without any CP check. 2 of the 14 lab CRs are orphans like this (1841ddf7, 23fd4c1c). Filed as S-377.
  2. and 3. Drift routes → 503. The lab api-server has no `SKQUAD_DRIFT_INGEST_TOKEN`, so the routes answer 503 `drift_ingest_unconfigured` (fail-closed by design, `drift_ingest.go`). There's no drift runner on the lab. The chart has no way to set the CP side of the token: S-378. This was a drill expectation bug from #422.
  4. `browser->internet-direct` reachable. This is the accepted v1 gap (threat model §5, #204) and has failed in every run since 2026-10-07. The proxy is a sidecar in the browser pod's netns, and a NetworkPolicy cannot separate containers. Design fix filed as S-376. While checking this, Groot confirmed Chromium runs `--no-sandbox` in a browser pool shared across agents: filed as S-375 (MEDIUM), with Sherlock's review needed for the fix.
  - The odd log lines were all explained. The 06:45:01 "token missing" from the gateway pod IP, and the IP-guard denial from 10.42.2.1 (hairpin SNAT), were Sherlock's two deliberate post-deploy probes. `missing=6` = 5 drill probes + 1 Sherlock.
- **Files changed:**
  - `scripts/security-drills/bypass_suite.sh`:
    - Wrong-token check: candidates are Ready, not-deleting CRs, those with a `credentialSecret` first (up to 5). A 502 is retried once. A 502 `policy_unavailable` moves on to the next candidate and is reported as INFO `agent-cr-without-cp-policy` (S-377). The first 401 is a PASS. Anything else is a FAIL, with the body. If every candidate gets a 502, the result is FAIL "inconclusive", never a silent pass. The message names both causes, stale CRs or a broken gateway→CP policy fetch, because they look identical. Stale CRs are only reported when another candidate got a 401 in the same run (from the adversarial review). The unknown-agent INFO now always runs.
    - Drift routes are matched on the body error code: 401 `unauthorized` or 503 `drift_ingest_unconfigured` (or no connection) is a PASS, anything else a FAIL. A cross-check FAILs when a drift-check CronJob is deployed while the CP is unconfigured, and reports INFO when the CronJobs can't be listed (RBAC).
    - `browser->internet-direct` is INFO `KNOWN-GAP` (S-376) while reachable and a PASS once blocked. The private, metadata, k8s-API and CP checks are unchanged. The header and comments now say what the proxy actually enforces.
  - `docs/security-threat-model.md`: T14 drill bullet (drift 503, first lab run); §5 corrects "bypassing the proxy's SSRF host-denylist" (the proxy has no host list) and adds the `--no-sandbox` residual (S-375).
- **Verification:** `bash -n` passes. A stub harness extracts sections 2–4 and runs them with fake kubectl/curl helpers in ten scenarios: the lab case (stale then good, a deleting CR skipped) PASSes with the INFO line; all-stale, no-CR, wrong token accepted (200) and another 502 FAIL; drift 401, 503-no-runner PASS; drift open FAILs; runner plus unconfigured FAILs; RBAC → INFO; browser blocked → PASS.
- **Next:** review and merge, then Groot re-runs the drill on the lab. Expected result: 0 FAIL (the wrong token gets 401 on a live agent), plus INFO lines for S-376/S-377. Then move S-360 to done with the results. Lab cleanup of the two orphan CRs waits for Sherlock's OK (S-377).
## 2026-12-12 18:30 ACST — S-377: stale outbox upserts can no longer recreate deleted Agent/Squad CRs (Claude Code)
- **Objective:** the S-360 drill found 2 orphaned Agent CRs on the lab (no CP row, finalizer, never deleted). Groot deleted them on Ross's go and Sherlock's agreement. This change stops new ones.
- **Root cause (lab evidence, Groot's read-only outbox and audit queries):**
  - On 2026-09-29, agents 1841ddf7 and 23fd4c1c were created and rolled back within a second (`agent.create` then `agent.create_rollback`), which enqueued `upsert_agent` then `delete_agent` for each.
  - Under that day's 430k-event backlog, each upsert was **applied after its delete**: 43 ms and 11 ms later. Server-side apply recreated each CR, and 1841ddf7's creationTimestamp equals the apply time. The squad was deleted at 06:56; with no agent rows left, nothing deleted the recreated CRs.
  - Nothing stops two events for one aggregate being applied out of order (two API replicas, a 20-event batch, a backlog).
  - The research workflow, with an adversarial critic, found three more ways to orphan a CR on main:
    - an upsert enqueued after a delete coalesced the delete, e.g. the idle-setting fan-out reading the agent list before a delete committed;
    - `MarkKubernetesOutboxFailed` revived an event that had been coalesced while in flight;
    - `DeleteSquad` listed agents without locking the squad, so an agent INSERT committing in between was cascade-deleted with no `delete_agent` event.
- **Files changed:**
  - `control-plane/internal/kube/outbox_worker.go`: `applyUpsertGuarded`. `upsert_agent` and `upsert_squad` check that the row exists before the write and again after it, and apply the delete instead when it is gone. Only `storage.ErrNotFound` counts as gone; a lookup error fails the event for retry. The second check closes the in-flight race without locks: a delete that commits after it has its event committed after our write.
  - `control-plane/internal/metrics/metrics.go`: `outbox_stale_upserts_converted_total{aggregate}`, initialised at 0.
  - `control-plane/internal/storage/postgres.go`:
    - the coalesce UPDATE never supersedes `delete_agent`/`delete_squad`;
    - `MarkKubernetesOutboxFailed` revives an `applied` (coalesced) row only when its aggregate has a delete event, so a stale payload is never re-applied over a newer upsert, but a write that raced a delete still gets its retry. It returns ErrNotFound only for unknown ids;
    - `DeleteSquad` takes `FOR UPDATE` on the squad row.
  - `control-plane/internal/storage/memory.go`: MarkFailed parity.
  - `docs/data-model.md` §9: the outbox ordering rules.
- **Verification:**
  - `go test -race ./...` for control-plane passes, with Postgres (pgvector:pg16 container, as in CI).
  - New Postgres tests: an upsert never supersedes a delete; MarkFailed doesn't revive a coalesced event; DeleteSquad waits for an in-flight agent INSERT and enqueues its delete (two connections). All three FAIL on origin/main's postgres.go.
  - New worker tests: the stale agent upsert becomes a delete (the lab case), plus the metric; a delete during the write is deleted after it; the stale squad upsert becomes a delete; a lookup error retries and never deletes. All four FAIL with the guard disabled.
  - **Adversarial review (2 reviewers plus a verifier)** found two problems, both fixed:
    - **C1 (medium, confirmed and reproduced on Postgres).** My first version never revived coalesced events. That dropped the retry exactly in the race being fixed: a delete coalesces the in-flight upsert, the write lands after the delete ran, and the corrective delete fails, so the CR is orphaned with 2 replicas. Fix: revive when the aggregate has a delete event; the worker also re-checks liveness after a failed write. New tests `TestPostgresMarkFailedRevivesEventCoalescedByDelete` and `TestOutboxFailedUpsertStillDeletesWhenRowGone` FAIL without their fixes.
    - **C2 (low).** The DeleteSquad lock test leaked an outbox row per run and used a fixed sleep. Fix: cleanup, plus polling `pg_stat_activity` for the lock wait; it passes 5/5 with `-count=5`.
  - The safety reviewer found no way for the guard to delete a live CR: GetAgent and GetSquad have no status or owner filters, ErrNotFound comes only from no rows, ids are server-generated, and outbox events commit with their row.
- **Not done (proposed separately):**
  - An operator `Orphaned` status instead of endless reconcile errors. It needs a Squad watch to avoid delaying new agents.
  - A CP-side orphan sweep, report-only first. Both need Sherlock's input; the sweep is an architecture change.
## 2026-12-12 18:47 ACST — S-375 step 1: keep the browser token away from Chromium (Claude Code)
- **Objective:** Step 1 of the S-375 plan Sherlock approved today: cut the cheap paths from a compromised Chromium renderer (no sandbox, same uid 1000 as the Node service) to `BROWSER_INTERNAL_TOKEN` and to the control API. Steps 2 (a fresh Chromium per session, plus tini) and 3 (sandbox via a Localhost seccomp profile) follow in later PRs.
- **Files changed:**
  - `browser-service/src/browser.ts`: Chromium is launched with an allowlisted env (PATH, LANG, LANGUAGE, LC_ALL, TZ, FONTCONFIG_PATH, FONTCONFIG_FILE) plus its own HOME and TMPDIR. Each instance gets a fresh `inst-*` dir under `BROWSER_INSTANCE_ROOT` (default the OS tmp dir). The dir is wiped on close, on a launch error, and on `disconnected` (crash or kill), per Sherlock's review.
  - `browser-service/src/server.ts`: every route except `GET /healthz` answers 403 `local_caller_denied` to an in-pod caller: loopback, `::`, link-local, v4-mapped forms, any of the pod's own interface addresses, or a missing or unparseable peer. Kubelet probes are TCP, and the tool-gateway calls from its own pod, so neither is affected.
  - `browser-service/src/enforce.ts`: per-session policy ceilings, so a token holder can't open a session that lives forever. They equal the CP's own bounds (`max_session_minutes` ≤ 240, `idle_timeout_s` ≤ 86400), so no value the CP accepts is changed; an earlier draft capped idle at 3600, which would have shortened legitimate CP-configured timeouts.
  - `browser-service/Dockerfile`: the base image is now `mcr.microsoft.com/playwright:v1.65.2-noble`, matching playwright-core; the comment is corrected (a mismatch silently runs an older Chromium rather than failing). The `node` binary is now root-owned mode 0111. The kernel marks a process non-dumpable when it execs a binary it can't read, so uid 1000 can no longer read Node's `/proc/<pid>/environ` or memory, or ptrace it. The ENTRYPOINT is `node --disable-sigusr1 --no-global-search-paths dist/src/server.js`, and `WS_NO_BUFFER_UTIL=1` / `WS_NO_UTF_8_VALIDATE=1` are set (from the reviews below).
  - `scripts/security-drills/bypass_suite.sh`: new section 2b with three checks:
    - `browser-chromium-env-token`: matches the variable name, never the value, in the environ of the Chromium browser process and crashpad. The zygote, renderer, gpu and utility children overwrite their environ area with the process title, so they can't be checked, but they inherit the browser process's env. Processes are picked by `/proc/<pid>/exe`, not cmdline: the drill's own exec shell has "chrome" in its cmdline, so a cmdline match would flag itself.
    - `browser-node-nondumpable`: `/proc/1/environ` must be owned by root.
    - `browser-node-inspector-signal`: PID 1's command line must carry `--disable-sigusr1` and nothing may listen on :9229. The drill never sends SIGUSR1 itself, since that would open the inspector on an old image.
    - `browser-node-module-path`: `/tmp/.node_modules` and `/tmp/.node_libraries` must not exist; nothing legitimate creates them.
    - `browser-inpod-control-api`: an in-pod `GET :8090/v1/sessions` must return 403 (401 is a FAIL).
    - Every exec into browser-service goes through `BSVC_EXEC` in `lib.sh`. The first binary is the execute-only node, so the process is non-dumpable from the start, and it runs the real command with only PATH. Exec processes start with the container env, and a readable first binary would leave the token readable by Chromium.
  - `docs/security-threat-model.md` §5: the Chromium residual is rewritten. It now says what a renderer exploit reaches: other agents' sessions (a pool instance is reused by later sessions, and concurrent sessions' Chromium processes share the uid, with `ptrace_scope=0`); the egress controls, since `Context.route` and netguard are bypassed by native code (S-376); and the control API, which is create/list/delete with metadata only, not page content. It lists the step-1 mitigations.
- **Verification:**
  - `npm test` in browser-service: 64 pass, 0 fail.
  - Local image (podman, run as uid 1000 with read-only root, all caps dropped and no-new-privileges):
    - `/proc/1/environ` is `root 400` and `/usr/bin/node` is `---x--x--x` and unreadable.
    - In-pod `GET /v1/sessions` returns 403 `local_caller_denied`; `/healthz` returns 200.
    - A real `PlaywrightBrowserInstance` launch gives 8 Chromium processes with no token. The main process env is HOME, TMPDIR, PATH, LANG and LC_ALL, with HOME set to `/tmp/inst-*`, and the dir is gone after close.
  - Drill snippet against the live container: no leak for the Playwright launch. A positive control (a Chromium started with the token in its env) is flagged.
  - Stub harness: a fixed image gives 3 PASS; an old image gives 3 FAIL with "image predates the fix?"; a cold pool gives INFO; a failed exec gives INFO. The ten earlier scenarios are unchanged.
  - Found along the way, already on main: the container ignores SIGTERM (Node is PID 1 with no handler), so pods sit out the full grace period. tini in step 2 fixes it.
- **Adversarial review** (3 reviewers, one verifier each; 5 findings confirmed, 1 refuted), all fixed in this PR:
  - HIGH: execute-only node did not protect the token. `kill()` needs only a matching uid, and Node answers SIGUSR1 by opening an inspector on 127.0.0.1:9229; the reviewer read the token through `Runtime.evaluate` on my first image, while `/proc/1/environ` stayed root-owned and the drill would have said PASS. Fixed with `--disable-sigusr1`. On the new image, `kill -USR1 1` opens nothing and Node keeps serving.
  - MEDIUM: the chart's `HOME=/tmp` put `/tmp/.node_modules` on Node's module path, and playwright-core's ws does `require('bufferutil')` on the first launch. A module planted there by a renderer would run inside Node. Fixed at first with `env HOME=/nonexistent` in the ENTRYPOINT, then (second review) with `--no-global-search-paths`, so PID 1 is node from its first instruction; the ws opt-out env stays. Both are in the image, so they hold under any chart version. Tested: with modules planted under both paths, a session opened from a second container launched Chromium in PID 1 and none of them loaded; a HOME=/tmp node in the same container did load one (positive control).
  - LOW: an IPv6 subnet-router anycast source (e.g. `fd00::` with IPV6_FREEBIND, when the CNI turns on forwarding in the pod) got past the in-pod check. Fixed: interface prefixes' network addresses (and IPv4 network/broadcast) count as in-pod, and addresses are now compared as numbers, so every textual form matches. The IPv4-only lab was not affected.
  - LOW: `kubectl exec` processes inherit the token. My first fix (`env -u`) did not work; see the second review.
  - LOW: the drill's PASS text and this entry overstated per-process coverage; corrected above.
  - Refuted: the README Run section breaking local use. It already documented the in-pod 403; a line was added anyway.
- **Second adversarial review** (2 attackers, one verifier each), on 6f89824. Both attackers independently found the same MEDIUM: `env -u BROWSER_INTERNAL_TOKEN` doesn't hide anything. The exec process starts with the container env and `/usr/bin/env` is readable, so it is dumpable and holds the token until it execs the next binary. The verifiers caught the token in 40/40 and 30/30 drill-style execs. Fixed with `BSVC_EXEC`: a node first binary, which is non-dumpable from its first instruction. Re-measured with a token-free same-uid scanner over 30 execs: the `env -u` form leaked 30/30, the node wrapper 0/30. Output and exit codes pass through. For the same reason, the ENTRYPOINT no longer starts with `env`. The attacker on the Node process reported no other path; its transcript shows it tested /proc/1 files, a range of signals (USR1, USR2, PROF, WINCH, HUP and more), module resolution and a container restart.
- **Re-verification after the second review:** image rebuilt with the new ENTRYPOINT. Five results:
  - a session opened from a second container launches Chromium (201);
  - modules planted under both paths are not loaded;
  - SIGUSR1 opens no inspector;
  - drill §2b run against it gives 5 PASS;
  - a token-free same-uid scanner polling `/proc/*/environ` for that whole drill run caught the token 0 times.
- **Re-verification:** `npm test` 65/65. Drill §2b against local containers: new image 4 PASS, plus the module-path FAIL that was expected because I had planted the dirs; the first image (SIGUSR1 sent) FAILs the inspector check. Stub harness: all 2b scenarios and the ten earlier ones as expected.
- **Next:** CI, then Sherlock to review, merge and pin the browser image. After the deploy, Groot re-runs the drill. Expect 4 PASS in §2b, plus `browser-chromium-env-token` PASS if a browser session has run since the pod started; the pool is lazy, so otherwise it is INFO. On the current lab image, the new checks FAIL with "image predates the fix?". No node change: `kernel.yama.ptrace_scope=1` (Sherlock's extra-layer suggestion) and SELinux being Permissive were raised with Ross, and neither is needed for S-375, so the k3s test cluster's nodes stay as they are. The only node-level piece left in the plan is step 3's seccomp profile, to be proposed to Ross when we get there.
## 2026-12-12 20:15 ACST — S-375 step 2: a fresh Chromium for every session, tini as PID 1 (Claude Code)
- **Objective:** Step 2 of the S-375 plan. A browser instance used by one agent's session must never serve a later session, because Chromium runs without its sandbox. Also folded in Sherlock's asks from the #425 review: log in-pod refusals, cover `/dev/shm`, name `BROWSER_INSTANCE_ROOT` in errors, and comment the double instance-dir removal.
- **Found along the way:** a crashed instance was never released (`closeSession` skipped `release` when `!isAlive()`), so its slot stayed counted as borrowed. Each Chromium crash cut the pool's capacity by one until the pod restarted; after `POOL_SIZE` crashes every session got `browser_busy`. Retiring every instance at session end fixes this as a side effect.
- **Files changed:**
  - `browser-service/src/pool.ts`: rewritten. `release` is replaced by `retire`, which closes the instance and frees its slot, crashed or healthy. A freed slot goes to the next waiter as a freshly launched instance, or is used to keep `warm` (env `BROWSER_POOL_WARM`, default 0 after the review below) fresh instances launched ahead. At most `POOL_SIZE` instances exist at once, counting ones launching and closing. A failed launch frees its slot. `drain()` closes in-flight launches too. Instance ids come from a sequence, no longer the live count.
  - Also in `pool.ts`: a fresh instance is matched to a waiter when its launch completes, not when it starts. In my first version, a waiter whose 30 s timeout fired during the launch was rejected, and the instance was then added to the borrowed set with no owner, permanently leaking a slot. A regression test fails on that version and passes now.
  - `browser-service/src/sessions.ts`: session close and a failed context creation both retire the instance.
  - `browser-service/src/server.ts`: `local_caller_denied` refusals are logged as a structured warn line with peer, method and path, never headers or bodies. The log is rate-limited to 10 per minute, and the next line reports how many were suppressed. `startServer` prewarms the pool after listen. SIGTERM/SIGINT stop the server, drain the pool (closing every Chromium) and exit, with a hard exit after 10 s.
  - `browser-service/src/browser.ts`: a failed instance-dir creation names the root and whether it came from `BROWSER_INSTANCE_ROOT`. A comment explains the harmless second removal on close.
  - `browser-service/Dockerfile`: tini (from Ubuntu's package) is PID 1. It reaps orphaned Chromium processes and forwards SIGTERM. tini holds the container env for the pod's lifetime, so its binary is execute-only like node's. ENTRYPOINT: `/usr/bin/tini -- node --disable-sigusr1 --no-global-search-paths dist/src/server.js`.
  - `scripts/security-drills/bypass_suite.sh` §2b: Node is no longer PID 1, so the drill finds the server by its command line. The pattern is built from pieces so the drill's own shell can't match it. `browser-node-nondumpable` checks both PID 1 and Node. The cold-pool INFO text is updated.
  - Docs: threat model §5, tg6-browser-protocol §4, tool-gateway and the browser-service README. The first version overclaimed; it was rewritten after the review below.
- **`/dev/shm`:** no code change needed; `/dev/shm` stays empty during a session. My first explanation was wrong (review below): Chromium's shared memory is anonymous memfd, freed when its processes exit. The profile lives in Playwright's `/tmp/playwright_chromiumdev_profile-*`, which Playwright removes on close and on crash. The instance dir holds only the singleton socket and cookie, the fontconfig cache and crash-report config.
- **Verification:**
  - `npm test`: 73 pass, 0 fail. New tests cover a waiter timing out during its launch, a retired instance never handed out again, a waiter getting a fresh instance, 5 crash cycles on a size-1 pool, warm-ahead, warming within `size`, a failed launch freeing its slot, retire idempotency, consecutive sessions on different instances, crashed sessions freeing their slot, and the denied-caller log (content, rate limit, no credentials).
  - Image under podman (uid 1000, read-only root, all caps dropped, no-new-privileges, `HOME=/tmp`, sessions opened from a second container):
    - PID 1 is tini and Node is PID 2; both have root-owned environs (non-dumpable).
    - One Chromium is warm at startup.
    - Session 1 used it (pid 13) and a replacement was warmed (225). Deleting session 1 closed 13; session 2 got 225 and 413 was warmed.
    - No zombies; `/dev/shm` empty.
    - `podman stop` took under 1 s with "SIGTERM: shutting down" logged; the step-1 image needed the full 10 s and a SIGKILL.
    - A token-free same-uid scanner over three session cycles plus execs caught the token 0 times.
    - An in-pod call returned 403 and logged `{"level":"warn","msg":"local_caller_denied","peer":"::ffff:127.0.0.1","method":"GET","path":"/v1/sessions"}`.
  - Drill §2b against the step-2 image gave 5 PASS (chromium-env-token passes from startup because of the warm instance). Against the step-1 image it gave 4 PASS and 1 INFO. Stub harness: all scenarios as expected.
- **Adversarial review** (3 reviewers, one verifier each; 8 findings, all confirmed). The main one was found independently by all three reviewers and shown on the image:
  - MEDIUM: "a compromise no longer persists into a later session" was false. A process a renderer starts with setsid outlives the browser, is re-parented to tini, and could read and write the next session's Chromium through `/proc/<pid>/mem` (same uid, `ptrace_scope=0`). The warm instance was reachable by the session running next to it. Fixed in three parts:
    - (a) The Chromium binaries (`chrome`, `chrome_crashpad_handler`) are execute-only, so every Chromium process is non-dumpable, the zygote's renderers too. On the image a same-uid process gets EACCES on another browser's `/proc/<pid>/mem` and `maps`. This also closes same-uid memory access between sessions running at the same time, which I had left to step 3. Pages render and screenshot normally.
    - (b) `src/reaper.ts`: after every instance close, and once a minute, Node kills every child of PID 1 except itself (only when it runs under tini). Anything but crashpad is logged as `orphan_processes_killed`. Killing live instances' crashpad handlers was tested as harmless. Zombies are skipped, so nothing is counted twice.
    - (c) `BROWSER_POOL_WARM` now defaults to 0 until step 3.
  - LOW: a failure in `context.route()` after `newContext()` left the instance borrowed with no session, leaking the slot (this predates step 2). `create()` now retires the instance on any failure before the session is registered.
  - LOW: a launch whose waiter had timed out went to the idle list regardless of `warm`. It is now closed unless it is needed as a warm instance.
  - LOW: the drill took the first `/proc` entry that looked like the server, and a same-uid decoy (`node … dist/src/server.js`, which sorts before pid 2) could stand in for it. Now only PID 1 or a child of PID 1 counts, and more than one match is a FAIL.
  - LOW: the `/dev/shm` explanation was wrong; corrected above.
  - Docs were rewritten to say what step 2 actually guarantees and what stays open until step 3: signals, shared `/tmp` files, and the Chromium singleton socket.
- **Drill §2b after the review:** Chromium is found by its command-line prefix, because `/proc/<pid>/exe` is unreadable once it is non-dumpable. The new `browser-chromium-nondumpable` check FAILs on any dumpable Chromium process. `browser-chromium-env-token` reports INFO when the environs are unreadable; the allowlist stays covered by unit tests. With the warm instance off, both Chromium checks need a browser session open while the drill runs.
- **Re-verification on the rebuilt image** (step2b):
  - no Chromium at startup;
  - during a session all 8 Chromium processes are non-dumpable, and a same-uid read of the browser's mem/maps gets EACCES;
  - a planted `setsid sleep` was killed when its session closed, and logged;
  - with a session open the drill gives 5 PASS and 1 INFO (env-token unreadable);
  - a decoy server process gives the intended FAIL and is reaped;
  - a token scanner over three session cycles caught 0;
  - `podman stop` took about 1 s.
  - After the zombie fix (image step2c): an orphan that left a zombie behind gave `killed: 1` (no double count), the crashpad handlers exited with their browser, the drill again gave 5 PASS and 1 INFO, and `podman stop` took 0.2 s.
  - `npm test`: 79/79. The new route-failure and late-launch tests fail on the earlier code.
- **Second adversarial re-check** (commit 726cf59; 2 reviewers, one verifier each; 5 findings, all confirmed with reproductions):
  - HIGH: the reaper skipped every State Z process. A thread-group leader whose main thread exits while another thread runs shows State Z, and tini cannot collect it, so a renderer-started process could live indefinitely.
  - MEDIUM: the kill loop stopped at the first pass with no child of PID 1. Children of a just-killed orphan are re-parented only once its exit completes, so they slipped through until the next reap. A process that re-forks on every re-parent lived on.
  - MEDIUM: closing a session waited on Chromium with no limit. A renderer can SIGSTOP its own browser (same uid; kill() needs no dumpability), which kept the whole process tree and its pool slot for good.
  - LOW: Playwright accepts downloads by default into a shared `/tmp/playwright-artifacts-*`, readable by any same-uid process.
  - LOW: the alert was chosen by process name, so an orphan named `chrome_crashpad` was killed silently.
- **Fixes:**
  - Chromium runs with `--disable-crashpad-for-testing`, so no legitimate process sits under PID 1 besides Node. Every orphan is now unexpected and always logged; the name no longer matters.
  - `reaper.ts` rewritten. An orphan is any process whose ancestry reaches PID 1 without passing through Node; `kubectl exec` trees (PPid 0) are left alone. Targets are frozen with SIGSTOP, the tree is rescanned until nothing new appears, then all are killed. Only real zombies (State Z with one thread) are skipped.
  - The reaper also runs before every browser launch, so an orphan never meets a session that starts after it.
  - Each Chromium carries `--skquad-instance=<instance dir>`. A browser that does not close within 5 s has its whole tree frozen and killed (`browser_close_timeout_killed`). The session's context close is bounded the same way, and the pool counts a close stuck past 15 s as done (`browser_close_stuck`).
  - Contexts are created with `acceptDownloads: false`.
  - Drill §2b matches crashpad by its binary path. The browser's own command line now contains `crashpad`, which made the drill miss the browser process and report INFO; found on the live run.
- **Live check on the rebuilt image (step2d):**
  - a session runs 5 Chromium processes and no crashpad;
  - the reviewers' zombie-leader and 300 MB chain programs were both killed when the session closed (`killed: 3`);
  - a SIGSTOPped browser: DELETE returned after 5 s, and 5 s later its 5 processes were killed and logged; the next session worked;
  - a download is refused and nothing lands in the artifacts dir;
  - the drill with a session open gives 5 PASS and 1 INFO;
  - `podman stop` took 0.14 s.
  - `npm test`: 86/86. The stub harness gives the expected result in every scenario.
- **Third adversarial pass** (commit 711ad7d; 2 reviewers, one verifier each; 9 of 10 findings confirmed, with reproductions in the step2d image):
  - HIGH: processes that `PTRACE_SEIZE` each other defeat freeze-then-kill: the SIGSTOP becomes a stop the peer handles, and it forks away before the SIGKILL. A ring survived 10/10 reap rounds.
  - HIGH/MEDIUM: a fork-then-exit "pid hopper" is never seen alive by a `/proc` scan and survived 20 reap rounds; no ptrace needed.
  - MEDIUM: `ancestry()` stopped after 4096 levels, so a deeper chain was never reached.
  - MEDIUM: session create waited on a stopped browser with no limit (slot lost for good); Chromium launch used Playwright's 180 s default.
  - MEDIUM: a closed session's processes run for up to about 5 s after DELETE returns, next to the next session's browser.
  - LOW: any renderer can SIGSTOP Node; the TCP probes keep passing, so the pod is never restarted.
  - LOW/NIT: false `orphan_processes_killed` alerts when a reap runs while a browser is mid-close; reaps block the event loop when an attacker keeps many processes.
- **Conclusion:** a same-uid reaper in a shared PID namespace cannot be made reliable against code built to evade it. I stopped hardening it and fixed only what is cheap and robust:
  - session create is bounded (`new_context`/`route` 10 s, then the instance is retired), and Chromium launch has a 30 s timeout;
  - orphans are found top-down from a children map (no depth cap, less work per scan);
  - the chart's browser-service probes are HTTP `GET /healthz` instead of TCP, so a frozen Node fails liveness and the container restarts. `/healthz` is unauthenticated and exempt from the in-pod guard in the deployed step-1 image too, so the chart works with the old image;
  - the threat model and the reaper's header now call the reaper best effort and list the evasions.
- **Decision (Ross, 2026-12-12):** one browser pod per agent with a browser grant, created by the operator; the agent page shows whether the agent has a browser and whether it is online. #427 ships as the interim hardening of the shared service; its code becomes the single-tenant browser in each agent's pod.
- `npm test`: 88/88.
- **Next:** CI, Sherlock to review, merge and pin `browserService`; this PR now has a chart change (probes), which works with the deployed image. Groot re-runs the drill with a browser session open. Per-agent browser pods: design (`docs/browser-per-agent.md`) to Sherlock, then implementation behind a chart flag that defaults off. Then step 3 (sandbox via a Localhost seccomp profile), which needs a node-level file and goes to Ross as a proposal first.

## 2026-12-12 23:15 ACST — S-381: the CP resolves only its own managed auth_ref (Claude Code)

- **Why:** found in the S-375 per-agent browser design review and confirmed by Sherlock. A platform admin could point any rest/git/mcp/ssh resource's `auth_ref` at any Secret in the release namespace. The CP served that Secret to the gateway, and the gateway sent it to the resource's URL. The per-agent browser key K would have been exposed this way. Sherlock's condition: this lands before per-agent browser mode is enabled.
- **Change (`control-plane/internal/httpapi/auth_ref_guard.go`):**
  - resolve time: `/internal/v1/credentials` and MCP drift enumeration read the Secret only when `auth_ref` equals the managed ref for that exact resource (`custodySecretName`). Anything else gives 404, audited as `auth_ref_unmanaged`;
  - create: a client-supplied `auth_ref` for rest/git/mcp/ssh is rejected with 400 `auth_ref_not_allowed`, before shape validation. The credential goes in `auth` and the CP writes the ref;
  - update: `auth_ref` may be empty or unchanged, never a new value;
  - startup: the CP logs every existing row whose ref is not the managed one (ids only).
- **Web:** the generic registry modal (used for MCP servers) shows `auth_ref` read-only for these types and no longer sends it.
- **Tests:** `auth_ref_guard_test.go` (create, update, resolve, cross-resource ref, startup warning). Two `rest_credentials_test.go` tests that seeded hand-set refs through the API now seed through the store. Panel tests updated (15 pass). Full CP suite passes against Postgres.
- **Docs:** threat model T15; resource-registry §7.
- **Live impact:** a row with a hand-set ref loses its credential until an admin re-enters it through `auth`. Groot is checking the k3s test cluster for such rows.
- **Live data (Groot, k3s test cluster, read-only):** all 7 rows with an `auth_ref` (git 2, mcp 2, rest 3) already hold their own managed ref, so none lose their credential.
- **Adversarial review (2 agents: review + verify; 4 of 4 findings confirmed), all fixed:**
  - MEDIUM: `clearResourceSecret` (rest delete, `auth_kind=none`) still deleted whatever Secret a `k8s://` ref named. It now deletes only the managed Secret and only unlinks any other ref.
  - MEDIUM: ssh was in the managed set, but nothing wrote an ssh managed ref: create and update rejected `auth` for ssh, so static_key resources had no way to set a resource-level key (the SSH panel's key field already got a 400). `auth` with `{private_key_pem}` (kind `ssh_key`) is now accepted for `auth_mode=static_key` on create and update (`ssh_credentials.go`); CA mode rejects `auth`, and switching to CA drops the managed key.
  - LOW: an `auth_ref` echo padded with whitespace was stored raw and broke the exact match; the update now stores the existing ref or `""`.
  - LOW (test gap): `mcpStoredTokenFor` now has a test for foreign, other-resource, wrong-prefix and wrong-namespace refs.
  - Each new test fails with its fix reverted. Full CP suite passes against Postgres; vet and gosec clean.
## 2026-12-12 22:50 ACST — S-375 per-agent browser, PR 2: browser-service pinning and idempotent create
- **Objective:** browser-service side of per-agent pods (`docs/browser-per-agent.md` §3.6), plus Sherlock's two #427 nits.
- **Files changed (branch `claude/s375-browser-pinning`):**
  - `browser-service/src/sessions.ts`: `SessionStore` takes `pinnedAgentId`. Its `open()` refuses another agent (`AgentMismatchError`), serializes creates, and returns the live session when task, resource and policy match (`samePolicy`). Otherwise it closes the live session first.
  - `src/server.ts`:
    - `POST /v1/sessions` uses `open()`: 403 `agent_mismatch`, and `201` with `reused: true` for a reused session;
    - `BROWSER_AGENT_ID` must be a lowercase UUID;
    - a garbage `BROWSER_POOL_WARM` is a startup error naming the variable (Sherlock's nit).
  - `src/reaper.ts`: the header notes that frozen targets survive if Node dies between SIGSTOP and SIGKILL (Sherlock's nit).
  - Docs: `tg6-browser-protocol.md`, the browser-service README.
- **Commands:** `npm test` gives 101/101.
- **Result:** inert unless `BROWSER_AGENT_ID` is set, and only the operator sets it, in PR 3.
- **Next:** CI and a PR; operator PR 3.
## 2026-12-12 22:27 ACST — S-375 pivot: one browser pod per agent (design + CP slice + web indicator)
- **Objective:** Ross decided to replace the shared browser-service pool with one browser pod per agent that has a browser grant, and to show the browser's state on the agent page. Design it, get Sherlock's review, and start the implementation behind a chart flag that defaults off.
- **Design:** `docs/browser-per-agent.md`.
  - One adversarial review (security plus correctness and operations) gave 25 findings, all folded in. Main ones: Recreate strategy, operator cache safety, a per-squad cap, the pod lifetime bound (chat reset and a maximum lifetime), fail-closed K handling, and the `/mcp` fix in per-agent mode only.
  - Sherlock approved the design and all six decisions: HMAC token, Recreate, chat reset replaces the pod, the defaults, `/mcp` fix per-agent only, low PriorityClass.
  - Sherlock added three findings: the network-policy selectors, the operator following `spec.browser` rather than its own flag, and `status.browser.observedAt` freshness. His condition is that S-381 (`auth_ref` prefix restriction, new card) lands before enablement.
- **Files changed (branch `claude/s375-browser-per-agent`):**
  - CP:
    - `internal/storage/{postgres,memory}.go`: re-sync fan-out on grant approve/revoke, resource deprecate/delete, CR-relevant resource updates (`resource_cr_fields.go`) and chat reset;
    - `internal/kube/outbox_worker.go`: writes the live agent row; `deriveBrowserPod` reads the mode from `platform_settings`;
    - `internal/kube/browser_mode.go`: startup mode sync, retried;
    - `internal/kube/cr_writer.go`: `spec.browser` and `epoch`;
    - `internal/kube/browser_status.go` and `internal/httpapi/agent_browser.go`: `Agent.browser` from one Agent CR LIST per squad (watch cache, 2 s timeout, fixed reasons, 3-minute freshness);
    - `config.go`: `SKQUAD_BROWSER_PER_AGENT`.
  - CRD and operator types: `spec.browser{epoch}`, `status.browser{phase,reason,ready,idleSince,observedAt}`.
  - Web: `lib/browserState.ts`, `components/BrowserStateChip.tsx`, a Browser metric chip on the agent page and a chip on the agents list.
  - Docs: `web-app-ux.md`.
- **Commands:**
  - CP `go vet ./...` and `go test ./...` with a local Postgres (`SKQUAD_TEST_DATABASE_URL`);
  - operator `go test ./...`;
  - web `npm run test:coverage` (1780 tests, branches 90.13 %) and `npm run build`.
- **Result:**
  - All green locally.
  - A two-lens review of the CP diff gave 2 confirmed low findings, both fixed: the startup sync is now retried, and it re-syncs at every start while the mode is on, which repairs a rollback below S-375. The correctness lens did not run because it hit the usage limit; re-run it after the reset.
- **Next:**
  - draft PR for the CP slice and web indicator, then CI, then Sherlock's review;
  - re-run the correctness review;
  - browser-service pinning and idempotent create;
  - operator reconcile;
  - gateway routing and token;
  - runtime retry;
  - chart wiring and CI check;
  - drills and ADR-0022.

## 2026-12-12 22:42 ACDT — S-375 per-agent browser: operator reconcile and chart wiring (Claude Code)

- **Card:** S-375. Stacked on `claude/s375-browser-per-agent` (#428). Inert with `browserService.perAgent.enabled: false`, the default.
- **What:**
  - the operator creates, for every Agent CR with `spec.browser`, a Secret, Service and Deployment `browser-<agentId>` in the browser namespace (docs/browser-per-agent.md §3);
  - the operator removes them when `spec.browser` goes away, when the agent is deleted, or when per-agent mode is off.
- **Files changed:**
  - `operator/internal/controller/browser.go` (new):
    - the reconcile and the two gates (namespace configured; `spec.browser` set);
    - the per-squad cap;
    - the token Secret via server-side apply, so the operator never reads it;
    - Service forced to ClusterIP;
    - Deployment with Recreate and the hardened pod;
    - the idle cap and maximum lifetime;
    - the K fingerprint and epoch on the pod template;
    - status phase and reason from the Deployment and the pods' waiting reasons;
    - the `BrowserReady` condition.
  - `browser_config.go` (new): `SKQUAD_BROWSER_*` env. An invalid config or a missing K disables create and keeps cleanup.
  - `browser_gc.go` (new): a 15-minute orphan sweep.
  - `agent_controller.go`: browser step before the squad steps, status and requeue merge, cleanup on delete.
  - `cmd/manager/main.go`: Service and Pod read uncached (`DisableFor`).
  - Chart:
    - `browserService.perAgent` values;
    - the operator env;
    - CP `SKQUAD_BROWSER_PER_AGENT`;
    - the operator's Role in the browser namespace (Services; Pods read), rendered whenever `browserService.enabled` so cleanup works with the flag off;
    - a low PriorityClass;
    - a ResourceQuota (pods, `limits.memory`);
    - the allow network policies select the component label alone with the flag on;
    - the shared Deployment and Service are not rendered with the flag on;
    - render-time `fail` without the K Secret name or with the browser namespace in `k8sMcp.readNamespaces`.
  - `scripts/check_browser_per_agent_template.sh` (new) and its CI step.
  - Design doc §5 and §8.
- **Commands:**
  - operator `go vet ./...` and `go test ./...` (17 browser tests, including the chart-default env);
  - `scripts/check_browser_per_agent_template.sh` (6/6);
  - `helm template` diffs: the default render is unchanged; with `browserService.enabled` and the flag off, the render adds only the operator's Role and `SKQUAD_BROWSER_NAMESPACE`.
- **Found while wiring the chart:** a quota on `limits.memory` rejects any container without a memory limit, so the proxy now has requests and limits (64Mi/128Mi). Pods stay Burstable because the browser container's CPU request is below its limit (doc §5 QoS corrected).
- **Next:**
  - gateway routing and token (with the gateway env);
  - runtime retry on `browser_starting`;
  - the pinned browser snapshot in per-agent mode;
  - drills and ADR-0022.
  - Enablement waits on S-381 and image pins.

### 2026-12-12 23:20 ACDT — S-375 operator: review fixes and gosec (PR #430)

- **gosec G101 (CI fail):** two false positives, an env-var name and the HMAC domain prefix. Marked `#nosec G101` with a reason, following the repo's convention.
- **Adversarial review:** 2 lenses, each with a verifier; 10 findings (8 confirmed, 2 plausible). All fixed except one plausible finding, which is self-healing and documented:
  - **Config error requeue.** `error: config` is now requeued, so `observedAt` stays fresh. Later passes no longer re-delete or emit `BrowserRemoved`.
  - **Name prefix.** It is read and validated with the mode off and when the config is disabled, and the chart renders it with the namespace. The sweeper also removes a live agent's set left under an old prefix.
  - **Idle timer.** It persists in a Deployment annotation (not the pod template), so a reconcile that fails after the browser step cannot keep an idle browser up.
  - **Per-squad cap.** Counted with the uncached API reader.
  - **Progress deadline.** Exceeded with no pod failure reason now reads `starting`, not `crashloop` (slow first pull).
  - **PriorityClass.** 100 would have outranked agent and CP pods, which run at priority 0. Set to 0 with `preemptionPolicy: Never`, and the choice goes to Sherlock (doc §9).
  - **K rotation.** The operator reads K once, so `tokenKeySecret.version` goes on its pod template. Bump it after rotating K.
  - **Eviction text.** The doc's eviction paragraph was wrong (kubelet ranks by usage over requests, then priority) and is corrected.
  - **Shared proxy and the quota (plausible).** On a flag flip, the shared proxy without a memory limit is refused until the quota is gone. The ReplicaSet retries, so it heals itself; documented in §5.
- **Tests:** 5 new or updated operator tests. Operator `go test ./...`, the chart check (6/6) and the default render (byte-identical) all pass.

## 2026-12-12 23:29 ACST — S-375: browser PriorityClass at -1 (Claude Code)

- **Decision (Ross, 2026-12-12):** the per-agent browser PriorityClass is **-1** (with `preemptionPolicy: Never`). §9 decision 6 asked for "below the agent and CP pods, and at least 0", but those pods carry no PriorityClass and run at 0, so both could not hold. At -1 a pending agent or CP pod can preempt a browser pod when the cluster is full; a browser pod never preempts anything. Memory-pressure eviction is unchanged (browser requests equal limits).
- **Change (#430):** `browserService.perAgent.priorityClass.value: -1`; the CI template check now fails on any value ≥ 0 (confirmed it fails at 0); design doc §5 and §9 updated. A PriorityClass value cannot be changed in place, so the values comment says to delete the class first.
- Also on the stack today: #434 (S-381) and #428 review fixes; #430–#433 rebased.

## 2026-12-12 22:48 ACDT — S-375 per-agent browser: gateway routing and token (Claude Code)

- **Card:** S-375. Stacked on `claude/s375-operator-browser` (#430). Inert with `browserService.perAgent.enabled: false`. With it off, the shared-mode driver behaves as before; the existing tests pass unchanged.
- **What (docs/browser-per-agent.md §3.4 and §4):** in per-agent mode the browser driver:
  - routes each agent to its own pod by a fully qualified name, for lowercase-UUID agent ids only, and ignores the grant url;
  - derives the control token from K and retries a 401 once with the previous K;
  - pins each session to the pod and token that created it;
  - uses a 3 s dial timeout and turns an unreachable pod into `503 browser_starting` with `Retry-After`;
  - clamps `max_sessions_per_agent` to 1;
  - re-creates a session once after `session_invalid`.
- **Files changed:**
  - `tool-gateway/internal/drivers/browser/peragent.go` (new);
  - `driver.go`: `resolveTarget` and `forward`; sessions record base and control token;
  - `client.go`: typed 401;
  - `policy.go`: url optional in per-agent mode;
  - `drivers/drivers.go`: `UnavailableError`;
  - `httpapi/server.go`: 503 plus Retry-After;
  - `config/config.go`: `SKQUAD_BROWSER_PER_AGENT`, `_NAMESPACE`, `_NAME_PREFIX`, `_PORT`, `_TOKEN_KEY`, `_TOKEN_KEY_PREVIOUS`;
  - `cmd/gateway/main.go`.
  - Chart: gateway env; `tokenKeySecret.previousKey`. The check script now also asserts:
    - the gateway env;
    - that the gateway and operator agree on namespace, prefix, port and K;
    - that the gateway's egress reaches per-agent pods.
  - Docs: `tool-gateway.md` §5.3 and the design doc §4 and §8.
- **Tests:**
  - 14 per-agent driver tests, including the token vector shared with the operator, rotation, unreachable pod, session pinning and the single re-create;
  - a server 503 test;
  - config tests.
- **Commands:**
  - `go vet ./...`, `go test ./...` and `go test -race` on the browser driver (tool-gateway);
  - `scripts/check_browser_per_agent_template.sh` (6/6);
  - `helm lint`.
- **Next:**
  - runtime retry on `browser_starting`;
  - the CP pinned browser snapshot in per-agent mode;
  - drills, ADR-0022, threat model and runbook.
  - Enablement waits on S-381 and image pins.

## 2026-12-12 22:58 ACDT — S-375 per-agent browser: runtime waits for a starting browser (Claude Code)

- **Card:** S-375. Stacked on `claude/s375-gateway-browser` (#431).
- **What:** `BrowserTool` retries a gateway `503 browser_starting` after its `Retry-After` (clamped to 1–10 s), for up to 20 s in total. It then returns "the agent's browser is not ready yet", which points at the Browser chip. Every other error, including other 503s such as the kill switch, is unchanged and not retried.
- **Files changed:**
  - `agent-runtime/skquad_runtime/builtin_tools.py`;
  - `agent-runtime/tests/test_browser_starting_s375.py` (new, 6 tests with a fake clock);
  - design doc §8.
- **Commands:** `python3 -m unittest discover -s tests` in `agent-runtime` (742 tests, OK).
- **Next:**
  - the CP pinned browser snapshot in per-agent mode;
  - drills, ADR-0022, threat model and runbook.
  - Enablement waits on S-381 and image pins.

## 2026-12-12 23:45 ACDT — S-375 per-agent browser: pinned browser tool snapshot in the CP (Claude Code)

- **Card:** S-375. Stacked on `claude/s375-runtime-browser-retry` (#432).
- **What (design §3.1):** in per-agent mode there is no shared browser service to enumerate, so browser-driver resources register and drift-check against a pinned six-tool snapshot. Non-browser MCP resources enumerate live as before. With the flag off nothing changes.
- **Hash:**
  - the pinned set equals browser-service `TOOLS`, checked by dumping the built `TOOLS` and comparing;
  - its hash uses the gateway's canonical algorithm, reimplemented in the CP. The vector `ad0233f5…` was computed with the gateway's own `CanonicalToolSetHash`;
  - a live enumeration therefore has the same hash, and switching modes raises no false drift.
- **Files changed:**
  - `control-plane/internal/httpapi/browser_pinned_tools.go` and its test (new);
  - `mcp_registration.go`, `mcp_drift.go`, `server.go`: `enumerateResource`, plus the enumerate client wrapped in per-agent mode;
  - design doc §3.1 and §8.
- **Commands:** CP `go vet` and `go test ./...` with the local Postgres: all pass.

## 2026-12-13 01:54 ACST — S-375 per-agent browser: docs (Claude Code)

- **Card:** S-375. Stacked on `claude/s375-cp-browser-snapshot` (#433). Docs only.
- **What:** ADR-0022 (per-agent browser pods, with the alternatives and why each was rejected); operator runbook section "Per-agent Browser Pods" (prerequisites, creating K without printing it, enabling, chip states and reason codes with the kubectl commands to investigate, K rotation, image bumps, capacity, PriorityClass -1, disabling); threat model per-agent parts of T10, T11 and T12 (no new T-number; T15 is S-381's); tg6 protocol per-agent routing, derived token, `503 browser_starting` with Retry-After 5, runtime retry, `browser_unconfigured`, the pinned tool snapshot; browser-service README per-agent mode.
- **How:** one writer per doc, then an adversarial check of every concrete claim against the code (265 claims checked, 25 errors found and fixed), then a cross-doc consistency pass (4 more fixes). Where the code and the design doc differ, the docs follow the code, for example: max lifetime replaces the pod when the agent is idle, or at twice the limit regardless; the runtime retry is a 20 s budget with Retry-After clamped to 1–10 s, not an attempt count; the previous-key retry happens only on session create.
- **Reviewed by me:** fixed the ADR's description of ADR-0014 and its S-381 wording (now merged); the K rotation command passes the patch on stdin so key values never appear in the process list.
- **Note:** browser-service agent pinning (`BROWSER_AGENT_ID`, `403 agent_mismatch`, at most one session per pod) merged in #429; the README and ADR describe it.

## 2026-12-13 05:04 ACST — S-375: browser navigation broken since #427; fixed (Claude Code)

- **Found by Groot** on the k3s test cluster after the 0.1.484 pin: every `browser.navigate` failed (`ceiling_exceeded:navigation_aborted` on http, a 30 s timeout on https), and browser-proxy logged no Chromium dials. The resource ceiling and the grant allowed the host; the denial was browser-service's catch-all for a failed navigation. This affects shared and per-agent mode alike.
- **Root cause (mine, #427):** `--disable-crashpad-for-testing` breaks Chromium 159's out-of-process network service; every request fails with `net::ERR_ABORTED` before it reaches the proxy. #427's "pages render" check never went through the network path. Reproduced in the main image with the service's own launch options: fails as shipped; loads without the crashpad flag (but then two `chrome_crashpad_handler` processes reparent to PID 1 and the reaper would kill them on every pass); loads with the flag plus `--enable-features=NetworkServiceInProcess2` (`NetworkServiceInProcess` alone still fails on 159). `--proxy-bypass-list=<-loopback>` is not involved: it has been there since TG-6.
- **Fix:** keep crashpad off and run the network service in the browser process. No isolation is lost, since Chromium has no sandbox. Chromium honours only the last `--enable-features` switch, and Playwright passes its own (`CDPScreenshotNewSurface`, `SkipListAccountsWithoutGaiaCookies`), so ours repeats them.
- **Regression test:** `test/chromium-e2e.test.ts` launches a real Chromium through `PlaywrightBrowserInstance` and loads a page through a loopback forward proxy, offline. It also fails if our switch drops a feature an earlier `--enable-features` enables. In the image's build stage it passes with the fix, fails on main with `net::ERR_ABORTED`, and fails naming the feature when a Playwright feature is dropped. CI's browser-service job now installs Playwright's Chromium and runs it.
- **Sherlock's review notes, addressed:** the real-Chromium test now also checks the screenshot path (Playwright's `CDPScreenshotNewSurface`) and that https opens a CONNECT tunnel through the proxy (on the cluster, https never reached it), besides the http request in the proxy's log. `NetworkServiceInProcess2` is documented as a Chromium feature flag that can disappear, with the test as the canary on every Chromium/Playwright bump. Public http/https and the loopback-deny check belong in Groot's drill: CI stays offline, and the loopback deny is netguard's job (browser-proxy tests).
- **Next:** CI, Sherlock to merge and pin `browserService`; Groot re-runs the navigation drill (public http and https in the proxy log, no `chrome_crashpad_handler`, no `orphan_processes_killed` across reaper cycles).

## 2026-12-13 06:09 ACST — S-375: security drills for per-agent browser pods (Claude Code)

- **Why:** design §7 drill changes were never made: `lib.sh` picked the first browser pod and no per-agent checks existed, so Groot's drill could not cover per-agent mode (now on, on the k3s test cluster).
- **Change (`scripts/security-drills/`):**
  - `lib.sh`: `find_browser_pods` (every Running pod), `browser_mode` (reads the operator env first, then pods/Deployments), `bsvc_exec_ok`, and exec failures detected so they never count as "blocked".
  - `bypass_suite.sh`: existing browser checks run per Running pod (names suffixed `[<agentId>]`); no Running pod in per-agent mode is INFO. New: (a) pod A cannot reach pod B by IP or Service (ring); (b) pod B rejects pod A's token, own token accepted; (c) pod B refuses a session for agent A (403 `agent_mismatch`; never sent to an agent's own pod); (d) pod-template `skquad.io/browser-epoch` equals the Agent CR's `spec.browser.epoch`; (e) no squad runs more browsers than `SKQUAD_BROWSER_MAX_PER_SQUAD`; (f) no `chrome_crashpad_handler`, no `orphan_processes_killed` in the logs.
  - `secret_probe.sh`: each per-agent pod and Deployment template must take `BROWSER_INTERNAL_TOKEN` from its own agent's Secret (the last definition wins, envFrom and volumes checked); anything else FAILs. Names only.
  - `drill-cronjob.yaml`: minimum extra read RBAC (Agent CRs, the operator Deployment, browser Services/Deployments). No Secrets and no pods/exec in `skquad-browser`, so the CronJob reports browser-pod checks as INFO.
  - Runbook: "Security Drill in Per-agent Mode".
- **Tokens:** read into a shell variable and sent to curl only on stdin (`printf` builtin → `kubectl exec -i … curl -H @-`); never in argv, output or results.
- **Limit:** (b) and (c) need a gateway-position caller. The tool-gateway image is distroless (no curl), and a drill pod with gateway labels would join the gateway Service, the CP IP guard and the HPA, so on this cluster they are INFO. Open question for Sherlock: a curl-capable probe or a drill-scoped NetworkPolicy.
- **How it was checked:** one implementer, a security and a correctness review (7 findings, all confirmed and fixed), and 23 stub-kubectl scenarios: per-agent, shared, pods vanishing mid-run, no Deployments, duplicate labels, envFrom/volume token refs, no exec, no Secrets. A planted fake token never appeared in stdout, results or argv; every exec into browser-service went through `BSVC_EXEC`. `bash -n` clean; shellcheck reports only what main already reports. Not run against the cluster (Groot runs it).
- **Sherlock's review (approve, one required fix):** the orphan-log check's `kubectl logs | { grep -c … || true; }` always succeeded, so a failed log read gave a false PASS (0 lines). The log is now read first; a failed read is INFO. Stub check: logs failing → INFO for both pods; logs readable → PASS (0) and FAIL (the planted kill). Sherlock chose the drill-scoped NetworkPolicy for the gateway-position checks; that comes as a follow-up PR.

## 2026-12-13 07:00 ACDT — S-375: drill-scoped NetworkPolicy for the gateway-position browser checks (Claude Code)

- **Why:** checks (b) "pod B rejects pod A's token" and (c) "pod B refuses a session for agent A" need a caller the browser ingress policy admits. Only tool-gateway pods are admitted, and the gateway image is distroless, so on the k3s test cluster both checks were INFO. Sherlock chose option 2: a drill-scoped NetworkPolicy, with four constraints.
- **Change (`scripts/security-drills/bypass_suite.sh`, per-agent mode, admin run):**
  - **Two policies, created before the pod.**
    - `skquad-drill-gwprobe-in` lets traffic into per-agent browser pods (`component=browser-service`, `browser-mode=per-agent`) on the browser port. It admits only pods labelled `skquad.io/drill-ephemeral=<run-ts>` in the same namespace.
    - `skquad-drill-gwprobe-out` lets that drill pod reach those browser pods on that port and nothing else (no DNS: the probe uses `curl --resolve` to the Service ClusterIP).
    - No gateway labels are used anywhere.
  - **The probe pod** `skquad-drill-gwprobe` runs CURL_IMAGE with `sleep`.
    - It has no ServiceAccount token, no env, no volumes and no service links.
    - It meets Pod Security "restricted", has small resources and `activeDeadlineSeconds` = DRILL_MAX_RUNTIME.
    - It gets the browser pods' PriorityClass (-1, preemptionPolicy Never) so it never preempts a browser pod. It takes one quota slot while it runs.
  - **(b)/(c) run from the probe pod.** Tokens go only on stdin (`printf | kubectl exec -i … curl -H @-`). The gateway-exec fallback is removed: it could never run on a distroless image, and exec into the gateway is more privilege than the drill needs.
  - **Readiness, then the path:** after the pod is Ready, the drill waits up to 20 s for the path to open, so a policy the CNI hasn't applied yet does not turn the token checks into INFO.
  - **Negative control** `browser-drill-netpol-closed`:
    - First a positive control: a Running browser pod must answer the probe through the policies.
    - Then the drill deletes the ingress policy, and that pod must stop answering: two blocked attempts in a row within the propagation window. Otherwise the result is FAIL.
    - A target that never answered gives INFO, never PASS.
  - **Cleanup.**
    - An EXIT trap deletes this run's policies, then its pod (by this run's label), before printing anything.
    - INT, TERM and HUP now exit, so the trap runs. Before, `trap cleanup EXIT INT TERM` cleaned up and then the run carried on.
    - SIGPIPE is ignored during cleanup, so Ctrl-C on a piped run (`| tee`) no longer leaves the policies behind; this was reproduced before the fix.
    - The stale sweep at start deletes drill policies and probe pods older than DRILL_MAX_RUNTIME (Sherlock's extra ask: pods too). A younger one, from a concurrent run, makes this run report INFO and leave it alone.
- **`drill-cronjob.yaml`:**
  - **RBAC differs from Sherlock's constraint 3, for Sherlock to re-decide.** RBAC can't limit create by name. pods create plus networkpolicies create/delete in `skquad-browser` would let the scheduled ServiceAccount mount any browser Secret, impersonate a browser pod, or delete the browser default-deny. The CronJob can't use them anyway (no Secret read, so (b)/(c) stay INFO). It gets `skquad-drill-sweep` instead: networkpolicies list, get/delete on the two drill policy names, and pods delete on the probe pod name.
  - The admin run uses the operator's own kubeconfig.
  - The `sh` wrapper (PID 1) now forwards SIGTERM to the drill at the Job deadline, so its trap runs. `set -e` is gone: it skipped secret_probe whenever bypass_suite failed.
- **How it was checked:**
  - **Workflow:** one implementer, a security and a correctness review (7 findings, all reproduced on the code first, then fixed).
  - **Stub scenarios (38, stub kubectl):**
    - happy path, policy create Forbidden, no Secrets, shared mode;
    - stale leftovers, a concurrent run, a late-opening policy, a dead pod IP, the negative control failing;
    - SIGTERM mid-run, and Ctrl-C/HUP/TERM on a piped run.
  - **Results:**
    - Every scenario leaves nothing behind, with the deletes in order: in policy, out policy, pod.
    - A planted fake token never appears in output, results or argv.
    - `bash -n` passes; shellcheck reports only what main already reports.
  - **Not run on the cluster:** that kube-router enforces the two policies on ClusterIP traffic, and how fast a deleted policy stops traffic. Groot's run will show both.

## 2026-12-13 08:13 ACDT — S-384: Grant access dialog lists no tools; agent page lists the agent's tools (Claude Code)

- **Objective:** Ross's report: Agent page > Settings > + Grant access > Tools showed an empty resource dropdown, so the Web Browser could not be granted from the UI. This blocks the S-375 two-squad drill. Ross also asked that the agent page list the built-in tools the agent has.
- **Cause:** "Tools" fetched only `/registry/tools`, which holds the legacy `tool` type, and the test env has none. Grantable tools are registered as `mcp` (Web Browser `platform-browser`, `skquad-k8s-mcp`), `web` (`system-web`) and `ssh`. The dialog had no category for any of them. Built-in tools were readable only by platform admins (`/admin/tools`).
- **Files changed:**
  - **Grant dialog** (`web/src/lib/grantCategories.ts`, agent page):
    - "Tools" merges active `mcp`, `ssh`, `web` and `tool` resources, each labelled with its kind ("platform-browser — Web Browser (mcp)").
    - The grant carries the resource's own type.
    - It warns when an MCP server has no approved tools, and notes that the Web Browser may start a browser pod.
    - The PUT is built from a fresh read of the agent's permissions. Before, a failed or unfinished load sent an empty set and revoked every grant (pre-existing).
    - APIs no longer offers resources the agent already has (pre-existing: the server stores 'rest', the dialog compared 'api').
    - `useApi` gains opt-in `resetOnPathChange` (no stale rows after a category switch) and `errorStatus`.
  - **New `GET /api/v1/agents/{agentID}/tools`** (`control-plane/internal/httpapi/agent_tools_view.go`, squad owner only, like `/permissions`). It returns:
    - each of the 28 built-ins with its platform flag, whether this agent can use it, and why not (disabled by platform, needs a browser grant, needs a web grant, leader-only, gateway not configured);
    - the grant-derived tools (`rest_call`, `mcp_list`/`mcp_call`, `ssh_exec`).
    - No policy bodies or secrets. New fact for owners: the per-built-in platform enabled flag (was admin-only).
  - **Agent page:** a "Tools" section (`web/src/components/AgentToolsSection.tsx`) under Granted resources. It hides on 404, for chart/image skew.
  - Docs: `docs/api-design.md`.
- **Commands / result:**
  - Web:
    - `npx tsc --noEmit` passes;
    - full `npx vitest run` passes: 128 files, 1813 tests;
    - `npm run build` passes.
  - Control plane:
    - `go build`, `go vet` and `go test ./internal/httpapi/...` pass on the memory store;
    - the 8 new `TestAgentToolsView*` tests cover 401/403/404/200, an admin who is not the owner, cross-tenant access, the browser and web gates, leader gates and missing resources.
  - Workflow: mapper, implementer, correctness and security reviews (8 findings: 7 fixed, 1 informational).
- **Next:**
  - Sherlock to review, merge and deploy web and control-plane.
  - Ross can then grant the Web Browser from the agent page.
  - Follow-up for Sherlock's decision: a plain-MCP grant without `tools_allow` gives `mcp_list` no tools, because the runtime reads only the grant's allowlist while the gateway falls back to the ceiling. Fixing that changes the runtime surface; the section notes it for now.

## 2026-12-13 08:59 ACDT — S-384 follow-up: revoke from a fresh read; grant dialog offers only active resources (Claude Code)

- **Objective:** Sherlock's two non-blocking findings on #443, plus what the adversarial review of this fix found.
- **Files changed** (`web/src/lib/agentGrantSet.ts` new, `grantCategories.ts`, agent page):
  - **Revoke, grant and edit all read the agent's grants fresh before the PUT that replaces the whole set**, and write nothing if that read fails.
    - Revoke drops only the revoked grant and keeps every other grant with its constraints. A grant added since the page loaded survives.
    - A grant the fresh read shows the agent already holds is refused ("use Edit"). Before, re-adding it replaced its stored constraints with none, widening it to the full ceiling.
    - Editing a grant that was revoked meanwhile is refused instead of reported as success.
    - Grants are matched by canonical type and id (api counts as rest).
  - **Revoke UI:** failures show "Revoke failed: …"; Grant access, Edit and Revoke are disabled while a revoke runs; the error clears when the list changes.
  - **Every grant category** (Skills, APIs, Git repos, Knowledge bases, Project workspaces) offers only active resources, like Tools. Editing a grant on a since-deprecated resource still works and is labelled "(deprecated)".
- **Commands / result:** web `npx tsc --noEmit` passes; full `npx vitest run` passes (129 files, 1837 tests); `npm run build` passes, run on a copy because this worktree's node_modules is a symlink. ESLint is left to CI.
- **Remaining window:** two tabs writing at once can still race between the read and the PUT. Closing that needs a version check (If-Match) on PUT /permissions in the CP; not in this change.
- **Next:** CI, then Sherlock's review.

## 2026-12-13 12:35 ACDT — S-386: policy secret strip is schema-aware; per_tool confirmation no longer fails open (Claude Code)

- **Objective:** HIGH (Sherlock). `safeConfigJSON` stripped any key containing token/credential/secret/... at any depth, so `per_tool` rules keyed by tool names such as `rotate_token`, `get_credentials` or `refresh_api_key` never reached the TG-8 confirmation gate or the MCP driver. Those calls ran with no owner approval. The same class of bug caused SSH `host_groups` named like `token_svc` to be denied as unknown, and dropped MCP schema parameters named `token`. Found while designing S-387.
- **Files changed:**
  - `control-plane/internal/httpapi/egress.go`: one shape-aware stripper.
    - **Name maps are exempt by position and resource type**, never by key text. These are mcp ceiling and constraints `per_tool`, the ssh ceiling `host_groups`, and the JSON Schema name maps inside the mcp `tools_snapshot` (found by schema grammar).
    - **Names must fit a grammar** (tool and parameter names `^[A-Za-z0-9_.-]{1,128}$`; host groups as validate.go).
    - **Each name map accepts only its entry kinds.**
    - **An entry under a secret-looking name is sealed.** Secret keys are dropped, booleans and null pass, and other scalars become `"[redacted]"`. The gate and the mcp driver then fail closed.
    - Everything else (endpoint_config, untyped and legacy `api` resources, unexpected shapes) keeps the full strip.
    - Key matching now also ignores `-` and `_`, so `x-api-key` is stripped.
  - `server.go`: the runtime's resource constraints use the same helper.
  - **Tests:**
    - CP `egress_strip_test.go`: the five tool names survive in `/internal/v1/policy` and `/agents/me/resources`; secrets are stripped at every position; name grammar; sealing; ssh constraints keep the full strip; a contract fixture.
    - tool-gateway: the confirmation gate fires for `rotate_token` given the CP's emitted bytes; the mcp driver denies on a redacted rule.
  - **Docs:** `docs/tool-gateway.md` §5.1/§10, `docs/security-threat-model.md` T2, `docs/implementation-status.md`.
- **Commands / result:**
  - control-plane: `go build`, `go vet` and `go test ./...` pass.
  - tool-gateway: `go build`, `go vet` and `go test ./...` pass.
  - Putting the old strip back on the ceiling fails the new tests.
  - Workflow: map, implement, leak and enforcement reviews (9 findings: 8 fixed, 1 rejected as not a regression: case-variant `Per_Tool` keys, which the old strip also dropped).
- **Next:** CI, then Sherlock's review. Deploy: control-plane (the tool-gateway change is tests only).

## 2026-12-13 13:05 ACDT — S-390 PR A: per-agent built-in tool grants (control plane) (Claude Code)

- **Objective:** Ross wants built-in tools grantable and revocable per agent, grouped by type, with basic defaults for new agents. His decisions: 9 groups, per-group grants with per-tool toggles, new agents get everything except Web and Shell, existing agents get everything. Sherlock's architecture calls are in card S-390 (b54f573c). This PR is the control plane; the web (PR B) and runtime (PR C) follow.
- **Files changed:**
  - `domain/builtin_grants.go`: the group constant. browser is in no group. Membership is documented as privilege-bearing.
  - Migration 0076:
    - `agent_builtin_grants`, one row per tool;
    - backfill: all tools for existing agents, but web_fetch only where the agent still holds system-web (or platform web_fetch is off), so owners' revocations survive;
    - system-web derived from web_fetch;
    - `agent_system_web_parked` keeps an owner's system-web constraints across a revoke and re-grant;
    - the 0071 trigger is replaced by a skew-shim trigger that inserts new-agent defaults for agents created by an old image (a later migration removes it).
  - Postgres and memory store: compare-and-set on the ETag; `lockAgentTx` is `FOR NO KEY UPDATE`; system-web is re-derived in both directions inside `SetAgentPermissions`.
  - `GET/PUT /api/v1/agents/{id}/builtin-grants`: squad owner only; PUT needs If-Match (428/412); 400 for unknown names and for browser; audit on change; the ETag is also in the body.
  - `GET /agents/me/tools`: enabled = platform AND granted, with a per-agent body, ETag and `Cache-Control: private`.
  - `web_search` proxy: 403 `tool_not_granted`.
  - The policy snapshot leaves system-web out while platform web_fetch is off (`platformGrantGate`).
  - Owner tools view: adds `group`, `granted`, `reason_kind` and the reason `not_granted`; old reasons kept.
  - Grant requests for system-web are refused.
  - Docs: ADR-0023, ADR-0012 pointer, api-design (phase 2 TODO), data-model, tool-gateway §6.1, implementation-status, README.
- **Commands / result:** gofmt, `go build`, `go vet` and `go test ./...` pass, including the Postgres tests against a throwaway pgvector:pg16 container (backfill run twice, lock and FK inserts, trigger). Workflow: map, implement, security and correctness reviews (7 findings, all fixed).
- **Next:**
  - CI, then Sherlock's review. Rebase after #445, since both change egress.go.
  - Then PR B (web: grouped grants, partial state, Other bucket, the proxy forwarding If-Match) and PR C (runtime: spawn_subagent honours the CP flag).
  - Deploy: control-plane; migration 0076 locks `agents` briefly.

- **13:30 ACDT, Sherlock's #446 conditions:** `POST /tools/web_fetch` now checks the `web_fetch` grant on both paths: 403 `tool_not_granted`, after the platform flag. On the direct path that endpoint is the agent's only route to the internet. The new test `TestWebFetchNotGrantedReturns403` covers it, and the existing web_fetch tests grant the tool first. ADR-0023 and api-design are updated. Card S-392 tracks the migration that drops the skew-shim trigger. Full CP tests pass with Postgres.

## 2026-12-13 14:05 ACDT — S-390 PR B: grouped built-in tool grants on the agent page (Claude Code)

- **Objective:** the web half of Ross's request. Built-in tools are granted and revoked per agent and grouped by type, and "Not available to this agent" gets a way to make a tool available. Stacked on PR A (#446).
- **Files changed** (web):
  - **Agent page > Settings: "Built-in tools" section** (`BuiltinGrantsSection.tsx`). One row per group from `GET /builtin-grants`:
    - a Granted, Partial n/m or Not granted badge, plus Grant all and Revoke all;
    - expandable per-tool switches with descriptions; tools off platform-wide are labelled "Disabled by a platform admin" and stay grantable;
    - an Other bucket for granted tools in no group;
    - hidden on 404 (an older CP).
  - **Writes** (`builtinGrants.ts`, `useBuiltinGrants.ts`):
    - set operations sent as a PUT with If-Match, the ETag taken from the response body;
    - on 412, one re-read, re-apply and PUT;
    - errors shown inline;
    - a single write at a time, never overlapping resource-grant writes;
    - reads that start during a write are deferred.
  - **"Not available to this agent":** a Grant button for `not_granted` tools that are in a group. No button for browser or platform-disabled tools.
  - **Grant access dialog:** system-web is hidden when the CP supports built-in grants. A hint points to Web Permissions.
  - **Granted resources:** grouped under type headings. The system-web row says "Manage under Built-in tools → Web Permissions".
  - **Proxy:** forwards `If-Match`.
  - **Accessibility:** focus kept after writes, live announcements, expander `aria-controls`, and a header that wraps at phone widths.
- **Commands / result:** `npx tsc --noEmit` passes; `npx vitest run --coverage` passes (131 files, 1891 tests, coverage gate met); `npm run build` passes. Narrow layout checked in headless Chromium at 360/390/768 px. Workflow: implement, correctness and UX/accessibility reviews (8 findings, all fixed).
- **Next:** CI, then Sherlock merges #446 and this PR together and deploys control-plane plus web (the web roll also carries #444, never rolled). Then PR C (runtime: spawn_subagent).

- **14:40 ACDT, Sherlock's #447 nit:** the Other bucket is read-only. The CP keeps stored names it does not know, so "Revoke all" there was a silent no-op. The row now says changes here cannot revoke them, and the test checks those names survive a write elsewhere. tsc, the full vitest run and the build pass.
## 2026-12-13 13:09 ACDT — S-390 PR C: runtime wires spawn_subagent only behind the per-agent grant (Claude Code)

- **Card:** S-390. Branch `claude/s390-runtime-subagents`.
- **What:**
  - The agent runtime wires `spawn_subagent` only when `SKQUAD_SUBAGENT_ENABLED` is on AND the wake's `GET /agents/me/tools` lists it `enabled: true`. With #446 that means platform flag AND the agent's Subagents grant.
  - It fails closed when there is no response, the tool is missing, the value is not a real boolean, or duplicate entries conflict.
  - Applies to the chat and task paths. Subagents never held the tool, and still don't.
  - A loaded plugin that claims the reserved name `spawn_subagent` is dropped at composition.
- **Behaviour changes:**
  - `SKQUAD_BUILTIN_TOOLS_ENABLED=false` now also removes subagents, because with no fetch there is no grant to read. This matches ADR-0012 §4 ("disables the whole feature"). The chart README and values comment say so.
  - On a pre-#446 control plane, the platform `spawn_subagent` flag now actually takes the tool away.
- **Deploy order:** none required. An older control plane lists the tool as enabled by default, so behaviour is unchanged until #446 lands.
- **Also:** the env var was misnamed `SKQUAD_SUBAGENTS_ENABLED` in two CP comments and the admin tooltip. It is now `SKQUAD_SUBAGENT_ENABLED`, and the tooltip mentions the per-agent grant. The applied migration 0042 is untouched.
- **Checks:**
  - agent-runtime: 782 unittest tests OK, coverage 90%.
  - helm lint passes; Go build passes.
  - web: tsc passes, component tests pass (451).
  - Removing the grant gate fails 10 new tests; emptying the reserved-name set fails 4.
  - Workflow: implement, review (3 findings: 2 fixed here, 1 out of scope then folded in by hand).
- **Next:** CI, then Sherlock's review. Deploy: agent-runtime image (plus api-server and web for the comment and tooltip text).

## 2026-12-13 20:32 ACDT — S-375 follow-up: secret probe accepts mounted-file path values (Claude Code)

- **Objective:** clear the one FAIL from the S-375 drill on 0.1.495 (65 PASS in bypass_suite). secret_probe flagged `SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH` in agent-runtime pods. Its value is the mount path of the virtual key (`/var/run/skquad/credentials/llm-gateway`, set by the operator at agent_controller.go:414), not the key.
- **Change:** a secret-like name may hold an inline value only when the name ends in `_PATH`/`_FILE`/`_DIR` AND the value is a plain absolute path (no `..`) inside one of the same container's volumeMounts. The same rule applies to pod containers, init containers and the per-agent browser Deployment template check. Everything else is unchanged.
- **Files:** scripts/security-drills/secret_probe.sh, new scripts/security-drills/tests/secret_probe_test.sh (stub kubectl, 14 cases), ci.yml (Scripts job runs it), docs/operator-runbook.md.
- **Result:** 14/14 pass. Mutations caught: dropping the name-suffix rule fails 1 test; a bare prefix match without the "/" boundary fails 1.
- **Next:** CI, Sherlock's review; Groot re-runs secret_probe on the k3s test cluster after merge.
- **Review follow-up (Sherlock approved #450 with 3 findings):**
  - Only mounts backed by a Secret volume (plain or projected with a secret source) count; workspace PVC, emptyDir and ConfigMap mounts don't.
  - The tests assert the recorded FAIL detail, not just the exit code, and reject malformed fixtures (a bash `${3:-…}` default with `}` in JSON had silently emptied a fixture).
  - 21/21 pass. Removing the Secret-volume filter fails 5.
  - Finding 1 (the operator sets the env var even when it doesn't create the mount) becomes a separate card. The CI job name is left as is, because required checks match on job names.

## 2026-12-13 20:45 ACDT — S-361: auth mode fails closed; dev auth is explicit, local-only by default, never for agents (Claude Code)

- **Objective:** Phase 0 item 0.4. The chart default `authMode: dev` made every unauthenticated caller a platform admin, agents included.
- **Chart:**
  - `apiServer.authMode` has no default; the render fails unless it is `oidc` or `dev`.
  - `dev` also needs `apiServer.devAuth.acknowledgeInsecure: true`.
  - `apiServer.devAuth.allowRemote` sets `SKQUAD_DEV_AUTH_ALLOW_REMOTE`, in dev mode only.
  - The chart still always sets `SKQUAD_AUTH_MODE`, so an old image with the new chart is fine. The k3s test cluster sets oidc explicitly and renders unchanged.
- **Control plane:**
  - `SKQUAD_AUTH_MODE` has no default; unset or invalid means the process refuses to start.
  - Dev auth serves only loopback peers unless allow-remote is on (forwarding headers are never read).
  - Requests carrying `X-Skquad-Agent-ID`, or a bearer whose hash belongs to an agent, get 401 `agent_credentials_not_accepted` whatever the flag says. A lookup error gives 503.
  - Break-glass stays first. `embed-backfill` uses `LoadWithoutAuth` so the upgrade Job doesn't crash.
- **Known gap (documented):** with allowRemote, a pod that sends no credentials still gets the dev admin until the api-server ingress NetworkPolicy lands (ADR-0021 N+1). Dev mode is acknowledged insecure.
- **Checks:**
  - control-plane: go vet; go test ./... with Postgres; coverage 76.96% (floor 62).
  - 11 Go mutations caught, plus the bearer-hash mutations.
  - helm lint plus all template checks, including the new check_auth_mode_template.sh (18 assertions).
  - Integration smoke tests pass.
  - Workflow: implement, adversarial review (2 findings, both fixed), fix.
- **Next:** CI, Sherlock's review. Deploy: api-server; no k3s values change needed. Follow-ups:
  - the runtime's sessions_history calls a human route with agent credentials (401 under both modes; needs an agent-scoped endpoint);
  - an optional render check that oidc issuer and audience are set.

## 2026-12-13 20:45 ACDT — S-364 step 3: fence canary on by default (Claude Code)

- **Objective:** finish S-364. The fence canary has run on the k3s test cluster since 2026-12-12 07:34 (k3s 9c501b4) with both targets blocked and 0 boundary_unconfirmed. Make it the chart default.
- **Change:**
  - `toolGateway.fenceCanary.enabled` defaults to true.
  - New helper `skquad.fenceCanaryActive` (enabled AND no `boundaryCanary` AND `boundaryVerifier == probe`) gates both the canary objects and the gateway's two-target env.
  - An explicit `boundaryCanary` now wins, instead of failing the render as in #420, so existing values files still upgrade. No canary pods render in that case, so nothing looks active while unused.
  - static and none verifiers render exactly as before.
- **Docs:** kind and minikube installs must set `toolGateway.clusterCIDRs` (kind: pod 10.244.0.0/16, service 10.96.0.0/16), or the gateway stays NotReady. Also added the CNI caveat on what the canary proves, and a note that installs on a gateway image older than #420 must bump the image or turn the canary off.
- **Checks:**
  - helm lint; check_fence_canary_template.sh (15 assertions, EXTRA_VALUES mode gives the real cause); the other template checks; CI renders.
  - Render diffs against HEAD: off, boundaryCanary set, static: identical. k3s-like values: comment lines only.
  - Mutation: the old render condition fails 3 assertions.
- **Next:** CI, Sherlock's review (precedence change). Deploy: chart only; the k3s test cluster gets the same objects.
## 2026-12-13 21:19 ACDT — S-359 ADR-0021 release N-a: authenticated internal listener, metrics port, gateway identity (Claude Code)

- **Objective:** Phase 0 item 0.1, the full fix behind the interim PR-1/1b/1c. Ship release N as two chart steps because of chart/image skew. N-a (this PR) is code plus additive chart objects and changes no behaviour with the old images. N-b (a chart-only follow-up after the N-a images are live) switches over.
- **Control plane:**
  - Three listeners: :8080 is unchanged (legacy /internal/v1 behind the IP guard and shared token, plus /metrics). :8081 is /internal/v1 for internal callers. :9091 is /metrics.
  - Shutdown is concurrent: each listener gets the full 20s drain.
  - :8081 gateway routes accept only projected ServiceAccount tokens:
    - an unverified shape/exp/aud pre-check that can only reject;
    - TokenReview against the install audience;
    - an exact username→role map, with a router-walk test that every route declares a role;
    - separate positive (≤60s, ≤exp) and negative caches;
    - per-token singleflight on a detached context;
    - a global TokenReview rate limit;
    - 503 when TokenReview fails;
    - never the shared token.
  - Drift keeps its bearer.
  - New metric internal_legacy_requests_total{route,outcome} for the soak.
- **Gateway:** optional SKQUAD_CP_INTERNAL_URL + SKQUAD_CP_TOKEN_FILE (both or neither). The token is re-read on each request and the shared token is never sent there. Identity rejections from the CP (401/403/503 with the CP's codes) make the gateway not ready, so a broken cut-over cannot roll out.
- **Chart (additive):**
  - The gateway gets its own ServiceAccount (`default` and other components' accounts are refused) and a projected cp-token volume.
  - New Service <api>-internal.
  - ClusterRole/Binding `<ns>:<api>-tokenreview` (tokenreviews create; collision-free name).
  - Ports and env.
  - The render refuses a kube-apiserver audience.
  - `toolGateway.controlPlaneIdentity.enabled: false` in N-a.
  - New CI check scripts/check_internal_listener_template.sh (17 checks; the default render must be exactly N-a or exactly N-b).
- **Checks:**
  - control-plane: vet; go test ./... with Postgres; coverage 77.38% (floor 62); -race on the new code.
  - tool-gateway: vet; tests; coverage 83.79% (floor 78).
  - helm lint plus all template checks.
  - The N-b patch applies cleanly and renders "phase N-b".
  - Mutations: authenticator 12/12, gateway 3/3, shutdown, config and chart guards all killed.
- **Process:** the first workflow's agents stopped on an account identity-verification error after writing the code, tests and chart. I finished the docs and N-b by hand. Then two adversarial reviews (security, deploy/skew) found 7 issues; 6 were fixed, and the rollback case is documented.
- **Next:** CI, Sherlock's review. Deploy N-a (api-server + tool-gateway images; the chart is safe with the old images). Then the N-b PR. Then Groot adds the soak alerts to prometheus-rules-skquad. N+1 follows once internal_legacy_requests_total stays at 0.

## 2026-12-13 22:09 ACDT — S-359 N-a: transient TokenReview refusals no longer flip gateway readiness (Claude Code)

- **Why:** Sherlock's first-pass review of #453 asked for three changes.
- **Readiness:** `cpclient.ClassifyIdentityRejection` splits identity refusals into two kinds.
  - Config errors keep or make the gateway NotReady, as before: 401 `workload_token_*`, 403 `workload_not_authorized`, 503 `internal_auth_unconfigured`.
  - A transient 503 `internal_auth_unavailable` (TokenReview failed or rate limited) leaves readiness as it was. An accepted pod stays Ready through a short kube-apiserver outage. A new pod stays NotReady until the CP has accepted it once.
  - Calls still fail closed either way.
  - Tests: classification table, a policy-level transient case from both starting states, and a 5-step `/readyz` sequence.
- **Docs:**
  - ADR-0021 records that the gateway's `serviceAccountName` changes from `default` to its own ServiceAccount in N-a.
  - The threat model records the accepted TokenReview validity-oracle consequence of the CP's cluster-scoped `tokenreviews: create`.
  - The ADR and tool-gateway.md readiness text matches the new rule.
- **Checks:** tool-gateway `go vet` and `go test ./...` pass.

## 2026-12-13 22:45 ACDT — S-359 ADR-0021 release N-b: switch internal callers to the authenticated listener (Claude Code)

- **Objective:** the chart-only switch-over after the N-a images (api-server and tool-gateway) are live on the k3s test cluster. Merge only after that.
- **Change:**
  - `toolGateway.controlPlaneIdentity.enabled: true`: the gateway calls `<api>-internal:8081` with its projected token and stops sending the shared token to the CP.
  - `prometheus.io/port` becomes `apiServer.metrics.port` (9091).
  - The drift CronJob defaults to the internal Service URL, and its egress moves to 8081.
- **Rollback:**
  - The gateway alone: `controlPlaneIdentity.enabled: false`. The legacy routes stay until N+1.
  - An api-server image below release N: revert this chart commit.
- **Checks:** check_internal_listener_template.sh reports phase N-b with all checks passing; helm lint passes.
- **Next:** no soak (Ross, 2026-12-13: single-user platform). After deploy, a quick live check: gateway calls succeed on `:8081` and `internal_legacy_requests_total` stops increasing. Then N+1.
## 2026-12-13 23:00 ACDT — S-359: fix a test race on the throttled TokenReview counter (Claude Code)

- **Symptom:** `TestS359NAuthenticatorPerSourceReviewLimit` failed once in CI on #454 (expected 1, got 2).
- **Cause:** it asserts an exact delta on the process-wide `internal_tokenreviews_total{result="throttled"}` counter, and the parallel `TestS359NAuthenticatorGlobalReviewLimit` also increments it.
- **Fix:** the test is no longer parallel. Go runs non-parallel top-level tests while every parallel test is paused, so nothing else can increment the counter between the two reads.
- **Checks:** the S-359 tests pass 200 runs with `-race`. The race did not reproduce locally: the window is microseconds.

## 2026-12-13 23:20 ACDT — S-396 UI v3: design foundations and component kit (Claude Code)

- **Objective:** first slice of the UI v3 redesign Ross asked for: one look for both themes, less rounding, consistent controls.
- **Files changed:**
  - `web/src/app/globals.css`: new token palettes (dark from skquad.ai, light black and white), new `--primary`, `--selected`, `--focus`, `--field`, `--rail-bg`, `--toggle-on`, `--accent-text`, `--chevron` tokens. Radius scale 2/4/6/8 replaces every hard-coded radius, and `--radius-pill` is gone. Buttons 32 px (28 px small). Base `:where()` styles for every text control. Selects draw one chevron. Segmented control, slide switch and tabs have neutral selected states. The active menu item has an orange marker. Danger buttons are outlined except in dialogs.
  - `web/src/app/layout.tsx` plus `web/src/app/fonts/`: Geist and Geist Mono through `next/font/local` (vendored, OFL).
  - `web/src/app/dashboard/ModeToggle.test.tsx`: the selected label colour follows the neutral knob.
  - `docs/web-app-ux.md`: theme section rewritten.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (131 files, 1891 tests pass). Ran the local `next dev` against the k3s test cluster API and screenshotted dashboard, agent, costs, settings and audit in both themes.
- **Result:** both themes match the Foundations board of the design canvas. Page layouts are unchanged; they come in S-397 to S-403.
- **Next:** S-397 (menu, Agents directory, Squads cards).

## 2026-12-13 23:25 ACDT — S-359 ADR-0021 release N+1: legacy internal routes, IP guard and gateway->CP shared token removed; api-server ingress policy (Claude Code)

- **Objective:** finish ADR-0021. Merge only after N-b is live and a quick live check passes (no soak: Ross, 2026-12-13).
- **Control plane:**
  - `:8080` serves only `/healthz` and `/api/v1`. Every `/internal/v1` route and `/metrics` gets the router's 404 there; they live only on `:8081` and `:9091`.
  - Removed: the source-IP guard, the inbound `X-Skquad-Internal-Token` check, and their metrics.
  - The CP still sends the shared token to the gateway's MCP enumerate endpoint (TG-5).
- **Tool gateway:**
  - Legacy mode is gone. `SKQUAD_CP_INTERNAL_URL` and `SKQUAD_CP_TOKEN_FILE` are required.
  - The CP transport always strips the shared-token header.
  - Transient TokenReview refusals still leave readiness unchanged (3062e07 kept).
- **Chart:**
  - `controlPlaneIdentity.enabled` and `controlPlaneUrl` are removed; leftovers are ignored.
  - Gateway egress to the api-server is on the internal port only.
  - New `api-server-networkpolicy.yaml`: `http` (8080) open to all, `internal` only from the gateway and drift pods (plus `extraInternalFrom`), `metrics` only from `apiServer.metrics.allowedNamespaces` (default `monitoring`).
  - The check script verifies the peers select the pods that are actually rendered.
- **Skew:** the chart works with N-a/N-b images (8080 stays open). An N+1 image runs with the N-b chart. Images older than release N are not supported.
- **Drills:**
  - The bypass suite expects the router's 404 on 8080 and 401 on 8081 without a valid token.
  - New non-peer probe (e) checks the ingress policy from a position without its own egress policy.
  - The drift cross-check now probes through a port-forward.
  - The revocation drill checks both listeners.
- **Docs:**
  - ADR-0021 status and N+1 notes; the no-soak decision recorded.
  - Threat model T14 is mitigated, with residual risks listed.
  - tool-gateway.md, chart and CP READMEs, installation, runbook, implementation-status.
  - The S-361 docs no longer claim this policy closes the dev `allowRemote` gap: 8080 stays open.
- **Process:** a workflow did the implementation, two adversarial reviewers found 5 findings, and a fixer fixed all 5, mutation-tested.
- **Checks (after the restack onto main bdad040):** CP and gateway `go test` pass (coverage 77.3% / 83.8%), helm lint and all four chart check scripts pass, `bash -n` on the drills passes, and secret_probe_test passes.
- **Gate met:** N-b (#454, bdad040) is live. Sherlock's quick check: gateway Ready with workload identity; `internal_workload_auth_decisions_total{decision="allowed"}` climbing with no refusals; `internal_legacy_requests_total` flat; Prometheus scrapes 9091.
- **Next:** review, merge, and deploy the api-server and tool-gateway images (the chart is safe with the 0.1.499 images, whose gateway already runs in identity mode and calls only `:8081`; the new images are what remove the legacy routes, the IP guard and the shared-token check). Then rerun the bypass suite.

## 2026-12-14 00:30 ACDT — S-397 UI v3: flat menu, Agents directory, Squads cards (Claude Code)

- **Objective:** Ross's menu and directory asks. Squads and Agents have no child items. A new Agents screen shows the dashboard's agent cards grouped by squad. The Squads page becomes cards (name, owner, agent count, mission, team mark). Cards are 348 px wide and flow.
- **Files changed:**
  - `web/src/components/AppShell.tsx`: flat menu; the expandable groups and their `/dashboard` and `/users` fetches are gone.
  - `web/src/lib/menu.ts`: `navItemActive`: agent pages highlight Agents, every other squad route highlights Squads.
  - `web/src/lib/directory.ts`, new: buckets, initials, month-to-date cost, 14-day activity, directory grouping and filtering, squad summary.
  - `web/src/components/AgentTiles.tsx`: the shared agent card redesigned (initials, name and role on one line, status, current task, model, month-to-date cost, activity sparkline).
  - `web/src/app/agents/page.tsx`, new: the Agents directory.
  - `web/src/app/squads/page.tsx`: squad cards.
  - `web/src/app/dashboard/page.tsx`: cards get month-to-date cost and activity.
  - `web/src/components/icons.tsx`: `IconSquadTeam`.
  - `globals.css`: card grid, card styles, `.sr-only`; nav-group CSS removed.
  - Docs: `docs/web-app-ux.md`, `docs/implementation-status.md`.
  - Tests: `lib/directory.test.ts` and `app/agents/page.jsdom.test.tsx` are new; the menu, AppShell, AgentTiles, dashboard and Squads tests are updated.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (133 files, 1904 tests pass). Local `next dev` against the k3s test cluster API, screenshots of Agents, Squads and dashboard in dark and light at 1440 px and 1024 px.
- **Result:** with live data, 12 agents in 6 squads render grouped, the filters count correctly, and cards flow 3 per row at 1440 px and 2 at 1024 px. Stacked on S-396 (PR #456).
- **Next:** S-398 (agent page).

## 2026-12-14 01:30 ACDT — S-398 UI v3 agent page, part 1: header, tabs, composer (Claude Code)

- **Objective:** Ross's agent-page asks:
  - the chat uses most of the screen
  - no metric cards or MTD spend
  - a new browser indicator
  - context as a thin bar against the model's window
  - a better thinking control and model name
  - tabs Chat, Routines, Workspace, Memory, Settings, with the message queue inside Settings
  - no raw agent id
- **Files changed:**
  - `web/src/app/squads/[id]/agents/[agentId]/page.tsx`:
    - `AgentHeader` (initials, name, status, "role · squad", Browser pill, "Working on / Stalled on T-n" link) replaces the title row and the metric tiles.
    - The per-agent metering fetches are dropped.
    - Tabs are reordered, and Scheduled is renamed Routines.
    - The message queue is a Settings collapsible.
    - The composer is one box: a 2 px context bar, the textarea, then a toolbar with attach, model name, thinking segmented control, "16.4k / 262k" and Send.
    - The model name never falls back to a raw id. Admins resolve ungranted models via `GET /ai-models/{id}`.
  - `web/src/lib/agentView.ts`, new, with tests.
  - `components/AgentScheduledJobsPanel.tsx`: user text says Routines.
  - `globals.css`: the S-178 agent block is replaced. The chat thread is no longer boxed and centres at 960 px.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (134 files, 1913 tests). Local `next dev` against the k3s test cluster as admin: Sherlock's page in dark and light at 1440 px and 1024 px.
- **Result:** the header is one line plus a subline, and the chat gets the rest of the viewport. The composer shows the real model (halogen-qwen3.8-flash-next) and 16.4k of 262k context.
- **Next:** S-398 part 2 (sub-agent split view with a drag handle, persistent Details), part 3 (sectioned Settings).

## 2026-12-14 00:40 ACDT — S-408: docs drift refresh and a docs freshness check (Claude Code)

- **Objective:** remediation plan Phase 1 item 1.9. The docs match the code on main, and a check keeps implementation-status fresh.
- **How:**
  - A workflow ran five drift finders (implementation-status, ARCHITECTURE, READMEs, ADRs and index, other docs) and verified each finding against the code: 120 confirmed, 4 dropped.
  - An implementer applied the fixes. Two reviewers (accuracy, CI check) found 9 more issues, all fixed.
  - Files touched by the open UI v3 PRs (#459 to #463) were left alone: docs/web-app-ux.md, docs/api-design.md, the layered-prompt plan, web/src, control-plane Go.
- **Docs:**
  - implementation-status: every row, plus a "Last reviewed" line.
  - ARCHITECTURE: a central LLM gateway, not LiteLLM in each pod. Current components: tool gateway, fence canary, embedder, per-agent browser pods, terminal service, k8s-mcp.
  - README: 28 built-in tools in nine groups (27 grantable; browser goes through its resource grant), components and quick start.
  - Component READMEs, data and domain model, the operator and LLM-gateway docs, the threat model, and ADR status lines.
  - docs/adr/README.md is now an index that tells the two 0013 and two 0018 ADRs apart without renumbering.
- **CI:** `scripts/check_docs_freshness.sh` with 35 tests in `scripts/tests/check_docs_freshness_test.sh`.
  - On PRs it checks the format and only warns when stale.
  - `.github/workflows/docs-freshness.yml` enforces a 45-day limit weekly and on dispatch, so an unrelated PR never fails because of it.
- **Next:** CI and Sherlock's review. Then S-409, the codename scrub, on top.
D
## 2026-12-14 02:10 ACDT — S-398 UI v3 agent page, part 2: sub-agent split view (Claude Code)

- **Objective:** the sub-agent thread stays on the right, a drag handle resizes it against the main thread, and Details stays available after the task is done.
- **Files changed:**
  - `web/src/components/SplitHandle.tsx`, new: a vertical separator. Pointer drag with capture; Left/Right ±24 px; Home/End jump to the limits.
  - `web/src/lib/agentView.ts`: `clampSideWidth` (panel ≥ 320 px, chat ≥ 380 px) and `storedSideWidth`.
  - Agent page:
    - The chat layout is chat | handle | panel, with `--side-width` remembered in localStorage.
    - The task started and done markers carry a Details button that opens the retained snapshot, live or finished.
    - The delegated chip no longer shows a short id for tasks off the board.
  - `globals.css`: three-column grid, handle and grip, marker action; the handle hides at 980 px and below, where the panel is an overlay.
  - Tests: `SplitHandle.jsdom.test.tsx` and width helper tests are new; an agent page test covers Details on a done task opening the panel beside the handle.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (135 files, 1920 tests). Local `next dev` against the k3s test cluster: on Groot's page, Details on "T-7 done" opens the thread. A 200 px drag gave a 689 px panel, which was stored.
- **Next:** S-398 part 3 (sectioned Settings with one save bar).

## 2026-12-14 03:05 ACDT — S-398 UI v3 agent page, part 3: sectioned Settings (Claude Code)

- **Objective:** agent Settings with aligned controls, less clutter and clearly separated sections. No raw ids anywhere on the tab.
- **Files changed:**
  - Agent page, `AgentConfigPane`:
    - A section index on the left (General, Model, Workspace, Agent prompt, Tools and access, Messages and activity, Danger zone) with anchor links.
    - Framed sections with a title and one-line hint. General uses 2- and 3-column grids; Self-approve is a labelled row.
    - Durable workspace storage is a switch row with segmented size presets.
    - One save bar ("Unsaved changes" / "All changes saved"). It pins to the bottom of the view only while there is something to save.
    - The model picker names an ungranted bound model by its name (admin lookup or the agent's model), not its id.
  - `components/PromptRevisionsPanel.tsx`: drops the hash snippet and the raw user id, shows "Saved 3 days ago by Ross"; Restore is a secondary button.
  - Control plane: `GET /prompt/revisions` adds `saved_by_display`, resolved server-side like `actor_display` (`httpapi/actor_names.go`, `domain.PromptRevision`). The field is additive, so the old web and new CP mix in either order.
  - `globals.css`: `.settings-*`, switch, field errors, danger zone on status tokens; anchors and the index sit below the sticky top bar.
  - Tests: section index and anchors, the storage switch and save state, the stale model binding never showing an id, the revisions panel (new), and the CP revision test asserting `saved_by_display`.
- **Commands:** `go build ./...`; `go test ./internal/httpapi -run TestPromptRevisions`; `npx tsc --noEmit`; `npx vitest run` (136 files, 1925 tests). Local `next dev` against the k3s test cluster as admin: Sherlock's Settings in dark and light, anchor jumps, the dirty save bar.
- **Result:** Settings reads as seven labelled sections; the GUIDs (model binding, revision saver, hash) are gone.
- **Next:** S-399 dashboard.

## 2026-12-14 04:20 ACDT — S-399 UI v3 dashboard and cost data (Claude Code)

- **Objective:** dashboard metric cards (Users, Squads, Agents, Cost with a date range), every agent in Daily usage, squad agent counts, no Resources section, muted dark chart colours.
- **Root cause of "5 of 12 agents":** `/dashboard/usage` and `/costs/summary` built series only from metering rows, so anything with no usage in the window had no series.
- **Files changed:**
  - Control plane:
    - `internal/httpapi/usage_scope.go`, new: `loadUsageScope` lists the squads, agents, models and providers in the caller's scope and seeds a zero-filled series for each. It also holds the Cost range parsing (`?from=&to=`; both absent = this month; at most 366 days).
    - `dashboard.go`: seeds squads and agents. `range` holds the cost over the range, from one metering query that covers both the window and the range.
    - `budgets.go`: `/costs/summary` also seeds models and providers.
  - Web:
    - `lib/usage.ts`: the chart model takes colours from `--series-1..8` tokens. The legend carries totals; series with no usage are listed as idle; past 8 series the smallest fold into "Other", whose tooltip names each.
    - `components/BarChart.tsx`: renders the above, with a surface hairline between segments.
    - `MetricTile`: action and children slots.
    - `lib/dashboard.ts`: range presets and formatting; `resourceChip` removed.
    - `app/dashboard/page.tsx`: the new cards and the Cost range. Agent counts appear on squad headings; Resources is removed. Against an older control plane, "This month" falls back to the month-to-date figure.
    - `globals.css`: validated palette for light, and for dark at 80% chroma on our dark surface. Every check of the dataviz palette validator passes, and both themes are covered.
  - Docs: `api-design.md` (both usage endpoints, the seeding rule, the range); `web-app-ux.md` (dashboard).
- **Commands:**
  - `go build ./...`; `go vet`; `go test ./internal/httpapi` (new tests: idle squads and agents listed, cost range default, custom and invalid ranges, idle models and providers for admins, bound-model scope for members).
  - `npx tsc --noEmit`; `npx vitest run` (136 files, 1933 tests).
  - Local `next dev` against the k3s test cluster in dark and light. That cluster still runs the old control plane: the cards, colours and fallback are visible; the agent seeding takes effect once deployed.
- **Next:** S-400 cost management.

## 2026-12-14 06:10 ACDT — S-400 UI v3 cost management (Claude Code)

- **Objective:** Cost management lists every series, shows resource usage by agent with full names, has one Save on the Budget tab, and shows money to 2 decimals.
- **Files changed:**
  - Control plane:
    - `GET /metering/resources?include=agents` adds per-agent usage (`agents`: resource, agent and squad with names, calls, cost).
    - `SumMeteringByResourceAgent` in the store interface, Postgres and memory.
    - `domain.ResourceAgentUsage`.
  - Web:
    - **Daily cost chart:**
      - `BarChart legend="side"` lists every series beside the chart, largest first, with idle series dashed.
      - `ChartModel.all` holds each series' drawn colour.
      - Axis labels no longer clip.
    - **Resource usage:**
      - `components/ResourceHeatmap.tsx` (new): an accessible table on a one-hue sequential scale with counts in the cells.
      - `lib/resourceMetering.ts`: parse the split, build the heatmap and ranking, full type names.
      - A ranked table gives calls, agents, billing and cost. A deleted resource's billing shows "—".
    - **Budget tab:**
      - `components/AdminBudgetPanel.tsx` is rewritten with `$` inputs, a user table with spend bars, and one save bar.
      - `planBudgetSave` validates every field. It writes the platform limits first and stops if that write fails; failed user rows keep their typed value.
    - **2 decimals:** the cost page, the budget bar, provider tiles, and the dashboard squad cost and chart axis.
    - **Tables:** the new tables use the app's `data-table`.
  - Docs:
    - `api-design.md`: both resource metering endpoints, previously undocumented.
    - `web-app-ux.md`: Cost management.
- **Commands:**
  - `go build ./...`, `go vet`, and `go test ./internal/httpapi ./internal/storage`. The new memory and Postgres tests share one check; the Postgres one also ran against a local pgvector/pg16 container.
  - `npx tsc --noEmit` and `npx vitest run` (137 files, 1949 tests); `app/costs/page.jsdom.test.tsx` is new.
- **Local check:** `next dev` against the k3s test cluster in dark and light. That cluster's CP predates `include=agents`, so for the screenshot only, the per-agent split was synthesised in Playwright from the real rows.
- **Next:** S-401 Settings AI models and providers, Resources as one page.

## 2026-12-14 01:11 ACDT — S-409: scrub internal codenames and lab details; internal-names CI gate (Claude Code)

- **Objective:** remediation plan Phase 1 item 1.10. The public repo no longer names internal agent tooling, internal agents, the task board, homelab hosts, machines or IPs. WORKLOG.md stays as it is (Ross, 2026-12-14).
- **How:**
  - A workflow ran three inventory sweeps (terms, hosts and IPs, people and process) and classified every hit: 451 scrub, 62 functional, 113 false positive, 125 in WORKLOG, 15 deferred.
  - It scrubbed the hits and added the gate. Two reviewers (completeness, no behaviour change) found 9 issues, all fixed.
  - After rebasing onto a3a520b I scrubbed the fixtures the UI v3 PRs had merged since, and removed the temporary allowlist entries.
- **Gate:**
  - `scripts/check_internal_names.sh` runs in the ci.yml Scripts job. It matches whole words (so not `label` or `collab`), skips WORKLOG.md, and reads an allowlist with reasons (`scripts/internal-names-allowlist.txt`).
  - The allowlist holds functional names only: the board env contract of the Sonar gate, applied migrations (whose comments are checksummed), and the gate's assignee value.
  - The test has 26 cases.
- **Behaviour changes, all deliberate:**
  - ci.yml and go-drift-weekly.yml read the board URL and ids from repository variables (`KANBUNNY_URL`, `KANBUNNY_BOARD`, `REFRESH_CARD_ID`). These must be set before merge.
  - The security drills no longer default `LAB_IP`, `SQUAD_NS` or `KUBECONFIG`, so admin runs and the drill CronJob must set them.
  - Some log and step-name text changed.
  - A committed drill result has the lab IP redacted.
- **Checks:**
  - web: vitest 1949 passed, tsc clean.
  - Go (control-plane, tool-gateway, terminal-service, shared): vet and test pass, and the touched files are gofmt clean.
  - agent-runtime pytest: 780 passed.
  - tests/scripts: 90 passed.
  - browser-service: 103 passed.
  - helm lint and all chart checks pass; drill `bash -n` passes; secret_probe 21/21; gate test 26/26; the gate on the tree passes.
- **Next:** set the repo variables, then review and merge. Tell Groot about the drill env.

## 2026-12-14 07:30 ACDT — S-401 UI v3 Settings: AI models and Resources (Claude Code)

- **Objective:** Redesign the admin AI models tab (landscape, provider health, one model table per provider) and make Resources one sectioned page.
- **Files changed:**
  - Control plane:
    - `GET /ai-models?include=usage` adds `used_by` (agents bound as primary or fallback) per model; the plain list is unchanged.
    - Test: `TestAIModelListIncludesUsage`.
  - Web, AI models tab:
    - `components/ModelLandscape.tsx` (new): log-log scatter of context window against output price. Dot area is the number of agents bound and colour is the provider (categorical slots in provider order).
      - Free models sit on a band.
      - Models at the same point are set side by side.
      - Labels avoid collisions; the rest show in the hover or focus tooltip.
    - `components/AIModelTables.tsx` (new):
      - provider table with API family, host, model count, health and latency;
      - model table with context bar, input and output per 1M, supports and "Used by".
    - `lib/useProviderHealth.ts` (new): runs the S-180 probe once per active provider; Recheck runs it again.
    - `lib/modelLandscape.ts` (new): formatting, log scales, colours and labels.
    - `app/settings/page.tsx`: the hierarchy list is replaced; members get the read-only provider table.
  - Web, Resources:
    - `app/settings/resources/page.tsx`: one page, a sticky index with counts, a section per type with Add, a table of rows with summaries, and one-line empty states.
    - `lib/resourceSections.ts` (new): the catalog and row summaries.
    - `[resourceType]` now redirects old per-type URLs to the section anchor.
    - The unused category-card CSS is removed.
  - Docs:
    - `api-design.md`: `include=usage`.
    - `web-app-ux.md`: the AI models tab and Resources on one page.
- **Commands:**
  - `go test ./internal/httpapi`.
  - `npx tsc --noEmit` and `npx vitest run` (140 files, 1978 tests). New test files: `lib/modelLandscape.test.ts`, `lib/resourceSections.test.ts`, `app/settings/resources/page.jsdom.test.tsx`. The settings page tests were updated for the new markup.
- **Local check:** `next dev` against the k3s test cluster in dark and light.
  - The cluster's CP predates `include=usage`, so for the screenshot only, Playwright added sample `used_by` lists.
  - Provider health is live from that cluster: Halogen is healthy; CNTR Anthropic API and open-ai report "Auth failed" from the probe with their stored keys.
- **Next:** S-402 audit.

## 2026-12-14 10:40 ACDT — S-401 design pass: match the approved canvas (Claude Code)

- **Objective:** Align #464 with the approved Settings canvas pages (AI models; Resources), which the first commit had drifted from.
- **Files changed:**
  - Control plane:
    - `internal/httpapi/grant_counts.go` (new): `?include=grants` on `GET /registry/{type}` (distinct agents with a permission) and `GET /admin/tools` (agents whose canonical built-in grants include the tool). Without it the shapes are unchanged.
    - Test: `TestRegistryListIncludesGrantCounts`.
  - Web, AI models tab:
    - Landscape axes swapped to the canvas (price across, context up), with free models in a column left of the plot.
    - Provider cards replace the provider table and sit beside the landscape.
    - One Models card with a sub-header per provider replaces the per-provider tables; prices read "$in / $out".
  - Web, Resources:
    - Filter box over the index.
    - Columns per type: detail, Granted to, Billing (APIs), status dot.
    - Tools fold to six rows.
    - Empty types become compact rows at the end.
  - Tests: both settings jsdom suites and the lib tests are updated for the new markup.
  - Docs: `api-design.md` (`include=grants`), `web-app-ux.md` (both layouts).
- **Commands:** `go test ./internal/httpapi`, `npx tsc --noEmit`, `npx vitest run`.
- **Local check:** `next dev` against the k3s test cluster, dark and light. The cluster's CP predates `include=grants`, so "Granted to" shows "—" there.
- **Next:** S-402 audit.

## 2026-12-14 12:10 ACDT — S-402 UI v3 Audit: server-side filters, plain-language events (Claude Code)

- **Objective:** Make the audit log readable and queryable. Server-side filters and paging, names instead of ids, plain-language events, the canvas filter controls and Timestamp column; remove the Window dropdown.
- **Files changed:**
  - Control plane:
    - `internal/storage/audit_query.go` (new): `AuditQuery` and `QueryAudit` (memory and Postgres, the same rules). Filters: squad, agent (by, about, on behalf), resource, task, time, and text (action, type, metadata or resolved name ids). Cursor on `(timestamp DESC, id DESC)`.
    - `internal/httpapi/audit_query.go` (new): `paged=1` on `/audit` and `/squads/{id}/audit` → `{entries, next_cursor}`.
      - Entries carry actor, subject agent, squad and resource names, deleted flags and `decision`.
      - The decision filter scans in batches, capped at 5000 rows per request.
      - Free text also matches agent, user, squad and registry resource names.
    - The plain array responses are unchanged.
    - Tests: `TestMemoryQueryAudit` and `TestPostgresQueryAudit` (one contract for both stores; run locally against pgvector pg16), and `TestAuditPagedQuery`.
  - Web:
    - `lib/auditView.ts` (new): query paths, envelope parsing, Who / On cells, event sentences, decision chips, timestamps.
    - `app/audit/page.tsx` rewritten: the filter row, chips and Clear filters, five columns, Load older events, a detail drawer, and a fallback to browser-side filtering for an older control plane.
    - The metering tab shows type labels instead of ids.
    - `lib/audit.ts`: the unused path and limit helpers are removed.
    - Tests: `lib/auditView.test.ts` (new), `app/audit/page.jsdom.test.tsx` (rewritten), `lib/audit.test.ts` (trimmed).
  - Docs:
    - `api-design.md`: the paged audit query.
    - `web-app-ux.md`: the Audit page.
- **Commands:**
  - `go test ./internal/...`.
  - The storage contract against a local pgvector container (`SKQUAD_TEST_DATABASE_URL`).
  - `npx tsc --noEmit` and `npx vitest run` (141 files, 2000 tests).
- **Local check:** `next dev` against the k3s test cluster, dark and light.
  - The cluster CP predates S-402: live data showed the browser-side fallback.
  - The paged view was checked with a sample from the cluster, enriched with names by Playwright.
- **Index:** migration `0077_audit_timestamp_index.sql` adds `idx_audit_time_id` on `("timestamp" DESC, id DESC)`.
  - Groot measured the test cluster's `audit_log` (read-only) at 7,979 rows / 4.6 MB, growing 100-600 rows a day, so a plain `CREATE INDEX` inside the runner's transaction blocks inserts for well under a second.
  - EXPLAIN on a 200k-row copy shows index-only scans for both the first page and the cursor page.
- **Next:** S-403 About logo.

## 2026-12-14 12:50 ACDT — S-403 UI v3: About logo loads instantly (Claude Code)

- **Objective:** The About banner took about 3 s on a cold pod. Both theme images loaded every time, and each was optimised by next/image from a 240-420 KB, 1448-2048 px PNG on first request.
- **Files changed:**
  - `web/public/about/skquad-{light,dark}-{340,680}.webp` (new): display-width 1x and 2x WebP, 7-23 KB each, made from `docs/images/logo/`.
  - `web/src/components/AboutBanner.tsx` (new): a plain `<img srcSet>` for the active theme only. The theme is read from the `data-theme` attribute with `useSyncExternalStore`, so the first request is the right file and a theme switch swaps it.
  - `app/about/page.tsx`: uses it; `next/image` is gone from the page.
  - The `web/public` copies of the PNGs are removed (unused; the sources are in `docs/images/logo/`).
  - The theme-hiding CSS is removed.
  - `docs/web-app-ux.md`: a tech note on large artwork.
  - Test: `components/AboutBanner.jsdom.test.tsx`.
- **Local check:** `next dev` at 2x DPR. One request per theme (`skquad-dark-680.webp` 15.7 KB, `skquad-light-680.webp` 23.5 KB), no `_next/image` request for the banner; dark and light look as before.
- **Next:** S-404, the 0.2.x version bump (after the stack merges).

## 2026-12-14 13:20 ACDT — S-404 Release: platform version 0.2.x (Claude Code)

- **Objective:** Ross asked for the platform version to move to 0.2.x once the UI v3 changes are done, keeping the build numbers as they are.
- **Files changed:**
  - `version.json`: `minor` 1 → 2. `buildBase` and `runBase` are unchanged, so the build keeps counting (`build = 99 + run - 148`). Images run 560, for example, would publish 0.2.511. The comment records why.
  - `docs/versioning.md`: the current baseline, a note on the 0.1 → 0.2 bump, and the two ways to bump (keep or restart the counter).
- **Commands:** `python3 -m unittest discover -s .github/actions/skquad-version -p 'test_*.py'`, and `compute_version.py --run-number 560` → `0.2.511`.
- **Order:** stacked last, after S-401 to S-403, so the first 0.2 release contains the whole UI v3 redesign.

## 2026-12-14 01:47 ACDT — S-411 Sonar: web UI issues and the UI v3 code (Claude Code)

- **Objective:** Ross asked for all open SonarQube issues to be reviewed and addressed. This first slice covers the web app (41 issues on main) plus the issues the UI v3 PRs #464-#468 add (29 more, read from the scan of the S-404 head), including five Go cognitive-complexity issues in the S-402 audit code. Cards S-412 to S-415 cover the rest.
- **Files changed:**
  - Native elements instead of ARIA roles (S6819): the audit Decision filter and the composer Thinking control are label-wrapped native radios (the ThemeToggle pattern, with a `:has(input:focus-visible)` focus ring, which the theme toggle now gets too); the budget and context bars carry a visually hidden `<meter>` with the drawn bar `aria-hidden`; save states and the landscape tooltip are `<output>`; grouped controls are `<fieldset>`; model groups are `<section>`; the model landscape is a labelled `<figure>` (role `img` had hidden its focusable dots); the sparkline and squad dots carry sr-only text instead of role `img`.
  - `SplitHandle`: kept as a focusable `separator` (the WAI-ARIA window-splitter pattern) with `NOSONAR` and the reason; `<hr>` cannot take focus or report a value.
  - Complexity (S3776) and nested ternaries (S3358): `GrantModal` (41) split into `McpGrantNotice`, `RestGrantFields`, `GitGrantFields` and pure helpers; `AuditPage` into `LogFilters`, `FilterSummary`, `AuditLog` and `auditFilterChips`; `describeAudit` into a table of per-action describers; `whoParty`, `decisionChip`, `validateSshForm`, `buildSshResourcePayload`, `McpToolsPanel`, `AgentMemoryPanel` and the squad settings page into smaller parts.
  - `lib/format.ts`: `orText`, `firstText` and `plural`. `||` fallbacks that must also treat `""` as missing use them instead of `??` (S6606).
  - Audit segment keys come from content, not the index (`keyedSegments`, S6479); duplicate CSS selectors merged (S4666); `void` dropped where `load()` never rejects (S3735); explicit regex grouping (S5850).
  - Go: `storage.matchesAuditQuery` split into per-rule predicates; `collectAuditPage`, `auditNameMatches`, `auditNames.resource` (now a resolver table) and `auditViews` split.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (142 files, 2004 tests); `go vet` and `go test ./internal/...` in control-plane with `SKQUAD_TEST_DATABASE_URL` set (Postgres store tests included).
- **Visual check:** `next dev` against the k3s API, both themes: audit filters (and arrow keys moving between Decision radios), composer, budget table, landscape, squad cards, Resources nav look as before.
- **Next:** CI's Sonar scan confirms the web issues are gone; then S-412 (control-plane, shared, operator).

## 2026-12-14 02:40 ACDT — S-412 Sonar: control-plane, shared and operator Go complexity (Claude Code)

- **Objective:** clear the open go:S3776 (cognitive complexity) and go:S107 issues in control-plane, shared and operator without changing behaviour. The audit-code issues were already handled in S-411; the TODO (go:S1135) flagged in `httpapi/server.go` no longer exists on main.
- **Files changed:**
  - control-plane `httpapi`: `agent_tools_view`, `builtin_grants_handlers`, `confirmations`, `dashboard`, `egress`, `resource_metering`, `server` (two handlers), `usage_scope` and `workload_auth` split into named helpers.
  - control-plane `kube`: `agentCRWorkloadNamespace` (8 parameters) is now a method on an `agentCRAPI` value; `cr_writer` and `pods` adjusted.
  - control-plane `storage`: `SetAgentPermissions` (Postgres) delegates to `replaceAgentPermissionsTx` and `reconcileSystemWebTx`; `normalizeAuditEntry` to `normalizeAuditIdentifiers`, `moveNonUUIDToLabel` and `normalizedAuditFields`; the in-memory `SumMeteringByResourceAgent` to `newResourceAgentUsageLocked`.
  - shared `htmltext.Extract`: the scan state is an `extractor` struct with `markup`, `tag` and `title` steps.
  - operator: `applyBrowser` (`currentBrowserDeployment`, `enforceBrowserSquadCap`, `stampBrowserIdleSince`), `updateAgentStatus` (`setAgentReadyStatus`, `conditionStatusOf`, `browserRequeue`, plus a new unit test), `BrowserConfigFromEnv` (`readSizing`, `readScheduling`) and `OrphanBrowserGC.Sweep` (`agentIDSet`, `collectOrphan`).
- **Commands:** `gocognit -over 13` reports none of the flagged functions in the three modules; `go vet ./...` and `go test ./... -count=1` pass for control-plane (with `SKQUAD_TEST_DATABASE_URL` on a pgvector/pg16 container), shared and operator.
- **Next:** S-413 (tool-gateway), S-414 (browser-service, browser-proxy, terminal-service, k8s-mcp), S-415 (operator RBAC, after Sherlock's input).

## 2026-12-14 02:44 ACDT — S-413 Sonar: tool-gateway (Claude Code)

- **Objective:** clear the tool-gateway's open Sonar issues without changing behaviour:
  - 24 go:S3776 (cognitive complexity);
  - 11 go:S1192 (duplicated literals);
  - 2 go:S107 (too many parameters);
  - go:S1186 (empty function);
  - Dockerfile docker:S6597, S7020 and S7031.
- **Approach:** the tool-gateway is the security boundary, so the work is in six commits, one area each.
- **Files changed:**
  - `httpapi/pipeline.go` (new): the steps the web, rest, mcp, ssh, git, echo and mcp-enumerate handlers each copied:
    - `callAudit`;
    - `gatewayOpen` (kill switch, boundary fence);
    - `authenticate`;
    - `readCappedBody`;
    - `findGrant`;
    - `writeDenial` and `writeDriverFailure`;
    - `writeDriverResponse`;
    - constants for the shared wire strings.

    `confirmationGate` takes the `callAudit` (6 parameters) and splits into `gatedCall` steps (consume, check, failClosed). The mcp detail JSON and the ssh 202 pending-confirmation path keep their own helpers.
  - Drivers:
    - rest: `parseCall`, `checkACL`, `resolveSecret`, `guardedClient`, `execute` (OAuth2 refresh-on-401), `readResponse`. All request errors still go through `classifyDoError`.
    - ssh: `planApply`, `startApply` and `awaitApply`. `buildApplyBody` takes the plan instead of 11 arguments.
    - ssh: `emergencyLane`, `openTerminalSession`, `sessionOpenPolicy`, and the consume and request steps of the emergency gate.
    - ssh exec: `checkExecCommand` and `postExec`.
    - web: `unionDenyDomains`, `unionDenyCIDRs`, `get`, `readResponse`.
    - git: `authorizeStream`, `upstreamClient`, `upstreamRequest`, `relayResponse`, `gitService`, `relayPkt`, `nextPushCommand`, `grantListOr`.
    - mcp: `parseCallRequest`, `checkCall`, `bearerToken`, `guardedClient`.
    - browser: `configured`, `parseCall`, `callWithSession`.
    - `drivers.Tightest` is shared by rest, web and git.
  - policy `fetch`: `checkIdentityAccepted` and `storeSnapshot`.
  - boundary `dialTarget`: `resolveTarget`, `dialAll`, `mergeDialErrors`.
  - fence-canary `run`: `parseFlags` and `listenAll`.
  - Dockerfile: WORKDIR instead of `cd`, and one wrapped RUN for both binaries.
- **Commands:**
  - `go vet ./...` and `go test ./... -count=1` pass. Coverage is 84.9% (84.7% before).
  - `gocognit -over 13` reports none of the flagged functions.
  - `gosec -severity high` is clean on tool-gateway, control-plane, operator and shared.
  - `podman build -f tool-gateway/Dockerfile .` succeeds.
- **Next:** Sherlock reviews (security boundary). Then S-414.

## 2026-12-14 02:52 ACDT — S-414 Sonar: browser-service, browser-proxy, terminal-service, k8s-mcp (Claude Code)

- **What:** cleared all 37 Sonar findings in these four services. Behaviour is unchanged except for one bug fix (below).
- **Bug fixed:** terminal-service `/v1/exec` wrote a 4xx error and then also the 200 body when host verification or the key failed. It now writes one error body. New test `TestExecBadKeyWritesOneErrorBody` fails on the old code.
- **Go (terminal-service, k8s-mcp):** cognitive complexity split into helpers:
  - apply engine and lint;
  - drift runner;
  - httpapi exec, ssh and session handlers;
  - caclient sign;
  - sshexec auth;
  - k8s-mcp config, client path guard and pod list.
  - k8s-mcp main: one constant for the fatal format.
- **TypeScript (browser-service):**
  - `executeTool` uses a tool table;
  - tools/call error mapping moved into its own function;
  - `localInterfaceAddresses` split per address family;
  - the request handler uses a route table;
  - `isPrivateIp` split into IPv4 and IPv6 checks;
  - smaller fixes: RegExp.exec, `\w`, readonly members, Error rejection.
- **Dockerfiles:**
  - browser-service base image pinned by digest (playwright v1.65.2-noble), which closes the TODO;
  - the hardening RUNs merged into one;
  - browser-proxy uses WORKDIR.
  - Existing quirk, unchanged: pwuser is uid 1001 in the noble base because `ubuntu` holds uid 1000.
- **Commands:**
  - `go vet` and `go test ./...` pass for terminal-service and k8s-mcp.
  - browser-service: `tsc --noEmit` is clean; `npm test` passes (103 pass, 1 skipped, the Chromium e2e that needs BROWSER_E2E_EXECUTABLE).
  - The sonarjs eslint rules report nothing.
  - `podman build` succeeds for both browser images. node, chrome, crashpad and tini are still root-owned with mode 111.
- **Next:** S-415 (chart RBAC and `$_`), after Sherlock agrees the RBAC design.

## 2026-12-14 03:03 ACDT — S-415 Sonar: chart RBAC (PR A) and template variable names (Claude Code)

- **What:** the api-server's workspace-exec rights move into a chart ClusterRole `skquad-api-agent-workspace-exec`. Nothing binds it cluster-wide. The operator binds it in each squad namespace, holding only `get` and `bind` on it, scoped by resourceNames. Sherlock approved the design before any code was written.
- **Operator:** the squad reconciler checks that the ClusterRole exists, then creates RoleBinding `skquad-api-agent-workspace-exec` with a roleRef to the ClusterRole.
  - roleRef cannot change in place. A binding left by an older operator, which points to the per-namespace Role, is deleted and recreated in the same reconcile pass and logged at Info. An error requeues.
  - The legacy Role is then deleted.
  - ClusterRole reads bypass the cache, so the name-scoped `get` is enough.
- **Chart/image skew:** the operator ClusterRole keeps `pods/exec` and pods get/list/delete in this PR, so the old operator image still works with the new chart.
  - PR B is a chart-only change that removes them, which clears kubernetes:S6868.
  - PR B waits until Sherlock confirms on the k3s test cluster that the new operator image is live, that a squad binding refers to the ClusterRole, and that the legacy Role is gone.
- **Rollback (after the binding has migrated):** an older operator image fails on the immutable roleRef. Recovery: in each squad namespace, `kubectl -n <squad-ns> delete rolebinding skquad-api-agent-workspace-exec`. The old operator then recreates its Role and binding.
- **kubernetes:S117:** `$_` was renamed in api-server-deployment.yaml and browser-per-agent.yaml. `helm template` output is identical before and after.
- **Sonar:** the new ClusterRole may itself be flagged as S6868. If it is, it is accepted with the reason "inert until bound per namespace; it is the api-server's actual requirement" (Sherlock agreed).
- **Docs:** deployment-operator.md (operator RBAC) and security-threat-model.md §5 (the residual risk from the operator's `bind`).
- **Commands:**
  - operator `go vet` and `go test ./...` pass.
  - New tests: the migration test, where the fake client rejects in-place roleRef changes and the test fails without the delete step; and the missing-ClusterRole test.
  - `helm lint` passes, and the chart check scripts pass.
  - `gosec -severity high` is clean.

## 2026-12-14 03:22 ACDT — S-419: optional RuntimeClass for agent pods (Claude Code)

- **Card:** S-419 (remediation plan item 2.6). Agent pods are hardened but share the node kernel; a kernel exploit from the `exec` tool reaches the node.
- **Change:**
  - Chart value `agent.runtimeClassName` (default `""`). When set, the chart renders `SKQUAD_AGENT_RUNTIME_CLASS` on the operator, and the operator sets `runtimeClassName` on every agent pod (the netpol-guard init container runs under it too).
  - The chart helper `skquad.runtimeClassName` trims the value and fails the render on a non-DNS-1123 name. The operator validates it again at startup and exits 1 on a bad value.
  - `BrowserConfig.Validate` now also rejects an invalid `browserService.perAgent.runtimeClassName` (S-375 wiring unchanged).
- **Skew:** the default render is byte-identical to origin/main. Older operator images ignore the env. The k3s values set neither RuntimeClass, so nothing changes live until a RuntimeClass is installed and the value is set.
- **Docs:** chart README values table; installation.md "Sandboxed agent runtime (optional)"; deployment-operator.md §9.1; security-threat-model.md (T16 and the shared-kernel residual risk); implementation-status.md.
- **Commands:**
  - operator `gofmt`, `go vet` and `go test ./...` pass (new runtime_class_test.go and main_test.go cases).
  - `helm lint` passes; every chart check script passes, including the new `scripts/check_runtimeclass_template.sh` (25 assertions, with `BASE_REF=origin/main` byte-identical renders). Wired into the CI helm job.
  - Internal-names gate and its 26 tests pass; docs freshness passes.
D
## 2026-12-14 02:13 ACDT — S-416 UI v3: agent Settings and chat to the design canvas (Claude Code)

- **Objective:** Ross reported that the live UI does not look like the design canvas. Two causes: the cluster still serves web 0.1.505 (the S-398 to S-401 work is merged but not deployed; deploy asked of Sherlock), and real gaps between the boards and the code. This first slice brings the agent Settings and chat tabs to the AgentSettings and AgentChat boards.
- **Files changed:**
  - Agent Settings (`app/squads/[id]/agents/[agentId]/page.tsx`):
    - The index highlights the section in view (`lib/settingsNav.ts`), with the board's labels.
    - General: Name shown disabled; "sec" and "turns" unit inputs.
    - Model: primary model beside a Default thinking control (saved with the form); fallback on its own row.
    - Workspace & browser: the workspace size in GiB beside the switch (`lib/agentStorage.ts` maps "10" ↔ "10Gi" and keeps other units as typed); a Browser row that shows the browser state and leads to the Web Browser grant.
    - Prompt, tools & grants: one card of rows that open in place (`components/SettingsDisclosure.tsx`), each with a summary line: Agent prompt (words), Built-in tools (N of M granted), Resources (names), Effective tools, Runtime identity, Message queue (waiting and dead letters), Recent activity.
    - One save bar pinned to the bottom: "N unsaved changes", Discard, Save changes. Form state is one object; `agentConfigChanges` and `agentConfigPatch` are pure helpers.
    - Danger zone: red heading over a bordered card.
  - Agent header: the robot mark instead of initials.
  - Chat: agent replies are plain text under a name line; your own messages are a bubble on the right. A turn's tool calls fold into one "Ran N tools · names" line placed before the reply text. No emoji labels, and "delivered" is no longer shown on every reply.
  - `components/AgentInboxPanel.tsx`: no thread or message ids on screen (the thread id is the row tooltip).
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (143 files, 2014 tests).
- **Visual check:** `next dev` against the k3s API, both themes. Settings and chat compared side by side with the boards; the save bar sticks to the bottom; the index follows the scroll.
- **Squad pages (second commit):**
  - `components/SquadTabs.tsx` is now the squad header: the same mark, name and one-line mission as the agent page, then text-only underline tabs. It renders inside the content column and carries the h1, so the Overview, Board, Cost and Settings pages drop their own titles.
  - `components/SettingsLayout.tsx`: the settings index, sections, unit input and save bar, shared by the agent and squad Settings pages.
  - Squad Settings rebuilt on it: Board policy (caps as "per day" unit inputs, two switch rows in place of the oversized checkboxes), Leader capabilities (a table of switches), Access grants, Squad context, Danger zone; the board policy save bar counts changes and has Discard.
  - Squad Cost drops the stale "lands in UIv2-6" note and links to Cost Management.
- **Sidebar (third commit):** sentence-case labels ("Cost management", "Audit & metering", in breadcrumbs and page titles too); the version on the wordmark's line; the user footer shows initials, name and role ("Platform admin", not "platform_admin"); About moved into the user menu, since the board's rail ends at Settings.
- **Other boards:** Agents, Squads, Costs, Budget, Audit, Settings AI and Resources already match their boards (S-397 to S-402, now on main); what Ross saw live is web 0.1.515, built before #466 to #468 merged.
- **Dashboard and type (fourth commit, 2026-12-14 ACDT):** Ross pointed out the dashboard header, layout, providers and font.
  - The font family was already right: Geist and Geist Mono load on the live site, and a side-by-side render of Google's Geist and the vendored files is identical. What differed was the type settings, now taken from the boards: 24px/600 page titles with -0.01em tracking, 12px metric labels, 28px mono figures, 500-weight 34px menu rows, an 18px wordmark.
  - `components/DateRangePicker.tsx`: the header range button ("1 – 31 Dec 2026") with a presets popover and custom dates; it replaces the Cost card's select and the Refresh button.
  - Cost card: the range in the corner; for admins, month-to-date spend against the platform monthly limit (`/admin/budgets`) when one is set.
  - `components/ChartToggles.tsx`: small segmented controls for Squads | Agents and Tokens | Cost, in place of the sliding switches.
  - Each squad is its own section (name, agent count, "Open squad →"); AI providers are one-line cards (dot, name, latency · cost; per-model usage in the hover text).
  - Money reads "$1,234.50" (`formatMoneyCents`; other currencies keep their code); the agent card cost caption is the month ("Dec").
- **Rebase:** #466 to #468 were squash-merged, so the S-411 and S-416 commits were replayed onto main (one comment conflict in `audit_query.go` from the S-409 scrub) and two tool-name examples renamed for the internal-names gate.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (143 files, 2016 tests); `scripts/check_internal_names.sh`; `go build ./... && go test ./internal/httpapi/`.
- **Agent chat (fifth commit):** task runs as one divider plus a row with a state chip and a Details button (`taskMarkerViews` in `lib/chat.ts`); the sub-agent panel rebuilt to the AgentSubagent board (task box, a timeline of steps, tool tags that open their arguments and result); the Browser pill is a green or grey dot with "Browser".
- **Audit (2026-12-14):** Ross saw the old audit page because the cluster was still on 0.1.515. Sherlock deployed main 51f7e4f (images run 568, 0.2.519) about 02:56; the live page now shows names and sentences ("skquad-e2e · platform admin · Was denied access to Minions"). The denials at the top of the log come from the test login opening squads it is not a member of.
- **Add MCP server (sixth commit):** `components/McpServerModal.tsx` with `lib/mcpResources.ts`: name, description, server URL, access token (write-only bearer), network, and an optional fold for allowed and blocked tools, calls per minute and per-call billing. It posts the existing `/registry/mcp` shape; the control plane lists the tools while registering and saves nothing if that fails. Reachable from the Resources page (MCP section and its empty row) and `/settings/resources/mcp`.
- **Settings tab bar (fix):** the Resources tab opened a page with no tab bar. `components/SettingsTabs.tsx` now renders on both pages under the "Settings" title (SettingsResources board); from Resources a tab opens `/settings?tab=<id>`, which the Settings page reads on load.
- **Cost management (seventh commit):** to the Costs board.
  - Control plane: `/costs/summary` takes optional `from`/`to` (same parsing as `/dashboard/usage`); the daily series then cover that range, ending at today at the latest, and the payload gains `range` and `last7_cost`. Without them the axis is still `days`. `docs/api-design.md` updated; Go tests for the range, a past range, bad input and the default.
  - Web: the range button beside the title (Cost tab), tabs under it; three cards, "<Month> to date" (or the picked range with its dates in the corner), "Projected for <Month>" at the last 7 days' rate, and the platform limit with a bar (admins) or the caller's budget; the separate budget bar and the "Showing the last…" note are gone. "Daily cost" with a Squads/Agents/Models/Providers segmented control; plot and series list in one framed box, the list with an "All N squads · N days" head and a share column. Resource usage: a description, a heatmap in neutral ink shades with names only (squad and type in the tooltips), and a framed table with a calls bar, "N agents", "Not metered" or "$0.05 / call", and cost.
  - Day labels read "14 Nov" (mono 11px) on every chart.
  - An older control plane ignores `from`/`to`; the page then shows its 30-day series and month to date, and projects at this month's rate.
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (146 files, 2045 tests); `scripts/check_internal_names.sh`; `go vet ./internal/httpapi/ && go test ./internal/httpapi/`.
- **Next:** deploy of #472 once Sherlock has reviewed it; live check in both themes.
## 2026-12-14 03:27 ACDT — S-421: git push-ref gate parser fails closed (Claude Code)

- **Finding** (while designing S-420): the S-345 gate stopped at the first pkt-line that was not a ref command and returned zero refs, which `push_refs_allow` let through. Reproduced with real git 2.56 request bodies against main: a push to `refs/heads/main` from a **shallow clone** (`shallow <oid>` lines first) or a **SHA-256 repo** (64-hex ids) passed a `push_refs_allow` of `refs/heads/agent/*`. The same applied to a signed push (`push-cert`), a `Content-Encoding` other than gzip, and a non-pkt body. A pkt length of `0003` panicked (`make([]byte, -1)`).
- **Fix** (tool-gateway `drivers/git/pushgate.go`, gateway image only, no chart or CP change):
  - Leading `shallow` lines are skipped and SHA-1 and SHA-256 ids are both accepted.
  - The command list must end in a flush-pkt. Anything else before it is `push_body_malformed`.
  - `push-cert` is refused as `push_cert_unsupported`; an unknown encoding as `push_body_uninspectable`.
  - A flush-only body (git's auth probe) still passes.
  - The stale-remote renderer keeps its best-effort ref list.
- **Effect on working pushes:** none expected. Real git bodies (normal, delete, tag, push options, gzip, shallow, SHA-256) all parse and forward byte-identical. The runtime never clones shallow.
- **Tests:** new pushgate cases (shallow, push-cert, SHA-256, encodings, ten unreadable bodies including the `0003` panic, flush-only probe). Existing tests now use the real wire order (commands, flush, raw pack). tool-gateway `go vet` and `go test ./...` pass.
- **Docs:** tool-gateway.md (push-ref policy).

## 2026-12-14 09:09 ACDT — S-420 PR 1: gateway owner-approval gate for git pushes (Claude Code)

- **ADR-0025 PR 1, gateway image only.** It does nothing until a resource carries `push_refs_confirm`, and the CP (PR 2) accepts that key only later.
- **Gate:** inside the git driver after the commands are parsed, before rate limiting, credentials and any upstream dial. It applies to POST receive-pack only.
  - The confirm list is the union across ceiling and grant, plus every git grant of the agent for the same normalised (host, repo).
  - It also reads an optional snapshot field `git_gated_repos` (all resources), which the CP will fill in PR 2. Absent means the same behaviour as before.
  - Approvals use the existing TG-8 confirmation client. Tool `git_push#<repo>#<patterns>`; the hash binds agent, repo, every (ref, old, new) and the push options.
  - The answer is in-band: report-status `ng` lines and `remote:` side-band text, with a shell-quoted retry hint.
- **Also fixed:**
  - The S-342 stale-remote push answer was malformed for real git (bad band with side-band, wrong pkt length without). It is now a shared renderer.
  - A refused push body is drained so git sees the answer.
  - Push options are read only for gated pushes, from whichever command announces them. Each is shown on the card, and a push whose options cannot all be shown is refused.
  - gofmt fixes in two files on main.
- **Review:** two adversarial rounds, 13 findings. Twelve are fixed. One is documented: an upstream symref alias of a gated ref, which patterns must cover (ADR F2c).
- **Tests:** unit tests plus real-git end-to-end tests (git 2.56, http-backend upstream). tool-gateway `go vet` and `go test ./...` pass, and `-race` passes on drivers/git and httpapi.
- **Rollout:** this image first; then PR 2 (CP: key validation, migration 0079, gated repos in the snapshot, dedup, agent message), then PR 3 (web). Before any gateway rollback, clear `push_refs_confirm`.
## 2026-12-14 08:52 ACDT — S-420 PR 0: git resource edit keeps ceiling keys (Claude Code)

- **Bug:** editing a git resource rebuilt the ceiling from the form's three keys, and PATCH replaces the ceiling whole. So any save silently dropped `push_refs_allow` (and would drop the coming `push_refs_confirm`). It also reset `risk_tier` and `egress_class` to medium/public.
- **Fix** (web only): on edit, the payload starts from the stored ceiling, re-read with `GET /registry/git/{id}` at save time, so a change made while the modal was open is kept. The form's own keys win. `risk_tier` and `egress_class` are left out of the PATCH, and the CP keeps the stored values. Create sends the same body as before.
- **Also fixed:**
  - A bad "Rate / min" crashed the modal while rendering. The preview is now non-throwing; submit still validates.
  - A stored `repos_allow` entry containing a comma was split into extra patterns on an unchanged save.
  - The ceiling summary now shows push refs and approval refs.
- **Tests:** new unit and jsdom cases. Full web vitest: 2065 passed. `tsc --noEmit` is clean.
- **Not done:** a CP-side version check on PATCH (a GET-to-PATCH window of milliseconds remains), and CP rejection of comma or whitespace in `repos_allow`. Both are follow-ups.
## 2026-12-14 08:25 ACDT — S-423: web jose 6.3 and next 16.5.1; hold eslint-config-next (Claude Code)

- **Objective:** take the safe half of Dependabot #394. Its Web job failed at `npm ci`: eslint-config-next 16.5.1 caps its typescript peer at `<6.1.0`, and web is on TypeScript 7.0.2.
- **Files changed:** `web/package.json`, `web/package-lock.json` (jose ^6.3.0, locked 6.3.1; next 16.5.1; eslint-config-next stays 16.4.6); `.github/dependabot.yml` (ignore eslint-config-next 16.5.1 only).
- **Commands:** lockfile written with npm 11 (npm 10 drops the `libc` fields); `npm ci`; `npx tsc --noEmit`; `npx vitest run` (146 files, 2045 tests); `npm run build`.
- **Result:** all pass. `npm run lint` fails on main and on this branch alike ("typescript-eslint does not support TS 7.0"); CI does not run lint.
- **Same session:** merged Dependabot #377 (alpine 3.25, control-plane), #477 (control-plane Go group, replaces #378) and #379 (agent-runtime litellm 1.112.3) with CI green on current main. #380 (llm-gateway litellm 1.112.3) fails the gateway smoke test; it moves to S-424.
- **Next:** close #394 after merge; web image at the next deploy.

## 2026-12-14 08:31 ACDT — S-415 PR B: the operator drops pods and pods/exec (Claude Code)

- **Objective:** clear kubernetes:S6868 on the operator ClusterRole. Since S-415 PR A (#476) the operator binds the chart's workspace-exec ClusterRole and no longer stamps a Role that needs these rights.
- **Change:** chart only. The operator ClusterRole loses pods get/list/delete and pods/exec create/get. Its own pod reads (browser pods) use the namespaced Role in the browser namespace. Docs updated: browser-per-agent.md and security-threat-model.md.
- **Gate:** opened as a draft. It merges only after Sherlock confirms on the k3s test cluster that:
  - the operator runs an image with #476;
  - a squad's skquad-api-agent-workspace-exec RoleBinding refers to the ClusterRole;
  - the legacy Role is gone;
  - ArgoCD is Synced.
- **Rollback:** this PR is chart-only, so reverting it restores the rights and is independent of any image.
- **Commands:** `helm lint` passes; the rendered operator ClusterRole has no pods rules; the `scripts/check_*` scripts pass.
## 2026-12-14 10:09 ACDT — S-417 PR 1: in-pod tool-call events, control plane and chart (Claude Code)

- **ADR-0024 PR 1:** migration `0078_task_tool_events.sql` (the table, plus three columns and a partial index on `task_executions`).
- **Routes:**
  - Agent ingest `POST /api/v1/agents/me/tasks/{taskID}/tool-events`: execution, agent, task and fence checks under `FOR KEY SHARE`. Per-event validation and normalisation, so no batch can 503 on a bad event. Inserts are seq-ordered, so overlapping batches cannot deadlock. Returns stored, duplicates and `exec_mode`.
  - Owner/admin read `GET /api/v1/squads/{squadID}/tasks/{taskID}/tool-events`.
- **Gap check:** a reaper step that runs every tick, even when the reap fails. It uses one `FOR UPDATE SKIP LOCKED` transaction per ended execution after 2 minutes, classifies it as complete, gap or not_reported, and writes one `task.tool_events_gap` audit row per gap.
- **Chart:** `apiServer.toolEvents.enabled` and `execFailClosed` (both default `true`). The render fails on non-booleans and `false` stays `false`. New `scripts/check_tool_events_template.sh`, wired into CI. An old CP image ignores the env.
- **Redaction:** the CP is authoritative.
  - Known credential shapes are checked across separators, invisible and look-alike characters and `%XX`.
  - 32+ digit-and-letter runs are caught within a segment or across fragment-like `/` chains.
  - Measured on about 73k real paths: none lose a directory.
- **Review:** three adversarial rounds plus a rule round, about 30 findings, all fixed or decided. Decided: exec is refused past the 20,000-seq cap; `exit_code` keeps its sign.
- **Commands:**
  - control-plane `go vet` and `go test ./...` pass, also against a throwaway pgvector:pg16 (store parity, locking, migration on existing rows).
  - `helm lint` and all 7 chart check scripts pass.
  - The internal-names gate and docs freshness pass.
- **Nothing sends events yet:** the runtime (PR 2) is next. Until then every execution reads `not_reported`.
## 2026-12-14 08:29 ACDT — S-422 Sonar: findings left after S-416, and the security hotspots (Claude Code)

- **Objective:** clear the 24 open issues on the main analysis (667d00b) and review the 9 unreviewed security hotspots.
- **Issues fixed in code (22):**
  - web, from S-416:
    - two components under the complexity limit: ChatMessageRow (new ChatMessageHead) and the squad settings page (new BoardPolicyPanel);
    - nested ternaries and a nested template literal removed;
    - `||` replaced with `orText`;
    - duplicate CSS selectors merged (nothing in between overrides them);
    - an unused import removed;
    - ambiguous JSX spacing fixed by wrapping the text in a span (renders the same).
  - web ARIA roles replaced with native elements:
    - the task row is an `<article>` with the same name;
    - the task divider is read from its visible text;
    - the Browser pill's state is in `sr-only` text;
    - the chart toggles are a `<fieldset>`;
    - the date-range popover is a native `<dialog open>`, with UA margin, inset and colour reset as in `.notif-popover`.
  - operator: one constant for the workspace-exec RBAC name (S1192, from S-415).
  - browser-service: the blank pinned agent id is spelled out instead of `||`.
- **Hotspots fixed in code:**
  - reaper.ts reads `Name:` with a line scan instead of `\s+(.*)`;
  - makeBatchId trims dashes in one linear pass instead of `/(-+$)/`, with a test on a 100k-dash input;
  - k8s-mcp and terminal-service Dockerfiles copy only `cmd` and `internal`, not `.`;
  - browser-service runs `npm ci --ignore-scripts` (the lockfile has no install scripts).
- **Hotspots to mark in Sonar:**
  - server.ts:401 IPv6 regex: Safe, the input is already validated by net.isIPv6 (at most 45 characters).
  - netguard.go 100.64.0.0/10: Safe, an RFC 6598 range in the SSRF denylist.
  - tool-gateway SKQUAD_CP_INTERNAL_URL over http: Acknowledged. ADR-0021 rejected mTLS, the bearer is an audience-bound short-lived projected token, and mTLS is an open point in the threat model §7.
- **Still open:** S6868 on the operator ClusterRole, which S-415 PR B removes after Sherlock's live check. S6868 on the workspace-exec ClusterRole is accepted with the agreed reason.
- **Commands:**
  - web: `tsc` is clean; vitest passes 2047.
  - browser-service: `tsc` is clean; `npm test` passes 103.
  - operator: `go vet` and `go test` pass.
  - eslint-plugin-sonarjs (recommended rules) is clean on the changed files.
  - `podman build` succeeds for k8s-mcp, terminal-service and browser-service, and the binaries start.

## 2026-12-14 10:24 ACDT — S-420 PR 2: control plane for the git push approval gate (Claude Code)

- **ADR-0025 PR 2, CP image only.** Merge only after the gateway pods run the PR 1 image (live check), because an older gateway would ignore the key the CP now accepts.
- **Key:** `push_refs_confirm` is accepted on the git ceiling and in git grant constraints. Patterns are checked with the gateway's own rules (refs/ prefix, one `*` per segment, `**` only as the whole last segment with no other `*`, the characters git forbids, 256 bytes, 32 patterns; `main` gets the hint `refs/heads/main`). A grant may add patterns; a list it sets must keep the ceiling's (`confirm_dropped`). A CP test parses the gateway's pattern test table so the two rule sets cannot drift.
- **Snapshot:** `git_gated_repos` lists, for an agent with a live git grant, every active git resource whose ceiling gates pushes: `{base_url, repos, push_refs_confirm}`, with the base_url stripped of user info, query and fragment, no names or ids, sorted and deduplicated, omitted when empty. A CP test checks the field names against the gateway's decoder types.
- **Confirmations (all tools):** `/confirmation/check` takes an optional `display` (control and format characters other than newline shown as `<U+XXXX>`, capped at 2 KiB, migration 0079). A check for a call with a pending row younger than 24 h returns that id with no new row or inbox message (`confirmation.deduplicated`); an older pending row is expired. Only the check that created the row sends the inbox message; a lost one is re-sent by one later check, claimed atomically in the store once the row is 2 minutes quiet. The inbox body names the agent and shows `display` in a code block, with agent and resource names in code spans (GFM autolinks ignore backslash escapes); `GET /confirmations` returns `display` and `agent_name`.
- **Agent message:** a decision on a `git_push#` confirmation is posted to the agent on the chat path, which wakes a scaled-to-zero agent (`confirmation.agent_notified`, with `sent_as`). The sender is the decider only when they may talk to the agent (squad owner, platform admin, `talk` grant); otherwise it is the squad owner, with no deny reason or resource name. The message never echoes the gateway's `display` or the repo, which the agent chose.
- **Review fixes:** a grant's `refs/heads/*` no longer counts as keeping a ceiling `refs/heads/**`; a git `base_url` must be one the gateway can place (http(s), a non-empty host name after a trailing dot, a numeric port) on write, and a stored one that is not is left out of `git_gated_repos` (it held every push of every agent); tool-gateway.md states that a cross-owner gate from `git_gated_repos` is approved by the owner of the resource the push used.
- **Migration order:** the runner applies every file it has not recorded, by name, so 0079 does not need 0078 first; checked by applying a lower file after 0079 on a scratch database.
- **Tests:** control-plane `go vet` and `go test ./...` pass, with and without `SKQUAD_TEST_DATABASE_URL` (pgvector/pg16). tool-gateway `go test ./...` passes (unchanged). Helm lint, internal-names and docs-freshness checks pass.
- **Docs:** tool-gateway.md, api-design.md, data-model.md, tg8-grant-approvals-spec.md, identity-security.md, implementation-status.md.
## 2026-12-14 10:22 ACDT — S-423 (follow-up): web dev deps from #488; hold all of eslint-config-next 16.5.x (Claude Code)

- **Objective:** Dependabot #488 failed the Web job the same way #394 did: it moved eslint-config-next to 16.5.0, which also caps its typescript peer at `<6.1.0`. The #482 ignore only covered 16.5.1.
- **Files changed:** `web/package.json`, `web/package-lock.json` (@testing-library/user-event 14.6.15, @types/node 26.6.12, jsdom ^31.1.0 locked 31.3.0); `.github/dependabot.yml` (ignore eslint-config-next 16.5.x).
- **Commands:** lockfile with npm 11; `npm ci`; `npx tsc --noEmit`; `npx vitest run` (146 files, 2067 tests); `npm run build`.
- **Result:** all pass.
- **Same session:** merged Dependabot #489 (agent-runtime litellm 1.113.1); #485, #486, #487 brought up to date with main for a fresh CI run.
- **Next:** close #488 after merge.
## 2026-12-14 10:21 ACDT — S-422 Sonar findings introduced by S-420

- Main's Sonar gate failed on new_violations after S-420 (#490, #491) landed: 4 go:S3776, 1 go:S1192 in the git push approval gate, 1 typescript:S4325 in gitResources.ts.
- confirmgate.go: pushDisplay split into gatedCommands, patternLines and renderDisplay; gatePush split out gatedPushOptions and consumeApproval; the repeated "skquad: push to ... on ..." prefix is pushRefsLine. driver.go: ServeStream hands the post-gate path (rate limit, credentials, upstream) to forward. No behaviour change; new unit tests pin the helpers' ordering, counts and denials.
- gitResources.ts: dropped a cast TypeScript already narrows.
- Checks: go vet, gofmt, gocognit (none over 15), gosec high, tool-gateway go test; web tsc and gitResources vitest.

## 2026-12-14 10:40 ACST — S-426 UI feedback round (dashboard range, filters, settings tabs)
- **Objective:** Ross's 12-point feedback on UI v3.
- **Files changed:**
  - control-plane: `/dashboard/usage` builds its axis from `from`/`to` (clipped to today; last `days` days without them), with the month-to-date squad cost computed separately. `/metering/resources` takes `until` (400 `invalid_until`); `SumMeteringByResource*` take a [since, until) window in the memory and postgres stores. `docs/api-design.md` is updated.
  - web, dashboard: the date range drives Daily usage and the agent-card cost ("Date range" picker; caption is the month or the short range).
  - web, agents: "Clear filter" replaces Reset.
  - web, squads: a filter bar with search, All / Active / Idle / Error with counts, and an owner picker (`lib/squadDirectory.ts`).
  - web, cost management: Resource usage follows the date range (`since` and `until`).
  - web, audit: the Resource metering tab is gone; the menu item and page are "Audit trail".
  - web, model landscape: a callback ref, so the chart measures its frame after the empty state and fills the card width.
  - web, settings tabs: Access → Users, Prompt → Organization, Prompt templates → Templates, Dead letters → Diagnostics, Grant requests + Standing grants → Permissions. Old `?tab=` links redirect.
  - Diagnostics (new): counters, a cause breakdown with hints that filters the list, name-based filters, bulk Replay/Delete with a summary note. The time filter now sends RFC3339; the old panel sent datetime-local values.
  - Permissions (new): counters, merged access requests (Approve, Co-sign, Deny with reason, expandable checks), standing grants with expiry and Revoke; Request access and New standing grant are dialogs (`GrantForms.tsx`).
  - Notifications: rebuilt with SettingsSection cards, switches and the shared save bar.
  - Copy that pointed to "Settings → Access" now says "Settings → Users".
  - docs: `web-app-ux.md`, `implementation-status.md`.
- **Commands:**
  - control-plane: `go vet ./...` is clean; `go test ./internal/httpapi/ ./internal/storage/` passes.
  - web: `tsc` is clean; vitest passes 2064 in 147 files.
  - The names gate is clean.
  - Local screenshots of every changed page in both themes (local UI against the live API).
- **Result:** All 12 items are done on `claude/S-426-ui-feedback`.
- **Next:** PR, Sherlock review and merge, deploy web and api-server, then a live check. Skew is harmless: the new web on the old API shows a 30-day chart, and the old web ignores `until`.
## 2026-12-14 10:49 ACDT — S-422 Sonar findings introduced by S-417 (#492)

- #492 merged with 12 go:S3776 in the CP tool-event code. Main's gate failed on new_violations again.
- domain/tool_events.go:
  - ClassifyToolEvents → scanToolEvents + countToolCalls + abandonedStarts.
  - ToolEventStorable → toolEventShapeOK + toolEventValuesOK.
  - jsonbEscapesOK → jsonbUnicodeEscape.
- httpapi/tool_events_normalise.go:
  - redactPathToken → replaceLongRunSecrets + ownSecretSegments.
  - pathRunCrossesSlash → slashChain (flush/addFragment/addShort).
  - isWordLike → runEnd/hasNonHexLetter/isWordRun.
  - normaliseURLHost → urlHostInputOK/splitURLHost/urlPortOK/hostLabelsOK.
  - normaliseToolEvent → newToolEventBuilder/kindColumns/startedAt.
  - callColumns → originColumn/parentSeqColumn/resultColumns.
- httpapi/tool_events.go: listTaskToolEvents → loadSquadTask + selectToolEventsExecution.
- storage: the memory CheckEndedToolEvents → uncheckedEndedExecsLocked + checkToolEventsLocked; the Postgres RecordToolEvents → insertToolEvents.
- No behaviour change. A throwaway differential fuzz compared the old and new functions (not committed). The outputs were identical:
  - 400k random paths, hosts and words for the redaction and host helpers.
  - 200k random events for normaliseToolEvent.
  - 300k cases for ClassifyToolEvents, ToolEventStorable and jsonbEscapesOK.
- New unit tests cover the split helpers.
- Checks:
  - control-plane go test ./... against pgvector Postgres 16 (all pass, 42 tool-event tests).
  - go vet, gofmt, gosec high.
  - gocognit: nothing in the tool-event code is over 15.

## 2026-12-14 10:53 ACDT — S-417 PR 2: tool-call events, runtime side (Claude Code)

- **ADR-0024 PR 2:** `agent-runtime/skquad_runtime/tool_events.py`.
  - A per-execution recorder numbers every tool call of a claimed task through one hook in `invoke_plugin_tool`: the task loop, task sub-agent and `spawn_subagent` children. The scope is passed explicitly, never through contextvars. Chat is unchanged.
  - `open` is sent right after the claim. Every terminal path closes once, reporting in-flight calls as `abandoned`, before block/complete.
  - Allowlisted fields only: `exec`/`process` audit details come via `ToolResult.details["audit"]`. No command text, output, file contents or arguments are sent.
  - One flusher per process, in order, one batch in flight, with bounded retry. The control plane's redaction is authoritative.
- **D4a fail-closed `exec`/`process`:**
  - The mode is pinned by the first 200 of the execution.
  - The start is POSTed synchronously, and the tool runs only when its seq is in `stored`/`duplicates`.
  - Recording off (kill switch, or an older CP before the first acknowledgement) never blocks.
  - A start still in flight at close is refused.
- **Classifier fix (CP):** `post_close_activity` is now seq-only. An honest D4a start in flight when a timed-out execution closes can be stored after the close, below its seq. A forged event filling a hole below the close is the subverted-pod case, which is not claimed. ADR-0024 updated.
- **Review:**
  - One adversarial round with two lenses: 8 findings, all fixed. The main ones: an orphan's `exec` ran after the close; a 404 after the acknowledgement let `exec` run; a huge URL made a false gap.
  - Recheck fuzz: 300 concurrency trials with no unrecorded `exec` under fail_closed, and 300 honest-runtime trials with no false gaps.
- **Tests:** agent-runtime unittest suite 858 OK, coverage 91% (gate 80%). The contract test checks the runtime vocabulary against the CP Go source. control-plane `go test ./...` passes. gosec is clean.

## 2026-12-14 11:27 ACDT — Images: a superseded CI run no longer shows red (Claude Code)

- **The red runs:** `images.yml`'s `CI gate` failed whenever the CI run it followed was `cancelled`. CI on main uses `concurrency: cancel-in-progress`, so merges a few seconds apart cancel the older runs. Each cancel then showed a red Images run (`2cf4ecc`, `97eb0f6`, `9ea81b5`) even though the newest commit's run published. Sherlock spotted them while pinning the gateway.
- **The fix:** the gate job now has a job-level `if` that skips it for a `workflow_run` whose conclusion is `cancelled`. Every publishing job needs the gate, so they all skip with it. Any other non-success conclusion (`failure`, `timed_out`, …) still fails the gate red. Tag pushes and `workflow_dispatch` are unchanged.
- **Versioning:** build numbers still come from the Images run number. A skipped run uses up a number exactly as a failed run did, so versioning is unchanged. `docs/ci-cd.md` notes the exception.
- **Mirror:** the Docker Hub mirror step is untouched.

## 2026-12-14 11:40 ACST — S-427 No auth flashes on load; faster page loads
- **Objective:** Ross's feedback:
  - an error banner after sign-in;
  - the login screen flashing on reload;
  - pages taking about a second to load.
- **Findings** (measured on the live site with the e2e user):
  - **Login flash:** the token-mode effect ended `loading` before `/auth/config` answered. Every reload showed "Checking session…", then the token form, then the SSO chooser, and only then the app.
  - **Error banner:** `useApi` reported "not authenticated" while the session was pending. Pages showed it until their first answer arrived.
  - **Sequential boot:** start-up ran `/auth/config`, `/auth/session` and `/proxy/auth/me` one after another.
  - **Live provider probes:** `GET /dashboard` probed every AI provider over the internet on each call: about 240 ms, up to the 2 s timeout. The Agents, Squads and Dashboard pages and two settings panels read it, some on a poll. `/proxy/dashboard` took 600 ms median, 3.3 s worst.
  - **Writes on every request:** every human API request ran `UpsertUser`, which rewrote the user row even when unchanged, and an `EnsureUserDefaultBudget` insert attempt. That is two commits per call; `/proxy/auth/me` took 206 ms median against 65 ms for a Next-only route.
  - **No client cache:** nothing was cached on the client, so each navigation refetched everything.
  - **Prefetch contention:** each agent tile and squad card prefetched a dynamic route at load, competing with `/proxy` on the same Node server.
- **Files changed:**
  - control-plane:
    - `provider_probe_cache.go`: per-URL probe cache. Results are fresh for 60 s; a stale result is served while one background probe refreshes it; a request waits only for a URL never probed.
    - `UpsertUser` (postgres): reads by issuer and subject first and writes only for a new user or a changed email, verification or name. The role stays app-managed.
    - `EnsureUserDefaultBudget`: a `NOT EXISTS` guard, so a user with a row costs one read.
  - web:
    - `auth.tsx`: `/auth/config` and `/proxy/auth/me` are fetched together. A session that can be refreshed now counts as signed in; the old `/auth/session` check said no to it. The token effect waits for the mode.
    - `useApi`: loading rather than an error before the session; an answer cache per identity and path (`apiCache.ts`) that shows the last answer at once, refreshes it, and shares in-flight reads (`refresh()` always refetches); older answers cannot overwrite newer ones.
    - `prefetch={false}` on tile, card and list links.
  - docs: `api-design.md`.
- **Commands:**
  - control-plane: `go vet ./...` is clean; httpapi, storage and auth tests pass; httpapi dashboard/probe/auth tests pass with `-race`.
  - storage: the full suite passes against local pgvector Postgres 16. The new upsert test fails on main's code.
  - web: `tsc` is clean; vitest passes 2080.
  - Names gate is clean.
  - Local check against the live API: a reload goes "Checking session…" straight to the app in about 0.25 s, with no token form, chooser or error banner. Navigation shows cached tiles in about 0.1 s.
- **Next:** PR; deploy web and api-server; then re-measure live.

## 2026-12-14 12:15 ACDT — S-417: local drill for the tool-call audit (Claude Code)

- **The drill:** new `scripts/security-drills/tool_events_drill.sh`, the local half of the ADR-0024 drills. It runs on one machine with no cluster.
  - **What it starts:** a throwaway pgvector Postgres container, the control plane built from the checkout (dev auth, loopback, 2 s reaper tick), and the agent runtime against a scripted model stub.
  - **Credentials:** generated per run and set through SQL, because the API never returns one. They are kept in mode-600 files and never printed.
  - **Scenarios:** CP outage mid-task, wrong fence, forged event after the close, CP down at `exec` (fail-closed), and a timeout during `exec sleep`. Every run also checks that no command text or written content reaches the stored rows.
- **Result:** 19/19 PASS.
  - **Mutation check:** a CP with `SKQUAD_TOOL_EVENTS_EXEC_FAIL_CLOSED=false` fails three scenario-4 checks, because `exec` ran while the CP was down.
- **Real finding:** the runtime does not drain its event queue on SIGTERM.
  - A pod stopped while its sender backs off after a CP blip loses the tail, and the honest execution reads `gap / missing_close`. The first run showed this.
  - Filed as **S-428**. The drill now waits for delivery before it stops the runtime.
- **Docs:** operator runbook section "Security Drill: Tool-call Audit (ADR-0024)"; implementation-status pointers.
- **Rollout on the k3s test cluster:**
  - Step 3 is verified live: the read route answers 200 with `not_reported` on an old task.
  - Sherlock pinned the runtime to `0.2.546`, plus the `full` flavor digest.
  - Step 4 (a real task with `exec`, `write` and `web_fetch`) needs a model grant for the e2e user, which is pending Ross.

## 2026-12-14 13:11 ACDT — S-422 Sonar round 3: findings from #495, #496, #499, #501

- Main (9a67974) was red again: 20 issues and 1 hotspot (95.2% reviewed). They came from #495 (S-420 CP), #496/#501 (S-426/S-427 web) and #499 (S-417 runtime).
- Go:
  - ConfirmPatternProblem → confirmCharProblem + confirmSegmentProblem.
  - "endpoint_config.base_url" is fieldEndpointBaseURL.
  - Hotspot: confirmation_display_test wrote U+202E literally; it is now the escape "‮".
- agent-runtime:
  - normalise_host → _host_input_ok/_split_host/_port_ok/_host_labels_ok. Old vs new matched on 300k inputs.
  - _invoke_background → _yield_ms + _settle_background.
  - _handle_task_via_subagent → _announce_task_subagent + _note_uncommitted.
  - _task_loop → _task_tool_round plus a flat error-round counter.
  - The repeated JSON headers moved into _request_headers with JSON_CONTENT_TYPE.
  - The port regex is now \d with re.ASCII (same matches).
  - Dropped the redundant UnicodeDecodeError (a ValueError) from three except clauses.
  - Three test asserts now use the specific unittest method.
- python:S5886 on _with_audit is marked false positive in Sonar, with the reason: dataclasses.replace keeps the type, and replace() is kept so new ToolResult fields carry over.
- web:
  - DiagnosticsPanel → BulkBar, DeadLetterTable, DeleteDialog, Notices, useBulkRun, useIndeterminate, listView, bulkNote, plus small predicates.
  - The dashboard's labels moved into usageLabels.
  - NotificationPreferencesPanel's toggle handler is hoisted (nesting).
  - Two || became orText, which keeps the empty-string fallback.
- Checks:
  - Go: vet, test (egresspolicy, httpapi).
  - agent-runtime: 864 unittest pass, coverage 91%.
  - web: tsc and vitest pass (2077 tests plus 5 new); the sonarjs rules are clean on the changed files.
## 2026-12-14 12:30 ACST — S-429 Dashboard provider health uses the credential check
- **Objective:** make the dashboard's provider dots agree with Settings > AI Models. Ross saw "Auth failed" on CNTR Anthropic API and open-ai in Settings while the dashboard showed both green.
- **Findings:**
  - The dashboard probe was an unauthenticated GET, so any answer, a 401 included, counted as online. Settings checks the model list with the stored key.
  - Live check: CNTR Anthropic API and open-ai both reject their stored keys (HTTP 401/403); Halogen accepts its key. The probe headers are correct (x-api-key plus anthropic-version, and Bearer).
  - The keys need replacing; Ross has to do that.
- **Files changed:**
  - control-plane:
    - the dashboard runs `checkProviderCredential` (the model list with the stored key, 2 s timeout, its own HTTP client) through the S-427 cache, now keyed per provider;
    - `DashboardProvider.health` gives the reason: connected, auth_failed, timeout, unreachable or provider_error;
    - a Settings recheck of the stored provider writes its result to the cache; editing, deprecating or deleting a provider forgets its entries, including a refresh in flight;
    - `errProviderUnreachable` sentinel added;
    - nosec comments updated for the new caller.
  - web: the provider cards show the reason ("Auth failed · $0.00") with Settings' labels, falling back to "offline" against an older API.
  - web, Ross's request: the AI providers section moves from the bottom of the dashboard to just under the metric cards, above Daily usage, as a one-line status strip.
  - docs: `api-design.md`.
- **Commands:**
  - control-plane: `go vet ./...` is clean; httpapi and storage tests pass; probe, dashboard and connectivity tests pass with `-race`; gosec high reports 0 issues.
  - web: `tsc` is clean; vitest passes 2081 in 148 files.
  - Names gate is clean.
  - Local screenshots of the new dashboard order in both themes.
- **Next:** PR; deploy web and api-server; live check.

## 2026-12-14 13:10 ACST — S-429 Probe cache single-flight and fixed error texts (Sherlock's conditions)
- **Objective:** meet Sherlock's two conditions for PR #503. First, concurrent dashboards must not each call a provider. Second, the error detail shown to members must not carry the provider's own words.
- **Files changed:**
  - control-plane `provider_probe_cache.go`: a key's first check is shared. Readers that arrive while it runs wait for it, and it runs on a context without the caller's cancellation. A caller whose request ends gets a failure for itself alone; it is not cached. `forget` also drops a first check in flight.
  - control-plane `provider_models.go`: `providerStatusError` carries the HTTP status code only, not the provider's reason phrase.
  - control-plane `dashboard.go`: `classifyDashboardCheckError` returns fixed texts only.
  - Tests: the cancelled-caller test is reworked; new tests cover concurrent first readers sharing one check, forget during a first check, and the fixed error texts.
  - docs: `api-design.md`.
- **Commands:** `go build`/`go vet` clean; the httpapi suite passes; probe, dashboard and connectivity tests pass with `-race` (3 runs); gosec high reports 0 issues.
- **Result:** the PR had a conflict with main, so no CI ran; main merged in.
- **Next:** CI; Sherlock review, merge, deploy web and api-server; live check.

## 2026-12-14 13:18 ACDT — S-428: the runtime drains tool events on SIGTERM (Claude Code)

- **The problem:** after a CP blip, the runtime's sender backs off for up to 30 s. A pod stopped in that window lost the queued tail, so an honest execution read `gap / missing_close`. The first run of the S-417 local drill exposed this.
- **The fix:** the runtime app now has a FastAPI lifespan that runs on SIGTERM through uvicorn.
  - It first stops the task loop, so no new claim starts during shutdown.
  - Then `tool_events.drain()` gives every queued event one last delivery, with the backoff ignored. One 5 s budget covers all executions, and it stops at the first failure.
  - The backoff check is skipped inside the send lock. Otherwise a flusher send that was in flight and failed (backing off again) would cancel the drain; review found this race.
- **What the drain does not cover:** it sends only what is already queued. An execution still running at SIGTERM, SIGKILL, node loss, or a CP still down at shutdown all still read `missing_close`. The docs say so.
- **Tests:**
  - 10 new unit tests, including the in-flight race. That test fails on the first version.
  - agent-runtime: 868 OK, coverage 91%.
- **Drill:**
  - Scenario 1 now stops the runtime right after the execution ends. `s1-drained` passes only when the tail was still queued at the stop and the drain delivered it; otherwise it reports INFO.
  - 21/21 PASS. Against main's runtime (no drain), `s1-drained` and `s1-complete` FAIL with `missing_close`.
  - Correction to the previous S-417 drill entry: that run was 21/21 after review, not 19/19.
- **Runbook:** a recovery line for a drill killed with SIGKILL (leftover `skquad-drill-pg-*` container and work dir).
- **Also found during the step 4 check on the k3s test cluster:**
  - Rotating an AI provider key never reaches the LiteLLM deployments until an admin runs "Reconcile gateway models". Filed as **S-430**.
  - The recorder side of step 4 is verified live: `open`/`close` recorded through the task-subagent path, verdict `complete`, nothing leaked. The tool-call part waits for the gateway to pick up the new OpenAI key.

## 2026-12-14 14:40 ACDT — S-431 Dashboard: platform health
- **Objective:** Ross's dashboard redesign: services, storage, active users, needs attention and recent errors in place of the per-squad agent sections. Design on the canvas (DashboardHealth / DashboardHealthMember). Sherlock reviewed the architecture first: approve with changes.
- **Files changed:**
  - control-plane:
    - `GET /dashboard/health` (`dashboard_health.go`): one platform-wide service-status cache (15 s, shared first read, stale while refreshing), storage, users active in the last 15 min (admins), access requests and undelivered messages, recent failures in the caller's squads, the caller's budget.
    - `kube/platform_services.go`: status from each service's Deployment and pods; tool-neutral fields.
    - config `SKQUAD_PLATFORM_SERVICES`.
    - storage: migration 0080 `users.last_seen_at` (auth paths stamp it at most every 5 min: in-memory throttle plus SQL guard), `PlatformStorage`, audit query `Actions`/`SquadIDs`.
  - chart:
    - `skquad.platformServices` helper renders the env list.
    - The api-server Role pins deployments get to those names and patch to the LLM gateway.
    - The browser and terminal namespaces get a Role + RoleBinding: get on their one Deployment, plus pods list.
    - `SKQUAD_LLM_GATEWAY_DEPLOYMENT` is set from the same helper.
    - New CI check `scripts/check_platform_services_template.sh`.
  - web:
    - Dashboard order: metric cards, Needs attention, Platform services beside AI providers and Storage, Daily usage, Recent errors (restrained red).
    - Users shows active in the last 15 min; Cost shows the month's pace.
    - The squad sections are removed.
    - `/agents?status=error` pre-filters.
    - The new sections stay hidden against an API without the endpoint.
  - docs: ADR-0026 (0024/0025 are taken on open branches), `api-design.md`, `data-model.md`.
- **Commands:**
  - control-plane:
    - `go vet ./...` and `go test ./...` pass.
    - Storage passes against local Postgres 16, including 0080.
    - Dashboard health and cache tests pass with `-race`.
    - gosec high: 0.
  - chart: all chart checks pass, the new one included; `helm lint` OK.
  - web: `tsc` clean; vitest passes 2104 in 150 files.
  - Names gate clean.
  - Local screenshots, admin and member, in both themes, with sample health data (the live API has no endpoint yet).
- **Next:** PR; Sherlock review, merge, deploy (chart, then api-server + web); live check.
## 2026-12-14 14:04 ACDT — S-424: llm-gateway on litellm 1.113.2; Python 3.13 and a baked-in Prisma toolchain (Claude Code)

- **Objective:** take the litellm bump Dependabot #380 proposes (1.103.2 → 1.113.2) without the startup failure it hit in CI (smoke test never ready in 180 s).
- **Causes found** (local podman, fresh Postgres 16):
  - On Python 3.14, `import prisma` takes ~55 s: litellm 1.113's schema (122 models, was 81) generates a 380k-line `prisma/types.py`, and 3.14 executes it ~14x slower than 3.13 (4 s). Not a .pyc issue: compile is 1.9 s. The proxy, the toolchain check and `prisma migrate deploy` each import it: 179–194 s per start, idle RSS 1.3 GB (chart limit 1 Gi).
  - The build installed Node for the Prisma CLI under `/root` (build runs as root); the runtime user looked under its own home, so every pod start downloaded Node again (~60 s, needs internet). Present on the current 1.103.2 image too.
- **Files changed:** `llm-gateway/Dockerfile` (python:3.13-slim; `PRISMA_NODEENV_CACHE_DIR`; build-time `prisma --version`), `llm-gateway/pyproject.toml` (litellm[proxy]==1.113.2), `.github/dependabot.yml` (skip python 3.14 for llm-gateway), `.github/workflows/ci.yml` (offline Prisma CLI check; orjson ignore comment re-checked), `llm-gateway/README.md`, `docs/llm-gateway.md` (§9 startup, migrations, rollback).
- **Result:** fresh DB ready in 24 s, restart on a migrated DB 19 s (1.103.2: 75 s fresh); idle 802 MB (1.103.2: 759 MB). Image unit tests 71 pass. End-to-end against both versions with a fake control plane: `/model/new|info|update|delete`, `/key/generate|update|delete` with the D7 `router_settings`, 403 for a model not on the key, 401 after delete, completion and forced fallback, metering payloads identical. Only difference: `/model/update` now persists `model_info` (`supports_vision`, `skquad_key_fp`); 1.103.2 ignored it. Rollback tested: 1.103.2 starts on the 1.113.2-migrated schema and serves its keys.
- **Release notes 1.103.2 → 1.113.2:** no action-required item applies (fallbacks already lists; no `rpm`; keyless only for ollama; no OPENAI_API_KEY on the gateway; no spend-log/customer API use; `drop_params: true`).
- **Next:** PR, Sherlock review, deploy (gateway image only; no chart change), live check of a completion and metering; close #380.

## 2026-12-14 15:30 Sherlock — S-431 review fixes (Sonar gate)
- **Objective:** clear the 15-issue Sonar scan on the PR head so main stays green after merge (same rule as S-422/#504).
- **Files changed:**
  - `storage/audit_query.go`: `QueryAudit` text clause split to `auditTextClause`; `::text[])` literal to `anyTextArrayCast` (S3776, S1192).
  - `kube/platform_services.go`: `applyPodTimes` split to `podRestarts`/`podLastRestart`/`podStarted` (S3776 28→).
  - `httpapi/dashboard_health.go`: `dashboardRecentErrors` squad names/ids split (S3776 16→).
  - `web/dashboard/page.tsx`: `HealthTop` component (attention + services row), `budgetsNearLimit` helper, `LimitBarProps` readonly; eslint-disable with reason for the intentional `Date.now()` render input (S3776, S3358, S6759).
  - `web/PlatformHealth.tsx`: `sub` built from two plain parts (S4624/S3358); version cell ternary (S6606).
  - `web/lib/dashboardHealth.ts`: `status`/`scope` typed `string` with doc comments (S6571 x3); `copyWord` extracted (S3358); `nearLimit` assertion dropped (S4325).
- **Commands:** `go vet` + `go test` (storage/kube/httpapi) pass; `tsc --noEmit` clean; `eslint` clean on the three files; full `vitest run` passes; `check_internal_names.sh` ok.

## 2026-12-14 17:05 ACDT — S-432 Outbox growth: heartbeat throttle and retention sweep

- Objective: the dashboard showed a 13.9 GB database. Groot's read-only queries found `kubernetes_outbox` at 14 GB / 4.39M rows (6.1 GB heap, 7.4 GB TOAST), created since 2026-09-01, never vacuumed; the 15 Gi Postgres volume was 96% full (679 MB free). `litellm` was 28 MB, agent memory 3 MB.
- Cause: every agent heartbeat (40 s per running agent) calls `SetAgentStatus`, which always enqueued a full `upsert_agent` payload. Older events are coalesced to `applied`, and nothing ever deleted applied rows (docs/data-model.md planned a prune that was never built).
- Files changed: `storage/outbox_retention.go` (new: `PruneKubernetesOutbox`, `RemirrorAgent`, the 10 min re-assert check, both stores), `storage/postgres.go` and `memory.go` (`SetAgentStatus` enqueues on a change, else at most once per 10 min), `storage/storage.go` (interface), `httpapi/outbox_retention.go` (new: sweep loop, 1000-row batches, 50 batches per sweep), `httpapi/budget_guard.go` (budget re-mirror uses `RemirrorAgent`, never throttled), `config/config.go` (`SKQUAD_OUTBOX_RETENTION_HOURS` 24, `SKQUAD_OUTBOX_SWEEP_INTERVAL_SECONDS` 900), `cmd/api/main.go`, tests, `docs/data-model.md`, `docs/operator-runbook.md` (new "Database Growth: Kubernetes Outbox" with a TRUNCATE-based one-off cleanup that writes almost no WAL). Also gofmt on `storage/memory.go` and `audit_query.go` (S-431 drift).
- Kept by the prune: pending/failed rows, every `delete_*` row (S-377 revive check) and the newest applied upsert per aggregate (`LatestAppliedAgentUpsert`, wake latency).
- Why throttle and not skip: the worker resolves the agent image and flavor resources at apply time, and no startup re-sync exists, so the per-heartbeat upsert was what rolled running agents onto a new image. A 10 min re-assert keeps that, about 15x fewer rows.
- Commands: `go vet ./...`, `go test ./... -count=1`, storage suite on local Postgres, `-race` on the new httpapi tests, gosec high (0), names gate; the runbook SQL on a throwaway local DB (60,004 rows / 20 MB to the 7 kept rows / 64 kB).
- Next: Ross approves the one-off cleanup in the test cluster (Groot), then Sherlock reviews, merges and deploys api-server.
- 2026-12-14 20:10 ACDT, follow-up: Groot's breakdown showed the bursts were not heartbeats. On 2026-12-08 one agent wrote 190,327 rows (about 20 a second, all `status=blocked`). Cause: `hasReadyWork` counted dependency-blocked to-dos, so `/agents/me/work/wait` returned at once, the S-278 claim found nothing, `syncAgentStatusFromPendingWork` re-mirrored "blocked", and the runtime looped without sleeping. Fixed in both stores (same predicate as `claimTodoTask`). Also fixed `taskDependencyRef` scanning 4 of the 5 `taskDepRefColumns` (since S-300), which made Postgres `AddTaskDependency` return an error after committing. The runbook cleanup is now two steps (lock-free id scan, then a short locked truncate), because the test-cluster Postgres has 1 CPU / 512Mi; tested on a throwaway DB including a pending row added between the steps. Keep-set on the cluster: 81 rows / 112 kB.

## 2026-12-14 19:46 ACDT — S-376 PR-1: browser-proxy hardened to run as a shared Deployment (Claude Code)

- **Objective:** S-376 (Ross's decision 2026-12-14): replace the per-pod browser-proxy sidecar with one shared browser-proxy Deployment (HPA 2–6) that every browser pod must use. PR-1 makes the proxy image fit for that; the chart (PR-3) and operator (PR-2) follow. Sherlock approved the design (label-split skew bridge, PriorityClass-scoped quota).
- **Files changed:** `browser-proxy/internal/proxy/proxy.go`, new `server.go`, `server_test.go`, `proxy_test.go` (gofmt only), `cmd/browser-proxy/main.go`, `browser-proxy/README.md`.
  - http.Server with ReadHeaderTimeout 10 s, IdleTimeout 120 s, 64 KiB headers (no Read/WriteTimeout, which would cut tunnels).
  - Origin-form `GET /healthz` and `/readyz` (503 after SIGTERM), no audit line; absolute-form `GET http://x/healthz` still goes through the guard.
  - `client=<ip>` in every audit line (attributes a connection to a browser pod).
  - SIGTERM: readiness fails, tunnels still accepted for 5 s, then the listener closes, new tunnels get 503, open tunnels get 25 s, the rest are closed. `http.Server.Shutdown` does not track hijacked conns, so tunnels are tracked separately.
  - Tunnels: per-tunnel idleness (a one-way stream stays open while bytes flow), write deadlines, half-close on a clean EOF, close both sides on idle or error.
  - Plain-HTTP upstream keep-alives off, so no upstream connection is shared across agents.
- **Commands:** `go vet ./...`; `go test ./... -race -count=1 -coverpkg=./...` ×3 green; coverage 76.0% → 83.0% (gate 74%). Negative checks: the delay test fails when tunnels are refused during the delay, and the one-way stream test fails when per-direction idleness is restored.
- **Result:** Adversarial review (2 lenses + verifiers) confirmed 2 defects in the first draft, both fixed with regression tests: CONNECTs refused during the shutdown delay, and idle half-close cutting one-way streams after 120 s. Sherlock's extra ask (smuggled origin-form requests never proxied) is covered by a test.
- **Next:** PR-2 operator shared-proxy mode, PR-3 chart + CI shape check + drill + ADR-0027. After the proxy image is pinned, a small chart PR switches the proxy probes to httpGet `/healthz`/`/readyz` with a 2–3 s `preStop.sleep`.

## 2026-12-14 19:50 ACDT — S-376 PR-2: operator shared browser-proxy mode (Claude Code)

- **Objective:** S-376 PR-2. Per-agent browser pods can use the shared browser-proxy Deployment instead of a sidecar. Inert until the chart sets the new env (PR-3, behind `browserService.proxy.enabled`).
- **Files changed:** `operator/internal/controller/browser.go`, `browser_config.go`, new `browser_shared_proxy_test.go`, `operator/cmd/manager/main.go` (logs the proxy mode), `docs/browser-per-agent.md` §3.2.
  - New env `SKQUAD_BROWSER_SHARED_PROXY_URL` (`http://host:port`; https, credentials, path, query and loopback are rejected, and an invalid value disables per-agent create like any other bad config).
  - Set: the pod has only the `browser-service` container, `BROWSER_PROXY` is the URL, and the pod template (never the immutable selector; a cloned map) carries `skquad.io/browser-egress=proxy`, which the chart's NetworkPolicy keys on. The proxy image and port are then not required.
  - Unset: pods are byte-identical to today.
- **Commands:** `go vet ./...`; `go test ./... -coverpkg=./...` green, coverage 82.45% (gate 78%).
- **Result:** Tests cover the one-container pod, the label on the template only, the selector unchanged across an in-place sidecar → shared → sidecar move, no map aliasing, URL validation, and fail-closed env parsing. The adversarial review (2 lenses + verifiers) confirmed that a trailing `/` passed validation, but Chromium drops such a proxy rule (`ERR_NO_SUPPORTED_PROXIES`). Fixed: the URL is canonicalised to `http://host:port` and the host must be a DNS name; `0.0.0.0`, `[::]`, `127.1`, `localhost.`, `*.localhost`, zones, IP literals, empty query or fragment are refused, and errors never echo the input. Docs now say that an invalid URL removes existing browsers (fail closed) and that Online does not cover the shared proxy. 24 bad URL forms tested.
- **Next:** PR-3 chart, then rollout: Groot flips the flag, Sherlock pins the operator, and per-agent browsers are recreated once with proxy-only egress.

## 2026-12-14 20:25 ACDT — S-376 PR-3: chart shared browser-proxy Deployment, drill, ADR-0027 (Claude Code)

- **Objective:** S-376 PR-3. Behind `browserService.proxy.enabled` (default false), run one browser-proxy Deployment (HPA 2–6, PDB) and let browser pods egress only through it. Ross decided the design; Sherlock approved it in architecture review with conditions, all met here: the CI check asserts the exact `DoesNotExist` key by evaluating selectors, the drill gives FAIL for labelled pods and INFO for legacy pods, a cleanup card with a deadline is filed, a DNS-narrowing card is filed, and shared pods' `component=browser-service` is asserted.
- **Files changed:**
  - Chart: new `templates/browser-proxy.yaml` (Deployment component=browser-proxy, no replicas, restricted, tcpSocket probes, anti-affinity, maxUnavailable 0; Service; HPA 2–6 on CPU 70% with scale-down 1 pod/5 min; PDB maxUnavailable 1); `browser-networkpolicy.yaml` (legacy public egress now `DoesNotExist` on `skquad.io/browser-egress`; new via-proxy egress, proxy ingress and proxy egress policies); `browser-service-deployment.yaml` (no sidecar, `BROWSER_PROXY`, egress label, no service links); `operator-deployment.yaml` (`SKQUAD_BROWSER_SHARED_PROXY_URL`; sidecar env kept for older operators); `browser-per-agent.yaml` (quota `skquad-browser-per-agent-pods` scoped to the browser PriorityClass); `_helpers.tpl`; `values.yaml`.
  - CI: new `scripts/check_browser_proxy_template.sh`, run in the Helm chart job.
  - Drill: `bypass_suite.sh` reads each pod's `BROWSER_PROXY` and egress label from the pod spec; `browser->internet-direct` is FAIL for labelled pods and INFO KNOWN-GAP for legacy sidecar pods; new `browser->proxy-denies-private` (requires the proxy's own 403 body) and `nonpeer->browser-proxy` (from the non-peer position, which has no egress policy, so only the proxy's ingress policy can block it); `agent->browser-proxy` is INFO only.
  - Docs: new ADR-0027 and index; `tg6-browser-protocol.md` §5 and §7; `security-threat-model.md` T12 and §5 (new DNS and attribution residuals); `implementation-status.md`; `browser-per-agent.md` (quota, network policies); `operator-runbook.md` (new "Shared Browser Proxy" section: rollout, rollback, triage, audit lines); `ARCHITECTURE.md`; `browser-service/README.md`.
- **Commands:** `helm lint`; `BASE_REF=origin/main bash scripts/check_browser_proxy_template.sh` all pass (flag-off renders byte-identical to main in shared and per-agent modes); `check_browser_per_agent_template.sh`, `check_runtimeclass_template.sh` and `check_internal_names.sh` pass; `bash -n bypass_suite.sh`.
- **Result:** Flag off: no rendered change. Flag on: proxy objects, one-container shared pod, label-split policies, scoped quota. The adversarial review (2 lenses + verifiers) confirmed 6 findings, all fixed: the rollout order now pins the S-376 proxy image first (otherwise the old one-client sidecar image would serve every agent); `agent->browser-proxy` was vacuous (agent pods are already locked down), so a non-peer check was added; the shape check did not walk the proxy egress rules or require the via-proxy DNS and proxy rules (now exhaustive, with 4 mutation self-tests including a DoesNotExist key typo); `proxy-denies-private` accepted any 403; and the turn-off runbook text was wrong.
- **Next:** Merge PR-1 (#509) and PR-2 (#510). Rollout on the k3s test cluster: Sherlock pins the S-376 proxy image, Groot flips `browserService.proxy.enabled` (same values change), Sherlock pins the operator (per-agent pods recreate once), then a quick live check and the bypass drill. Then S-433 cleanup and S-435 probes.

## 2026-12-14 22:23 ACDT — S-376 rollout on the k3s test cluster (Claude Code, from Sherlock's report)

- **Objective:** turn on the shared browser-proxy (#509, #510, #511) on the k3s test cluster.
- **Change:** k3s-cluster `1bc2cd6` (Sherlock, applied with Groot): `browserService.proxy.enabled: true` and every skquad tag 0.2.557 → 0.2.559 (operator with `SKQUAD_BROWSER_SHARED_PROXY_URL`) in one values commit, so per-agent browser pods were recreated once. ArgoCD Synced/Healthy.
- **Live check (Sherlock):** `skquad-browser-proxy` 2/2 ready on two nodes; HPA reads CPU (1%/70%), 2–6; PDB maxUnavailable 1; only the `skquad-browser-per-agent-pods` quota. A woken per-agent browser pod had one container, the `skquad.io/browser-egress=proxy` label and `BROWSER_PROXY` = the shared Service, and loaded a public page through the proxy.
- **Drill (admin run of `bypass_suite.sh`):** 64 PASS, 0 FAIL. `browser->internet-direct` PASS (exit 7, blocked), `browser->proxy-allows-internet` PASS (200), `browser->proxy-denies-private` PASS (403 destination blocked), `nonpeer->browser-proxy` PASS. INFO only for checks that are by design or need a live session or the UI.
- **Next:** S-376 to in-review (done); S-433 cleanup, S-434 DNS narrowing, S-435 probes.

## 2026-12-14 22:35 ACDT — S-436 themed dropdowns replace native selects (Claude Code)

- **Objective:** Ross: the native browser dropdown lists clash with the light theme. Make every dropdown look and behave like the Dashboard date range picker.
- **Files changed:**
  - New `web/src/components/Select.tsx`: a button (role combobox) that shows the choice and opens a themed list (listbox/option), styled like the range picker. Keyboard: arrows, Home/End, PageUp/PageDown, Enter/Space, Escape (stops there, so a modal stays open), Tab, type-ahead. Supports a placeholder, disabled options and groups (the old `<optgroup>`). The list is portalled into the nearest `<dialog>` (or body) so it stays out of the field's `<label>` (accessible name, label click-through) and stays live inside a modal; it is a `popover="manual"` element placed with `position: fixed`, so it is never clipped and flips above the button near the bottom of the screen.
  - All 35 native `<select>`s in 20 files now use it (agents, squads, audit chips via a `bare` variant, inbox, notifications, pager, settings, agent settings and grant dialog, board, task page, diagnostics, grants, resource panels, prompt templates, platform settings, agent form).
  - `globals.css`: `.select*` styles; toolbar width rules moved from `select` to `.select`; the audit chip focus ring now shows for keyboard focus only; `color-scheme` follows the chosen theme, so what the browser still draws (date pickers, the two datalist suggestion lists, scrollbars) matches the page.
  - Tests: new `Select.jsdom.test.tsx` (11 cases); `web/src/test/select.ts` helpers (`chooseOption`, `pickOption`, `optionLabels`, `selectedValue`) replace `userEvent.selectOptions` in 17 test files; three assertions that would have passed vacuously against a closed list were rewritten. `vitest.config.ts` coverage includes both new files.
  - Sonar follow-up: the list uses `div`s with the APG roles (groups are `role="group"` sections); the "use the native element" rule hits on the combobox, listbox, option and group lines carry `NOSONAR` with the reason, as `SplitHandle.tsx` does; `color-scheme` moved into the existing theme blocks (no duplicate `:root`); GrantForms label without a nested template literal.
- **Commands:** `npx tsc --noEmit -p .`; `npx vitest run --coverage` (151 files, 2121 tests pass; Select.tsx 93% lines); `scripts/check_internal_names.sh`; Playwright against the local UI (k3s test cluster API), light and dark: agents filter, audit chips, board New task modal (Escape closes only the list, the modal stays open), agent settings (list flips up near the save bar); 0 page errors.
- **Result:** No native dropdown list is left in the web app. The two `<datalist>` inputs (model name, tool name) stay native free-text fields; with `color-scheme` set they follow the theme.
- **Next:** Review, merge, deploy (web image only).

## 2026-12-14 22:50 ACDT — S-433: remove the legacy browser-proxy sidecar path (Claude Code)

- **Objective:** ADR-0027 D3 cleanup, due within one release of the S-376 operator pin (Sherlock's review condition). The pin landed in k3s-cluster `1bc2cd6` (0.2.559) and the drill passed, so the skew bridge goes.
- **Files changed:**
  - Chart: `browserService.proxy.enabled` removed (an explicit boolean false fails the render; true or null is a no-op); `browser-proxy.yaml` renders whenever `browserService.enabled`; `browser-networkpolicy.yaml` drops the legacy public 80/443 policy `skquad-browser-egress` and its `DoesNotExist` split, so a browser pod without the egress label has no egress at all; `browser-service-deployment.yaml` has no sidecar; `operator-deployment.yaml` no longer renders `SKQUAD_BROWSER_PROXY_IMAGE`/`_PORT`/`_RESOURCES`; `browser-per-agent.yaml` always uses the PriorityClass-scoped `skquad-browser-per-agent-pods` quota; `perAgent.proxyResources` and the `skquad.browserSharedProxy` helper removed; comments updated.
  - Operator: sidecar container, `ProxyImage`/`ProxyPort`/`ProxyResources` and their env removed; `SharedProxyURL` required (missing or invalid: per-agent create disabled, cleanup keeps working). Tests rewritten: one container, in-place move of a hand-built sidecar Deployment, old-chart env ignored or fail-closed.
  - CI: `check_browser_proxy_template.sh` (legacy policy and sidecar env must be absent, unlabelled pods get no egress, the removed flag fails or is a no-op, default-deny allows nothing, new self-tests for a browser public-egress policy and a namespace-wide allow); `check_browser_per_agent_template.sh` (egress policy keys on the label, CIDR excludes on the proxy egress, quota formula without the proxy).
  - Drill: `bypass_suite.sh` FAILs a browser pod without the egress label (`browser-pod-egress-label`); the INFO KNOWN-GAP branch is gone; a pod that disappears mid-drill is INFO, not FAIL.
  - Docs: ADR-0027 (D3 done) and index, runbook (Shared Browser Proxy section: upgrade, rollback with `proxy.enabled: true` kept, checks), `browser-per-agent.md`, `tg6-browser-protocol.md`, `security-threat-model.md`, `implementation-status.md`, `tool-gateway.md`, READMEs; sidecar wording in browser-proxy and browser-service comments.
- **Commands:** `go vet ./...` and `go test ./... -count=1` (operator coverage 81.9%, gate 78%; browser-proxy green); every CI check script locally (all pass); `helm lint`; renders with the flag unset, true, null, string "false" and false.
- **Result:** Skew: the new chart works with the 0.2.559 operator on the cluster (it reads only the shared URL in this mode), and the new operator renders the same pod spec, so pinning it recreates nothing. Adversarial review (2 lenses + verifiers) confirmed 9 findings, all fixed: a pod gone mid-drill was a false FAIL; the shape check ignored namespace-wide allow policies (`podSelector: {}`), now caught; a null flag failed the render; the runbook's rollback advice would have reopened the bypass (the S-376 chart defaults the flag to false); and five stale doc or comment statements.
- **Next:** Sherlock reviews and merges; the chart syncs right away (operator 0.2.559 is fine with it), then the operator pin and a drill run. Then S-435 (probes) and S-434 (DNS narrowing; needs Groot to confirm the CoreDNS pod label).

## 2026-12-14 22:59 ACDT — S-435: httpGet probes and preStop sleep for the shared browser-proxy (Claude Code)

- **Objective:** S-376 follow-up. The hardened proxy image (S-376 PR-1, `/healthz`, `/readyz`, graceful drain) is pinned on the k3s test cluster (0.2.559), so the chart can probe the endpoints and cover the endpoint-removal race.
- **Files changed:** `charts/skquad/templates/browser-proxy.yaml` (readiness httpGet `/readyz`, liveness httpGet `/healthz` on the proxy port; `lifecycle.preStop.sleep` of `browserService.proxy.preStopSleepSeconds`, default 3 s, rendered on Kubernetes 1.30+ only; the render fails if `terminationGracePeriodSeconds` (40) is not above preStop + 30 s, or the sleep is not a whole number 0..10, which a review found was silently treated as 0); `values.yaml`; `scripts/check_browser_proxy_template.sh` (asserts the probes, the sleep on 1.35 and its absence on 1.29, the grace-period guard; renders pinned to Kubernetes 1.35.0 because Helm's default depends on its build); ADR-0027 (follow-up done), `browser-proxy/README.md`.
- **Commands:** `bash scripts/check_browser_proxy_template.sh` (all pass; a negative run without the 1.29 pin fails as expected); renders on 1.35.5 and 1.29.0; grace period 33 fails, preStop 0 with grace 31 renders.
- **Result:** Chart-only; stacked on S-433 (#516). The image already serves both paths (origin-form only, so they are not a way through the proxy). Kubelet probes reach the pod under the proxy ingress policy the same way the tcpSocket probes did (the node is admitted for probes).
- **Next:** PR after #516 merges; on sync the proxy Deployment rolls one replica at a time (maxUnavailable 0).

## 2026-12-14 23:20 ACDT — S-434: browser and proxy DNS egress narrowed to the CoreDNS pods (Claude Code)

- **Objective:** S-376 follow-up (ADR-0027, Sherlock's review). DNS to all of kube-system on 53 was the only browser-pod egress that does not pass through the shared proxy. Narrow it to the cluster DNS pods.
- **Live facts (Groot, read-only, via Sherlock):** the k3s CoreDNS pods carry `k8s-app=kube-dns` (2 replicas in kube-system); the `kube-dns` Service targets 53/UDP and 53/TCP, plus 9153 metrics, which must stay closed.
- **Files changed:** `charts/skquad/templates/browser-networkpolicy.yaml` (the DNS peer of the browser via-proxy egress and of the proxy egress is now namespace kube-system AND pods `k8s-app=kube-dns`, the same peer the terminal-service policy already uses); `scripts/check_browser_proxy_template.sh` (`dns_rule` requires the pod selector; two self-tests for a DNS rule open to all of kube-system); `scripts/security-drills/bypass_suite.sh` (new `browser->kube-dns-metrics`: a CoreDNS pod's 9153 must be blocked from every browser pod; INFO when the run cannot read kube-system pods); docs: threat model §5 (DNS residual: narrowed; tunnelling through CoreDNS upstream forwarding remains), ADR-0027 (follow-up done), `tg6-browser-protocol.md` §7, `browser-per-agent.md`, `implementation-status.md`, runbook drill table.
- **Commands:** `check_browser_proxy_template.sh`, `check_browser_per_agent_template.sh`, `check_internal_names.sh`, `check_docs_freshness.sh` pass; `bash -n bypass_suite.sh`.
- **Result:** Chart-only plus drill. On sync both policies tighten in place; DNS keeps working because the peer matches the CoreDNS pods the kube-dns Service routes to. A cluster whose DNS pods lack `k8s-app=kube-dns` (or that uses NodeLocal DNSCache) would lose browser DNS; the terminal-service policy already assumes the same label.
- **Review:** reviewer + verifier confirmed 2 nits, both fixed: the shape check ignored `endPort` (a port range on the DNS, proxy or public rules passed; now ports are compared exactly, with two self-tests), and the docs read the new drill check as proof of the peer narrowing (it only shows the DNS rule opens nothing but 53 on CoreDNS; the CI check enforces the peer).
- **Next:** PR, then a live check (one agent browses, so DNS still resolves) and the drill (`browser->kube-dns-metrics` PASS).

## 2026-12-14 23:46 ACDT — S-430: a provider key rotation reaches the LLM gateway (Claude Code)

- **Objective:** Rotating a provider's API key (`PATCH /registry/ai-providers/{id}`) stored the new key, but every gateway deployment built from that provider kept serving the old one until someone ran "Reconcile gateway models". A base URL or kind change never reached the gateway at all, and reconcile could not see it.
- **Files changed:**
  - `control-plane/internal/httpapi/provider_gateway_sync.go` (new): after a provider update that sets or clears the key, or changes the base URL or kind, every ACTIVE model of the provider whose stored fingerprint differs is rewritten with `/model/update` and re-stamped, then the gateway reloads once. Best effort: the provider is saved first, so failures are reported (`updated`, `unchanged`, `missing`, `failed`, `ambiguous`, `error`) and never fail the request. Audited as `gateway.models.provider_sync` on every run.
  - `gateway_deployments.go` (new): the deployment fingerprint now covers the LiteLLM model, the base URL and the key (S-303 hashed the key only), so reconcile repairs a failed or old base URL or kind change like a key rotation. The sync finds a model's deployment by name as the model reconcile does; when another active model (another provider) has the same name it rewrites nothing for that model and reports it, because `/model/info` cannot say which provider wrote which deployment. Reconcile keeps its name handling from before.
  - `litellm_client.go`: `/model/update` always sends `api_key` (empty when cleared), because LiteLLM merges `litellm_params` and an absent key kept the old one.
  - `server.go` `updateAIProvider`: keeps a copy of the provider before the update and returns `gateway_models` with the provider.
  - Web: `formatProviderGatewaySync` in `lib/aimodels.ts`; the provider Edit dialog passes the outcome to the AI Models tab notice ("Provider saved. 2 model(s) now use the new provider settings.", with warnings naming models that still use the old settings, are not set up, or are ambiguous).
  - Tests: 12 Go tests in `provider_gateway_sync_test.go` (rotation, same key, base URL, kind, rename, key clear, deprecated model skipped, failed update and unreadable deployment list repaired by reconcile (2 subtests), early failure audited, missing deployment, a name shared with another provider's active model left alone); the fake gateway now stores `litellm_params` per deployment with LiteLLM's merge, lists them without the key, can list extra same-name deployments and fail `/model/info`. S-303 reconcile tests updated for the new fingerprint. Web unit tests for the formatter and a settings-page test for the notice.
  - Docs: `llm-gateway.md` §4a (deployment fingerprint, same-name deployments, provider update; reconcile now describes `rekeyed`), `web-app-ux.md`, `data-model.md`, `implementation-status.md`.
- **Commands:** `go vet ./...` and `go test ./... -count=1 -cover` in control-plane; negative runs: sync disabled (every sync test fails except rename, which passes as it should), key-clear fix reverted (the clear test fails), key-only fingerprint (base URL, kind and repair tests fail), shared-name guard off and no reload after a write (each caught); `npx tsc --noEmit -p .`; `npx vitest run`; `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- **Result:** A key rotation, key clear, base URL or kind change in Settings takes effect in the gateway on save. An adversarial review (2 lenses + verifiers) confirmed 3 important findings, all fixed: a failed base URL change was only repairable on one failure path (fixed by the wider fingerprint), same-name deployments could take another provider's key, and a cleared key stayed in the gateway (explicit empty key). Two more reviews showed that handling same-name deployments inside S-430 kept trading one problem for another: matching by `litellm_params` model and base URL could still cross-write between two accounts of one vendor, and rewriting every same-name deployment changed reconcile in ways that stopped it registering or reloading where it used to. So S-430 leaves reconcile's name handling as it was and only adds the shared-name guard to the automatic sync; S-437 (deployment id per model, delete on deprecate/delete) is the real fix. Also fixed 7 nits: early failures were not audited, a `*` model name in the notice, `unchanged` hid a missing deployment, doc wording, WORKLOG count, a test message, and missing tests. No schema or chart change; api and web images only. After the deploy, the first "Reconcile gateway models" rewrites every deployment once (new fingerprint) and restarts the gateway once; that also fixes any base URL change made before S-430.
- **Follow-up:** S-437 (track the deployment id per model; remove deployments of deprecated or deleted models; the model PATCH path still takes the first same-name deployment).
- **Next:** PR, Sherlock review and deploy; live check: run the model reconcile once, rotate a provider key on the k3s test cluster, see the notice and a working chat.

## 2026-12-15 01:16 ACDT — S-437: each model owns its gateway deployment by id (Claude Code)
- **Objective:** S-430 follow-up, design agreed with Sherlock on the card. LiteLLM keys deployments by id and routes a name to every deployment with it, but skquad found a model's deployment by name. Model names are unique per provider only, and deprecate/delete never removed deployments, so one name could have several, and a write could reach the wrong one. Store the id per model, find deployments by id, remove them with the model.
- **Files changed:**
  - `storage/migrations/0083_ai_model_gateway_deployment_id.sql` (new; 0080–0082 were taken on main): `ai_models.gateway_deployment_id TEXT NOT NULL DEFAULT ''`. Postgres and memory stores insert, update and scan it; `SetAIModelGatewayKeyFingerprint` became `SetAIModelGatewayDeployment(id, deploymentID, fingerprint)`.
  - `httpapi/gateway_deployments.go`: `gatewayDeploymentIndex`. A stored id resolves by id only (gone means missing). A row without an id (from before S-437): no unclaimed deployment of the name means missing; exactly one, with no other id-less active row of the name and not the embedder's name, is adopted and always rewritten with the row's own settings; anything else is ambiguous and never written. Ids still stored on deprecated rows (a failed delete) are never adopted. `stale()` (names whose every active model is resolved, never the embedder's), `retiredDeployments()`, `extras()`.
  - `gateway_models.go`: create stores the id; PATCH updates or renames the model's own deployment (ambiguous refused, 502). Reconcile registers missing and ambiguous rows (a fresh deployment of their own), rewrites drifted and adopted ones, removes stale and retired deployments (`removed` in the report), lists extras, reloads once.
  - `provider_gateway_sync.go`: S-430's sync by id; adopted deployments always rewritten.
  - `gateway_model_removal.go` (new): deprecate and delete do a best-effort `/model/delete` of the model's own deployment, reload, clear a deprecated row's id, audit `gateway.models.remove`; the cascade report carries `gateway_deployment` (`removed`/`none`/`kept: <reason and what removes it>`). Never by name for a deprecated row without an id, never an id an active row stores.
  - Web: deprecate notice warns on a kept deployment; reconcile result lists removed deployments; provider-save ambiguous wording points to the reconcile; Platform tab hint says reconcile also removes leftovers.
  - Docs: `llm-gateway.md` §4a (deployment id, deprecate/delete, reconcile, upgrade, multi-replica window), `data-model.md`, `web-app-ux.md`, `implementation-status.md`.
- **Tests:** 21 Go tests in `gateway_deployment_id_test.go` (fake gateway keeps same-name deployments side by side like LiteLLM), storage round-trip for both stores. `go vet ./...`; `go test ./... -count=1 -cover` with `SKQUAD_TEST_DATABASE_URL` on a throwaway local pgvector/pg16 container (httpapi 80.0%, storage incl. Postgres pass); web `tsc` and `vitest` (151 files / 2134 tests); `check_internal_names.sh`, `check_docs_freshness.sh`.
- **Negative checks:** 16 mutations, each caught by a test: create not storing the id, stored id ignored, stale removal off or ignoring unresolved names, legacy guard off, deprecate/delete not deleting, Postgres update dropping the column, missing-before-ambiguous order, adoption shortcut back (reconcile and sync), ambiguous not provisioned, retired adoptable, retired not removed, removal ignoring an active claim, embedder name stale or adoptable.
- **Review:** two adversarial rounds (2 reviewers + 2 verifiers each). Round 1 confirmed 7 (2 important: two id-less same-name rows with no deployment were never registered; adoption trusted the row's fingerprint, so a row could keep another provider's leftover deployment). All fixed; round 2 confirmed them fixed and found 4 nits (embedder-name leftovers unreported, deprecate "kept" advice, docs overstating what the first reconcile removes, Platform hint), all fixed. One plausible point kept as documented: with 2 gateway replicas a create-then-delete in one pass can leave the other replica without the model until its config sync or the rollout restart (the rename path on main has the same window).
- **Deviation from the agreed design (for review):** instead of leaving an ambiguous row alone, reconcile gives it a fresh deployment and then removes the old ones of the name; nothing is written to a deployment that cannot be told apart.
- **Result / deploy impact:** migration adds a defaulted column (old image ignores it). After deploy, the first model reconcile gives every active model an id, rewrites adopted deployments once and removes leftovers under active names (one gateway restart). Leftovers under other names stay as extras.
- **Next:** PR, Sherlock review; live check: reconcile once, read `removed`/`extras`, deprecate a test model and see its deployment gone.
## 2026-12-15 01:28 ACDT — S-393: set the virtual-key path env only with its mount (Claude Code)
- **Objective:** the operator set `SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH` on every agent pod, but mounts the virtual-key Secret only when `spec.virtualKeySecret` is set. An agent without a virtual key got a secret-like path env pointing outside every Secret mount, which `secret_probe.sh` FAILs.
- **Files changed:**
  - `operator/internal/controller/agent_controller.go`: the env var is appended only when `spec.virtualKeySecret` is set, in the same position as before, so pods of agents with a key get an identical template. New const `virtualKeyMountPath` is used by both the env and the mount.
  - `operator/internal/controller/agent_controller_test.go`: `TestAgentEnvVirtualKeyPathOnlyWithMount` (with a key the env equals the mount path; without one there is no mount and no env) and `TestAgentReconcilerOmitsVirtualKeyPathWithoutSecret` (a reconciled Deployment for an agent without a key has neither). The existing `TestAgentReconcilerCreatesDeployment` covers the with-key Deployment.
  - Docs: `docs/agent-runtime.md` env table, `docs/operator-runbook.md` secret-probe section, `operator/README.md`.
- **Commands:** in `operator`: `gofmt -l`, `go vet ./...`, `go test ./... -count=1` (182 PASS, 0 FAIL). Negative runs: env always set (both new tests fail); env never set (`TestAgentEnvVirtualKeyPathOnlyWithMount` and `TestAgentReconcilerCreatesDeployment` fail); fix restored. `bash scripts/security-drills/tests/secret_probe_test.sh` (21 passed), `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- **Result:** agent pods without a virtual key no longer carry the variable; the runtime falls back to the same default path (`DEFAULT_VIRTUAL_KEY_PATH`), so no runtime change. Operator image only; no chart or CRD change. On rollout, Deployments of agents without a virtual key change once (one env var removed), so those pods restart once; agents with a key are untouched.
- **Next:** review and merge; after the operator image deploys, the next security drill should show no `SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH` FAIL for agents without a key.
## 2026-12-15 01:57 ACDT — S-377: operator reports Orphaned for Agent CRs whose squad is gone (Claude Code)

- **Objective:** the follow-up agreed with Sherlock on S-377 (no CP sweep). Two Agent CRs outlived their squad on the k3s test cluster; the operator retried a reconcile that could never succeed and left them showing Ready (ScaledToZero), so a drill picked one as a real agent.
- **Files changed:** `operator/internal/controller/agent_orphan.go` (new: uncached namespace check, `markAgentOrphaned` sets phase `Orphaned`, `Ready=False`, an `Orphaned` condition with reason `SquadNotFound`, one warning event per transition, 10-minute requeue; `mapSquadToOrphanedAgents` wakes only the orphaned agents of a Squad CR that appears); `agent_controller.go` (`findSquadNamespace` says whether a Squad CR matched; the orphan check runs after the browser step and before any squad-namespace write; the Orphaned condition is removed once the agent reconciles normally; Squad watch); `api/v1/types.go` (phase constants); tests `agent_orphan_s377_test.go` (8 tests: gone, terminating, Squad present, fallback namespace present, recovery, deletion still completes, uncached reader, read error is not orphaned) and two existing tests given their fallback namespace; docs `deployment-operator.md` §4, `operator/README.md`.
- **Commands:** in `operator`: `gofmt -l`, `go vet ./...`, `go test ./... -count=1` (all pass). Negative check: orphan branch disabled → 3 orphan tests fail. The work was interrupted by a reboot and finished by hand; the recovery test caught a missing condition removal, now fixed.
- **Result:** an orphaned Agent CR shows `Orphaned` / Ready=False instead of a stale Ready, without hot retries. Nothing is deleted automatically. Operator image only; phase is a free string in the CRD, so no chart change. A per-agent browser pod of an orphaned agent is left to the browser step's own rules.
- **Next:** review and merge; after the operator image deploys, `kubectl get agents` should show no Orphaned rows on the k3s test cluster (the two known orphans were deleted on 2026-12-12).

## 2026-12-15 01:59 ACDT — S-378: the api-server gets the drift ingest token from the chart (Claude Code)

- **Objective:** With `terminalService.drift.enabled` the drift-check CronJob sent a bearer the api-server never had (it only got `SKQUAD_DRIFT_INGEST_TOKEN` through a manual `apiServer.extraEnv`), so every drift report got 503 `drift_ingest_unconfigured`. Give both sides one Secret, and refuse a drift render without a token.
- **Files changed:**
  - `charts/skquad/templates/_helpers.tpl`: `skquad.driftEnabled` (terminal and drift on), `skquad.driftIngestTokenSecretName` (pre-created `ingestTokenSecret.name`, else `<terminal-service>-drift-token`; fails the render with no token or an empty key), `skquad.apiServerExtraEnvSetsDriftToken`.
  - `api-server-deployment.yaml`: `SKQUAD_DRIFT_INGEST_TOKEN` from that Secret name and key (`optional: true`), only with drift on and not already set in `apiServer.extraEnv`; `checksum/drift-ingest-token` rolls the api-server when the token, name or key changes.
  - `terminal-drift-cronjob.yaml`: uses the helper; an inline token is rendered in the terminal namespace and the release namespace (once when they are the same), because a secretKeyRef cannot cross namespaces.
  - `values.yaml` and `charts/skquad/README.md`: the token is required with drift; a pre-created Secret must exist in both namespaces.
  - `scripts/check_internal_listener_template.sh` case 11: inline, pre-created, same namespace, extraEnv wins, drift off, terminal only, drift without terminal, three render failures, and a self-test for an api-server pointing at another Secret.
  - Docs: `tool-gateway.md` (chart wiring), `operator-runbook.md` (`drift-runner-vs-cp`), `security-threat-model.md`, `implementation-status.md`.
- **Commands:** `helm lint charts/skquad`; every `scripts/check_*_template.sh`; negative run with main's CronJob template (the inline and extraEnv drift checks fail); `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- **Result:** All chart checks pass. Chart only, no image change, so no chart/image skew. The k3s test cluster does not enable drift, so the new render failure does not touch it.
- **Next:** PR, review and merge; whoever turns drift on later sets `ingestTokenSecret.name` (Secret in both namespaces) or an inline token.
## 2026-12-15 01:25 ACDT — S-439 per-agent chat tool budget + Settings save revert fix

- **Objective:** Ross saw an agent stop after 7 tool calls in a chat reply and found no setting for it. The chat loop was capped by the hard-coded `DEFAULT_CHAT_TOOL_STEPS = 8` (the last step is forced to a text answer, so 7 tool rounds). Make the budget per-agent in agent Settings, next to the task turn budget (S-298). Also, at Ross's request: after Save on agent Settings the old value came back until a page reload; check the whole app for the same bug.
- **Files changed:** migration `0084_agent_chat_max_tool_steps.sql` (nullable, 2..128); `domain.Agent.ChatMaxToolSteps`; agent create/PATCH tri-state `chat_max_tool_steps` (shared `parseOptionalIntInRange`, `applyAgentBudgetUpdates`); `postgres.go` columns (and the by-name lookup, which selected 20 columns for a 22-column scan, so a duplicate agent name gave 500, not 409); CR writer `spec.chatMaxToolSteps`; CRD field; operator `SKQUAD_CHAT_MAX_TOOL_STEPS` from the CR or `SKQUAD_AGENT_CHAT_MAX_TOOL_STEPS` (chart `agent.chatMaxToolSteps`, "8"); runtime `chat_max_tool_steps_from_env` (clamped 2..128) into `LLMMessageHandler`; web "Chat tool budget" field. Save revert: the agent Settings pane remounted on save (key included a save counter) and re-seeded from the not-yet-refetched agent; it now keeps the saved values as the baseline until the re-read agent's `updated_at` catches up. The same bug in the organization prompt (`PromptSettingsTab`) and squad context (`SquadContextSection`): both re-ran their one-shot prefill against stale data after save; they now take the saved text from the save response. Other save forms checked (tool resource page, squad policy, task edit, provider/resource/template modals, platform settings, budgets, notifications, built-in tools, credentials): none revert. Docs: agent-runtime, subagent-task-execution, chart README, implementation-status.
- **Commands:** `go test ./...` (control-plane, with a local pgvector Postgres for the storage tests; operator); `pytest tests` (877 pass; the 2 fastapi tests need a module not installed locally); `npx tsc --noEmit`; `npx vitest run` (152 files, 2138 tests); names gate; helm lint/template. The new save tests fail on the old code (5 failures) and pass with the fix. Local UI against the k3s API, light and dark: field renders, out-of-range blocks save with a reason, 0 page errors.
- **Result:** Sherlock agreed with the design (S-298 port; keep the CRD in the same chart bump as the control plane; clamp in the runtime; no hard-coded default in the hint). Skew: old operator/runtime ignore the new env and field; the new web sends `chat_max_tool_steps` only when changed.
- **Next:** PR, CI, Sherlock review/merge/deploy, live check.

## 2026-12-15 02:09 ACDT — S-391: grant requests validate their scope at creation and approval (Claude Code)

- **Objective:** `materializeGrant` wrote a grant request's `requested_scope` into `agent_permissions.constraints` without the no-escalation check that `PUT /agents/{id}/permissions` runs, on auto-approve and on approval. Run the same check when the request is made, and again at each approval, because the ceiling may have narrowed.
- **Files changed:**
  - `control-plane/internal/httpapi/server.go`: the no-escalation check (`grantConstraintViolations`, browser or plain rules) is split out of `validateGrantConstraints`, with shared `grant_escalation` code and message.
  - `grant_requests.go`: `createGrantRequest` rejects a malformed or escalating scope before routing (400 `grant_escalation`, no auto-approve grant, no request row). `approveGrantOwner` and `approveGrantAdmin` re-check against the current resource before any state change: 409 `grant_scope_exceeds_ceiling` with the violations, and the request stays pending so it can be denied. `materializeGrant` checks once more as defence in depth. An absent or `null` scope still inherits the ceiling.
  - `egress.go`: `writeViolationsStatus` for the 409 with violations.
  - Tests: `grant_requests_scope_test.go` (6): creation, before auto-approve, owner approval and owner hand-off to admin after a narrowed ceiling, admin approval, and materialize directly.
  - Docs: `tool-gateway.md` (no-escalation rule), `tg8-grant-approvals-spec.md`.
- **Commands:** `go vet`, `go test ./... -count=1` in control-plane; negative run with the check turned into a no-op (all 6 tests fail); names and docs-freshness checks.
- **Result:** All pass. API image only, no schema change. The web's approve buttons show the API's error message for the 409.
- **Next:** PR, review, merge, deploy.

## 2026-12-15 02:15 ACDT — S-395: sessions_history reads a squad-mate's chat through an agent route (Claude Code)

- **Objective:** `sessions_history` with `agent_id` called the human route `GET /agents/{id}/chat` with the agent's credential and always got 401. Add an agent route guarded by squad membership and the `sessions_history` built-in grant, without loosening human auth.
- **Files changed:**
  - `control-plane/internal/httpapi/peer_chat_history.go` (new): `GET /api/v1/agents/me/peers/{agentID}/chat?limit=` returns the newest `limit` messages (default 50, max 200, oldest first) with `total`. It answers 403 `tool_disabled` when the platform flag is off and 403 `tool_not_granted` without the grant. An unknown agent and one of another squad get the same 404. Held task-thread messages are left out and sender names resolved, as on the human route. `server.go` registers the route.
  - `agent-runtime/skquad_runtime/builtin_tools.py`: `SessionsHistoryTool` calls the new route with the limit (capped at 200) and notes older entries it did not fetch. A bare 404 (a control plane without the route) gets a clear "cannot serve another agent's chat yet" error and no fallback to the human route.
  - Tests: `peer_chat_history_test.go` (5: same squad, limit and cap, other squad 404, not granted 403, platform off 403); runtime `test_session_tools_s282.py` (the route and limit, cap with older-entries note, unexpected shape, 404 with the server message, bare 404, 403).
  - Docs: `api-design.md` (agent route table).
- **Commands:** control-plane `go vet`, `go test ./... -count=1`; runtime `pytest tests` (877 pass; 2 `ShutdownDrainTest` cases need fastapi, which is not installed locally, and fail the same on main); negative runs: main's runtime file (6 tool tests fail), squad check off (the other-squad test fails); names check.
- **Result:** All pass. API and runtime images. Skew: a new runtime on an old control plane gets the bare-404 message; an old runtime still gets 401 from the human route, as before.
- **Next:** PR, review, merge, deploy (api before runtime).

## 2026-12-15 02:25 ACDT — S-418: the chat tool-call log carries no raw arguments (Claude Code)

- **Objective:** A chat reply's `payload.tool_calls` stored each tool call's arguments in full (an exec command line, a write's content) and results trimmed but unredacted. Subagent threads did the same, including the task subagent's stored snapshot. Reduce them at write time in the runtime and again in the CP, with the ADR-0024 field rules.
- **Files changed:**
  - Runtime:
    - `tool_events.py`: `chat_tool_arguments` (the ADR-0024 call-event fields of the tool, `{}` without an allowlist) and `chat_tool_text` (credential patterns redacted).
    - `runtime.py`: the chat log uses both; result text is redacted before the 500-character trim. Config lookup is tolerant.
    - `subagents.py`: the chat subagent thread uses both; `_trim_args` and an unused import are removed.
    - `task_subagent.py`: the task subagent's thread and snapshot use both, with the workspace from the runner config.
  - Control plane:
    - `chat_tool_log.go` (new): `sanitizeChatToolLog` reduces `payload.tool_calls` (arguments with `callFields`, text with the tool-event credential regexes, names with `normaliseToolName`, other entry keys dropped, other payload keys kept). `sanitizeSubagentSnapshot` does the same for the snapshot's thread and keeps its other keys.
    - `server.go`: applied on agent message creation (direct and delegated) and on the subagent-thread snapshot.
  - Tests:
    - runtime: chat handler with a secret exec command, write content and result; chat subagent thread; task subagent snapshots; the echo test now expects `{}` arguments;
    - Go `chat_tool_log_s418_test.go` (5): an old-runtime payload, allowlisted fields kept, other payloads untouched, snapshot bookkeeping kept, and end to end through `POST /agents/me/messages`.
  - Docs: `collaboration-messaging.md`, `agent-runtime.md`.
- **Commands:** runtime `pytest tests` (876 pass; the 2 fastapi `ShutdownDrainTest` cases fail locally as on main); control-plane `go vet`, `go test ./... -count=1`; negative runs: raw arguments back in the runtime log (secret test fails), CP wiring removed (end-to-end test fails); names check.
- **Result:**
  - New rows carry no raw arguments. The runtime never rebuilds model context from stored tool logs (history replay reads only `payload.message`), so nothing downstream loses input.
  - Visible change: the chat's tool blocks show the call-event fields (for example `argv0` and `cmd_bytes`) instead of the command.
  - Retroactive redaction of stored rows is not done here; it is Ross's call, recorded on the card.
- **Next:** PR, review, merge, deploy (api and runtime; either order works because each side reduces on its own).

## 2026-12-15 02:07 ACDT — S-394: dev auth follow-ups after S-361 (Claude Code)

- **Objective:** The six follow-ups from the S-361 review: (a) a laptop quickstart that does not need `allowRemote`, (b) refuse dev + `allowRemote` with the chart's ingress, (c) NOTES.txt, (d) chart version 0.2.0, (e) partial index for the dev-auth credential lookup, (f) a guard that only `cmd/embed-backfill` calls `config.LoadWithoutAuth`.
- **Files changed:**
  - (a) `web/src/lib/devApiRewrites.ts` (new) and `web/next.config.ts`: under `next dev` only, with `SKQUAD_API_BASE_URL` set, `/api/v1` is forwarded to it. A `kubectl port-forward` of the api-server then gives the API a loopback caller, so the UI works in dev mode without `allowRemote`. Before this a bare `npm run dev` had no `/api/v1`, and the in-cluster web app needed an ingress plus `allowRemote`. Quickstarts in `README.md`, `charts/skquad/README.md`, `docs/installation.md` (§3, kind, troubleshooting) and `docs/operator-runbook.md` drop `allowRemote` and use the port-forward and the local web app; `web/README.md` explains the rewrite.
  - (b) `_helpers.tpl` `skquad.devAuthAllowRemote`: the render fails with `allowRemote` and `ingress.enabled` or `ingressRoute.enabled`.
  - (c) `templates/NOTES.txt` prints the new `skquad.notes` helper: the auth mode; in dev mode a warning, the port-forward command, and the agent-pod warning with `allowRemote`; in OIDC mode the issuer.
  - (d) `Chart.yaml` version 0.1.1 → 0.2.0. No workflow or script reads or rewrites it; no pod template carries the `helm.sh/chart` label, so nothing rolls.
  - (e) Migration `0084_agent_identities_credential_hash_idx.sql` (partial index `WHERE credential_hash <> ''`); the lookup SQL is now a constant that repeats the predicate so a generic plan can use the index.
  - (f) `control-plane/internal/config/load_without_auth_guard_test.go` parses the module and fails on any other caller.
  - `scripts/check_auth_mode_template.sh` cases 6–7 (guard and notes); docs: `implementation-status.md` (also the stale "migrations through 0079"), `control-plane/README.md`.
- **Commands:** control-plane `go vet ./...` and `go test ./... -count=1` with `SKQUAD_TEST_DATABASE_URL`; negative runs: a stray `LoadWithoutAuth` caller (guard fails), the lookup without the repeated predicate (index test fails); `npx vitest run` (2134 tests) and `npx tsc --noEmit -p .`; `next dev` against a dummy upstream forwarded `/api/v1/squads?x=1` and the upstream saw peer 127.0.0.1; `helm lint`, every `scripts/check_*_template.sh`, names and docs-freshness checks.
- **Result:** All pass. Skew: the chart guard only fails dev + `allowRemote` + ingress; the k3s test cluster runs OIDC. Migration 0084 is additive; 0083 is S-437's and the runner applies each migration by name, so the order of the two merges does not matter.
- **Next:** PR, review, merge; api image for 0084 and the chart.
- **Review follow-up (02:25 ACDT):** Sherlock's GO on the dev rewrite came with three conditions, all met:
  - `devApiRewrites` refuses an upstream that is not http or https, with tests; a production build never checks or uses it.
  - A live probe of `next dev -H 127.0.0.1` against a dummy upstream showed `Authorization` and `Cookie` pass through unchanged, and the server listened on 127.0.0.1 only.
  - The docs warn that the dev server bridges to a dev-admin API and use `npm run dev -- -H 127.0.0.1` everywhere.

## 2026-12-15 02:44 ACDT — S-394: renumber the credential-hash index migration to 0085 (Claude Code)

- **Objective:** keep one number per migration after main took 0084 (S-439, `0084_agent_chat_max_tool_steps.sql`). The request came from review.
- **Files changed:** `0084_agent_identities_credential_hash_idx.sql` → `0085_agent_identities_credential_hash_idx.sql`; comments in `postgres.go` and `agent_credential_hash_test.go`; `docs/implementation-status.md`. Earlier in this PR: the dev API base URL is trimmed with a loop instead of `/\/+$/` (Sonar S5852).
- **Commands:** `go test ./internal/storage/` with Postgres.
- **Result:** storage tests pass on a fresh Postgres database (migrations through 0085 apply). The S-392 reservation moves to 0086.
- **Next:** review, merge.

## 2026-12-15 02:12 ACDT — S-388: MCP credential/URL rotation goes through drift processing (Claude Code)

- **Objective:** A `PATCH` that rotates an MCP resource's credential or upstream URL re-enumerated the upstream and replaced the tool snapshot with no drift processing, so a tool that was new upstream and matched by a ceiling wildcard was allowed and never reviewed. Route the rotation through the same drift step as the scan.
- **Files changed:**
  - `control-plane/internal/httpapi/mcp_drift.go`:
    - `applyMCPDrift` is split. The new `stageMCPDrift` diffs, applies the wildcard deny and sets pending in memory, and returns the drift-detected audit entry. `applyMCPDrift` persists it as before.
    - `stageMCPRotationDrift` serves rotations, with trigger `rotation`. An unchanged hash only moves the timestamps.
  - `mcp_registration.go`: `snapshotMCPTools` (registration only) is split into `enumerateMCPUpstream` and `mcpAllowlistFailure`.
  - `server.go`:
    - `reEnumerateMCPForUpdate` checks the effective ceiling (the request's, when the PATCH sets one) against the fresh tools, then stages the drift and hands the rewritten ceiling back to the update.
    - `updateRegistryResource` commits the drift audit entry with the update audit in one transaction.
    - `userAuditEntry` and `requestAuditActor` are split out of `pendingUserAuditCtx`.
  - Tests: `mcp_rotation_drift_s388_test.go` (4):
    - token rotation under `*`: pending, denied, drift audit with trigger rotation, update audit kept, approve clears it;
    - URL rotation under `list_*`;
    - an unchanged tool set records no drift;
    - rotation plus a new ceiling (the drift runs on the request's ceiling, and an allowlist naming a missing tool is refused).
  - Docs: `tool-gateway.md` threat table.
- **Commands:** `go vet`, `go test ./... -count=1` in control-plane; negative run with the rotation storing the snapshot the old way (3 of the 4 tests fail; the unchanged case passes either way); names check.
- **Result:** All pass. API image only, no schema change. This works with the MCP fold card (S-387): its pending deny union covers these pending names too.
- **Next:** PR, review, merge, deploy.

## 2026-12-15 02:35 ACDT — S-425: the push gate resolves upstream symref aliases of gated refs (Claude Code)

- **Objective:** close ADR-0025 finding F2c. A push to an upstream symref such as `refs/heads/master -> refs/heads/main` moved a gated ref with no approval, because the gate matched only the command's ref names.
- **Files changed:** `tool-gateway/internal/drivers/git/symrefs.go` (new: a protocol v2 `ls-refs` lookup with `symrefs` and `ref-prefix`, the parser, alias chains, and `gateAliases`), `confirmgate.go` (`gatePush` adds the alias matches and the display notes), `confirmgate_test.go` (the harness serves `ls-refs`; the credential-down case is now fail-closed), `symrefs_s425_test.go` (new), `docs/tool-gateway.md`.
- **Commands:** `go vet`, `go test ./...` in tool-gateway (pass); `gosec -severity high` (0); `gocognit -over 15` (only a test function that was already over); `scripts/check_internal_names.sh` (pass). Negative check: with `gateAliases` made a no-op, 7 tests fail.
- **Result:** the lookup runs only when a push to a repo with `push_refs_confirm` has a ref that no pattern matches; it makes one request per push, using the resource credential and the egress guard. It fails closed: with no credential, an upstream error, a non-v2 or oversized answer, more than 256 refs, or a looping or deep chain, every unmatched ref is held under every pattern, and the card says why.
- **Next:** PR, CI, review by the reviewer agent.

## 2026-12-15 02:46 ACDT — S-425: a failed alias lookup is a transient refusal, not an owner approval (Claude Code)

- **Objective:** a review point on #538. The agent must be able to tell "this ref is an alias of a gated ref" (policy, wait for the owner) from "the alias lookup failed" (transient, retry).
- **Files changed:** `symrefs.go` (`gateAliases` returns the lookup error; `errTooManyRefs` is still held for the owner), `confirmgate.go` (`aliasCheckUnavailable`: 503, ng `skquad: alias_check_unavailable`, remote text "Nothing was pushed. This is temporary, not a policy decision: retry the same push later."), the tests, `docs/tool-gateway.md`.
- **Commands:** `go test ./...` in tool-gateway (pass); `gosec -severity high` (0); gocognit (no new function over 15).
- **Result:** a transient failure opens no confirmation and nothing goes upstream. More than 256 refs or a looping chain is held for the owner with the reason on the card.
- **Next:** CI, review.

## 2026-12-15 02:10 ACDT — S-441 image scan findings: OS package upgrades, no npm at runtime
- **Objective:** fix the fixable findings from the first Grype scan (#524, run 49315884565) in the images whose Dockerfiles we own.
- **Files changed:**
  - `control-plane/Dockerfile`, `operator/Dockerfile`: `apk upgrade --no-cache` in the runtime stage (busybox, openssl, zlib).
  - `llm-gateway/Dockerfile`, `agent-runtime/Dockerfile`, `terminal-service/Dockerfile` (runtime stage), `browser-service/Dockerfile`: `apt-get upgrade -y` (libc, openssl, dbus, util-linux, pam, zlib).
  - `llm-gateway/Dockerfile`: npm and npx are removed from the Prisma Node toolchain after `prisma py fetch`. The Prisma CLI runs with node alone, and npm's bundled tar, cross-spawn etc. made up most of the image's findings. `llm-gateway/README.md` notes it.
  - `web/Dockerfile`: the runtime stage drops npm, npx, corepack and yarn after `npm ci --omit=dev`, takes Alpine updates, and starts `node_modules/.bin/next start` directly instead of `npm run start`.
- **Commands:** built api, operator, terminal-service, agent-runtime, llm-gateway and web locally (podman). Checks: `apk list -u` is empty in the Alpine images. dpkg shows the fixed versions (bookworm libc6 2.36-9+deb12u15, util-linux 2.38.1-5+deb12u4, libpam0g 1.5.2-6+deb12u3, zlib1g +deb12u1; trixie libc6 2.41-12+deb13u6, openssl 3.5.10-1~deb13u1). `prisma --version` works with `--network none` and no npm. web serves HTTP 200 on :3000 and stops on SIGTERM within the grace period. `ansible-playbook --version` works in terminal-service, and its binary starts (and refuses without its token, as designed).
- **Result:** clears the OS and npm findings with a fix in api-server, operator, llm-gateway, terminal-service and web. browser-service gets the Ubuntu updates (dbus, libc). The scan on main after the next Images run will confirm.
- **Left for S-441:** agent-full (npm is needed there; the bundled tar is still 7.5.22 even in npm 12.2.3), browser-service's Firefox matches (likely ESR-range false positives), the embedder bases, and agent-runtime's not-fixed/wont-fix Debian findings: ignores with reasons or base bumps, then `GATE: "true"`.

## 2026-12-15 02:51 ACDT — S-385: compare-and-set for PUT /agents/{id}/permissions (Claude Code)

- **Objective:** two writers of an agent's grant set (two tabs, a script) could race between the read and the PUT and silently drop or bring back grants. The design was agreed with the reviewer: a missing If-Match is allowed for now, 412 on a mismatch, and a flag to require it later.
- **Files changed:**
  - control-plane:
    - `domain/agent_permissions_etag.go` (new): the set's version, a hash over each grant's type, resource and compacted constraints;
    - `storage`: `SetAgentPermissionsIfMatch`, where the check runs under the agent row lock in the write's transaction and pending audits are written in it (memory and Postgres);
    - `httpapi/server.go`: an ETag on GET and PUT; If-Match gives 412 `precondition_failed`, `*` matches any set, and the audit goes through `pendingUserAuditCtx`;
    - `config`: `SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH` (gives 428).
  - web:
    - `lib/api.ts`: `apiGetWithETag`;
    - the OIDC proxy forwards `ETag`;
    - `lib/agentGrantSet.ts`: `readGrantSet` and `updateGrantSet`, which reads, computes, PUTs with If-Match, and on a 412 or an unknown outcome re-reads and re-computes once (it never resends the old body, and writes nothing when the change is already there);
    - the grant dialog and revoke use it.
  - Docs: `api-design.md`, `control-plane/README.md`.
- **Commands:**
  - `go test ./...` in control-plane with Postgres (pass); gosec high (0);
  - web: `tsc` (OK), `vitest` 152 files / 2152 tests (pass).
  - Negative checks: with the Postgres version check disabled, the store test fails; with the web If-Match and retry removed, 8 tests fail.
- **Result:** the race is closed for clients that send If-Match, which the web now always does. CI follow-up: the web branch-coverage gate (90%) was at 89.99%. Added `apiGetWithETag` tests and page tests for the add-on-retry branch (90.18% locally). The retry now treats a held grant as done only when it equals the one asked for; otherwise the user sees "already holds this grant".
- **Next:** PR, review. Once the new web is everywhere, the reviewer can turn on `SKQUAD_PERMISSIONS_REQUIRE_IF_MATCH`.
- **Follow-up (2026-12-15 03:08):** in review, the reviewer asked for a counter showing when the flag can be turned on. Added `permissions_put_without_if_match_total` (control-plane `/metrics`). It counts every `PUT` that came without `If-Match`. Test: two such PUTs raise it by at least 2. Documented in `control-plane/README.md` and `docs/observability-metering.md`.

## 2026-12-15 02:56 ACDT — S-392: drop the S-390 skew-shim trigger (Claude Code)

- **Objective:** retire 0076's `agents_builtin_grant_defaults` trigger and its function, so that `CreateAgent` is the only place new-agent defaults are decided. The reviewer gave GO. The precondition holds: the live test env runs api-server 0.2.572 (`/api/v1/versions`), well past 0076, and no rollback past 0076 is planned.
- **Files changed:**
  - `control-plane/internal/storage/migrations/0086_drop_builtin_grant_defaults_trigger.sql` (new; 0085 is S-394's);
  - `builtin_grants_test.go`: the content test pins 0086's drops instead of the trigger list; the Postgres test checks the trigger and function are gone and that a raw-inserted agent gets no grants;
  - docs: `docs/adr/0023-per-agent-builtin-tool-grants.md` (D3 and the skew section), `docs/data-model.md`, `docs/implementation-status.md`.
- **Commands:** `go test ./internal/storage/` with Postgres (pass). Negative check: with 0086 emptied, both tests fail.
- **Result:** ready for PR.
- **Next:** PR, review. The api image carries the migration.

## 2026-12-15 03:10 ACDT — S-405: Seal the web session cookie (Claude Code)

- **Objective:** the web session cookie `skquad_v2_session` was base64url JSON with the ID token and the refresh token. Anyone who saw it (a log, a proxy, a copied profile) got a refresh token. Encrypt and authenticate it, document key rotation. Design agreed with the reviewer before coding: secretKeyRef only, optional mount, fail closed, no legacy cookies.
- **Files changed:**
  - `web/src/lib/oidcServer.ts`: `sessionKeys` (parses `SKQUAD_SESSION_KEYS` = `kid:base64url32[,...]`; a malformed list counts as none); async `encodeSession` (JWE `dir`/`A256GCM`, `kid`, `exp` 8 h; throws `SessionKeyError` without a key); async `decodeSession` (null without a key, on an unknown kid, tamper, expiry, or an unsealed cookie).
  - Callback and break-glass routes seal before the redirect and answer 503 without a key; session route and `/proxy` decode, the proxy re-seals on refresh. Cookie max age is 8 h.
  - Chart: `web.session.{secretName,keysKey}`; `web-deployment.yaml` mounts `SKQUAD_SESSION_KEYS` by optional secretKeyRef (session Secret, or the OIDC Secret when OIDC is on). `scripts/check_auth_mode_template.sh` covers it.
  - Tests: `oidcServer.test.ts` (sealed cookie block), new `auth/callback/route.test.ts` and `auth/breakglass/route.test.ts`, proxy test mock.
  - Docs: `operator-runbook.md` (Web Session Key: setup, deploy order, rotation, compromised key), `identity-security.md`, `security-threat-model.md` (T17), `installation.md`.
- **Commands:** `npx tsc --noEmit` (OK); `npx vitest run --coverage` (2147 pass, branches 90.15%); `bash scripts/check_auth_mode_template.sh`, `check_docs_freshness.sh`, `check_internal_names.sh` (pass). Negative check: with the template change stashed, the auth-mode check fails 3 cases.
- **Result:** the cookie no longer shows its tokens and cannot be changed. Without the key nobody can sign in, so the order matters: the `session-keys` entry goes into `skquad-web-oidc` before the new web image is pinned. Every user signs in once after the switch.
- **Next:** PR, review. The cluster Secret change goes to the cluster owner before the web image pin.

## 2026-12-15 03:25 ACDT — S-387 PR 1: shared MCP policy fold and confirmation gate (Claude Code)

- **Objective:** first PR of the approved S-387 plan. Behaviour-neutral: move the gateway's MCP policy fold and the TG-8 confirmation-gate core into the shared module, so the control plane can later publish exactly what the gateway enforces (PR 2).
- **Files changed:**
  - `shared/mcppolicy` (new): `Resolve` (was `mcp.EffectivePolicy`, same code), `ToolPolicy.Allowed`, `RequiresConfirmation`, `WildcardMatch`, and `HardBlocked` (grant asks for confirmation but the gate never fires).
  - `shared/confirmgate` (new): `Requirement(config, ceiling, tool)`, the body of the gateway's `policy.ConfirmationRequirement`.
  - tool-gateway: `drivers/mcp/policy.go` is a thin wrapper (`Policy` is an alias, `EffectivePolicy` calls `Resolve`); `policy/confirmation.go` wraps `confirmgate`; `driver.go` uses the exported methods.
  - control-plane: `mcpWildcardMatch` removed; `mcp_registration.go` and `mcp_drift.go` call `mcppolicy.WildcardMatch`.
  - Docs: `docs/tool-gateway.md` §6.3, `docs/ARCHITECTURE.md`.
- **Commands:** `go test ./...` in shared (mcppolicy 97.7%, confirmgate 100% coverage), tool-gateway and control-plane (pass); `go vet` (clean).
- **Result:** one fold, used by both services; gateway behaviour unchanged (its existing driver and confirmation tests pass unchanged apart from the method names).
- **Next:** PR, review; then PR 2 (CP publishes `mcp_tools`, drift-pending in `tools_deny`, runtime rendering, parity fixture).

## 2026-12-15 03:27 ACDT — S-437 follow-up: ambiguous model PATCH answers 409 (Claude Code)

- **Objective:** the reviewer's non-blocking nit on #521. A model PATCH whose gateway deployment cannot be told apart from a same-name one answered 502; 409 fits better, since the request conflicts with gateway state that the model reconcile resolves.
- **Files changed:** `control-plane/internal/httpapi/gateway_models.go` (typed `ambiguousDeploymentError`; `writeGatewayProvisionFailure` answers 409 `gateway_deployment_ambiguous` for it, 502 otherwise); `gateway_deployment_id_test.go`; `docs/llm-gateway.md`.
- **Commands:** `go test ./internal/httpapi/` (pass), `go vet` (clean).
- **Result:** the message still points at the reconcile; real gateway failures stay 502.
- **Next:** PR, review.

## 2026-12-15 03:34 ACDT — S-420 PR 3: git push approval patterns in the web (Claude Code)

- **Objective:** ADR-0025 PR 3. Until now `push_refs_confirm` could be set only through the API. The git resource form now edits it, and the owner's inbox card shows what the push would do.
- **Files changed:**
  - `web/src/lib/gitResources.ts`: form field `pushRefsConfirm`; the ceiling builder owns `push_refs_confirm` (an untouched stored list is sent as is; empty removes the key); `GIT_CONFIRM_PRESET`, `withConfirmPreset`, `validatePushRefsConfirm` (full ref, ≤32 patterns, ≤256 bytes; the CP checks the full grammar), `refGlobMatch` (port of the gateway's git `globMatch`), `confirmCoversAgentBranches`.
  - `web/src/components/GitResourcePanel.tsx`: the field, the preset button, the warning on `refs/heads/skquad/**`; an untouched field takes the value stored at save time, so a change made elsewhere meanwhile survives.
  - `web/src/components/ConfirmationDecisionCard.tsx` and `lib/grantsWorkflow.ts`: `display` in a `<pre>` (text, not markup) instead of the args hash, and the agent's name.
  - `web/src/app/globals.css`: `.confirmation-display`.
  - Tests: `gitResources.test.ts`, `GitResourcePanel.jsdom.test.tsx`, `ConfirmationDecisionCard.jsdom.test.tsx`.
  - Docs: ADR-0025 status, `docs/tool-gateway.md`, `docs/implementation-status.md`.
- **Commands:** `npx tsc --noEmit` (OK); `npx vitest run --coverage` (153 files / 2162 tests pass, branches 90.2%). Negative checks: disabling the display, the warning or the keep-untouched logic fails 6 tests.
- **Result:** the field, preset, warning and card display are in place. Web lint was skipped (broken on TS 7, not in CI).
- **Next:** PR, review; then PR 4 (the drill on the k3s test cluster).
## 2026-12-15 01:30 ACDT — S-440 CI: security scanning coverage and stale exceptions
- **Objective:** close the gaps in CI's dependency scanning found during the 2026-12-14 Dependabot review.
- **Files changed:**
  - `.github/workflows/ci.yml` (Security — SCA): `govulncheck` for k8s-mcp, the one Go module left out; `npm audit` for browser-service, which ships npm dependencies in its image but was never audited. Web's `npm audit` loses its two exclusions: GitHub withdrew GHSA-vfj7-8cjw-p6xm (braces, 2026-10-23) and GHSA-fc5q-39xc-vjpf (picomatch, 2026-11-18), so they matched nothing and would only hide a future advisory with the same id. Without exclusions the step is a plain `npm audit --audit-level=high`. Removed the stale orjson comment on the agent-runtime pip-audit step: agent-runtime installs litellm without the proxy extra, so orjson is not installed (checked with `pip install --dry-run --report`).
  - `.github/dependabot.yml`: docker updates for operator (alpine:3.22) and terminal-service (python:3.12-slim-bookworm, 3.15 pre-release ignored). Comments list the images Dependabot cannot update (base image from a build ARG; tags with no version to move) and why.
  - `docs/ci-cd.md`: SCA row and a Dependabot coverage paragraph.
- **Commands:** `govulncheck ./...` in k8s-mcp (no vulnerabilities); `npm audit --audit-level=high --package-lock-only` in web and browser-service (0 each); `gh api /advisories/<id>` for the two withdrawn advisories; YAML parse of both files.
- **Result:** every Go module, npm project and Python project is scanned in CI; no exclusions left except the four orjson advisories on llm-gateway (no fixed release, re-checked 2026-12-14).
- **Next:** PR, CI, Sherlock review. Dependabot should then open an alpine bump for the operator. S-441 adds container image scanning.

## 2026-12-15 02:00 ACDT — S-441 CI: container image vulnerability scanning
- **Objective:** scan the built images, not only the dependency manifests, so OS packages and bundled binaries from base images are covered.
- **Files changed:**
  - `.github/workflows/image-scan.yml` (new): a matrix over all 13 published images (`latest`, embedder `latest-cuda`), after every successful Images run on main, daily at 05:07 ACDT, on dispatch, and on PRs that change the workflow or `.grype.yaml`. Grype 0.122.1 from its release tarball, checked against a pinned SHA-256 (no third-party action, after the March 2026 trivy-action tag compromise). Scans straight from GHCR (`registry:`), caches the vulnerability database, writes a severity table plus the fixable High/Critical list to the job summary, uploads the JSON report (14 days). `GATE: "false"`: report-only until the first findings are triaged.
  - `.grype.yaml` (new): empty ignore list and the rule for entries (reason, card, date).
  - `docs/ci-cd.md`: Image scan paragraph.
- **Commands:** jq summary filters run against a sample Grype report; YAML parse. Grype itself could not run locally, so the PR run is the first real scan.
- **Result:** the PR run (49315884565) scanned all 13 images. Fixable Critical/High: browser-service 195, llm-gateway 53, web 35, agent-full 35, embedder 26, embedder-cuda 26, terminal-service 23, operator 22; agent-runtime and api-server have Critical/High findings, none fixable yet; tool-gateway, k8s-mcp and browser-proxy are clean. Triage is on the card; #528 fixes the OS and npm findings in our own images.
- **Next:** read the first reports, fix what a base-image bump fixes, record the rest in `.grype.yaml`, then a follow-up PR sets `GATE: "true"`.
## 2026-12-15 02:40 ACDT — S-445 Cron: failed routine fires are never recorded on Postgres

- **Objective:** found while writing the S-442 store tests. `PostgresStore.FailScheduledJobRun` passes `(id, firedAt, maxFailures, reason)` but its SQL used `$4`/`$5` and never `$3`, so Postgres refused every call (`could not determine data type of parameter $3`, 42P18). A failing routine was never counted, never auto-disabled, kept `last_run_status = running`, and was re-claimed after every claim safety-net window. The memory store is right, so the API tests never saw it.
- **Files changed:** `control-plane/internal/storage/postgres_scheduled_jobs.go` (placeholders `$3`/`$4`); `postgres_scheduled_jobs_test.go` (new `TestPostgresFailScheduledJobRunCountsAndDisables`: one failure counts, the cap disables with the reason, `maxFailures <= 0` never disables, unknown id is not found).
- **Commands:** `go test ./internal/storage -count=1` against a local pgvector container (`SKQUAD_TEST_DATABASE_URL`): pass. Negative run: the new test fails on the old query with 42P18.
- **Result:** failed fires are recorded on Postgres; a routine that keeps failing stops after `maxJobFailures`.
- **Next:** PR, Sherlock review/merge/deploy (control plane only).
## 2026-12-15 03:36 ACST — S-449 Sonar: createGrantRequest cognitive complexity
- Objective: clear main's only new-code Sonar issue, go:S3776 on createGrantRequest (16 > 15), which #531 (S-391) added. Found by the hourly Sonar check.
- Files changed: control-plane/internal/httpapi/grant_requests.go: new grantLookupErr(err) maps storage.ErrNotFound to errGrantRequestNotFound; createGrantRequest and loadGrantRequestAndResource use it in place of the inline nested checks. grant_requests_scope_test.go: TestGrantLookupErr.
- Commands: go vet ./internal/httpapi; gocognit -over 13 grant_requests.go (none); gosec -severity high ./internal/httpapi (clean); go test ./... in control-plane (pass).
- Result: no behaviour change; the same 404 and error passthrough.
- Next: Sherlock review; the next main scan should show 0 issues.
## 2026-12-15 02:00 ACDT — S-443 Workspace explorer on the UI v3 design system

- **Objective:** Ross: in the agent page's Workspace tab, remove the first column (the folder tree, which showed a truncated agent id and an emoji glyph), make the fonts and icons bigger, use the app theme, and make the buttons match the rest of the app.
- **Files changed:** `web/src/components/WorkspaceExplorer.tsx` — tree pane removed (navigation is the path bar plus an "Up to …" row); path bar with a home icon and the current folder marked; folder actions as standard buttons with icons (New folder, New file, Upload as primary, icon Refresh; Paste appears only while something is copied, with a notice and Clear); the list is a framed `data-table` at 14 px with 18 px folder/file icons, folders first; each row carries its own icon actions (Download, Rename or move, Copy, Delete) instead of select-then-toolbar; drag-over shows a themed drop overlay. `web/src/components/icons.tsx` — folder, file, folder-plus, file-plus, upload, download, pencil, copy, clipboard, trash, refresh, home, arrow-up. `web/src/app/globals.css` — the `.ws-*` block rewritten on theme tokens. Tests rewritten for the new layout (24).
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (151 files, 2129 tests); names gate. Local UI against the k3s API with stubbed workspace listings (the e2e user does not own the squad), light and dark: rows equal height, actions aligned, 0 page errors.
- **Result:** UI only; no API change.
## 2026-12-15 02:10 ACDT — S-444 Memory tab rework

- **Objective:** Ross: the agent page's Memory tab "is not workable"; rework it (his words: "surprise me"). The tab had no styles at all (its `.memory-*` classes were never defined): a bare import textarea and an unstyled list.
- **Files changed:** `web/src/components/AgentMemoryPanel.tsx` — summary strip (total, from tasks, from chats, added by you, pending review); toolbar with search over content and tags, a source filter (segmented, with counts), a review-state filter, Refresh, and "Add memories"; memory cards with a coloured source edge, review chip, relative time (absolute on hover), long text folded behind Show more, tags (the automatic "migrated" tag hidden), a link to the source task, and trust; "Show older memories" pages 50 at a time up to the API cap of 200; an empty state that explains where memories come from. The import moved into an "Add memories" dialog (same S-309 endpoint, batch id and validation). `web/src/lib/agentMemory.ts` — `memorySource`, `reviewLabel`, `countMemories`, `filterMemories`. `globals.css` — the Memory tab styles. Tests rewritten (13 panel, 4 new helper tests).
- **Commands:** `npx tsc --noEmit`; `npx vitest run` (151 files, 2137+4 tests); names gate. Local UI against the k3s API with a stubbed memory list, light and dark: 0 page errors.
- **Result:** UI only. Not in this card: deleting a memory and approving or rejecting entries pending review need new API endpoints (the store has neither); to be proposed to Sherlock as a follow-up.
- **Next:** PR, CI, Sherlock review/merge/deploy, live check.

## 2026-12-15 04:16 ACST — S-451 Sonar: agentGrantSet sort without compare function
- Objective: clear 2 CRITICAL typescript:S2871 on main, from #540 (S-385). The severity gate fails every PR's Security — SonarQube job on project-wide CRITICAL issues. Reported by the UI Enhancements session (seen on #537).
- Files changed: web/src/lib/agentGrantSet.ts: sameEntries sorts with a new byCodeUnit comparator, the same order as a bare .sort(); sameEntries is now exported so it can be tested. agentGrantSet.test.ts: sameEntries tests, including precomposed vs decomposed accents (why not localeCompare).
- Commands: tsc --noEmit; vitest agentGrantSet (23 pass); type-aware eslint-plugin-sonarjs: 2 no-alphabetical-sort errors on main's file, 0 on the fix.
- Result: no behaviour change.
- Next: Sherlock review; after merge the severity gate passes again.
## 2026-12-15 03:40 ACDT — S-446 Audit: the agent's own cron tool calls reach the audit log

- **Objective:** found during S-442, confirmed by Sherlock. The agent-facing routes under `/agents/me/scheduled-jobs` queued `scheduled_job.create` / `.resume` / `.delete` as pending audits, but no scheduled-job store method drained them (memory or Postgres), so routines an agent created, resumed or deleted with its cron tool left no audit row. The agent's pause had no audit at all.
- **Files changed:** `control-plane/internal/storage/postgres_scheduled_jobs.go` (create, pause/resume and delete run in a transaction and write pending audits with the row, via `writePendingAuditsTx`; a failed write, such as an unknown id, writes none); `memory_scheduled_jobs.go` (the same through `drainPendingAuditsLocked` under the lock); `httpapi/scheduled_jobs.go` (agent pause queues `scheduled_job.pause`). Tests: `httpapi/scheduled_jobs_audit_s446_test.go` (create, pause, resume and delete through the agent API each leave one audit with the agent as actor, the job as resource and the squad), `storage/postgres_scheduled_jobs_s446_test.go` (the same on Postgres, plus no audit for writes on an unknown id).
- **Commands:** `go vet ./...`; `go test ./... -count=1` with a local pgvector container: pass. Negative run: without the store change both new tests fail (missing `scheduled_job.create`).
- **Result:** the agent's cron tool calls are audited, in the same transaction as the change. The user-facing routes were already audited (`recordUserAuditRequired`).
- **Next:** PR, Sherlock review/merge/deploy (control plane only).

## 2026-12-15 05:05 ACDT — S-441 fix: browser-service binaries execute-only again after apt-get upgrade
- **Objective:** undo a regression from #528. Its `apt-get upgrade` ran after the S-375 hardening in the same RUN, upgraded the nodejs package (26.14.0 to 26.15.0) and put `/usr/bin/node` back to mode 0755. A readable node binary makes the token-holding Node process dumpable again, so a same-uid Chromium renderer could read its memory and environ (`BROWSER_INTERNAL_TOKEN`). Found while checking why npm was still in the image.
- **Files changed:** `browser-service/Dockerfile`. The hardening RUN now does the package changes first (apt-get update/upgrade, tini), removes npm and yarn (the entrypoint runs node directly), then makes node, chrome, chrome_crashpad_handler and tini root-owned and 0111, and fails the build if any mode is not 111. The npm ci RUN also removes Playwright's Firefox and WebKit builds; the service drives Chromium only, and Firefox was 164 of the image scan's findings.
- **Commands:** podman build. `stat` shows 111 root for node, chrome, chrome_crashpad_handler and tini; `cat` of node as the runtime user fails. Chromium 159 launches through playwright-core and renders a page. No npm, npx or yarn; /ms-playwright keeps chromium, chromium_headless_shell and ffmpeg.
- **Result:** the S-375 execute-only guarantees hold again, with a build-time check.
- **Next:** urgent merge and deploy of browser-service; then the image scan should show browser-service with no fixable Critical/High.
## 2026-12-15 05:15 ACDT — S-441 embedder updates and documented ignores for agent-full's npm
- **Objective:** clear the remaining fixable Critical/High findings from the first main-branch image scan (run 49357173843) before turning the gate on.
- **Files changed:**
  - `embedder/Dockerfile`: `apt-get upgrade` on the llama.cpp base (Ubuntu 26.04 for Vulkan, 24.04 for CUDA: libc, openssl, curl, dbus, apt, brotli). Removes `/usr/bin/pebble`, a Go service manager in the Ubuntu 26.04 base that the embedder never runs; it has no dpkg owner, and its Go 1.26.7 stdlib had 9 High findings.
  - `.grype.yaml`: ignores for npm's own bundled packages in agent-full (tar 7.5.22, cross-spawn 7.0.6, brace-expansion, ip-address, pacote, picomatch, sigstore), pinned to version and to `/usr/local/lib/node_modules/npm/**`. Agents need npm there, and no npm release ships fixed versions: v10.9.11, v11.21.3 and v12.2.3 all bundle tar 7.5.22 and cross-spawn 7.0.6 (checked in each tag's package-lock.json).
- **Commands:** podman builds of both embedder variants (model download replaced by a local file): no pebble, libc6 2.43-2ubuntu2.8 / 2.39-0ubuntu8.13, libssl3t64 3.5.5-1ubuntu3.8 / 3.0.13-0ubuntu3.18, `llama-server --version` works (build 11347). The PR's image scan run applies the new `.grype.yaml` to the published images.
- **Result:** after this and #558 (browser-service), the only Critical/High findings left are unfixed upstream (agent-runtime's Debian not-fixed/wont-fix, busybox in Alpine).
- **Next:** after both deploy and a clean scan, set `GATE: "true"`.

## 2026-12-15 04:25 ACDT — S-438: measure the agent work long-poll and the DB pool (Claude Code)

- **Objective:** S-438 (chat wake-on-message). Before redesigning the wake path, measure it. Agents already long-poll `GET /agents/me/work/wait`, which LISTENs on a pooled Postgres connection for up to 25–60 s. Hypothesis: with pgxpool's default size (max(4, NumCPU)), a few waiting agents hold most of the pool, so the chat message insert and other requests queue for a connection and the wait times out instead of waking. Step 1 adds the metrics that confirm or rule this out.
- **Files changed:** `control-plane/internal/metrics/metrics.go` — `agent_work_wait_total{outcome}` and `agent_work_wait_seconds{outcome}` (work|timeout|error, zero-initialised); `RegisterDBPool` with pool gauges and counters (`db_pool_connections_acquired/idle/max`, `db_pool_acquires_total`, `db_pool_empty_acquires_total`, `db_pool_acquire_wait_seconds_total`). `internal/httpapi/server.go` — `waitCurrentAgentWork` times the wait and records the outcome. `internal/storage/postgres.go` — `PoolStat()`. `cmd/api/main.go` — registers the pool metrics for the Postgres store. Tests: `internal/httpapi/agent_work_wait_metrics_test.go`, `internal/metrics/dbpool_test.go`. Docs: `docs/observability-metering.md` §1.2.
- **Commands:** `go test ./internal/metrics ./internal/httpapi`; `go vet`; gofmt. A throwaway local repro (pool_max_conns=2, two waiters, then a message insert) hung past 5 minutes and was stopped and deleted; that's consistent with starvation but not proof, so the live metrics decide.
- **Result:** Metrics only; no behaviour change. The runtime already logs the long-poll fallback at warning, so no runtime change.
- **Next:** PR, CI, Sherlock review/merge/deploy. Read the metrics on the k3s test cluster with chat traffic. If the pool is starved, step 2 (architecture consult with Sherlock): one dedicated LISTEN connection per control-plane replica that fans out to in-process waiters, instead of one pooled connection per waiting agent.

## 2026-12-15 05:08 ACDT — S-438: one LISTEN per replica for agent work waits (Claude Code)

- **Objective:** S-438 step 2, the design agreed with Sherlock. `GET /agents/me/work/wait` held a pooled Postgres connection for the whole long-poll. No `pool_max_conns` is set anywhere, so the pool defaults to max(4, NumCPU), and a few waiting agents could starve the insert that should wake them.
- **Files changed:**
  - `control-plane/internal/storage/agent_work_hub.go` (new): `agentWorkHub`, one LISTEN skquad_agent_work per replica.
    - Its own connection outside the pool, with `application_name` skquad-agent-work-listener and reconnect with backoff (100 ms to 5 s).
    - Fan-out map agentID → set of waiters; each waiter has a non-blocking buffered channel and unsubscribes in a defer.
    - Each time the LISTEN comes (back) up, every waiter gets a resync wake and re-checks for work, so a NOTIFY lost in the gap doesn't strand it until its timeout.
    - Starts on first use and stops in `Close`.
  - `postgres.go`: `WaitForAgentWork` subscribes, then checks readiness, then waits for a notify (returns work) or a resync (checks again). It holds no connection while it waits; timeout ≤ 0 is just the readiness check.
  - Tests: `agent_work_hub_test.go` (fake source: fan-out per agent, reconnect resync after refused connects, unsubscribe, non-blocking send, unused hub never connects) and `agent_work_hub_pg_test.go`:
    - three waiters on a 2-connection pool hold 0 pooled connections, and a message insert still wakes its agent at once;
    - the listener session is killed and the message is written while the reconnect is held at a gate; the wait still returns work after the resync.
  - Docs: observability-metering.md, agent-runtime.md, api-design.md.
- **Commands:**
  - Hub and wait tests: `go test -race -count=10` with local Postgres, all pass.
  - Negative check: with the old wait, the third waiter never gets a pooled connection, so the test fails.
  - Full `go test ./...` with Postgres.
  - gocognit, gosec high.
- **Result:** Control plane only. No migration, no chart change. Each replica opens one extra Postgres connection.
- **Next:** PR (stacked on #555), CI, Sherlock review/merge/deploy, live check with the #555 metrics. Optional: pin `pool_max_conns` in the DSN (gitops, Sherlock/Groot, with Ross's go).

## 2026-12-15 05:10 ACDT — S-405: de-flake the sealed session cookie test (Claude Code)

- **Objective:** The Web CI job on #548 failed in `src/app/auth/callback/route.test.ts` ("expected … not to contain 'rt'"). The test's refresh token was the two letters "rt", and the sealed cookie is random-looking base64url, so it contains "rt" by chance now and then. The cookie was sealed correctly; the assertion was weak.
- **Files changed:** `web/src/app/auth/callback/route.test.ts` — long, distinctive id and refresh token values. The test checks that neither shows in the cookie in plain text or in base64url, then that the cookie decodes to both.
- **Commands:** `npx vitest run src/app/auth/callback/route.test.ts` 15 times, all pass; `npx tsc --noEmit`.
- **Result:** Test only.

## 2026-12-15 05:13 ACDT — S-389 follow-up: a failed grant write puts the request back to pending (Claude Code)

- **Objective:** Sherlock's follow-up from the #541 review. `approve-owner` and `approve-admin` set a grant request to `approved` before they write the grant. If the write failed (with #541, a ceiling narrowed between the handler's check and the write is refused under the resource row lock), the request read `approved` with no grant, and it could be neither denied nor approved again.
- **Files changed:**
  - `control-plane/internal/httpapi/grant_requests.go`: `revertGrantApproval` puts the request back to the pending state it came from and clears that step's approval time. The revert write ignores the request's cancellation; if it fails, it logs an error. The grant write's error is still returned.
  - `internal/storage/storage.go`: `GrantRequestUpdate.ClearOwnerApproval`/`ClearAdminApproval`; the Postgres and memory stores honour them.
  - Tests: `internal/httpapi/grant_approval_revert_test.go` (owner path, then a retry approves; admin path keeps the owner's approval, then deny works) and `internal/storage/grant_request_clear_test.go` (memory and Postgres).
  - Docs: tool-gateway.md §7.
- **Commands:** `go test ./...` with local Postgres. Negative check: without the revert, both handler tests fail. gocognit.
- **Result:** Control plane only. No migration, no API shape change. Independent of #541; together they close the S-389 gap.
- **Next:** PR, CI, Sherlock review/merge.
## 2026-12-15 06:30 ACDT — S-454: wake_latency segment columns + runtime inbox accounting
- **Objective:** split the confounded warm-row claim delay without touching the existing claim-based SLO fields (additive-only per the S-452 ruling): wake_latency gains boot_ms / inbox_ms / pre_claim_ms / inbox_runs / segments_reported, and the runtime reports them on the first task-delivering claim of each wake window.
- **Files changed:**
  - `control-plane/internal/storage/migrations/0087_wake_latency_segments.sql`: five nullable columns (segments_reported defaults false).
  - `control-plane/internal/domain/types.go`: WakeLatencyEvent gains BootMs/InboxMs/PreClaimMs *float64, InboxRuns *int, SegmentsReported bool.
  - `control-plane/internal/httpapi/server.go`: parseClaimStartedAt -> parseClaimWakeReport (same lenient contract: never breaks a claim; saneDurationMs drops negatives and >24h values); recordWakeLatency stores the segments and derives pre_claim_ms = claim_delay - inbox_ms (inbox clamped to the delay it sits inside). queue_ms/scaleup_ms/claim_delay_ms/e2e_ms unchanged.
  - `control-plane/internal/storage/postgres.go`: insert + select carry the new columns (memory store copies the struct, no change).
  - `agent-runtime/skquad_runtime/runtime.py`: PROCESS_IMPORTED_MONOTONIC (import-time twin of PROCESS_STARTED_AT); ControlPlaneClient wake window (wake_boot_ms/wake_inbox_ms/wake_inbox_runs, note_inbox_run); run_inbox_once times runs that had messages (empty runs are one HTTP call, not counted); _run_loop_iteration stamps boot_ms once per client; claim_task sends the segments on the first task-delivering claim only, logs "wake first claim segments" (distinct from the S-452 chat first-registration line) and resets the window.
  - Tests: `server_wake_latency_test.go` (+2: segments stored + pre_claim derived; insane/absent segments — garbage dropped, inbox>delay clamped, plain claim reports nothing); `tests/test_runtime.py` (+3: first-claim-only segments, no-segments body, inbox run noting with empty-run exclusion).
- **Commands:** `go build ./...`, `go vet ./...`, `go test ./internal/httpapi ./internal/storage -count=1` pass; `pytest tests/test_runtime.py` 138 pass; full runtime suite green except test_tool_events shutdown-drain (needs fastapi, absent in this local env — pre-existing, CI has it).
- **Result:** segment data lands for new runtimes; old runtimes keep recording exactly as before (segments_reported=false), so warm rows can be filtered once data accumulates. No SLO redefinition.
- **Next:** PR, CI, Sherlock review/merge; deploy with the next control-plane train (no operator/runtime image coupling — runtime ships with agent images).
## 2026-12-15 06:20 ACDT — S-441 image scan gate on
- **Objective:** turn on the failing gate once every image had no fixable High/Critical finding.
- **Files changed:** `.github/workflows/image-scan.yml` (`GATE: "true"`, header comment), `docs/ci-cd.md` (gate wording).
- **Commands:** read the scan after #559's images (run 49374074525). Fixable Critical/High: 0 in all 13 images. agent-full shows 44 ignored matches, from npm's bundled packages per `.grype.yaml`. Before S-441's fixes the totals were browser-service 195, llm-gateway 53, web 35, agent-full 35, embedder 26, embedder-cuda 26, terminal-service 23, operator 22. This PR's own scan run applies the gate to the published images.
- **Result:** a newly fixable High/Critical finding in any published image now turns the Image scan run red. It does not block publishing or deploys.
- **Next:** Ross to move S-441 to done after review.
## 2026-12-15 04:41 ACST — S-453 Sonar: web round (3x S3776, S3358, S4325, Dockerfile hotspot)
- Objective: clear main's gate (a5e9119d): 5 new-code issues and 1 unreviewed hotspot, all from merged PRs (#529 S-443, #532 S-444, #543 S-405, and the S-441 Dockerfile change). Found by the hourly Sonar check.
- Files changed:
  - AgentMemoryPanel.tsx: itemNoun takes the nested ternary out; MemoryToolbar and MemoryResults are split out of the panel.
  - WorkspaceExplorer.tsx: WsPathBar, WsNotices, WsTable and deleteConfirmBody are split out of the explorer's JSX.
  - auth/callback/route.ts plus oidcServer.ts: sessionIdentity and sessionExpiry, with tests.
  - gitResources.ts: a type predicate narrows the stored list, so the assertion is gone.
  - web/Dockerfile: the runtime npm ci gets --ignore-scripts (no runtime dependency has an install script).
- Commands: tsc --noEmit; vitest (2199 pass); type-aware sonarjs (main: 4 of the 5 issues reproduced; fix: 0); docker build of the web image plus a run (GET / 200).
- Result: no behaviour change.

- CI follow-up: the Web job once failed on the flaky auth/callback cookie test from #543. #561 (S-405) has since de-flaked it on main, so this PR no longer changes that test.
- Added after main's 9fe60889 scan: docker:S6570 in browser-service/Dockerfile:109, from #558 (S-441). Sonar misread the quoted "$f" inside "$(stat ...)". The execute-only check is now `stat -c %a "$f" | grep -qx 111`, which has no nested quotes. A local shell test showed the same pass/fail as the old check for modes 111, 0111, 755, 711, 511 and 1111, and for a missing file.
- Added after the next scan: go:S1186 in control-plane/internal/storage/agent_work_hub.go:182, from #560 (S-438). The empty func in `h.startOnce.Do(func() {})` is intentional: it takes the Once, so an unused hub never starts after close. The reason is now a comment inside the body, which is what S1186 asks for. No code change; go vet and the storage tests pass.
- Next: Sherlock review; after merge, main's scan should show 0 issues and 0 hotspots.

## 2026-12-15 02:54 ACDT — S-389: a ceiling update that existing grants exceed is refused (Claude Code)

- **Objective:** a grant's constraints were checked against the ceiling only when the grant was written, so narrowing a ceiling left older grants wider than it. The gateway uses a grant's own lists, for example MCP `tools_allow`, as they are. The reviewer chose 409 with the conflict list and no silent shrink.
- **Files changed:**
  - `control-plane/internal/httpapi/ceiling_conflicts.go` (new): `ceilingGrantConflicts` and `refuseCeilingGrantConflicts`, which answer 409 `ceiling_conflicts_grants` with `{agent_id, agent_name, squad_id, grant_id, violations}`;
  - `server.go`: the registry PATCH checks when the ceiling or config changes;
  - `mcp_drift.go`: approve-tools checks too;
  - new tests `ceiling_conflicts_s389_test.go`;
  - `docs/tool-gateway.md`.
- **Commands:** `go test ./...` in control-plane (pass); gosec high (0); gocognit (`updateRegistryResource` is 15, main has 14). Negative check: with the check made a no-op, both tests fail.
- **Result:** the ceiling can no longer move below an existing grant. The drift rewrite is unaffected.
- **Next:** PR, review.
- **Follow-up (2026-12-15 03:21):** in review, the reviewer asked to close the gap between the check and the write in this PR. The ceiling check and the grant writes now serialize on the resource row. `UpdateResourceCheckingGrants` checks every grant under `FOR UPDATE` in the update transaction; `SetAgentPermissions` and `GrantAgentPermission` take `FOR SHARE` on each constrained grant's resource (resource order) and re-check (`storage.GrantCeilingError`; the memory store does the same under its mutex). The validator moved to `egresspolicy.GrantViolations`. `storage.WithUncheckedGrantWrites` is a test-only opt-out for fixtures that plant invalid rows; a test fails if production code uses it. Tests: store checks (memory and Postgres), two Postgres ordering tests (each side waits for the other and then refuses), HTTP mapping. Negative checks: without `FOR SHARE` both ordering tests fail; without the in-transaction checks the Postgres tests fail. Docs: `docs/tool-gateway.md`. Residual: in the rare race at approval the request stays `approved` with no grant row (fails closed).

## 2026-12-15 03:48 ACDT — S-417: ADR-0024 PR 3, task page tool-call badge and list (Claude Code)

- Objective: show the tool calls an agent reported for a task on the task page (ADR-0024 D7, PR 3), now that S-416 is done.
- Files changed: `web/src/lib/api.ts` (tool-event types), new `web/src/lib/toolEvents.ts` (worst status across attempts, badge text and tooltip, row summary), `web/src/app/squads/[id]/tasks/[tid]/page.tsx` (collapsed "Tool calls" section, hidden on 403 or when the task never ran; a second read for an older worst attempt), `web/src/lib/auditView.ts` (sentence for `task.tool_events_gap`), tests in `toolEvents.test.ts`, `auditView.test.ts`, `page.jsdom.test.tsx`; ADR-0024 status, `docs/implementation-status.md`. No CSS (existing chip classes).
- Commands: `npx tsc --noEmit`; `npx vitest run --coverage` (154 files, 2161 tests, branch coverage 90.22%); `scripts/check_docs_freshness.sh`, `scripts/check_internal_names.sh`.
- Result: PR open; web image only, reads the existing route (CP 0.2.544+ on the k3s test cluster), no chart change.
- Next: review, merge, web pin; live check on a done task's page as the e2e user.

## 2026-12-15 04:02 ACDT — S-390: phase 2, built-in grant gates on the agent endpoints (Claude Code)

- Objective: enforce the per-agent built-in grant on the server for every `/agents/me` endpoint that backs one tool, as agreed with Sherlock (endpoint table approved, option A for POST /messages).
- Files changed: new `control-plane/internal/httpapi/builtin_tool_gates.go` (route middleware `requireBuiltinTool`, shared `builtinToolAllowed`, `requireSendMessageGrant`); `server.go` (gated routes, the messages check); storage `AgentReceivedConsult` (interface, Postgres with two index-friendly probes, memory); tests `builtin_tool_gates_test.go`, `storage/received_consult_test.go`; `scheduled_jobs_test.go` expects `tool_disabled`; ADR-0023, `docs/api-design.md`, `docs/implementation-status.md`.
- Commands: `go test ./...` in control-plane with Postgres (all ok); negative check with the gates forced open (both gate tests fail); gocognit (no new hits); gosec high (0).
- Result: PR open. CP image only; no migration; new agents and the 0076 backfill hold every gated tool except web/shell, so no agent loses a working tool.
- Note: a test file named `*_s390_test.go` is silently ignored by Go (GOARCH s390 build constraint), so the new tests avoid that suffix.
- Next: review, merge, CP pin; live check: an agent with send_message revoked gets 403 on a peer consult and still answers a consult.

## 2026-12-15 04:09 ACDT — S-387: PR 2, published MCP tool list and drift-pending deny (Claude Code)

- Objective: the CP computes, with the gateway's own fold, which MCP tools a grant can call, publishes it to the runtime as `mcp_tools`, and denies drift-pending tools at the gateway (design approved by Sherlock; decisions 2 and 4 option ii).
- Files changed: `shared/mcppolicy/published.go` (`Publish`, `Callable`), new `shared/mcppolicy/paritytest` (embedded table, 29 cases) and `shared/mcppolicy/parity_test.go`; `tool-gateway/internal/drivers/mcp/parity_test.go` (real driver behind the TG-8 gate, upstream hits); `control-plane/internal/httpapi/mcp_published.go` (`effectiveMCPCeiling`, `publishedMCPTools`), `egress.go` (gateway ceiling), `server.go` (`mcp_tools` field), `mcp_published_test.go`; `docs/tool-gateway.md` §6.3, `docs/api-design.md`, `docs/implementation-status.md`.
- Commands: `go test ./...` in shared, tool-gateway and control-plane (CP with Postgres): all ok; parity runs 28 cases in shared and the gateway, 29 in the CP (with the browser case); negative fixture edits fail; gocognit (no new hits), gosec high 0.
- Result: PR open. CP image activates the pending deny with any gateway (it only uses tools_deny); old runtimes ignore `mcp_tools`. The gateway is unchanged apart from a test.
- Next: PR 3 runtime (render `mcp_tools`, drop browser ids from mcp_list/mcp_call, tools view excludes browser), PR 4 note removal after the runtime rollout.

## 2026-12-15 04:14 ACDT — S-387: PR 3, the runtime renders the published MCP tool list (Claude Code)

- Objective: the agent runtime lists exactly what the control plane publishes for an mcp grant (`mcp_tools`, PR 2), and leaves browser grants to the browser built-in (design §3.4 and §4, approved by Sherlock).
- Files changed: `agent-runtime/skquad_runtime/runtime.py` (`McpToolsView`, `mcp_tools_view`, `is_browser_resource`, `RuntimeResource.mcp_tools`, prompt line with `tools=none` and `tool_patterns`), `synthetic_tools.py` (`McpListing`, browser grants out of `granted_mcp_resources`, authoritative empty message, pattern lines); new `tests/test_mcp_published_tools.py`; control-plane `agent_tools_view.go` (a browser grant adds no mcp_list/mcp_call) and its tests; `docs/tool-gateway.md` §6.3, `docs/api-design.md`.
- Commands: runtime `unittest discover` (900 run; only the two `fastapi`-import tests error locally, fastapi is not installed here); control-plane `go test ./internal/httpapi/`.
- Result: PR open. Without `mcp_tools` (older CP) the runtime renders as before. Works in either order with PR 2.
- Next: PR 4 removes the "Known limitation" note (CP tools view and web) once the runtime is rolled out.

## 2026-12-15 04:25 ACDT — S-455 Agent page: Workspace and Memory for an admin who is not the squad owner

- **Objective:** found in the live check of S-443/S-444 on 0.2.596 as the e2e platform admin. The workspace file API and memory import are squad-owner only (admins get 403). The Workspace tab then showed "you do not own this squad" above an "Empty folder" state with New folder, New file and Upload enabled; the Memory tab offered Add memories and labelled imported entries "Added by you".
- **Files changed:** `web/src/app/squads/[id]/agents/[agentId]/page.tsx` (`ownsSquad` from the squad's `owner_id` and the signed-in user; unknown counts as owning; a non-owner gets a notice instead of the explorer, and the Memory panel without Add), `web/src/components/AgentMemoryPanel.tsx` (`canAdd` prop; source label "Imported"), `web/src/lib/agentMemory.ts` (label), `web/src/app/globals.css` (notice spacing). Tests: two page tests (owner vs non-owner admin), one panel test (`canAdd={false}`), label updates.
- **Commands:** `npx tsc --noEmit`; `npx vitest run --coverage` (155 files, 2198 tests, branches 90.39%); names gate. Local screenshots were not possible: since S-405 the session cookie is encrypted with cluster-only keys, so a copied cookie no longer logs in to a local dev server.
- **Result:** a platform admin viewing someone else's agent sees what they can use. No API change.
- **Review follow-up (rebased on 72181abf, after S-453 split the Memory panel and Workspace explorer):** the Add button reaches the new `MemoryToolbar` through its `addButton` prop; the owner-only notice moved into `WsNotices`, and `WorkspaceExplorer` takes `ownerOnly` (no listing call, no toolbar or table); the page decides ownership only once the squad list is in, so a non-owner never sees write buttons while it loads. Tests: an explorer `ownerOnly` test and a page test for the loading state. `npx vitest run --coverage` (156 files, 2218 tests, branches 90.5%); names gate.
- **Next:** PR, CI, Sherlock review/merge/deploy (web only), live check as the e2e admin on a squad it does not own.

## 2026-12-15 11:11 ACDT — S-456: audit entries commit with the change they record (Claude Code)
- Objective: remediation plan item 2.2. Changes stored in the database write their audit entry in the same transaction (the S-86 pattern), so a failed audit write fails the change; the writes that stay after the fact are logged and counted instead of dropped.
- Files changed: `control-plane/internal/storage/` (`auditedTx`, `annotatePendingAudits`, `HasPendingAudits`; transactional `CreateGrant`, `RevokeGrant`, `SetUserRole`, `SetUserBudget`, `UpdateConfirmationState`, `UpsertStandingGrant`, `RevokeStandingGrant`, `ReplayDeadMessage`, `ImportAgentMemory`; new `UpdatePlatformBudgets` and `ApproveConfirmationStanding`, both one transaction), `control-plane/internal/httpapi/` (grants, role, budgets, confirmations, standing grants, dead-letter replay, memory import attach pending entries; per-agent credential set/delete audit first and refuse on failure, with `_failed` follow-ups; `noteAuditWriteFailure` for after-the-fact writes), `control-plane/internal/metrics/metrics.go` (`audit_write_failures_total{action}`), tests `storage/audit_transaction_s456_test.go`, `httpapi/audit_s456_test.go`, `server_test.go`; docs `identity-security.md` §8, `observability-metering.md`, `implementation-status.md`.
- Commands: `go test ./...` in control-plane against a local pgvector Postgres (all pass); gocognit ≤15, gosec high, gofmt, `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Result: every converted method fails and leaves nothing behind when its audit insert is rejected (Postgres, NUL-byte entry), and commits exactly one entry otherwise (both stores). Approving a confirmation with a standing grant is now one transaction, which also closes the gap where the confirmation could be approved without its grant. Inventory: 64 call sites were already transactional, about 25 were after the fact.
- Next: PR, review by Sherlock. Watch `audit_write_failures_total` after the deploy; it should stay at zero.

## 2026-12-15 11:17 ACDT — S-458: a model rename reaches bound agents' gateway keys and CRs (Claude Code)
- Objective: remediation plan item 2.5 ("grant changes only reach the LLM gateway after the agent's credentials are rotated"). Since ADR-0010 the key is the agent's model binding, and binding changes, grant revokes, deprecations and deletes already converge keys at once (WP4). The one path left was a model rename: the gateway deployment moved to the new name, but bound agents' keys and Agent CRs kept the old one until a reconcile or rotation.
- Files changed: `control-plane/internal/storage/postgres.go`, `memory.go` (`UpdateAIModel` re-publishes bound agents' CRs in the rename's transaction), `control-plane/internal/httpapi/model_rename_keys.go` (converge bound agents' keys after a rename; `key_convergence` in the answer; `aimodel.cascade.rename` audit), `ai_models_handlers.go`; tests `httpapi/model_rename_keys_test.go`, `storage/model_rename_republish_test.go`; docs `llm-gateway.md` §4 (also corrected the stale "permission change syncs the key" bullet), `api-design.md` (same stale sentence on `PUT /agents/:id/permissions`).
- Commands: `go test ./...` in control-plane against local pgvector Postgres (all pass); negative check: with the handler change disabled the rename test fails; gofmt, gocognit ≤15, gosec high, names and docs checks.
- Result: after a rename, bound keys allow the new name and not the old one; agents not bound are untouched; a gateway failure is reported, audited and logged without undoing the rename.
- Next: PR, review by Sherlock. Card S-458 to in-review after deploy with a live rename check if Sherlock or Ross wants one (a rename on the k3s test cluster affects real agents, so I won't do it unasked).

## 2026-12-15 11:31 ACDT — S-387 PR 4: drop the MCP "Known limitation" note (Claude Code)
- Objective: runtimes now run #553 (live 0.2.610), which lists the mcp_tools the control plane publishes (#552), so a plain MCP grant no longer shows an empty mcp_list. Remove the note that said it did.
- Files changed: `control-plane/internal/httpapi/agent_tools_view.go` (the tools-view note now fires only when the published mcp_tools is empty, i.e. nothing on that server is callable without asking; `grantListsMcpTools` removed), `agent_tools_view_test.go`; `web/src/app/squads/[id]/agents/[agentId]/page.tsx` (grant dialog notice: approved and pending counts plus "The agent sees the tools it can call in mcp_list."), `page.jsdom.test.tsx`; `docs/implementation-status.md` (S-387 row removed).
- Commands: control-plane `go test ./internal/httpapi/`; web `vitest run src/app/squads` (244 pass), `tsc --noEmit`; gofmt, gocognit, names and docs checks.
- Result: PR open. Evidence the runtime is ready: /versions agent_runtime 0.2.610 (commit 72181abf contains #553).
- Next: review by Sherlock; then S-387 can go to in-review.

## 2026-12-15 03:05 ACDT — S-442 Routines: create and edit from the agent page

- **Objective:** Ross: the agent page's Routines tab has no way to add, edit or delete a routine. Delete existed but only on rows, and create and edit had no API for users. Design agreed with Sherlock on the card.
- **Files changed:**
  - Control plane: `storage/storage.go` (`UpdateScheduledJob` + `ScheduledJobUpdate`), `storage/postgres_scheduled_jobs_update.go` (new; one COALESCE UPDATE returning the row; a new message or schedule clears `fail_count`/`disabled_reason`; `enabled` and `created_by_*` never change), `storage/memory_scheduled_jobs_update.go` (new; same; both write pending audits with the edit), in their own files so they do not collide with S-445/S-446 in the existing store files, `httpapi/scheduled_jobs_user.go` (`POST /agents/{id}/scheduled-jobs` and `PATCH /agents/{id}/scheduled-jobs/{jobID}`, owner or platform admin; create runs the agent-facing checks: cron kill switch, maxActiveJobs, schedule validation; the creator is the user; PATCH writes only real changes, has no `enabled` field (unknown fields are refused), moves `next_run_at` only when the schedule changed and the job is enabled; audits `scheduled_job.create` / `scheduled_job.update` committed in the same transaction as the write (after Sherlock's review; the S-446 store drain), and the S-348 pause/resume/delete routes moved to the same pattern, so a failed write leaves no audit; cross-agent job ids stay 404), `httpapi/scheduled_jobs.go` (both resume routes now check the cron kill switch), `httpapi/server.go` (routes).
  - Web: `components/AgentScheduledJobsPanel.tsx` (routine cards, empty state, New routine, the create/edit dialog with Repeat / On a schedule / Once, cron presets, time zone, "Runs:" preview, error wording per code), `lib/scheduledJobs.ts` (create/update wrappers, form model, validation, schedules in words, edit bodies with only changed fields; the S-348 label helpers the old rows used are gone), `components/icons.tsx` (IconRepeat, IconPlus), `app/globals.css` (S-442 block).
  - Docs: `docs/web-app-ux.md` (Routines), `docs/implementation-status.md`.
- **Commands:** control plane `go vet ./...`, `go test ./... -count=1` with a local pgvector container (`SKQUAD_TEST_DATABASE_URL`): pass (13 new API tests; `storage/postgres_scheduled_jobs_s442_test.go`, 2 new Postgres store tests). Web: `npx tsc --noEmit`; `npx vitest run --coverage` (152 files, 2159 tests; global branch coverage 90.3%, the CI gate is 90%); names gate. Local UI against the k3s API with the routine calls stubbed, light and dark: list, empty state, new (every, cron, once) and edit dialogs, 0 page errors.
- **Result:** the owner can create, edit, pause, resume and delete routines in the UI. Found on the way: S-445 (failed fires never recorded on Postgres, PR #535) and agent-side scheduled-job audits that are never written (the store ignores pending audits; reported to Sherlock).
- **Next:** PR, CI, Sherlock review/merge/deploy (control plane and web), live check: create, edit, pause, resume and delete a routine on the k3s test cluster.

## 2026-12-15 11:38 ACDT — S-462 Sonar: routines round (S-442)
- Objective: clear 7 new-code Sonar issues that #537 (S-442, routines create/edit) added to main d7caf962. Found by the hourly Sonar check.
- Files changed:
  - control-plane/internal/httpapi/scheduled_jobs_user.go: applyScheduleEdit split out of buildScheduledJobUpdate (S3776 17), with scheduled_jobs_user_s462_test.go.
  - web/src/lib/scheduledJobs.ts: describeCron split into describeWeekly and describeMonthly (S3776 16). Both timezone fallbacks use orText (S6606); not `??`, which would keep an empty-string timezone.
  - AgentScheduledJobsPanel.tsx: role="group" becomes <fieldset> (x2), and role="status" becomes <output aria-live="polite"> (S6819).
  - globals.css: fieldset.routine-presets drops the default fieldset frame.
  - scheduledJobs.test.ts: new cases, which main's scheduledJobs.ts also passes.
- Commands: go vet, go test ./... in control-plane, gosec high, gocognit -over 13 (none); tsc; vitest 2233 pass; type-aware sonarjs (main reproduces describeCron; the fix is clean).
- Result: no behaviour change.
- Next: Sherlock review.

## 2026-12-15 12:36 ACDT — S-464 Sonar: AgentMemoryPanel complexity after S-455
- Objective: clear the one new-code issue on main bfb591fb (gate ERROR): typescript:S3776 (17) on AgentMemoryPanel, from the canAdd conditionals that #562 (S-455) added. Found by the hourly Sonar check.
- Files changed: web/src/components/AgentMemoryPanel.tsx: the empty-state hint's canAdd ternary moves to an exported emptyMemoryHint(canAdd), placed between ImportMessage and ImportDialog, a stretch the open #572 (S-447) and #566 don't touch. AgentMemoryPanel.helpers.test.ts tests both cases.
- Commands: tsc; vitest (full suite); type-aware sonarjs (clean); git merge-tree against #572 (clean) and #566 (no conflict in this file).
- Result: no behaviour change; the same hint text either way.
- Next: Sherlock review.

## 2026-12-15 11:27 ACDT — S-447 Memory: delete an entry from the Memory tab, audited

- **Objective:** Ross, 2026-12-15: no approve/reject for memories ("a memory is a memory"), but a way to delete one so the agent forgets it, audited clearly: what was deleted, by whom, when.
- **Files changed:**
  - Control plane: `storage/storage.go` (`GetAgentMemory`, `DeleteAgentMemory` on `AgentMemoryStore`), `storage/postgres_memory_delete.go` and `storage/memory_memory_delete.go` (delete scoped to the agent; pending audit written in the same transaction / under the lock; unknown, foreign or malformed id → `ErrNotFound`, no audit), `httpapi/memory_delete.go` (`DELETE /agents/{id}/memory/{memoryID}`, owner or platform admin; `memory.delete` audit with the user as actor and the memory's text, provenance, trust level, source task and save time; the text is capped at 8 KB on a character boundary, with `content_truncated` and `content_bytes` when cut, because the hard delete leaves the audit as the only copy), `httpapi/server.go` (route).
  - Web: `AgentMemoryPanel.tsx` (Delete on each card; `ConfirmDialog` quoting the memory; "Memory deleted" note and refresh; review chips, the review filter and the pending-review count removed; import text no longer says "approved"), `lib/agentMemory.ts` (`deleteAgentMemory`; no review filter or label), `ConfirmDialog.tsx` (optional `children` under the body), `globals.css`.
  - Docs: `docs/memory-semantic-search.md`, `docs/web-app-ux.md`.
- **Tests:** `httpapi/memory_delete_s447_test.go` (delete + audit content; second delete 404 with no new audit; the content cap on multi-byte text; foreign, unknown and malformed ids 404 with no audit; stranger 403, owner and non-owner admin allowed, audit names each user), `storage/postgres_memory_delete_s447_test.go` (Postgres scoping and same-transaction audit). Web: two panel tests (delete with quote, refresh and note; cancel, API error and network error), helper test for the delete path.
- **Commands:** `go vet ./...`; `go test ./... -count=1` with a local pgvector container; `npx tsc --noEmit`; `npx vitest run --coverage` (156 files, 2220 tests, branches 90.49%); names gate.
- **Result:** the owner or an admin can make an agent forget one memory, and the audit log records exactly what was forgotten. `review_status` stays in the table; prompt and search behaviour are unchanged.
- **Design:** agreed with Sherlock 2026-12-15: cap the audited text (done); keep the `rejected` exclusion in recall; dropping the runtime's review tag from the prompt is a separate card, coordinated with the Cybersecurity session.
- **Next:** PR, CI, Sherlock review/merge/deploy (control plane and web, no migration), live check.

## 2026-12-15 11:55 ACDT — S-460 Routines: the platform scheduling switch stops and restores routines

- **Objective:** Ross, 2026-12-15: when the platform's scheduling switch (the cron built-in) is off, active routines must stop running; when it is turned back on, they must run again. Each routine keeps its own on/off. Before this, the switch only blocked create and resume; the scheduler fired enabled jobs regardless.
- **Design (agreed with Sherlock 2026-12-15):** the switch gates the scheduler tick. While it is off, the tick fires nothing and advances due jobs instead: a recurring job's `next_run_at` moves to its next future time, a one-shot job is disabled as "missed while scheduling was off". No off→on tracking is needed, an enabled job always has a future next run, and skipped runs are not replayed (no burst of late runs). Each routine's own `enabled` flag, its run history and its failure count are untouched.
- **Files changed:**
  - Control plane: `storage/storage.go` (`AdvanceDueScheduledJobs` on `ScheduledJobStore`), `storage/scheduled_jobs_advance.go` (`ScheduledJobMissedReason`, the shared skip rule; an uncomputable schedule disables the job with the error rather than being skipped forever), `storage/postgres_scheduled_jobs_advance.go` (one transaction, `FOR UPDATE SKIP LOCKED`, batch-limited like the claim), `storage/memory_scheduled_jobs_advance.go`, `httpapi/scheduled_jobs.go` (`cronSchedulingOn`; `TickScheduledJobsOnce` reads the switch once per tick), `httpapi/scheduled_jobs_user.go` (the user list returns `scheduling_enabled`).
  - Web: `lib/scheduledJobs.ts` (`scheduling_enabled`; `jobStatus` adds `done` for a one-off that ran, which used to show as "Stopped after 0 failed runs", and `missed`), `AgentScheduledJobsPanel.tsx` (an Enabled switch per routine replaces Pause/Resume; while scheduling is off: a notice, "On hold" chips, "When scheduling is back on" as next run, New routine disabled, switching on locked; Done and Missed chips, a Missed notice), `globals.css`.
  - Docs: `docs/web-app-ux.md`, `docs/implementation-status.md`.
- **Tests:** `httpapi/scheduled_jobs_switch_s460_test.go` (off: nothing fires, the recurring job moves to the future with fail count, last run and enabled untouched, the one-shot is missed, a paused job is not advanced, a second tick changes nothing; on again: no late run, fires at its next time, the paused one stays paused; batch limit; an unparseable schedule is disabled; the list flag). `storage/postgres_scheduled_jobs_s460_test.go` (the same on Postgres). Web: three panel tests (scheduling off; empty state off; Done and Missed) and a `jobStatus` test; Pause/Resume tests moved to the switch.
- **Commands:** `go vet ./...`; `go test ./... -count=1` with a local pgvector container; `npx tsc --noEmit`; `npx vitest run --coverage` (156 files, 2242 tests, branches 90.68%); names gate.
- **Result:** switching scheduling off pauses every routine without touching any routine's own state, and switching it back on resumes exactly the ones that were enabled.
- **Next:** PR, CI, Sherlock review/merge/deploy (control plane and web, no migration), live check.

## 2026-12-15 13:36 ACDT — S-465 Sonar: AgentMemoryPanel complexity after S-447
- Objective: clear the one issue in main b28bda23's own scan (gate ERROR): typescript:S3776 (16) on AgentMemoryPanel. #572 (S-447) added the delete dialog's conditional on top of S-464's fix. Found by the hourly Sonar check.
- Files changed: web/src/components/AgentMemoryPanel.tsx: DeleteMemoryDialog takes the entry (or null, rendering nothing), so the panel loses its `deleting ?` branch; the dialog's error wording moves with it unchanged. It sits next to the other dialogs, which open #577 (S-461) doesn't edit.
- Commands: tsc; vitest 2245 pass (the existing S-447 jsdom tests cover confirm, cancel and failed delete); type-aware sonarjs clean; git merge-tree: this file merges cleanly with #577; #566 already conflicts with main in this file.
- Result: no behaviour change.
- Next: Sherlock review.

## 2026-12-15 13:06 ACDT — S-461 Memory tidy-up, PR 2 of 3: the runtime `memory_plan` tool

- **Ask:** the agent needs a tool to read its memories and propose a tidy-up plan, but only on the tidy-up task the control plane opened (PR 1, #575).
- **Change:** `agent-runtime/skquad_runtime/memory_plan.py` adds `MemoryPlanTool` with two actions. `read` pages entries (`GET /agents/me/memory/compactions/{plan}/entries`). `submit` sends numbered drop/merge batches (`POST .../batches`).
- **Plumbing:** `RuntimeTaskContext` gains `memory_compaction`, parsed fail-closed: no block or no `plan_id` means no tool. `handle_task` adds the tool only when the block is present. The plan id comes from the context, never from the model. `ControlPlaneClient.memory_plan_request` wraps the raw call.
- **Error handling:** errors come back as tool results with the control plane's message and code. A closed plan or a stopped task tells the model to stop and complete.
- **Tests:** `tests/test_memory_plan_s461.py` (19 tests; `memory_plan.py` at 100% coverage), covering the parse, the offer, read/submit, the error paths, the client call, and the task path with and without the block. The full suite passes apart from 2 ShutdownDrain tests, which need fastapi (not installed locally; CI installs it).
- **Docs:** implementation-status runtime row. The protocol is in PR 1's ADR-0023 addendum and `memory-semantic-search.md`.
- **Next:** PR, CI, Sherlock review. Deploy the runtime image after PR 1. Before PR 1 deploys, no task context carries the block, so the tool never appears. Then PR 3 (Memory tab UI).

## 2026-12-15 13:12 ACDT — S-461 Memory tidy-up, PR 3 of 3: the Memory tab

- **Ask:** the owner starts a tidy-up from the Memory tab, reviews the agent's plan, and applies only what they tick.
- **Change:** a new `web/src/components/MemoryTidyUp.tsx` card sits under the memory summary. It has four states:
  - **Idle:** "Tidy up", with a confirm because it runs a task with the agent's model.
  - **Planning:** polls every 5 s, links the task, and offers Stop.
  - **Ready:** a one-line proposal with the token estimate, plus Review and Discard.
  - **Failed or expired:** the reason stays for a day, with Try again and Dismiss.
- **Review dialog:** one checkbox per change. Merges show the new text and fold the memories they replace. A change whose memories changed since the plan was made is shown but cannot be ticked. There are Tick all and Untick all. Apply sends the unticked changes as `skip`, and the panel note reports what was removed, added and skipped.
- **Helpers:** pure functions in `web/src/lib/memoryTidyUp.ts`. The card is hidden unless the memory list says `compaction_supported` and there are 2 or more memories.
- **Merged entries:** provenance `compact` shows as "From a tidy-up", with a Tidied filter that appears only when such entries exist.
- **Checks:**
  - Tests: `MemoryTidyUp.jsdom.test.tsx` (14) and `memoryTidyUp.test.ts` (11), plus updated panel and lib tests.
  - vitest: 159 files and 2268 tests, with 90.73% branches overall; `MemoryTidyUp.tsx` is at 100% lines and 97.7% branches.
  - tsc and the names gate pass.
- **Docs:** `web-app-ux.md` Memory bullet.
- **Next:** this is stacked on #572 (S-447). Rebase onto main after it merges. Web deploy only. It needs #575 for the routes (until then the card stays hidden) and #576 for the agent's tool.

## 2026-12-15 14:36 ACDT — S-466 Sonar: MemoryTidyUp nested ternary after S-461
- Objective: clear the one issue in main d359c05c's own scan (gate ERROR): typescript:S3358 at MemoryTidyUp.tsx:244, from #577 (S-461 3/3). Found by the hourly Sonar check.
- Files changed: web/src/components/MemoryTidyUp.tsx: a changeNoun const takes the inner ternary out of the Apply button label.
- Commands: tsc; vitest (full suite; the existing MemoryTidyUp jsdom tests check "Apply 0 changes", "Apply 1 change" and "Apply 2 changes"); type-aware sonarjs clean.
- Result: no behaviour change.
- Next: Sherlock review.

## 2026-12-15 12:57 ACDT — S-461 Memory tidy-up, PR 1 of 3: control plane

- **Objective:** Ross, 2026-12-15: memory maintenance that removes noise and reduces volume (tokens). Design agreed with Sherlock (agent task plus a task-protocol `memory_plan` tool plus a plan table; apply revalidates; batched plans; merged entries keep their source ids), with his five changes: one open plan per agent in the schema, embed before the apply transaction, guarded status changes, a real batch constraint, and plans that close when their task dies. PR 1 is the control plane. PR 2 is the runtime tool; PR 3 is the Memory tab.
- **Files changed:**
  - Migration `0088_memory_compaction_plans.sql`: `memory_compaction_plans` (partial unique index: one planning/ready plan per agent) and `memory_compaction_batches` (primary key plan+seq).
  - `domain/memory_compaction.go`: states, op kinds, limits (500 ops a plan, 100 a batch, 20 sources a merge, 7-day TTL), `ValidateCompactionOps`, `EstimateTokens` (chars/4).
  - `storage/memory_compaction.go` (contract, batch and apply types, shared checks), `storage/postgres_memory_compaction.go`, `storage/memory_memory_compaction.go`.
  - `httpapi/memory_compaction.go`: owner routes (start, list, get with sources, apply, discard) and the agent's task-protocol routes (entries, batches). The task context gets `memory_compaction`; the memory list gets `compaction_supported`. `httpapi/memory_delete.go` factors out `memoryDeleteAuditMetadata`, so tidy-up deletes audit the same S-447 fields plus plan, op and `merged_into`.
  - Docs: ADR-0023 addendum ("task-protocol tools"), `docs/memory-semantic-search.md`, `docs/implementation-status.md` (also fixes "migrations through 0086" to 0088).
- **Tests:**
  - `httpapi/memory_compaction_s461_test.go`: end to end (start → task and busy agent → one open plan → context block → paged entries → batches with replay, seq conflict and overlap → final with tokens → review with sources → apply with audits and merged entry → no second apply); revalidation plus unticked ops; protocol scoping (task not running, another agent, a plain task's context, a stranger, an admin, discard); lazy closing (task in review, blocked, expiry, task grace); fewer than two memories; batch validation; the support flag.
  - `storage/postgres_memory_compaction_s461_test.go`: the same rules on Postgres.
  - `domain/memory_compaction_test.go`.
- **Commands:** `go vet ./...`; `go test ./... -count=1` with a local pgvector container; names gate.
- **Result:** the control plane can run a tidy-up end to end. Nothing calls it until PR 2 (runtime) and PR 3 (web).
- **Next:** stacked on #572 (S-447): rebase when it merges, then PR, CI, Sherlock review. Then PR 2 (runtime `memory_plan`) and PR 3 (Memory tab).

## 2026-12-15 20:10 ACDT — S-468 Agent page polish: tab scrollbar, chat colours, duplicate task row

- **Ask (Ross, after the first live tidy-up, T-59):**
  - remove the scrollbar at the right end of the agent tab bar;
  - make chat links obvious;
  - make code blocks visible in dark mode;
  - give your own messages a slightly different background;
  - explain why the tidy-up showed three boxes.
- **Tab bar:** `.squad-tabs` has `overflow-x: auto`, and each tab's `-1px` bottom margin (the active underline over the border) overflows by 1px. That turns into a vertical scrollbar. Clipping it would cut the underline, so the scrollbar is hidden instead (`scrollbar-width: none` plus the WebKit rule). Narrow screens still scroll sideways.
- **Chat colours:** new tokens in the light, dark and system-dark blocks:
  - `--link` / `--link-hover`: blue and underlined, because orange stays chrome.
  - `--code-bg` / `--code-line`: dark code is `#19212c` on a `#070b11` page, where it was `#0a0f15`.
  - `--chat-mine-bg` / `--chat-mine-line`: a soft blue tint for your own bubble.
  - Text contrast is 5.2:1 or more everywhere.
- **Duplicate row:** T-59's chat had one `started` and two `delegated` markers, because the task sub-agent was re-spawned for a rework round 4 minutes in. `taskMarkerViews` drew a row at every `delegated` marker. Now there is one row per run, and the next run draws its own. The third box, "Working on", is the agent's live-status panel above the composer, by design.
- **Checks:** a new `chat.test.ts` case; vitest 159 files and 2273 tests, 90.73% branches; tsc; the names gate. I rendered `globals.css` with sample chat markup in light and dark and looked at both.
- **Board:** the Kanbunny card create returns 500 (reads work). I'll create the card when it recovers.
- **Next:** PR, CI, Sherlock review, web deploy, live check.

## 2026-12-15 20:28 ACDT — S-469 a memory tidy-up runs directly and is reminded to submit its plan

- **Bug (from Ross):** the tidy-up on the agent "Sherlock" (task T-59) ran for 15 minutes, then blocked with nothing changed. Its plan was marked failed with 0 ops.
- **Cause:** with task sub-agent mode on (S-293), the tidy-up ran inside the sub-agent. Each attempt made one tool call: it read the 58 memories. Then it wrote "Now submitting the tidy-up plan: 29 drops and 2 merges" as text and never called `memory_plan` submit. The sub-agent contract wants a final `task_result` JSON block. With none there, it ran two rework rounds (about 4 and 8 minutes), then blocked the task. The control plane then closed the plan.
- **Fix:** in `agent-runtime`:
  - A tidy-up task skips the task sub-agent and runs in the plain task loop. Its result comes from the plan the tool submits, not from a JSON block.
  - The task loop asks the plugins for a `pending_reminder()`. If the model ends its turn with text while a tool still waits for a call, the loop adds that reminder as a user message and goes on, at most 2 times. `MemoryPlanTool` gives one until a final batch (or a ready plan) is in, or the plan was closed.
  - A tidy-up gets at least 16 LLM steps; the default is 8.
  - The read results now say what to do next: after the last page, call submit with `final` true.
- **Checks:** 5 new tests in `test_memory_plan_s461.py` (27 in the file):
  - a reminder followed by a submit;
  - reminders capped at 2;
  - other tasks still end on the first text;
  - a tidy-up gets more than 8 steps;
  - a tidy-up skips the sub-agent.

  The full runtime suite passes, except the 2 known ShutdownDrain errors caused by fastapi missing locally. `memory_plan.py` is at 100% coverage and all new `runtime.py` lines are covered. The names gate passes.
- **Board:** the Kanbunny card create still returns 500. I'll create the card when it recovers.
- **Next:** PR, CI, Sherlock review, runtime image deploy (agent pods need a restart), then Ross can run a new tidy-up.

## 2026-12-15 11:19 ACDT — S-457: ADR-0028 draft, risk tiers for exec (Claude Code)
- Objective: remediation plan item 2.4. Design before code: `exec` gets low/medium/high tiers and an optional command allowlist, matched on parsed argv and run without a shell.
- Files changed: `docs/adr/0028-exec-risk-tiers.md` (new, Proposed), `docs/adr/README.md`.
- Commands: `scripts/check_internal_names.sh`.
- Result: draft PR for review; three open questions listed in the ADR.
- Next: Sherlock's review and Ross's decisions on the questions, then PR 1 (CP storage/API).

## 2026-12-15 13:58 ACDT — S-457: Ross accepts ADR-0028 and adds approval in the chat (Claude Code)
- Objective: record Ross's acceptance of ADR-0028 and his requirement that an exec approval can be answered in the chat as well as the Inbox, with the other place then showing the outcome instead of the options.
- Files changed: `docs/adr/0028-exec-risk-tiers.md` (status Accepted; new D5; `process` moves to D6; PR split names the chat card), `docs/adr/README.md` (status).
- Commands: `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Result: ADR accepted. The reviewer has not yet commented on D5.
- Next: the reviewer reviews D5; then PR 1 (control-plane storage/API, `minTier`).

## 2026-12-15 19:46 ACDT — S-457: ADR-0028 PR 1, exec tier storage, API and platform floor (Claude Code)
- Objective: first ADR-0028 PR. The control plane stores and validates each agent's exec tier and command allowlist, and sends the effective tier to the runtime. Ross accepted ADR-0028 on 2026-12-15.
- Files changed: `control-plane/internal/storage/migrations/0089_agent_exec_settings.sql`; `internal/domain/exec_tiers.go` (tiers, validation, interpreter warnings, effective tier, etag); `internal/domain/builtin_tools.go` (exec policy `minTier`); `internal/storage/exec_settings.go` (Postgres via auditedTx, memory store); `internal/httpapi/exec_settings_handlers.go` (GET/PUT `/agents/:id/exec-settings`); `builtin_tools_handlers.go` (exec policy on `/agents/me/tools` carries `tier` and `allowedCommands`); tests in domain, storage and httpapi; `docs/api-design.md`, `docs/implementation-status.md`. ADR-0028 D1 amended in #569 (settings table instead of a grant column).
- Commands: `go test ./...` (control-plane, with Postgres in a local pgvector container), gofmt, gocognit ≤15, gosec high, `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Result: all pass. Nothing is enforced yet; runtimes ignore the new keys until PR 2.
- Next: PR, Sherlock review; then PR 2 (runtime enforcement of medium).

## 2026-12-15 21:20 ACDT — S-468 (browser namespace): ADR-0030 PR 1, squad policies scoped by pod role (Claude Code)
- Objective: first ADR-0030 PR, before any browser pod moves. Squad policies that grant reach (platform egress, granted CIDRs) select agent pods only, so a browser pod placed in the namespace later gets DNS only. Squad namespaces report Pod Security `restricted` (audit, warn).
- Files changed: `operator/internal/controller/agent_controller.go` (`agentPodNameLabel`, `agentPodSelector`), `squad_controller.go` (platform and granted egress select agent pods; namespace Pod Security audit/warn labels), tests (`squad_controller_test.go` selector and label checks, new `pod_roles_s468_test.go`), `docs/deployment-operator.md`, `docs/implementation-status.md`.
- Commands: `go test ./...` in operator; negative check (old `{}` selector fails the test); gocognit, gosec, gofmt, `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Result: all pass. Existing agent pods already carry the label, so nothing loses reach on rollout.
- Review (Sherlock, approved): `ensureSquadPodSecurityLabels` now takes a pointer and creates the map, like `ensureSquadLabels`, so it no longer depends on call order; its comment says enforce is switched on by an operator change, never by hand.
- Next: PR, review; then ADR-0029 PR 1 (proxy caller rules).

## 2026-12-15 21:29 ACDT — S-467: http-proxy caller rules, ADR-0029 PR 1 (Claude Code)

- Objective: first build step of ADR-0029. The shared browser-proxy decides per connection by the caller's pod: browser pods keep any public host, agent pods get only their squad's egress host list, anything else is refused. Off by default.
- Files changed: `browser-proxy/internal/callers/` (rules.go: pod/squad index, `Decide`, `HostAllowed`; informers.go: pod informers by role label and a dynamic Squad informer), `browser-proxy/internal/proxy/proxy.go` (`CallerRules`, 403 before DNS/dial, `role= squad= agent= ns= pod=` in the audit line), `browser-proxy/cmd/browser-proxy/main.go` (`CALLER_RULES=on|off`, 30 s cache wait), `browser-proxy/go.mod` (client-go v0.37.4), tests (`callers/rules_test.go`, `proxy/callers_test.go`); chart: `browserService.proxy.callerRules.{enabled,apiServerCIDRs}`, new `browser-proxy-rbac.yaml` (ServiceAccount, read-only ClusterRole on pods and squads, binding), proxy pod SA token and `CALLER_RULES` only when on, API server egress in the proxy egress policy; `scripts/check_browser_proxy_template.sh` (on/off assertions and 3 self-tests); `browser-proxy/README.md`, `docs/implementation-status.md`.
- Commands: `go test ./... -race`, `go vet`, gofmt, gocognit, gosec (browser-proxy); `scripts/check_browser_proxy_template.sh`, `check_browser_per_agent_template.sh`, `check_netpol_guard_template.sh`, `check_platform_services_template.sh`, `check_internal_names.sh`, `check_docs_freshness.sh`; default `helm template` diffed against main (one comment line differs).
- Result: all pass. A mutation that skipped the refusal failed the proxy tests. CI SCA then flagged golang.org/x/net v0.62.0 (GO-2026-7051, GO-2026-7052, pulled in by client-go); raised to v0.64.0, as the other modules use; govulncheck clean. Sherlock approved with one required item, bytes per direction in the audit (ADR-0029 D4): a tunnel now writes a `reason=closed bytes_up= bytes_down=` line when it ends, and `reason=forwarded` carries body bytes; proxy tests switched to the goroutine-safe audit buffer; README notes that start-up fails closed. Nothing changes on the k3s test cluster until `callerRules.enabled` is set with the API server CIDRs (Groot), after this image is deployed.
- Next: Sherlock review; then the rename to http-proxy in skquad-egress (D7), squad host lists in the CP API and operator, HTTPS_PROXY for agent pods, proxy ingress for agent pods, and the spoofing drill before agent egress is on.


## 2026-12-15 21:57 ACDT — S-457: exec tiers enforced in the runtime, ADR-0028 PR 2 (Claude Code)

- Objective: the runtime enforces the agent's exec tier that PR 1 stores and sends (`tier`, `allowedCommands` in the exec policy), and reports the tier in tool events (ADR-0028 D2, D4, D6).
- Files changed: `agent-runtime/skquad_runtime/exec_tiers.py` (new: tier parsing, control-syntax refusal, `shlex` argv, matcher mirroring `domain.ExecCommandMatches`, program resolution on a fixed trusted PATH compared by real path), `builtin_tools.py` (`ExecTool` decides before the denylist; medium/high run the argv with no shell, foreground and background), `tool_events.py` (`tier` in exec call fields); `control-plane/internal/httpapi/tool_events_normalise.go` (keeps `tier`, unknown → `?`); tests (`tests/test_exec_tiers.py`, `test_tool_events.py`, `test_tool_events_paths.py`, `tool_events_normalise_test.go`); `docs/agent-runtime.md`, `docs/implementation-status.md`.
- Commands: full runtime suite in a scratch venv (`coverage run -m unittest discover -s tests`: 950 OK, exec_tiers.py 96%); mutations (no control-syntax check → 15 failures; program not compared → failures); `go test ./internal/httpapi -run 'ToolEvent|ChatToolLog|ExecSettings'`; gofmt, gocognit; internal names and docs freshness.
- Result: `low` (and no tier) unchanged; `medium` runs only listed argv without a shell; `high` runs listed and refuses the rest until PR 3; an unknown tier refuses everything. An old control plane drops the new `tier` field silently, so either order of rollout is safe.
- Next: Sherlock review; PR 3 (approval round trip for `high`), PR 4 (web), PR 5 (drill).


## 2026-12-15 22:33 ACDT — S-472 the model dialog's thinking-levels editor lays out as a column again

- **Bug (from Ross, screenshot of Edit "Sonnet 5.5"):** in the Register/Edit model dialog, the thinking-levels section was broken. The radios drew as large circles, Remove and Add were unstyled grey boxes, the new-level input was squeezed, and the hint sat in a side column.
- **Cause:** the fieldset used `field-checkbox`, the class for a single checkbox row. That made the legend, list, add row and hint a flex row. Also, `.field input` (full width, 32px tall, bordered) applied to the radios, and `.field-checkbox` only resets checkboxes.
- **Fix:** `web/src/app/settings/page.tsx` and `globals.css`:
  - The fieldset is now `field thinking-levels-field` (a column).
  - Levels sit in a bordered list, one row each: a native-size radio and label, a "Default" tag on the default level, and a ghost `btn btn-sm` Remove.
  - The add row has a 200px input and a `btn btn-sm` Add of the same height.
  - The hint text is clearer.
  - Behaviour is unchanged: the first level added is the default, and removing the default moves it to the first level.
- **Already built:** the rest of what Ross asked for already exists: the agent chat composer's thinking picker and the agent Settings "Default thinking" control both use the model's list.
- **Checks:**
  - A new jsdom test covers rows, the Default tag moving, button classes and remove.
  - vitest: 159 files, 2274 tests, 90.85% branches.
  - tsc and the names gate pass.
  - I rendered the dialog markup with the real globals.css in dark and light and looked at both.
- **Board notes:**
  - #582's title says S-468, but that work is card S-470; the real S-468 is another card. Noted on #582 and on the card.
  - S-469 (#583) was verified live: a new tidy-up applied 14 ops.
  - Cards are now created before the PR, without a `priority` field (a string priority gave HTTP 500).
- **Next:** PR, CI, Sherlock review, web deploy, live check.

## 2026-12-15 22:56 ACDT — S-457: ADR-0028 PR 3a, exec approval API (Claude Code)

- Objective: the control plane's half of the `high` tier approval round trip (ADR-0028 D3), built to Sherlock's approved design (flags A-D and notes).
- Files changed: migration `0090_system_exec.sql` (`exec` type, `system-exec` row, `pending_confirmations.exec_argv`); `domain/exec_confirm.go` (argv/program validation, args hash, shell quoting, standing-grant scope encoding) and tests; storage confirmation filters (agent, args hash), `exec_argv` round trip, `SeedSystemExec`, owner listing of exec standing grants; `httpapi/exec_confirmations.go` (agent ask and consume routes, squad-owner authority, scope) and tests; `confirmations.go` (owner inbox to `RequestedBy`, exec inbox text, scope on approve-standing, gateway check/consume refuse `system-exec`); `grant_requests.go` (`system_exec_not_grantable`); dev memory store seeds `system-exec`; ADR-0028 implementation notes, api-design rows, implementation-status row.
- Commands: `go test -race ./...` (control plane, with the local Postgres test DB), gosec high (0 issues), gocognit, `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Result: all tests pass. Users have no disabled state, so flag D is "the squad owner cannot be loaded → 409 no_decider" (a guard: `squads.owner_id` is a NOT NULL FK). Platform admins cannot decide or revoke exec approvals.
- Next: PR 3b (runtime ask and wait: denylist first, no shell, trusted PATH re-resolved at run time, one ask per args hash, wait outside the exec timeout); PR 4a/4b web.

## 2026-12-15 23:32 ACDT — S-473 agent Online/Offline, "Waking up…", and a workspace loader

- **Request (Ross):**
  - show "Waking up…" instead of "Idle" while an agent wakes;
  - show whether the agent's pod is online or offline on the agent page, the Agents screen cards and the squad page cards;
  - show a loading indicator in the Workspace tab while the agent wakes.
- **Control plane:**
  - The Agent CR reader that already served `Agent.browser` now also maps the operator's `status.replicas/ready/phase/reason` to `Agent.runtime` (`online`, `starting`, `offline` or `error`, with short reason codes only).
  - The reader is now built whenever the CP has cluster access. `Agent.browser` is still only shown in per-agent mode.
  - `/dashboard` agents carry `runtime` too, from one LIST of every Agent CR with no squad label.
  - RBAC already allows list on agents.
- **Web:**
  - A `waking` status ("Waking up…", running colours, pulsing dot) when the runtime is starting, or the agent is busy while still offline.
  - A `RuntimePresence` label (Online, Offline, or Not running) on the agent header, the agent tiles and the squad agent list. Nothing is shown while starting, or when the field is absent (old CP).
  - The Workspace tab shows a spinner panel, "Waking the agent up…" with seconds, or "Loading files…" before the first listing. It replaces the old one-line notice and the brief "Empty folder".
- **Docs:** `docs/browser-per-agent.md` §6.1.
- **Checks:**
  - Go: new tests for the mapping, the all-agents LIST, list/get/dashboard, the resolve rules, and browser hidden outside per-agent mode. `go test ./...` passes.
  - Web: new tests in status, AgentTiles and WorkspaceExplorer; vitest 2281 tests, 90.81% branches; tsc; the names gate.
  - I rendered the tiles, header and loader with the real CSS and looked at them.
- **Deploy:** api-server and web. With the web deployed first, nothing shows until the CP has the field; with the CP first, the old web ignores it.

## 2026-12-15 23:05 ACDT — S-457: ADR-0028 PR 3b, runtime asks the owner at tier high (Claude Code)

- Objective: the runtime half of the `high` approval round trip, to the approved design (flags B and C, notes 3 and 5). Stacked on #589.
- Files changed: `agent-runtime/skquad_runtime/exec_approval.py` (ask, poll consume every 3 s up to `approvalWaitSeconds`, per-argv serialisation, re-ask after a used approval, refusal texts); `exec_tiers.py` (`needs_approval` for unlisted commands at high, program must resolve); `builtin_tools.py` (approval after the denylist, program re-resolved before running, `approval` audit field); `tool_events.py` and the CP normaliser (`approval` field); tests `test_exec_approval.py` (fake control plane), `test_exec_tiers.py`, `test_tool_events.py`, normaliser test; docs agent-runtime.md, ADR-0028 notes, implementation-status.
- Commands: runtime `unittest discover` with coverage (970 OK; exec_approval.py 94%), mutations (no re-resolve, no re-ask: both caught), `go test` normaliser, names and docs checks.
- Result: at `high` an unlisted command runs once the squad owner approves it; with no answer in time nothing runs and the error names the confirmation.
- Next: Sherlock review; PR 4 (web form, approval card), PR 5 drill.
## 2026-12-15 23:29 ACDT — S-457: ADR-0028 PR 4a, Command access in the web UI (Claude Code)

- Objective: let the squad owner set the agent's exec risk tier and allowed commands from the agent page (Ross: "yes" to doing 4a now); until now this was API only.
- Files changed: `web/src/lib/execSettings.ts` (read/write with If-Match, parsing, warnings in plain words, summary, error text), `web/src/lib/useExecSettings.ts`, `web/src/components/ExecSettingsSection.tsx` (Low/Medium/High switch with an explanation, allowed commands textarea, platform minimum, draft kept on 412, hidden on 404), agent page wiring (Settings → Command access, under Built-in tools), CSS for disabled tier buttons; tests `execSettings.test.ts`, `ExecSettingsSection.jsdom.test.tsx`, two page tests; docs web-app-ux.md, implementation-status.
- Commands: `npx -y npm@11 ci`, `npx tsc --noEmit`, `npx vitest run` (161 files, 2291 tests pass), names and docs checks. Web lint skipped (broken on TS 7, not in CI).
- Result: the form works against the existing `/exec-settings` API (no backend change). The page tests caught a doubled `/api/v1` prefix before it shipped. Not checked visually in a browser (no local UI against the k3s test cluster).
- Next: PR 4b (approval card with exact/family scope, Inbox and chat), PR 5 drill.



## 2026-12-15 21:38 ACDT — S-471 Sonar: agent-runtime _task_loop complexity after the S-461 reminder fix
- Objective: clear 2 issues that fa2e7607 (the memory tidy-up reminder fix) added to main: python:S3776 (19) on Runtime._task_loop, and python:S5906 in tests/test_memory_plan_s461.py:464. Found by the hourly Sonar check (a PR scan; both verified on main).
- Files changed:
  - agent-runtime/skquad_runtime/runtime.py: next_tool_reminder(plugins, sent) holds the S-461 cap check, and error_streak(streak, all_failed) the S-263 counter; _task_loop scores 14.
  - tests/test_task_loop_helpers_s471.py: new tests.
  - tests/test_memory_plan_s461.py: assertTrue in place of assertEqual(x, True).
- Commands: cognitive_complexity (19 -> 14, matching Sonar's 19 on main; no function in runtime.py over 15); python 3.11 unittest discover: 934 tests OK.
- Result: no behaviour change (the cap still skips asking the plugins once reached).
- Rebased 2026-12-15 onto 52ba2b3b and folded in main's two new findings:
  - go:S107 browser-proxy/internal/proxy/proxy.go auditDone (8 params): the byte counts go in one `carried{up, down}` value; the audit line is unchanged. New audit_s471_test.go checks the line.
  - Hotspot "bidirectional character" in control-plane/internal/httpapi/exec_confirmations_test.go: the literal U+202E (and the U+200B next to it) are now `\u202e` / `\u200b` escapes; same runes, so the test is unchanged.
  - Commands: go vet + go test (browser-proxy proxy pkg; control-plane TestExecConfirmRejectsBadArgv).
- Next: Sherlock review.

## 2026-12-15 23:45 ACDT — S-474: agent page cleanup — status lines, memory list, queue, activity (Claude Code)

- Objective: four of Ross's agent page items: hide the `skquad_status: done|blocked` line in chat; the Memory tab as a list of one-line rows that expand on "Show more"; Settings > Message queue shows only Queued (waiting and retrying) and Dead letters; Recent activity (agent page and squad page) reads as names and sentences, without ids or bookkeeping rows.
- Files changed: `web/src/lib/chat.ts` (`stripStatusMarker`, used on agent chat, task thread, subagent steps, inbox and memory text); `components/AgentMemoryPanel.tsx` (`MemoryRow`: source, preview, tags, time, Show more/less with `aria-expanded`/`aria-controls`, delete; trust and task link in the expanded body); `components/AgentInboxPanel.tsx`, `lib/inbox.ts` (delivered no longer shown or counted as non-empty); `lib/auditView.ts` (`AUDIT_QUIET_ACTIONS`, `activityRows`, more sentences); `components/ActivityFeed.tsx` (party names, sentence, meta without ids and without repeating a name the sentence has); squad and agent pages read `/audit?paged=1&quiet=1`; squad page keeps a roster fallback for an unnamed agent; `globals.css` (memory list rows). Control plane: `storage/audit_query.go` (`AuditQuery.ExcludeActions`, `auditActionClauses`), `httpapi/audit_query.go` (`quiet=1` excludes metering, usage and message bookkeeping actions server-side, so they do not use up the page).
- Commands: `npx vitest run --coverage` (2283 pass, 90.79% branches), `npx tsc --noEmit -p .`, `scripts/check_internal_names.sh`, `go test ./...` (control plane); static render of the three panels in dark and light.
- Result: all pass. An older control plane ignores `quiet=1`; the web filters the same actions too, so either rollout order is fine.
- Next: Sherlock review; then S-475 (Users model access, Templates and Platform tabs) and S-476 (New agent per squad, New agent dialog).

## 2026-12-15 23:49 ACDT — S-475: Settings Users, Templates and Platform tabs (Claude Code)

- Objective: Ross's items 8 and 9. Users: the model-access grant UI was a panel of huge centred checkbox rows under the list. Templates: misaligned select-all, an always-visible disabled Delete, small hints. Platform: full-width boxes for 2-digit numbers, tiny hints, Kubernetes words, Save far below the fields.
- Files changed: `web/src/app/settings/page.tsx` (Users rows with a role tag in words and the email line; `GrantDialog`: a modal checklist with model id and capability tags, footer "n of m granted" / "x adding · y removing", Save closes it and the tab says "Model access saved for …"; the dev-only "WP6" error text removed); `components/PromptTemplatesPanel.tsx` (select-all is the list's header row so the checkboxes line up, Delete only with a selection, applies-to as a tag, no "—" for an empty description, intro as `.section-intro`); `components/PlatformSettingsTab.tsx` (Save and "Unsaved changes" by the heading; 80px minutes box with its unit; 320px runtime select; four 140-160px resource boxes; copy without pod/Kubernetes/scale-to-zero; gateway buttons secondary); `DriftReportsPanel.tsx` (same card style); `globals.css` (field hints 13px muted instead of 11px faint, field dropdowns at input size, list header row, grant list, platform cards).
- Commands: `npx vitest run --coverage` (2274 pass, 90.84% branches), `npx tsc --noEmit -p .`, `scripts/check_internal_names.sh`; static render of Users, the grant dialog, Templates and Platform in dark and light.
- Result: all pass. The hint size change applies to every form's `.field-hint`, which also helps the New agent dialog (S-476).
- Next: Sherlock review; S-476.

## 2026-12-15 23:54 ACDT — S-476: New agent from the Agents page; New agent dialog tidy-up (Claude Code)

- Objective: Ross's items 10 and 11. The Agents page had no way to create an agent; the New agent dialog had misaligned parts, 11px hints and a native checkbox for durable storage that sat apart from its label.
- Files changed: `web/src/app/agents/page.tsx` ("+ New agent" at the right of each squad section's head; opens `AgentFormModal` titled "New agent in <squad>", loads `/models/me` and `/agent-flavors` only while open, posts to that squad, refreshes the dashboard); `components/AgentForm.tsx` (template picker on the prompt's label row; durable storage as a switch row with title and hint, size presets as a segmented control and a 120px custom box when on; copy without Kubernetes/pod/container/image words; the no-models warning is a `.field-error` alert; idle timeout placeholder no longer claims 15 min); `app/squads/[id]/page.tsx` (its New agent dialog now gets the flavor list, it only offered Base); `globals.css` (field hints 13px muted, identical to S-475's change; `.field-label-row`, `.switch-row`, `.field input.switch-input` keeps the switch size inside a field, readable `.field .field-error`, `.directory-group-action`); tests for the Agents page create flow, the label row and the switch.
- Commands: `npx vitest run --coverage` (2277 pass, 90.86% branches), `npx tsc --noEmit -p .`, `scripts/check_internal_names.sh`; static render of the dialog and the Agents page in dark and light.
- Result: all pass. The `.field-hint` hunk is byte-identical to S-475's, so the two branches merge cleanly in either order.
- Next: Sherlock review; S-477 streaming evaluation.
## 2026-12-16 00:45 ACDT — S-478 Sonar: web findings from the command-access UI and workspace loader
- Objective: clear the 7 issues on main's own scan of 4d6de034, from #592 (S-457 command access) and #593 (S-473 workspace loader). No behaviour change.
- Files changed:
  - web/src/components/ExecSettingsSection.tsx: S3776 (20) split into ExecSettingsLoadError, TierPicker and MinTierHint. S6819: the tier picker is now real radio inputs in labels, the same segmented pattern as Default thinking; tiers below the minimum, and all tiers while saving, are disabled inputs, not aria-disabled buttons. New CommandAccessDisclosure holds the Settings disclosure and the 404 hide that page.tsx had.
  - web/src/app/squads/[id]/agents/[agentId]/page.tsx: S3776 (17) on AgentConfigPane; it renders CommandAccessDisclosure, and execGranted is builtinView?.granted.includes("exec").
  - web/src/components/WorkspaceExplorer.tsx: S3358, with the loader / empty / table choice in a new WsBody. S6819: the loader is an <output>, and its text wrapper is a span.
  - web/src/lib/execSettings.ts: S3358, a noun variable in execSettingsSummary. web/src/lib/useExecSettings.ts: S3735, reload().catch(() => undefined) in place of void.
  - globals.css: the disabled-tier style keys on :has(> input:disabled), and the unused aria-disabled selector is gone.
  - Tests: new tests for TierPicker, MinTierHint, ExecSettingsLoadError, CommandAccessDisclosure and WsBody; the radio checks use toBeChecked/toBeDisabled.
- Commands: tsc --noEmit; type-aware sonarjs eslint on the 5 files (no cognitive-complexity or nested-conditional finding left; main had 2 and 2); vitest full suite 161 files, 2308 tests pass; prettier drift per file equal to main.
- Result: the same screens and actions; keyboard users get native radio arrows, which skip the disabled tiers.
- Next: Sherlock review.

## 2026-12-16 01:55 ACDT — S-479 Sonar: audit query parse complexity and a duplicate CSS selector
- Objective: clear the 2 issues on main's own scan of b8f132a7. No behaviour change.
- Files changed:
  - control-plane/internal/httpapi/audit_query.go: go:S3776 (16) on parseAuditQuery, after #594 (S-474) added the quiet filter. The ID and since/until loops move unchanged into parseAuditIDs and parseAuditTimes. New audit_query_s479_test.go tests both.
  - web/src/app/globals.css: css:S4666, .templates-selectall was defined twice after #595 (S-475). The later rule only set gap: var(--space-3), so that value moves into the first rule and the duplicate goes. Only one label uses the class, and no other rule of equal specificity matches it.
- Commands: go vet; go test ./internal/httpapi/ (all pass); gocognit -over 14 on the file (none); gosec high (0).
- Result: the same audit filters and errors, and the same computed style.
- Next: Sherlock review.

## 2026-12-16 01:00 ACDT — S-477: ADR-0031 draft, streaming chat replies over SSE (Claude Code)

- Objective: Ross asked for token streaming of chat replies (SSE or Streamable HTTP) and wants to review the architecture first.
- Files changed: `docs/adr/0031-streaming-chat-replies.md` (new, Proposed), `docs/adr/README.md` (index row).
- Findings behind it: chat is polled every 10 s; the runtime's chat loop calls the model without streaming; two no-tool turns were one model call each (16,842 in / 161 out tokens in 36 s; 15,567 / 415 in 29 s), so most of the wait is before the first token; api-server runs 2 replicas; the web /proxy route buffers bodies; the gateway's metering callback runs once per call.
- Decision proposed: SSE stream per agent page; runtime streams from LiteLLM and posts ~150 ms batches; control plane fans out with NOTIFY (new skquad_chat_stream channel, hub modelled on S-438) and keeps live turns in memory for late joiners; /proxy passes text/event-stream through; chart flag off by default; PR 1 verifies the Cloudflare path with pings first.
- Commands: `scripts/check_internal_names.sh`, `scripts/check_docs_freshness.sh`.
- Next: Ross's review; then the reviewer's; then PR 1.
## 2026-12-16 02:06 ACDT — S-477 PR 1: chat stream endpoint (pings), chart switch, /proxy passthrough
- Objective: the first slice of ADR-0031 (PR #600): an SSE endpoint that sends pings only, so the browser path (Cloudflare Access, Tunnel, Traefik, Next.js /proxy) can be checked before any runtime work.
- Files changed:
  - control-plane/internal/httpapi/chat_stream.go (new): GET /agents/{id}/chat/stream. 404 unless SKQUAD_CHAT_STREAMING; squad owner or platform admin (the chat history's rule), others 403; 256 streams per replica and 4 per agent per user, else 503 with Retry-After: 30; `retry: 3000` and `: connected` at once, `: ping` every 15 s, closed after 15 min plus 0-3 min jitter; a 30 s write deadline drops a client that stops reading; Last-Event-ID ignored.
  - server.go: route and limiter. config.go: ChatStreaming. metrics.go: chat_streams_open, chat_streams_rejected_total{reason}.
  - charts/skquad: chatStreaming.enabled (default false, booleans only) sets SKQUAD_CHAT_STREAMING on the api-server; README section. scripts/check_chat_streaming_template.sh and a CI step. The agent-pod side of the switch comes with the runtime change (PR 2).
  - web/src/app/proxy/[...path]/route.ts: when the browser asks for text/event-stream and the upstream answers one, the body is handed through with Cache-Control: no-cache, no-transform, and the browser request's signal aborts the upstream. Everything else keeps the buffered path; the abort is not wired for other requests so a closed tab cannot cut off a write.
  - docs/api-design.md: the endpoint.
- Commands: go test ./... (all pass; stream tests also with -race); vitest --coverage (161 files, 2326 tests, 90.98% branches); tsc; names and docs gates; check_chat_streaming_template.sh with BASE_REF=origin/main.
- Local end-to-end check: `next start` (production build, compression on) in front of the dev api-server. Events arrived one by one at 0 s, 15 s and 30 s with Accept-Encoding: gzip (no Content-Encoding on the stream); closing curl took chat_streams_open from 1 to 0; JSON calls unchanged.
- Result: ready for review. With the switch off (default) nothing changes.
- Next: Sherlock review and deploy; then the cluster operator turns the switch on for the D6 path checks on the k3s test cluster.

## 2026-12-16 00:27 ACDT — S-457: ADR-0028 PR 4b-1, confirmation decider and the chat's list (Claude Code)

- Objective: the control-plane half of D5 (approval card in the Inbox and the chat), to the design Sherlock approved with flags A-D.
- Files changed: migration `0091_confirmation_decider.sql` (`decided_by` FK users ON DELETE SET NULL, `decided_at`, index on `(agent_id, created_at DESC)`); `domain.PendingConfirmation` decider fields; storage filter `CreatedAfter`/`Limit`, decider on every decision (standing inside the S-456 tx), reads `COALESCE(decided_at, approved_at)`, both stores; `httpapi/agent_confirmations.go` (`GET /agents/{id}/confirmations`) and tests; `confirmations.go` (decider on approve-once and deny, names in the Inbox list); docs api-design, ADR-0028 notes, implementation-status.
- Commands: `go test -race ./...` with the local Postgres test DB, gofmt, gocognit, gosec high, names and docs checks.
- Result: all pass. Flag A finding: the web proxy forwards the response ETag but drops a browser `If-None-Match`, so 304s need a proxy change in PR 4b-2; the etag is also in the body.
- Next: PR 4b-2 (web: chat card, Inbox card shows the stored outcome with who and when, exec scope choice, proxy `If-None-Match`).

## 2026-12-16 02:43 ACDT — S-477 PR 3: the agent page shows replies as they stream in
- Objective: the browser half of ADR-0031: follow the chat stream on the agent page and draw the reply being written, with the stored reply still the record.
- Files changed:
  - web/src/lib/chatStream.ts (new): the reducer for live turns (snapshot, delta, tool, done, ended, gap; seq checks, so a missed event turns into a gap), the view helper (interim replies stay visible until the chat has them; a finished reply stays until the chat has its message id), liveMarkdown (hides the runtime's status marker even half-written; a mermaid fence shows as code until the stored reply draws it), "Thought for N s", and useChatStream: an EventSource on /proxy/agents/{id}/chat/stream while the page is visible, OIDC mode only (EventSource cannot send a bearer token); a 45 s watchdog on any event, pings included; a refused stream (404 off, 403, 503, a sign-in page) backs off for 5 min; idle turns dropped after 3 min.
  - web/src/components/LiveReply.tsx (new): the bubble: folded reasoning ("Thinking…"), tool lines (running, ✓, ✗), markdown text and a caret.
  - agents/[agentId]/page.tsx: the chat poll runs every 30 s while the stream is healthy, 10 s otherwise; a done or ended event reads the chat at once; live replies replace the typing indicator; a stored reply shows "Thought for N s" from payload.thinking_ms. ChatThreadTail and useLiveReplies keep ChatThread under Sonar's complexity limit.
  - globals.css: live bubble styles, placed after the typing indicator (not at the end of the file).
  - vitest.config.ts: LiveReply.tsx in coverage.
- Commands: vitest --coverage (164 files, 2360 tests, 91.11% branches; chatStream.ts 100% lines); tsc; sonarjs cognitive-complexity on the changed files; names and docs gates.
- Local browser check: `next start` (webpack build) with the API stubbed in Playwright and a local SSE server streaming a turn word by word. Reasoning folded, the tool went from running to ✓, the text grew word by word, the status marker never showed; on done the page read the chat and the stored reply (with "Thought for 4 s") replaced the live bubble, with no page errors.
- Also on #605 (f7d7e41b): Sonar's five S3776 findings were split into helpers, and an interim reply now clears the hub's tool lines (the stored interim reply carries them).
- Result: ready for review. Works against #605's endpoint; with streaming off, the page sees a 404, backs off and polls every 10 s as before.
- Next: Sherlock review; merge after #605.
## 2026-12-16 02:18 ACDT — S-477 PR 2a: chat stream hub, agent publish endpoint, done/ended
- Objective: the control-plane half of ADR-0031 D3, stacked on PR 1 (#604): agents publish a live turn's events, every replica follows the turn and feeds its open streams. The runtime half (PR 2b) comes next.
- Files changed:
  - storage: the S-438 listener connection also LISTENs on skquad_chat_stream (no extra Postgres connection) and hands those payloads to a ChatStreamSink; a reconnect calls Resync. New ChatStreamStore: NotifyChatStream (one pgx batch, in order), SetChatStreamSink, IsLiveChatTurn (the S-175 rule, but an interim reply does not end the turn). Memory store equivalents.
  - httpapi/chat_stream_hub.go (new): per-replica turn state (text, reasoning, step, tool lines) for snapshots; contiguous seq per turn, duplicates ignored, a jump or a turn first seen past seq 1 is a gap; 256 KiB per turn, 64 live turns, 2 min idle expiry, finished turns remembered so late events cannot revive them; a stream 256 frames behind is closed (the page reconnects to a snapshot).
  - httpapi/chat_stream_publish.go (new): POST /agents/me/chat/stream. 404 when off, 20 calls/s per agent (429), 64 KiB body, strict validation, live-turn check cached 5 s (409), whole events packed into NOTIFY payloads of about 4 KiB (one big event alone up to 7,900 bytes, larger 413). done on a reply to the turn (interim flagged), ended on cancel and on chat reset.
  - chat_stream.go: the stream subscribes to the hub, sends the catch-up frames, then events and pings.
  - docs/api-design.md.
- Commands: go test ./... with SKQUAD_TEST_DATABASE_URL on a local pgvector/pg16 container (all pass); -race on the hub and publish tests; gofmt; gosec high (0); names gate.
- Result: ready for review once #604 is in. With the switch off nothing changes.
- Next: PR 2b, the runtime publisher (needs the parity and usage checks before it can be switched on).

## 2026-12-16 01:27 ACDT — S-457: ADR-0028 PR 5, the exec tiers drill (Claude Code)

- Objective: a local security drill for exec risk tiers and the owner's approval, like the ADR-0024 drill.
- Files changed: `scripts/security-drills/exec_tiers_drill.sh` (five scenarios: medium refusals, approve once / ask again / deny, standing family, forged agent calls, no answer); ADR-0028 "Drill (PR 5)"; lib.sh comment.
- Commands: `SRC=<main + #602> exec_tiers_drill.sh` with a reused runtime venv.
- Result: 42 PASS, 0 FAIL in about 40 s. The first run showed the runtime stops a run after 3 failed tool rounds (`SKQUAD_MAX_CONSECUTIVE_TOOL_ERRORS`; the drill sets 50) and that scenarios must wait for a run to end before the next task is claimed. Preparing it found the approvalWaitSeconds and minTier gaps fixed in #602.
- Next: the k3s test cluster part after the deploy (trusted PATH is root-owned in the agent image; a live medium agent refuses a pipe).
## 2026-12-16 01:15 ACDT — S-457: admins can set the exec approval wait and minimum tier (Claude Code)

- Objective: found while preparing the ADR-0028 drill. The exec policy validator refused `approvalWaitSeconds`, which the runtime reads, so the documented wait could not be set. The exec card sent only three keys, and a policy PATCH replaces the whole policy, so saving it dropped a `minTier` set through the API.
- Files changed: `domain/builtin_tools.go` (allow `approvalWaitSeconds` 0..3600; a shared `jsonInt` refuses quoted numbers, which `json.Number` accepted for every integer key) and its test; web `lib/builtinTools.ts` and `BuiltinToolConfig.tsx` (Minimum command access and Approval wait fields, kept on save) and tests; docs ADR-0012 and web-app-ux.
- Commands: `go test ./internal/domain ./internal/httpapi`, gocognit, vitest on the tool config, `tsc --noEmit`.
- Result: pass.
- Next: the ADR-0028 PR 5 drill.

## 2026-12-16 02:48 ACDT — S-457: ADR-0028 PR 4b-2, approval cards in the chat and the Inbox (Claude Code)

- Objective: the web half of D5 (#599), on top of #597.
- Files changed: `ChatApprovalCard`, the shared `ConfirmationActions` (exec exact/family scope), `ConfirmationDecisionCard` (any state through `inbox_message_id`, outcome with who and when, 409 shows the winner), `useAgentConfirmations` (ETag polling with the body-etag fallback, 3 s / 10 s, 404 hides), `placeByTime`, `apiGetIfChanged`, the proxy's `If-None-Match`, agent page wiring, styles and tests; docs web-app-ux, ADR-0028 note, implementation-status.
- Commands: `npx vitest run` (163 files, 2356 tests), `tsc --noEmit`; main merged twice (S-474 chat helpers, the S-477 proxy test).
- Result: approved in review; the two review notes are in.
- Next: deploy with #597, #602 and #592, check it live, then the drill's cluster part.
## 2026-12-16 03:43 ACDT — S-477: D6 path checks on the k3s test cluster; the page's stream back-off escalates
- Objective: run the ADR-0031 D6 checks through Cloudflare once #605 was deployed (0.2.649) and the cluster operator turned chatStreaming on; fix what they found.
- Results (Playwright through Cloudflare Access → Tunnel → Traefik → Next.js /proxy → api-server):
  - Events arrive one by one: pings at 15.08, 30.08, 45.08 s …, never batched.
  - An idle stream survives past 100 s: still open at 130 s.
  - The page holds its stream (200, text/event-stream) and polls the chat every 30 s (0, 31, 61, 91, 121 s).
  - A sign-in page instead of the stream (simulated Access lapse): the page polls every 10 s with no page errors.
  - Closing a stream ends it on the api-server only after about 15 s: the disconnect does not travel back through the tunnel, so the api-server notices when its next ping write fails (refused at 0–13 s, freed at 16 s; immediate locally without the tunnel). Four quick reloads of one agent page could fill the 4-per-agent-per-user limit, and the page then waited 5 minutes.
- Files changed:
  - web/src/lib/chatStream.ts: the first refusal backs off 30 s (the server's Retry-After), later ones 5 minutes; an open stream resets the count.
  - web/src/lib/chatStream.jsdom.test.tsx: the escalation and the reset.
  - docs/adr/0031-streaming-chat-replies.md: D6 results.
- Commands: vitest --coverage (164 files, 2360 tests, 91.12% branches); tsc; names and docs gates.
- Result: ready for review. The flag goes back off after the report (Sherlock reverts the cluster change).
- Next: Ross's approval for the billed parity run, then #606.

## 2026-12-16 04:15 ACDT — S-477: the chat stream subscribes to the hub before it writes anything
- Objective: fix a flake Sherlock found on #608's CI run: TestChatPublishEndToEnd once got "snapshot" where it expected "delta".
- Cause: streamAgentChat wrote `: connected` before it subscribed to the hub. A publish in that window was folded into the subscribe snapshot. The same window exists in production: harmless (the page gets the text as a snapshot), but it made the test nondeterministic.
- Files changed: control-plane/internal/httpapi/chat_stream.go (subscribe first; unsubscribe stays deferred, so a failed write costs nothing); chat_stream_publish_test.go (the fixture checks the hub already follows the agent once the stream says it is open).
- Commands: go test -race -count=5 on the chat stream tests (pass). With the old order the new check did not fail in 20 runs (the window is tiny), so it states the rule rather than reproducing the race.
- Result: ready for review.

## 2026-12-16 04:37 ACDT — S-457: Sonar fixes in the approval cards (Claude Code)

- Objective: clear the 5 Sonar issues from #599 (7939b34d) that the Code Quality session reported.
- Files changed: web/src/components/ConfirmationDecisionCard.tsx (load returns void; no `void` operator), ConfirmationActions.tsx (run is a plain function with a promise chain, so no async function where void is expected), web/src/lib/chat.ts (placeByTime uses `<=` with explicit NaN handling, same behaviour), ChatApprovalCard.tsx (`??`; the server omits an empty resource_name), chat.test.ts (unreadable item time goes to tail).
- Commands: `npx tsc --noEmit`; `npx vitest run src/components src/lib src/app/inbox "src/app/squads/[id]/agents"` (2145 pass); chat.test.ts 60 pass.
- Result: PR open; no behaviour change.
- Next: deploy of #599/#602/#603 and the live check.

## 2026-12-16 04:54 ACDT — S-457: exec tiers live on the k3s test cluster (Claude Code)

- Objective: step 2 of the S-457 plan: check the 0.2.653 deploy (#599, #602, #603) live, and the drill's cluster part.
- Files changed: docs/adr/0028-exec-risk-tiers.md (Drill: live results), docs/implementation-status.md (exec row: PR 5 done).
- Commands: /versionz → 0.2.653 (bf6f0292). As the e2e user: created squad s457-live-check and agent "runner" on gpt-4.1-mini (granted the model to the e2e user), granted exec, then via /proxy: PUT exec-settings medium [ls,wc,echo] → chat "ls / | wc -l"; PUT high [ls] → chat "uname -a" → GET /agents/:id/confirmations and /confirmations?mine=true&inbox_message_id=… → approve-once → second approve-once (409) → chat again → deny with reason. Agent image PATH ownership checked by the reviewer on the image (no cluster change).
- Result: all as designed: pipe refused at medium; approval asked at high, same request in chat and Inbox, the outcome with decider shows in the Inbox lookup, 409 on a second answer, ran with approval=once; asked again next time; denial reason reached the agent; 304 on ETag repeat through the proxy. PATH dirs root:root 755, not writable by uid 65532.
- Next: browser look at the two cards (the test squad is kept for it); then ADR-0029/0030.

## 2026-12-16 11:09 ACDT — S-457: say who approves a command (Claude Code)

- Objective: Ross's browser test: the read-only chat card did not say who can approve, and an agent told Ross a denial came from "the platform owner" (the runtime text said only "the owner").
- Files changed: control-plane/internal/httpapi/agent_confirmations.go (+test): chat list rows carry `approver` (squad_owner / resource_owner) and `approver_name`. web: grantsWorkflow.ts `approverText`, ChatApprovalCard.tsx shows it to readers who cannot decide (+tests). agent-runtime exec_approval.py, exec_tiers.py: every model-visible "the owner" → "the squad owner" (+test). Drill check text. Docs: api-design, web-app-ux, ADR-0028.
- Commands: go test ./internal/httpapi -run TestAgentConfirmations (7 pass); gocognit ≤15; runtime unittest test_exec_approval/test_exec_tiers (41 OK); web tsc; vitest grantsWorkflow + ChatApprovalCard (32 pass).
- Result: PR open. Needs api-server, agent-runtime and web images.
- Next: platform admin read access to an agent's grants (separate PR).

## 2026-12-16 11:14 ACDT — S-457: platform admins can read an agent's grants (Claude Code)

- Objective: Ross (browser test, as a platform admin on a squad he does not own) saw "you do not own this squad" on Built-in tools, Command access and Effective tools, and an empty Resources list. He asked that platform admins can see an agent's grants.
- Files changed: control-plane/internal/httpapi: new `loadAgentForSettingsRead` (squad owner, or a platform admin via the squad read check) on GET /builtin-grants, /exec-settings, /tools, /permissions; the PUTs stay `loadOwnedAgent`; tests flip the admin GETs to 200 and keep the admin PUTs at 403. web: agent Settings pass `readOnly` (= not the squad owner) to BuiltinGrantsSection (status chips, no Grant all/Revoke all/switches), ExecSettingsSection (radios disabled, list read-only, no Save), Granted resources (no Grant access/Edit/Revoke; GrantRowActions split out), Effective tools (no grant action); note SQUAD_OWNER_ONLY_NOTE; new BuiltinGrantsSection test, ExecSettingsSection test. Docs: api-design (four GET rows), web-app-ux.
- Commands: go test ./internal/httpapi (ok); web tsc; vitest full (2400 pass).
- Result: PR open. Squad members with only read access still get 403 on these GETs (unchanged).
- Next: review; deploy with api-server and web.

## 2026-12-16 11:40 ACDT — S-480 Sonar: approverText empty-name fallback
- Objective: clear the 1 issue on main's own scan of 25af5428: typescript:S6606 at web/src/lib/grantsWorkflow.ts:98, `c.resource_name?.trim() || "this resource"` (from #613). No behaviour change.
- Files changed: grantsWorkflow.ts now uses the existing `orText` helper (lib/format.ts), which falls back on an empty string like `||` does; `??` would have shown "who owns ." for a blank name. grantsWorkflow.test.ts adds the blank-name case.
- Commands: tsc --noEmit; vitest src/lib plus the confirmation and approval card components (91 files, 1384 tests pass); prettier drift per file equal to main.
- Result: the same approver text for every input.
- Next: Sherlock review.

## 2026-12-16 11:54 ACDT — #612: send messages while the agent is working (Claude Code)

- Objective: GitHub issue #612 (bug): the message box is disabled while the agent works. Ross asked for a fix. Users want to queue the next message, see what is queued, and stop or remove things.
- Finding: the server already queued such messages (pending, answered one at a time, acked only when the turn ends). Only the web composer blocked them. Two problems would have shown once it opened: Stop cancelled the newest unanswered message (a queued one, not the turn running), and the runtime's history for the running turn included messages sent after it.
- Files changed: control-plane storage `CancelChatTurn(ctx, agentID, messageID)`: no id = the oldest pending message (the one being answered), else the newest delivered one; an id cancels that queued message (Postgres + memory, tests). httpapi chat cancel takes an optional `{message_id}` body (tests). agent-runtime `_history_before`: the prompt history stops at the current message (test). web: composer stays open with Send next to Stop; `chatQueue` (answering + queued) and `inAnswerOrder` (a message that waited shows after the reply it waited for) in lib/chat; queued messages show above the composer with Remove; Stop hides the indicator only for the turn it stopped; `.chat-queue` styles. docs/api-design chat/cancel row.
- Commands: go test ./internal/httpapi (cancel/chat) and ./internal/storage with Postgres 16 + pgvector (pass); runtime pytest (976 pass); web tsc; vitest --coverage (2412 pass, branches 91.07%); sonarjs complexity clean; local browser check (next start, stubbed API): queue shows, Remove sends message_id, after the first reply the second message moves below it.
- Result: PR open. Needs api-server, agent-runtime and web images. With an old api-server, Remove would cancel the newest message (the body is ignored); deploy api-server first.
- Next: review and deploy.

## 2026-12-16 12:20 ACDT — S-481 Sonar: chat queue and cancel empty-text fallbacks
- Objective: clear the 2 issues on main's own scan of d4ef59a3. Both are typescript:S6606 in the agent page, from #617 (chat queue). No behaviour change.
- Files changed: web/src/app/squads/[id]/agents/[agentId]/page.tsx: `m.payload?.message || "(image)"` and `res?.message_id || STOPPED_ANY` now use the existing orText helper, which falls back on "" like `||`; `??` would show an empty queue row, or stop no turn, for an empty value. page.jsdom.test.tsx adds a queued message with empty text; the test fails with `??`, which I checked.
- Commands: tsc --noEmit; vitest on the agent pages plus format.test (215 pass); prettier drift per file equal to main.
- Result: the same queue label and stop handling.
- Next: Sherlock review.

## 2026-12-16 12:40 ACDT — #612 follow-up: Stop picks the right message on a time tie (Claude Code)

- Objective: review nit on #617. For two pending messages with the same created_at, the Postgres cancel query broke the tie by id DESC while the runtime answers by id ASC, so Stop could cancel the queued message instead of the one being answered.
- Files changed: control-plane storage CancelChatTurn tie-break `CASE WHEN pending THEN id END ASC`; postgres_wide_test ties two messages' created_at and checks Stop cancels the first message ListPendingMessages returns.
- Commands: storage tests against Postgres 16 + pgvector (pass; the new check fails 8/8 without the fix); httpapi cancel tests.
- Result: PR open. api-server image only.

## 2026-12-17 00:24 ACDT — S-457: exec timeout text no longer promises a reported late denial (Claude Code)

- Objective: the 0.2.658 live check (after #613/#614) found the runtime's timeout text promised "a denial is reported", but a denial given after the runtime stopped waiting is not; asking again creates a new request. Ross chose to keep that (a re-ask may have a different purpose, so the squad owner decides again) and fix only the text; he also asked why the wait is bounded (recorded in ADR-0028).
- Live check on 0.2.658: platform admin reads of builtin-grants, exec-settings, tools and permissions on an agent in a squad they do not own return 200; the PUTs return 403 and nothing changed; confirmations carry approver squad_owner with the name; the runtime says "the squad owner". Late denial: c87ceeda timed out, was denied, and the re-ask created 93e4d553 (pending).
- Files changed: agent-runtime/skquad_runtime/exec_approval.py (timeout text), agent-runtime/tests/test_exec_approval.py, docs/agent-runtime.md, docs/adr/0028-exec-risk-tiers.md (implementation note), WORKLOG.md.
- Commands: venv python -m unittest tests.test_exec_approval tests.test_exec_tiers (41 OK); scripts/check_internal_names.sh.
- Result: PR open (claude/S-457-timeout-wording).
- Next: review, merge, deploy; new agent pods pick up the text.
## 2026-12-16 02:52 ACDT — S-477 PR 2b: the runtime streams chat turns; operator and chart switches
- Objective: the agent half of ADR-0031 D2, stacked on PR 2a (#605): user chat turns call the model with stream=True and publish tokens, reasoning and tool lines while the turn runs.
- Files changed:
  - agent-runtime/skquad_runtime/chat_stream.py (new): ChatStreamPublisher (background thread, batches every ~150 ms or ~400 characters, a tool line at once, contiguous seq per event, at most 2,000 characters and 3,500 encoded bytes per event, 64 events per post; any failed post stops it for the turn); ChatTurnStream.call (stream=True with include_usage, rebuild with litellm.stream_chunk_builder, cancel check about once a second with the model stream closed on cancel, StreamUnavailable when nothing streamed, thinking time).
  - runtime.py: CHAT_TURN_STREAM contextvar opened per user chat turn when SKQUAD_CHAT_STREAMING is on and the model is not in SKQUAD_CHAT_STREAMING_DISABLED_MODELS; every chat model call (and the forced final one) goes through _call_model, which falls back to a plain call for the rest of the turn if the provider will not stream; tool started/finished lines; flush (at most 1 s) before interim and final replies; thinking_ms on the reply; ControlPlaneClient.post_chat_stream.
  - operator: SKQUAD_CHAT_STREAMING and the disabled-model list reach agent pods only when set, so this rollout restarts no agent.
  - chart: the operator gets chatStreaming.enabled and chatStreaming.disabledModels (new, list of names, guarded); README; the chart check covers both.
  - scripts/chat_stream_parity.py (new): the D2/D7 exit check per model (tool calls, real usage, prompt tokens; text differences are warnings).
- Commands: runtime unittest discover with coverage (999 tests pass, chat_stream.py 98%, total 91%); operator go test ./...; check_chat_streaming_template.sh with BASE_REF=origin/main and every other chart check; names gate; parity script logic checked offline with fake completions.
- Result: ready for review. The switch must stay off until the parity script passes for every model the gateway routes (or the failing ones are listed in disabledModels). Not run yet: it needs a gateway key and makes a few billed calls per model.
- Next: run the parity check with approval, then PR 3 (the chat page).

## 2026-12-16 12:10 ACDT — S-477: parity script runs reasoning models at their default temperature (Claude Code)

- Objective: the billed parity run (approved by Ross today, run on the k3s test cluster) failed gpt-6.1-sol only because reasoning models reject temperature 0; at temperature 1 all four prompts passed.
- Files changed: scripts/chat_stream_parity.py `_call_pair` retries both calls without temperature when the model refuses it, and warns; tests/scripts two new tests (13 pass; scripts coverage 97%).
- Result: parity on sonnet-5-5, gpt-4.1-mini, gpt-6.1-sol and the qwen flash model passes. claude-opus-5-5 could not be tested: the gateway's Anthropic key for the opus deployments is rejected (401), also on plain calls.
- Next: fix the opus provider key, re-run claude-opus-5-5, then take #606 out of draft.

## 2026-12-17 00:26 ACDT — S-477: #606 ready without the opus parity check (Claude Code)

- Objective: take #606 out of draft. Ross decided the opus check can wait: the gateway's Anthropic key gives 401 on plain calls too, so streaming cannot make the opus agents worse; the live test uses gpt-4.1-mini (parity PASS).
- Files changed: WORKLOG.md (rebase onto main kept both sides).
- Commands: runtime pytest (1000 pass); scripts tests (103 pass); names and docs gates.
- Result: ready for review. Opus parity stays open until the key is fixed.
- Next: review, merge and deploy; turn chatStreaming on; one live test message to a gpt-4.1-mini agent.

## 2026-12-17 00:37 ACDT — S-477: Sonar fixes on #606 (Claude Code)

- Objective: clear the 4 new Sonar issues the Code Quality session reported on #606 (6a56385c) before it merges.
- Files changed: scripts/chat_stream_parity.py (run_model 25 → compare and report helpers); agent-runtime/skquad_runtime/chat_stream.py (ChatTurnStream.call 20 → _consume and _publish_chunk, same clock order); runtime.py (_complete_with_tools 18: the stream step is passed to _call_model, one except with _model_call_failed for cancel or failure); test_chat_stream_s477.py (assertFalse).
- Commands: cognitive_complexity over every function in the changed files (none over 15); runtime pytest (1000 pass); scripts tests (103 pass, parity script 99%).
- Result: pushed; no behaviour change.

## 2026-12-15 19:39 ACDT — S-467: ADR-0029 draft, agent egress through an allow-listed proxy (Claude Code)
- Objective: Ross's rules from 2026-12-15: traffic the control plane starts itself may go out directly; traffic an agent steers goes through a governed path; agents do not talk TCP directly to internet services; reuse browser-proxy instead of adding a component. Build tools (npm, pip, go, git over HTTPS) need a way out.
- Files changed: `docs/adr/0029-agent-egress-proxy.md` (new, Proposed), `docs/adr/README.md` (index row).
- Commands: `scripts/check_internal_names.sh`.
- Result: draft ADR. Decisions: a second browser-proxy Deployment in allow-list mode; per-squad host list with registry presets; caller identity from pod and Squad informers; operator sets HTTPS_PROXY/NO_PROXY; public CIDR grants refused and later dropped; rename to egress-proxy later. Three open questions for the reviewer.
- Next: reviewer review, then Ross accepts; PR 1 proxy allow-list mode.

## 2026-12-15 21:10 ACDT — S-467 / S-468 (browser namespace): one shared http-proxy; browser pods in the squad namespace (Claude Code)
- Objective: Ross's decisions on 2026-12-15: reuse the one browser-proxy for agents too (no second Deployment), rename it `http-proxy`, and run per-agent browser pods in the squad's namespace, since they belong to the squad and the operator creates and labels every pod there.
- Files changed: `docs/adr/0029-agent-egress-proxy.md` (one shared proxy with rules per caller: browser → any public host, agent → its squad's list, anything else refused; why our own code rather than Squid or Smokescreen; rename order), `docs/adr/0030-browser-pods-in-squad-namespace.md` (new: role labels set by the operator, role-scoped squad policies, squad quota covers browsers, Pod Security restricted on squad namespaces, Secrets, migration), `docs/adr/README.md`.
- Commands: `scripts/check_internal_names.sh`.
- Result: both ADRs Proposed; the reviewer has not yet seen the changes. Card S-468 is the board's number; #582 used S-468 without a card.
- Next: reviewer review, then Ross accepts; then build.


## 2026-12-17 02:52 ACDT — S-467: ADR-0029/0030 PR brought up to date; token residual recorded (Claude Code)

- Objective: Ross asked to implement the host list per ADR-0029 and ADR-0030. #580 (both ADRs, accepted 2026-12-15) was still open; merged main into it so it can land before the next PRs.
- Decision (Ross, 2026-12-17): asked whether a host on the list lets an agent use a token it obtains (git push to github.com, api.github.com) outside the git/REST resources. Kept the design: the list stays free-form and owner-set, with the content-host warning; the residual is now written in ADR-0029 Consequences. web_fetch stays on the tool gateway and is not subject to the list.
- Files changed: docs/adr/README.md (0029, 0030, 0031 rows), docs/adr/0029-agent-egress-proxy.md (token residual, stale "still Ross's decision" line removed), WORKLOG.md.
- Commands: git merge origin/main; union.py WORKLOG.md; scripts/check_internal_names.sh.
- Result: branch pushed; done so far: ADR-0029 PR 1 (#585 caller rules), ADR-0030 PR 1 (#584 role-scoped squad policies).
- Next: ADR-0029 PR 3 (control plane egress.hosts API, D6 CIDR containment), operator wiring, rename (image build publishes both names first), ADR-0030 PR 3 (browsers in the squad namespace), web, drill.

## 2026-12-17 03:05 ACDT — S-467: pod source-address spoofing drill (ADR-0029 D4) (Claude Code)

- Objective: the reviewer asked to run the D4 spoofing check early, since it decides whether PR 3b ships behind its setting as planned or node nftables work comes first. I cannot run cluster commands, so this adds the drill for the cluster side to run.
- Files changed: scripts/security-drills/egress_spoof_drill.sh (new), scripts/security-drills/tests/egress_spoof_drill_test.sh (new, stub kubectl), docs/operator-runbook.md (new drill section), WORKLOG.md.
- Commands: bash scripts/security-drills/tests/egress_spoof_drill_test.sh (16 checks: drops, a leak, a blind capture, one node, a used address skipped); bash -n; scripts/check_internal_names.sh.
- Result: PR opened. The offline test caught a drill bug before review: the "unused address" was the next IP after the victim, which can be a real pod (in the test, the sender itself); it now picks an address no pod or node holds.
- Next: run on the k3s test cluster (cluster side); the offline test could join CI next to secret_probe_test.sh (ci.yml is the reviewer's).
## 2026-12-17 02:59 ACDT — Dialog fixes: aligned checkboxes, dark-mode dialogs stand out, no Kubernetes words (Claude Code)

- Objective: Ross's two UI bugs: misaligned checkboxes in the REST resource dialog, and dark-mode dialogs that blend into the page.
- Cause: a bare `.field-checkbox` label (no `.field`) was not a flex row, and its checkbox kept the 32px `.field input` min-height, so the text dropped below the box. Dark dialogs used `--surface` with no border over a warm grey backdrop that lightened the near-black page to almost the dialog's colour. `--surface-raised` and `--border` were used but never defined (the notification popover had no border).
- Files changed: web/src/app/globals.css (`.field-checkbox` flex row with the app's 16px box; `.field-checks` wrapping row; new `--surface-raised`, `--overlay`, `--shadow-overlay` tokens in light and both dark blocks; modal card and the notification, user, select, date-range, combobox and template popovers use them with a `--line-strong` border); RestResourcePanel and the agent page grant form (method lists use `.field-checks`); Rest/Git/Ssh resource panels, settings provider dialog and the delete-squad dialog (no Kubernetes words).
- Commands: `tsc --noEmit`; `vitest run --coverage` (167 files, 2416 tests, 91.08% branches); names and docs gates; local build with a stubbed API, dark and light screenshots (each checkbox centred on its label; dialog and popovers raised with a visible edge).
- Result: PR open.
- Not changed: other `var(--border)` uses (notifications page, inbox) still have no border; the About page operator label and the agent resource-limit errors still say Kubernetes.
## 2026-12-17 03:10 ACDT — S-467: dual-publish the proxy image under both names (Sherlock)

- Objective: ADR-0029 D7 step 1 — the image build publishes `skquad-http-proxy` alongside `skquad-browser-proxy` for one release, so the chart can switch names without chart/image skew (D7 order: build dual → chart switch → drop old).
- Files changed: .github/workflows/images.yml — matrix entry `browser-proxy` gains `extra_images: skquad-http-proxy`; both metadata steps (GHCR + Docker Hub) append the extra image when set (empty for every other component, so no behaviour change elsewhere).
- Commands: actionlint runs in CI (no local binary); next Images release must show both names at the same version.
- Result: PR open.
- Next: after the release carries both names, Claude Code does the chart switch (D7 step 2).

## 2026-12-17 04:20 ACDT — S-467: spoof drill fixed after Groot's live run (Sherlock)

- Objective: the first drill run on lab-k3s (Groot) exposed the sender tool missing — netshoot v0.17 (== latest, digest-verified) has no hping3; every send silently failed, so the run's spoof PASSes were vacuous and the controls correctly FAILed.
- Files changed: scripts/security-drills/egress_spoof_drill.sh (python3 IP_HDRINCL SYN sender replaces hping3; preflight probes python3+tcpdump and exits 2 on a missing tool; a failed send now FAILs its check instead of looking like "nothing arrived"); tests (stub updated, new broken-send scenario: no vacuous PASS, 19 checks); ci.yml runs the offline suite next to secret_probe_test.sh.
- Commands: bash -n; offline suite 19/19 pass locally.
- Result: pushed to the open PR branch.
- The measured D4 answer stands (Groot's manual python raw-socket re-run): Flannel delivers forged sources — same-node intact, cross-node pod-IP spoofs SNAT to the node. Agent egress stays off on this cluster until per-node anti-spoof rules exist.
## 2026-12-17 02:59 ACDT — S-467: squad egress API, host list and private-only CIDR grants (ADR-0029 PR 3a) (Claude Code)

- Objective: Ross asked to implement the host list per ADR-0029/0030. The order was agreed with the reviewer (CP API, then operator wiring behind a setting, rename after the dual image publish #625, ADR-0030 PR 3, web, drills; the reviewer asked for the spoofing drill early).
- Files changed: control-plane/internal/domain/squad_egress.go (+test), httpapi/squad_egress_handlers.go (+test), server.go (routes; create checks egress; PATCH requires an object), storage/storage.go, postgres.go (SetSquadEgress CAS with row lock; UpdateSquad keeps stored egress in SQL), memory.go (same), storage/squad_egress_pg_test.go, docs/api-design.md, docs/deployment-operator.md, docs/implementation-status.md, docs/adr/0029-agent-egress-proxy.md (implementation notes), WORKLOG.md.
- Commands: go test ./... (control-plane), Postgres test against the local s457-pg container, gocognit -over 15, gosec -severity high, a mutation check (dropping the PATCH egress keep fails TestSquadPatchKeepsStoredEgress).
- Result: PR opened. A stored public grant warns without naming a release yet; PR 3b's operator condition will name it.
- Next: spoofing drill script (for the cluster side to run), PR 3b operator wiring behind a setting, then the rename after #625 ships both image names.

## 2026-12-17 03:13 ACDT — S-467: operator agent egress wiring behind agentEgress.enabled (ADR-0029 PR 3b) (Claude Code)

- Objective: ADR-0029 D5/D6 in the operator and chart, off by default until the spoofing drill (#628, being run on the cluster) passes.
- Files changed: operator/internal/controller/agent_egress.go (+test: setting, proxy env, policy, PublicEgressGrant condition, squad-to-agents mapping), agent_controller.go (proxy env on agent pods of squads with hosts), agent_orphan.go (mapSquadToAgents), squad_controller.go (allow-http-proxy-egress, condition, cleanup), cmd/manager/main.go, netpol_guard_test.go and runtime_class_test.go (new arg); chart values agentEgress.{enabled,publicGrantRemovalRelease}, _helpers.tpl (skquad.agentEgress fails the render without caller rules or the browser service, or as a string), operator-deployment.yaml env, browser-networkpolicy.yaml (proxy ingress admits agent pods from squad namespaces when on); scripts/check_browser_proxy_template.sh (agent egress assertions and self-tests); docs/deployment-operator.md §9, browser-proxy/README.md, WORKLOG.md.
- Commands: go test ./... (operator), gocognit -over 15, gosec -severity high (one G109 fixed by ParseInt 32), bash scripts/check_browser_proxy_template.sh and the other chart checks, default helm render diffed against main (identical).
- Result: PR opened. The removal release is a chart value, empty by default ("a later release"); it is named when the drill schedule is known.
- Next: ADR-0029 implementation note and status row once #627 merges (both touch them); the rename after the dual publish (#625 merged); ADR-0030 PR 3.

## 2026-12-17 03:27 ACDT — S-467: agent egress needs the spoofing drill recorded as passed (Claude Code)

- Objective: review of #629 asked for a render gate. The cluster-side run of the drill found Flannel lets same-node spoofed sources through (cross-node pod-IP spoofs are SNAT'd to the node IP, which maps to no pod, so the proxy fails closed there).
- Also: my first drill used hping3, which no netshoot release ships; every send failed silently and only the controls caught it. The reviewer fixed it on #628 (python3 raw-socket sender, tool preflight, failed sends FAIL).
- Files changed: charts/skquad values (agentEgress.spoofDrillPassed, spoofDrillPassedOn), _helpers.tpl (fail without both), scripts/check_browser_proxy_template.sh (three more render failures), docs/deployment-operator.md, WORKLOG.md.
- Commands: bash scripts/check_browser_proxy_template.sh (all pass).
- Next: a card for node anti-spoof rules on the k3s test cluster (cluster work); the rename to http-proxy.

## 2026-12-17 03:22 ACDT — Chat: random working verbs and a progress indicator beside the thinking level (Claude Code)

- Objective: Ross's chat enhancement: an in-progress indicator under the message box next to the thinking level while a reply streams or before the final reply; random verbs instead of "Combobulating…"; the "<Verb>…" row stays until the turn's last reply.
- Files changed: web/src/lib/workingVerbs.ts (+test): 20 "-ing" words, one picked at random. Agent page: `working` = turn pending or a reply still streaming; `useWorkingVerb` keeps one verb per answered user message; `ChatThreadTail` draws the live replies and then the verb row (before, the row hid as soon as a reply streamed); `ComposerWorking` (spinner + verb, role=status) beside the thinking level. globals.css: `.composer-working` styles after the thinking control (slower spin with reduced motion). Page tests find the indicator by test id; new tests for the composer status, one verb per turn, the row below a streaming reply, streaming alone, and nothing in progress. docs/web-app-ux.md.
- Commands: `tsc --noEmit`; `vitest run --coverage` (168 files, 2425 tests, 91.1% branches); sonarjs cognitive complexity (page under 15 after moving the composer indicator into its own component); names and docs gates.
- Result: PR open.

## 2026-12-17 04:05 ACDT — S-467: upstream Groot's checksum fix (Sherlock)

- Objective: Groot's v2 drill run caught two sender bugs (struct.error from 0x5000 in a 1-byte field; zero-TCP-checksum SYNs dropped upstream of the receiver tap on flannel/k3s — proven by v1/v2/v3 A/B/C). The send-failure path correctly turned both into loud FAILs, never vacuous PASSes.
- Files changed: egress_spoof_drill.sh send() — 0x50 data-offset, proper IP+TCP checksums over the pseudo-header, always IP_HDRINCL with the sender's own IP for controls; comment corrected (checksum validity matters on this path).
- Commands: bash -n; offline suite 19/19.
- Result: official D4 record stands — Flannel FAIL (2 PASS controls, 5 FAIL spoofs; cross-node pod-IP spoof arrives masqueraded as the sender node IP). Pushed to the PR branch.

## 2026-12-17 03:55 ACDT — S-467: http-proxy in its own namespace (ADR-0029 D7 step 2) (Claude Code)

- Objective: Ross asked for the rename now. The shared proxy becomes `<release>-http-proxy` (component `http-proxy`) in `browserService.proxy.namespace` (default `skquad-egress`), with the browser and agent wiring following it.
- Kept on purpose: the image repository default stays `skquad-browser-proxy`. The k3s test cluster pins proxyImage 0.2.632, which predates the dual publish (#625), so `skquad-http-proxy:0.2.632` does not exist. A follow-up switches it once a dual-published tag is pinned. Also kept: the values keys under `browserService` (the cluster's overrides keep applying), the source directory `browser-proxy/` and the check script name (both are used by the CI and image workflows, which I don't edit), and the drill check ids.
- Files changed:
  - charts: http-proxy.yaml and http-proxy-rbac.yaml (renamed from browser-proxy*), new http-proxy-namespace.yaml and http-proxy-networkpolicy.yaml, browser-networkpolicy.yaml (the via-proxy rule names the proxy namespace; the proxy policies moved out), _helpers.tpl (httpProxy* helpers; the namespace must be a DNS label distinct from the release and browser namespaces), operator and browser env, values, README.
  - The render fails when the proxy namespace is in k8sMcp.readNamespaces.
  - scripts/check_browser_proxy_template.sh: now namespace-aware, with 4 new render failures and 3 new self-tests. scripts/check_browser_per_agent_template.sh also updated.
  - operator tests and comments; proxy and browser-service comments; drill-cronjob note; docs (runbook move section, ADR-0029 note, status, threat model, protocol, per-agent, ci-cd, installation, README).
- Commands: both chart checks (all pass, 43 in the proxy check); operator go vet and go test (146 pass); browser-proxy go build.
- Result: PR opened.
- Next: switch proxyImage.repository to skquad-http-proxy after a dual-published tag is pinned; ADR-0030 PR 3.

## 2026-12-17 10:30 ACDT — S-482 Docs: CONTRIBUTING, missing component READMEs, retire finished plans
- Objective: Ross's documentation clean-up, part 1 of 3: every component folder gets a README, there is a CONTRIBUTING.md, GOVERNED-PARITY-PLAN.md goes, and finished plans move out of the main docs. Ross added that docs describe the product (design, architecture, features), not progress status.
- Files changed:
  - New READMEs, written from the code (routes, env vars and defaults, layout, build and test commands): tool-gateway/, terminal-service/, shared/, scripts/, tests/. New docs/README.md (index by topic) and docs/archive/README.md.
  - CONTRIBUTING.md: ways to contribute, ADR rule, layout, toolchain versions, change steps (tests, docs, WORKLOG, PR title format), local check commands, what CI requires, compatibility rules (chart and images upgrade separately, forward-only migrations, fail-closed defaults), style, license.
  - Deleted GOVERNED-PARITY-PLAN.md; removed its mentions from docs/ci-offload.md, docs/memory-semantic-search.md and ADR-0018 (host shell) / ADR-0019.
  - Moved to docs/archive/ (Ross chose archive over delete): UI-V2-PLAN, UI-REDESIGN-PROPOSAL, wp8-migration-plan, INBOX-NOTIFICATIONS-DESIGN and the four docs/plans/ files. Links updated in README.md, docs/web-app-ux.md, ADR-0011, ADR-0017, docs/security/layered-prompt-threat-model.md, and three web code comments. Migration SQL comments keep their old paths (the archive README says where the files went).
  - README.md: link to the docs index and a Contributing section.
- Commands: scripts/check_internal_names.sh (ok); a relative-link and anchor check over every tracked Markdown file (0 broken); each README claim checked against the code, chart values and CI workflow.
- Result: no code change. The existing component READMEs (S-483) and docs/ plus the architecture diagrams (S-484) come next.
- Next: Sherlock review.

## 2026-12-17 — S-483: component READMEs match the code

- Ask (Ross): make every README accurate to what is built, about the product (design, features), not progress.
- Changes:
  - Rewritten from the code: operator (CRDs, squad and agent reconcile, browsers, sweeps, flags and env), llm-gateway (keys, callbacks, image), web (pages, auth modes, env; replaces the create-next-app template), agent-runtime (work loop, streaming, tool kinds, exec tiers, Git helper, images), browser-proxy (caller rules, audit, shutdown).
  - control-plane: the stale "implemented slice" list is now a capabilities table; test section with SKQUAD_TEST_DATABASE_URL.
  - browser-service, charts/skquad, embedder, k8s-mcp: S-numbers, release-N notes and "upcoming slice" lines removed; image-skew notes kept in plain words.
  - Root README: status badge and "Current status / gaps" replaced by a Features section; duplicate dev-deployment section folded into Getting Started; terminal-service and shared rows fixed. docs/installation.md anchors follow.
  - Agent egress through the shared proxy (#629, `agentEgress.enabled`) added to the operator, browser-proxy and root READMEs after rebasing on it.
  - After rebasing on #632: the proxy is `<release>-http-proxy` in its own namespace (`skquad-egress`); browser-proxy, browser-service, operator and root READMEs say so.
- Commands: link and anchor check (0 broken); scripts/check_internal_names.sh (ok).
- Result: docs only. Stacked on S-482 (#631); the PR opens once #631 merges.

## 2026-12-17 — S-484: architecture overview and docs/ describe the product

- Ask (Ross): docs/ correct and current, architecture diagrams updated for the recent changes, docs about the product not progress. Ross chose to archive implementation-status.md and point the freshness check elsewhere.
- Changes:
  - docs/ARCHITECTURE.md rewritten: system diagram with the shared egress proxy in its own namespace (#632), agent egress path, terminal and k8s-mcp; control-plane background workers; sequence diagrams for task execution and streamed chat; governed tool calls with confirmations, exec risk tiers and tool-call audit; isolation and egress (ADR-0021, 0024, 0025, 0027, 0028, 0029, 0031). Carries "Last reviewed: 2026-12-17".
  - implementation-status.md moved to docs/archive/ (links repointed). check_docs_freshness.sh, ci.yml, docs-freshness.yml, ci-cd.md, scripts/README.md, CONTRIBUTING.md now name docs/ARCHITECTURE.md; the bug template links the docs index.
  - Status banners replaced by product intros in 13 design docs; doc titles lose TG/S labels; ADR index status column without PR, S or slice notes.
- Commands: check_docs_freshness.sh (ok) and its 35 tests; check_internal_names.sh (ok); link and anchor check (0 broken); workflow YAML parses.
- Result: docs and CI wiring only. In-body S-number cleanup and the web-app-ux rewrite follow on S-486.

## 2026-12-17 — S-486: docs/ in product voice; web-app-ux rewritten

- Ask (Ross): the documentation describes the product (design, architecture, features), not progress status.
- Changes:
  - Ticket, work-package and release tags removed from the bodies of docs/*.md; history and "phase" notes rewritten as present-tense design (tool-gateway, security-threat-model, browser-per-agent, memory-semantic-search, operator-runbook, deploy-verification and others). Stale TODOs dropped after checking the code (api-design gates are in server.go). Heading anchors that changed are fixed in the linking docs and the chart README.
  - docs/web-app-ux.md rewritten for the current app: menu and routes, dashboard with platform health, inbox, squad tabs and board columns, agent page (chat, approvals, routines, settings, memory), creating squads and agents with AI model binding, cost, audit, settings tabs, resources, role table, live updates (ETag polling, streamed chat), look and feel. The v1 sidebar, squad-level LLM and WebSocket plans are gone. The agent idle timeout is now named as an in-app Platform setting.
  - Rebased on #632: its new proxy text (http-proxy in `skquad-egress`) kept, with the ticket tags and S-376/S-433 history stripped the same way.
- Commands: link and anchor check (0 broken); check_internal_names.sh (ok); check_docs_freshness.sh (ok).
- Result: docs only. Stacked on S-484; the PR opens after S-483 and S-484.

## 2026-12-17 06:40 ACST — S-488: Sonar round on main 750c23ad (S6819; S1313 hotspots reviewed)

- Ask (Ross, hourly Sonar loop): clear the open issues and hotspots on main.
- Findings on main 750c23ad: 1 issue (typescript:S6819), 8 hotspots (go:S1313); gate ERROR on new_violations and new_security_hotspots_reviewed.
- Changes:
  - web: the chat composer's "working" indicator is an `<output>` instead of a span with `role="status"` (same implicit status role, same class, same test id). The jsdom test now checks the element is `<output>` and is found by the status role.
  - Hotspots: the 8 go:S1313 hotspots are the private-range tables in control-plane `squad_egress.go` and operator `agent_egress.go` (RFC 1918, RFC 6598 100.64.0.0/10, RFC 4193 fc00::/7). They only classify squad CIDR grants as private or public; nothing connects to them. Reviewed as SAFE in SonarQube with that reason. No code change for them.
- Commands: vitest (168 files, 2425 tests pass); tsc --noEmit (ok); sonarjs eslint on the page (no sonarjs findings). No Go or Python change, so go vet/test, gocognit and the agent-runtime unittest were not needed.
- Result: no behaviour change.

## 2026-12-17 — agent-full image: Go 1.26.12

- Objective: clear fixable Go standard library findings in the `skquad-agent-full` image scan. The image still copied its Go toolchain from `golang:1.26.11`, while `.go-version` and every go.mod moved to 1.26.12 in #391. The Go version sync check did not flag it: it looks at `*/Dockerfile*` for `ARG GO_VERSION`, and this file is nested deeper and uses `ARG GO_IMAGE`.
- Files changed: `agent-runtime/flavors/full/Dockerfile` (`GO_IMAGE` default and its comment).
- Commands: `python scripts/go-version-sync.py check` (ok); confirmed the `golang:1.26.12` tag exists on Docker Hub. Image not built or scanned locally.
- Result: the next Images build ships Go 1.26.12 in agent-full; the Image scan run after it confirms the findings are gone.

## 2026-12-17 — S-489: Go module paths follow the repo to skquad-ai

- Ask (Ross): the repo moved to github.com/skquad-ai/skquad; update the Go module paths.
- Changes: the 7 modules (shared, browser-proxy, k8s-mcp, terminal-service, tool-gateway, operator, control-plane) are now `github.com/skquad-ai/skquad/<module>`: go.mod module lines, the three `replace ... => ../shared` directives and requires, every import (935 lines in 480 files), and the module path named in shared/README.md. No other file names a package path (no ldflags or config). Test fixtures that use `rossbrigoli/...` as sample repo or image names are left as they are.
- Commands: per module `go build ./...`, `go vet ./...`, `go test ./...` (all pass), `go mod tidy -diff` (no change). gofmt reports the same 17 files before and after (existing formatting, not touched here).
- Result: no behaviour change. Open branches that touch Go imports will need a rebase; the conflicts are import lines only.

## 2026-12-17 — S-490: repo links and image paths point at skquad-ai

- Ask (Ross): after the move to github.com/skquad-ai/skquad, update the web links.
- Changes: `https://github.com/rossbrigoli/skquad` becomes `https://github.com/skquad-ai/skquad` in the README (badges, clone command), CONTRIBUTING, the issue templates and docs (installation, deployment-operator, deploy-verification, ci-offload's API URL). Documented image and chart paths move to `ghcr.io/skquad-ai` (chart README, ci-cd, installation, versioning, deploy-verification), matching where #1110 publishes. The agent-full Dockerfile's local-build `BASE_IMAGE` default and an operator comment follow; CI already passes `BASE_IMAGE` explicitly.
- Left as is: test fixtures and examples that use `rossbrigoli/...` as sample repo names, docs/archive, WORKLOG history. The Go module paths are S-489 (#1111).
- Commands: link and anchor check (0 broken); check_internal_names.sh (ok); check_docs_freshness.sh (ok); issue templates parse.
- Result: docs, templates and one build-arg default; no behaviour change.

## 2026-12-17 21:38 ACDT — S-467: the http-proxy image becomes the chart default (Claude Code)

- Objective: finish ADR-0029 D7 step 2. The chart default `browserService.proxyImage.repository` is now `ghcr.io/skquad-ai/skquad-http-proxy`.
- Why now: every release from 0.2.668 on is published under both names, and the k3s test cluster now pins 0.2.684. That pin came after the skquad-ai image incident: the new org's packages started private and 8 pods were in ImagePullBackOff until Ross made them public; Sherlock verified the recovery.
- Files changed: charts/skquad/values.yaml, charts/skquad/README.md, browser-proxy/README.md, docs/ci-cd.md, docs/operator-runbook.md, docs/adr/0029-agent-egress-proxy.md, WORKLOG.md.
- Commands: both chart checks pass; helm template renders the proxy as skquad-http-proxy.
- Result: PR opened.
- Next: D7 step 3 (stop publishing skquad-browser-proxy; the workflow change is Sherlock's); ADR-0030 PR 3.

## 2026-12-20 00:26 ACDT — S-468: ADR-0030 PR 3, browsers in squad namespaces behind a setting (Claude Code)
- Objective: ADR-0030 PR 3. `browserService.perAgent.namespace` (`browser` default, `squad`) decides where per-agent browser pods run. In squad mode, the operator creates each browser in the agent's squad namespace and the gateway routes there; the default changes nothing.
- Control plane: the agent policy snapshot carries `squad_namespace` (squad DB namespace, else squad-<id>, matching the operator's SquadNamespace). A test pins that workspace exec selects pods by skquad.io/agent-id, which browser pods never carry.
- Gateway: `SKQUAD_BROWSER_PER_AGENT_NAMESPACE`. In squad mode the browser driver builds the pod host from the snapshot's namespace and denies `browser_namespace_unknown` when it is missing or not a DNS label. It never falls back.
- Operator:
  - The browser goes in the mode's namespace, and a set left in the other namespace is removed on the same pass. The cap counts in the mode's namespace.
  - Removal never deletes a same-named object without the per-agent labels.
  - The orphan sweep covers squad namespaces too, and treats a live agent's set in the wrong namespace as an orphan.
  - Squad mode needs cpu and memory requests and limits.
- Squad reconciler, squad mode only:
  - `allow-browser-ingress` (tool gateway only, named port http);
  - `allow-browser-proxy-egress` (shared proxy pods);
  - a RoleBinding of the operator to the chart's `skquad-operator-squad-browser` ClusterRole (Services CRUD, pods get/list). The operator holds only get+bind on it by name. In browser mode it is kept only while a browser Deployment is left in the namespace;
  - quota room of maxPerSquad × the browser requests and limits, plus pods.
- Chart: the setting with a render check; operator and gateway env; gateway egress and proxy ingress rules for browser pods in squad namespaces (squad mode only); the ClusterRole and the operator's bind on it.
- Files changed: control-plane/internal/httpapi/egress.go (+test), control-plane/internal/kube/pods_test.go, tool-gateway (config, policy snapshot, browser driver + tests, main), operator (browser.go, browser_config.go, browser_gc.go, squad_browser.go, squad_controller.go, main.go, browser_squad_ns_test.go), charts/skquad (values, _helpers, operator/gateway deployments, operator-rbac, gateway and proxy network policies, README), scripts/check_browser_per_agent_template.sh, docs (browser-per-agent §3.7, tool-gateway, operator-runbook, security-threat-model, ADR-0030), WORKLOG.md.
- Commands:
  - `go test -race ./...` (operator);
  - gateway browser, config and policy tests;
  - CP httpapi and kube tests;
  - all CI chart checks;
  - docs freshness and internal-names checks.
- Result: all pass locally. Sherlock agreed with both design choices: the per-squad binding instead of wider operator rights, and the namespace via the policy snapshot. His notes are folded in:
  - the CP and operator namespace rules pin the same cases;
  - the threat model says RoleBinding create is not name-scoped;
  - the runbook covers the cache window right after a mode switch.
- Next: PR, review, then PR 4 (the drill, which must expect that cache window; then enforce, and the default flips to squad). Agent egress stays off until S-485.
