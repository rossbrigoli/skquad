# Semantic agent memory (S-212, verified GP-3)

> **Status:** Implemented and live since S-212; this page is the operational
> reference plus the GP-3 verification record (2026-12-07). The
> GOVERNED-PARITY-PLAN §GP-3 "wire the embedder" gap predates S-212 — the
> wiring exists; what was missing was a verification + latency record.

## How it works

**Write paths (auto-embed, best-effort):** every agent-memory write calls
`embedMemoryText` before insert —

| Write path | Trigger | Provenance |
|----------|---------|------------|
| Task completion | runtime `POST /tasks/{id}/complete` summary | `task_completion` |
| Memory import | owner UI/API `POST /agents/{id}/memory/import` | import |
| Chat reset | `POST /agents/{id}/chat/reset` transcript archive | `chat_reset` |

Embedding failure never fails the write — the row lands without a vector and
the backfill catches it.

**Delete (S-447):** the squad owner or a platform admin removes one memory
with `DELETE /agents/{id}/memory/{memoryID}`. The `memory.delete` audit
(user as actor, the memory's text, provenance, trust level, source task and
save time) commits in the same transaction as the delete. The delete is
hard, so the audit is the only copy left; its text is capped at 8 KB, with
`content_truncated` and the full `content_bytes` when it was cut.

**Tidy up (S-461):** the squad owner or a platform admin asks the agent to
tidy its memory (`POST /agents/{id}/memory/compactions`). The control plane
opens a plan (one open plan per agent, a partial unique index) and gives the
agent a "Tidy up memory" task. The agent reads its memories oldest first
(`GET /agents/me/memory/compactions/{plan}/entries`) and submits the plan in
numbered batches (`POST …/batches`, idempotent per seq) through its
task-protocol `memory_plan` tool (see the ADR-0023 addendum): `drop` ops
forget memories, `merge` ops replace two or more with one shorter entry. A
plan holds at most 500 ops; the final batch sets token estimates (about four
characters a token) and makes it ready. Nothing changes until the owner
applies it (`POST …/{plan}/apply`, with any unticked ops in `skip`): merged
text is embedded first, then one transaction revalidates each op (an op whose
memories are gone is skipped and reported), deletes, inserts the merged
entries (provenance `compact`, trust `distilled`, review `approved`,
`metadata.source_ids`), writes a `memory.delete` audit per removed memory
(the S-447 fields plus `plan_id`, `op_id`, `merged_into`) and one
`memory.compact` audit. A plan closes lazily on read: expired after 7 days,
failed when its task ended without a final batch. The owner can discard an
open plan. `GET /agents/{id}/memory` returns `compaction_supported: true`
on servers with these routes.

**Backfill safety net:** `embed-backfill` re-embeds rows whose
`embedding_model` differs from the configured model (including NULL). Runs
as a Helm post-install/post-upgrade Job when
`embedder.backfillOnUpgrade=true` (default), or manually
(`kubectl exec deploy/skquad-api-server -- embed-backfill`). It is
idempotent; oversized rows (beyond the model context window) are
**permanently skipped** and stay `embedding IS NULL` by design.

**Read path:** `GET /api/v1/agents/me/memory/search?q=&limit=`
(agent-scoped, `X-Skquad-Agent-ID` + agent bearer). The query embeds
through the same model, and the store ranks by pgvector cosine distance
(`embedding <=> q`), hard-scoped to the caller's own rows. Trust gating:
`rejected` rows are never recalled; `pending_review`/`approved` are.
Rows without an embedding sort last (`CASE WHEN embedding IS NULL THEN 1
ELSE 0 END`) and are only reachable when the vector ranking leaves room.

**Config (chart):** `apiServer.memoryEmbeddings.{enabled,model,embedderUrl}`
→ `SKQUAD_MEMORY_EMBEDDINGS_ENABLED` / `_MODEL` / `_EMBEDDER_URL`.
Deployed: `enabled=true`, model `qwen3-embed-0.6b`, embedder
`skquad-embedder.skquad-system.svc:8080/v1`. Failure semantics: feature
off → `503 memory_search_disabled`; embedder down at query time →
`502 embedder_unavailable`.

## Verification record (GP-3, 2026-12-07, live cluster)

**Embedding coverage** (`agent_memory`): 91/92 rows embedded with
`qwen3-embed-0.6b`. The single un-embedded row is a 123 KB `chat_reset`
transcript — correctly and permanently skipped as oversized.

**Retrieval quality + latency** (from inside the full-flavor agent pod,
end-to-end incl. query embedding + ranked query, limit 5):

| Query | Latency | Top score |
|-------|---------|-----------|
| "gitops service promote governance" (cold)¹ | **300 ms** | 0.582 |
| "tool gateway rest call credentials" | **85 ms** | 0.628 |
| "embedder image tag deploy failed" | **87 ms** | 0.539 |
| repeat of first query (warm) | **51 ms** | 0.582 |

¹ Sample query recorded pre-retirement; gitops-service was retired per ADR-0019.

Cold path ≈ 300 ms (first embedder call), warm ≈ 50–90 ms per search.
Scores are cosine distance (lower = closer); ranking was semantically
sensible on all probes. At this latency the search call is negligible
inside an agent turn — no caching layer warranted.

**Write path:** all three write paths embed at insert time (code above).
Decisive check: a manual `embed-backfill` run on 2026-12-07 reported
`scanned=1 embedded=0 failed=0 skipped=1` — every eligible row already
carried its vector, i.e. write-time embedding is doing all the work and
backfill is a true no-op safety net. The one skip is the 123 KB transcript
(41 419 tokens > 32 768 model context), rejected by the embedder with a
typed `ContextWindowExceededError` and permanently skipped by design.

## Known gaps / follow-ups

- **Distillation/approval workflow** (ledger gap) is a separate, later
  slice by design (plan §GP-3 follow-up).
- Oversized transcripts (> model context) are unretrievable semantically;
  they remain in the table and fall to the bottom of keyword-order recall.
  A chunking pass is the natural fix if this ever matters in practice.
- Search is agent-hard-scoped; cross-agent/squad recall is not exposed.
