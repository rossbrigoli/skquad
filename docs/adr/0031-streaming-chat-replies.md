# ADR-0031: Streaming Chat Replies to the Browser over SSE

- **Status:** Proposed. Reviewed by the reviewer 2026-12-16: approve with
  changes; the changes are applied below (marked "Review").
- **Date:** 2026-12-16
- **Deciders:** Ross, the reviewer, Claude Code
- **Card:** S-477.
- **Builds on:** [ADR-0001](0001-agent-runtime.md) (runtime + LiteLLM),
  [ADR-0002](0002-llm-gateway.md) (LiteLLM proxy gateway),
  [ADR-0004](0004-message-bus.md) (Postgres message bus), S-438 (the
  `skquad_agent_work` LISTEN/NOTIFY hub), S-175 (chat cancel), S-195
  (interim progress replies).
- **Code references** are to main at 0396fc80.

## Context

A chat turn today reaches the browser in one piece, after it has finished:

```
browser ──POST /agents/{id}/chat──▶ control plane ──NOTIFY skquad_agent_work──▶ runtime (long-poll)
runtime ──completion() per tool step, blocking──▶ LLM gateway (LiteLLM proxy) ──▶ model
runtime ──POST /agents/me/messages (type=reply)──▶ control plane (row in messages)
browser ──GET /agents/{id}/chat every 10 s──▶ control plane
```

- The runtime calls `litellm.completion(**kwargs)` without `stream`, once
  per tool step (`agent-runtime/skquad_runtime/runtime.py`,
  `_complete_with_tools`, ~line 2532). Nothing is visible until the
  final reply (or an S-195 interim reply) is posted.
- The agent page polls chat every 10 s
  (`web/src/app/squads/[id]/agents/[agentId]/page.tsx`, `useApi(... /chat, 10000)`),
  so a finished reply can sit unseen for up to 10 s.
- Measured on recent turns of one agent on the k3s test cluster (audit `llm.metering.ingest` rows): a
  no-tool turn of one model call took 36 s for 16,842 input / 161 output
  tokens; another took 29 s for 15,567 / 415. Multi-tool turns took 90-130 s.
  Most of the wait comes before the first output token (the self-hosted
  model reading a ~16k-token prompt, or a wake-up), and during tool steps
  the user sees nothing.

Ross wants the reply to appear token by token as the model writes it, the
way Claude Code's chat does, carried over a streaming HTTP transport (SSE
or Streamable HTTP).

Constraints that shape the design:

1. **Two api-server replicas** (`charts/skquad/values.yaml`,
   `replicas.apiServer: 2`). The runtime's writes and the browser's
   stream can land on different replicas, so a turn's live text cannot
   live in one process's memory alone.
2. **The web's `/proxy` route buffers** every response
   (`web/src/app/proxy/[...path]/route.ts`: `await upstream.arrayBuffer()`),
   so a stream would arrive in one piece.
3. **The path to the browser has proxies in it:** browser → Cloudflare
   edge (Access) → Cloudflare Tunnel → ingress → web pod (Next.js) →
   api-server. Each hop must pass an event stream without holding it back
   or cutting an idle connection.
4. **Small Postgres** (1 CPU / 512Mi). No per-token table writes.
5. **Chart/image skew:** the cluster takes the chart from main before the
   images, so the new behaviour must be off until switched on, and each
   side must work with the other side's old version.

## Decision

### D1. Transport to the browser: Server-Sent Events

`GET /api/v1/agents/{agentID}/chat/stream` answers `text/event-stream`.
SSE because the flow is one way (server → browser), it is plain HTTP
(passes Cloudflare, cookies and the existing proxy auth), and the browser's
`EventSource` reconnects on its own with `Last-Event-ID`. MCP's
"Streamable HTTP" is SSE on the response of a POST, which adds nothing
here; WebSockets add a second protocol through every hop for no gain.

One stream per open agent page, covering **every turn of that agent** (not
one per turn), so the page also sees turns it did not start (another tab,
a wake from a task, a routine).

Events (all `data:` JSON; `id:` = `<turn>:<seq>`). There is **no replay**:
the endpoint accepts `Last-Event-ID` on reconnect and ignores it; a page
that reconnects mid-turn gets a `snapshot` instead (Review).

| event | data | when |
|---|---|---|
| `snapshot` | `{turn, text, reasoning, step, tools[]}` | on connect, for a turn already in progress |
| `delta` | `{turn, seq, text?, reasoning?}` | new tokens (appended) |
| `tool` | `{turn, seq, step, name, state: "started"\|"finished", ok?}` | a tool call in the turn starts or ends |
| `done` | `{turn, message_id}` | the final reply row is stored |
| `ended` | `{turn, reason: "cancelled"\|"failed"}` | the turn stopped without a reply |
| `gap` | `{turn}` | this replica missed part of the turn (D3) |
| comment `: ping` | | every 15 s, keeps proxies from closing the connection |

Visibility is the chat history's rule (`listAgentChatMessages`,
`server.go` ~5862): squad owner and platform admins. Other users get 403.
Today a non-owner squad member sees only their own user messages in an
agent's chat, never an agent reply (`server.go` ~5881-5889); whether squad
members should read agent chat at all is a product decision for a
separate card, not part of this ADR (Review).

The server closes a stream after 15 minutes plus a random 0-3 minutes
(jitter, so many pages do not reconnect at once); `EventSource` reconnects
through a fresh proxy session, so an expired login cannot keep a stream
open.

**Connection limits (Review):** at most 256 concurrent streams per
api-server replica and 4 per agent per user. Past either limit the
endpoint answers 503 and the page falls back to polling (D5).

### D2. Runtime: stream from the model, publish in batches

- The chat loop calls `completion(..., stream=True,
  stream_options={"include_usage": True})` and iterates the chunks. At the
  end of each step it rebuilds the full response with
  `litellm.stream_chunk_builder(chunks, messages)` (litellm 1.113.2 is
  pinned). Tool calls are still executed only after the step completes.
- **That the rebuilt response equals the non-streamed one is an
  assumption until tested (Review).** Streamed tool-call reassembly
  (parallel calls, per-chunk `index`, `arguments` split across chunks) is
  where chunk builders break, and a silent mismatch corrupts tool
  execution. **PR 2 exit criterion:** a parity test runs the same prompt
  set with and without `stream=True` against **every provider the gateway
  routes** (Anthropic Messages, OpenAI, the self-hosted llama.cpp server)
  and compares `content`, `tool_calls` (count, names, parsed arguments,
  order), `usage` and `context_tokens`. A provider that fails parity keeps
  non-streamed calls (D6 `chatStreaming.disabledModels`).
- A per-turn **publisher** (background thread, best effort, like the
  S-183 thread sink) sends batches every ~150 ms or 400 characters:
  `POST /api/v1/agents/me/chat/stream`
  `{turn, events: [{seq, type: "delta", text, reasoning}, {seq, type: "tool", ...}]}`.
  **Every event has its own `seq`**, contiguous per turn, and no event
  carries more than 2,000 characters of text (longer deltas become several
  events), so no event is ever split later (D3). `turn` is the id of the
  user's chat message (the correlation id the final reply already
  carries). A failed publish is dropped and logged; it never fails or
  slows the turn.
- **Flush before reply (Review):** before posting the final reply (or an
  S-195 interim reply), the runtime flushes the turn's pending events,
  waiting at most 1 s, so `done` does not overtake the tail of the live
  text. If the flush times out, the reply is posted anyway (the stored
  message replaces the bubble).
- Reasoning (`delta.reasoning_content`, when the model sends it under the
  agent's thinking level) is published as `reasoning`, shown folded while
  the turn runs. **It is live only and not stored (Review):** the final
  reply stores only `thinking_ms` (how long the model reasoned), and after
  `done` the fold becomes a one-line "Thought for 12 s". Reasoning is
  unredacted model text, the same posture as replies (D7).
- **Cancel gets faster:** the S-175 cancel check also runs every ~1 s
  while chunks arrive. On cancel the runtime **explicitly closes** the
  stream's underlying HTTP response (breaking out of the iterator alone
  leaves the upstream generating and spending tokens) (Review).
- If a provider refuses `stream=True`, the runtime falls back to the
  non-streamed call for that turn (the reply still arrives as today).
- Tasks are out of scope (their threads keep the S-183 working-turn posts);
  the same publisher can serve them later.
- Off unless `SKQUAD_CHAT_STREAMING=1` (chart value, D6).

### D3. Control plane: fan out with NOTIFY, keep live turns in memory

- `POST /api/v1/agents/me/chat/stream` (agent token; body cap 64 KiB;
  ≤ 20 requests/s per agent, excess answered 429 and dropped by the
  runtime) validates and issues `NOTIFY skquad_chat_stream, '<json>'`. No
  table write.
- **The turn must be live (Review):** `turn` must name a user chat message
  addressed to the calling agent that is still unanswered (the same rule
  S-175 cancel uses: not acked, cancelled or dead). Anything else is 409 and
  dropped, so a buggy agent cannot paint over an older turn or another
  agent's. The check is cached per replica for 5 s per turn.
- **No fragments (Review):** events are packed whole into NOTIFY payloads
  of at most 4 KiB; an event is never split across payloads (the runtime's
  2,000-character cap per event keeps every event well under that). Since
  every event has its own `seq`, a lost payload is always a visible gap.
- **Ordering guarantee this design relies on (Review):** Postgres delivers
  a NOTIFY at commit, and on one listener connection in commit order. So
  `done` can never announce a reply row that is not yet visible, and
  events reach each hub in the order they were published, without extra
  machinery.
- Each replica runs a **chat stream hub** modelled on `agentWorkHub`
  (`control-plane/internal/storage/agent_work_hub.go`): its own LISTEN
  connection outside the pool, reconnect with backoff, fan-out to the
  in-process SSE subscribers of that agent.
- Each hub keeps the **text so far of live turns** it has seen (all
  replicas receive every NOTIFY), so a page that connects mid-turn gets a
  `snapshot`. A turn is dropped from memory on `done`/`ended`, or 2 minutes
  after its last event. Memory bound: 256 KiB per turn, 64 live turns per
  replica; past that the turn stops streaming and the page waits for the
  final reply.
- **Gaps:** `seq` is contiguous per turn (one per event). If a replica's LISTEN was down
  and it sees a jump, it sends `gap` for that turn and stops streaming it;
  the page shows "…" and waits for `done`. (A reconnect is rare; correctness
  never depends on the stream, only on the stored final reply.)
- When the runtime stores the final reply (`POST /agents/me/messages`,
  `type=reply`, with a correlation id), the control plane NOTIFYs `done`
  with the message id, so the page fetches it at once instead of waiting
  for the next poll. Cancel and failed-turn closures emit `ended`.

### D4. The web app's `/proxy` route: pass event streams straight through

This is not a new proxy. LiteLLM already streams from the model to the
agent pod; the browser cannot reach the gateway or the pod, so the tokens
travel agent → control plane → browser, and the browser reaches the
control plane only through the web app's existing `/proxy` route, which
adds the login token. That route waits for the whole response today.

In `web/src/app/proxy/[...path]/route.ts`, when the upstream answers
`text/event-stream`, return `new Response(upstream.body, …)` with
`Content-Type: text/event-stream` and `Cache-Control: no-cache, no-transform`,
and pass the browser request's `AbortSignal`
to the upstream `fetch` so a closed tab closes the api-server stream. Every
other response keeps today's byte-exact buffered path. Session handling is
unchanged (the stream is authorised once, at connect).

### D5. Chat page: a live bubble

- The agent page opens one `EventSource` on `/proxy/agents/{id}/chat/stream`
  while it is visible, and closes it when hidden.
- A live turn renders as an agent bubble that grows with `delta` (same
  markdown renderer, status-marker stripping as in S-474), a folded
  "Thinking" section for `reasoning`, and a line per tool call
  ("Searching the web…", ✓/✗).
- On `done` the page refreshes the chat and the stored message replaces
  the live bubble. On `gap`, `ended` or a lost stream it falls back to
  today's polling.
- **Safety nets against a silent stall (Review):** a proxy can hold a
  stream open with nothing flowing; no error fires and `EventSource` never
  reconnects. So (a) a **watchdog**: no event and no ping for 45 s → the
  page closes the stream and opens a new one; and (b) while a stream is
  healthy the chat poll continues at **30 s** instead of 10 s (back to
  10 s whenever there is no stream).
- If the stream endpoint answers 404 (older control plane) or the flag is
  off, the page behaves exactly as today.

### D6. Rollout and switches

- Chart: `chatStreaming.enabled` (default **false**) sets
  `SKQUAD_CHAT_STREAMING` on agent pods and the api-server. With it off the
  runtime does not stream, the control plane answers the stream endpoint
  with 404, and the web never opens a stream.
- Order: control plane + web first (endpoints exist, flag off), then the
  runtime image, then flip the flag on the k3s test cluster (cluster operator).
- `chatStreaming.disabledModels` (list of model names, empty by default):
  models whose provider failed the D2 parity or D7 usage check keep
  non-streamed calls.
- PR 1 lands the stream endpoint with pings only (D1, D4, no runtime
  change). It verifies the whole path on the k3s test cluster before
  anything else is built: browser → Cloudflare Access → Cloudflare Tunnel
  → **Traefik** (the k3s ingress; it does not buffer by default, so the
  check is that it really does not) → Next.js `/proxy` → api-server.
  Checks: events arrive one by one; an idle stream survives past 100 s
  with pings; closing the tab ends the api-server stream (abort
  propagation); an Access session that expires mid-stream leaves the page
  able to recover (the stream ends and the reconnect either succeeds or
  falls back to polling).
- D6 results (k3s test cluster, 0.2.649, 2026-12-16): events arrived one
  by one (pings at 15 s, 30 s, 45 s, …); an idle stream was still open at
  130 s; the page held its stream and polled the chat every 30 s; a
  sign-in page instead of the stream left the page polling every 10 s
  with no errors. Closing a stream does end it on the api-server, but not
  at once: the disconnect does not travel back through the tunnel, so the
  api-server notices only when its next ping write fails (released after
  about 15 s; immediate without the tunnel). A stale stream holds its
  per-agent slot until then, so the page waits only 30 s (the server's
  Retry-After) after a first refusal and 5 minutes after later ones.

### D7. Metering, audit and limits

- The gateway's metering callback (`llm-gateway/skquad_litellm_callbacks.py`,
  `async_log_success_event`) runs once per call on the assembled stream, so
  `llm.metering.ingest` keeps one row per model call.
- **Usage on streamed calls is a hard check before PR 2 (Review):** each
  provider, including the self-hosted llama.cpp server, must return usage
  under `include_usage`. Estimated usage is not accepted for metering: a
  provider that does not return it keeps non-streamed calls
  (`chatStreaming.disabledModels`).
- Stream publishes are not audited (they are copies of text that is stored
  and audited as the final reply). `message.send` for the final reply stays.
- The streamed text is the same text the final reply stores; nothing is
  redacted from replies today, so the stream bypasses no filter. If reply
  redaction is ever added, it must also run in the publisher.

## Consequences

- The reply, the model's thinking and each tool step appear as they
  happen; the stored final message is unchanged, so history, audit,
  memory and tasks are unaffected.
- **Not faster to the first word.** Time before the first token (prompt
  reading on the model server, waking) is unchanged; on the measured turns
  that is most of the wait. Prompt/prefix caching on the model server and
  a smaller prompt are separate work.
- The `done` event removes the up-to-10 s poll delay for the final reply.
- New moving parts: one LISTEN connection per replica (as S-438), one SSE
  connection per open agent page through Next.js, a background publisher
  thread per streamed turn. Postgres load is NOTIFYs only (a few per
  second per live turn).
- The stream is best effort by design: any failure falls back to the
  current behaviour.

## Alternatives considered

1. **Faster polling of a "live text" endpoint** (no streaming): simpler and
   proxy-proof, but not token streaming; rejected by Ross.
2. **WebSockets:** two-way not needed; harder through Cloudflare Access and
   the Next.js proxy; no gain over SSE.
3. **Partial text in a Postgres table** (UNLOGGED, upsert per batch, read
   by each replica): survives LISTEN gaps, but writes several times a
   second per turn on the small Postgres, and still needs NOTIFY to avoid
   polling. NOTIFY + memory is lighter; snapshot-on-connect covers the
   common gap (a page that connects late) and the stored final reply
   covers the rest. If that ever proves insufficient, the next step is a
   hub-to-hub snapshot request, not a table (Review).
4. **One long streamed POST from the runtime** (chunked NDJSON, "Streamable
   HTTP" upstream): fewer requests, but harder in the runtime's stdlib HTTP
   client and on retries; batches of ~150 ms are enough.
5. **Stream on the send itself** (the POST of the chat message answers
   with an event stream for that reply, the Streamable HTTP pattern):
   no separate connection per page. Rejected (Review): it holds the
   message-bearing POST open for the whole turn (90-130 s on measured
   multi-tool turns); any hop that cuts it leaves the browser unable to
   tell whether the message was accepted, so it needs an idempotency key
   to retry safely. Separating submit (fast POST) from observe (GET SSE)
   makes retries safe by construction. It also does not remove the NOTIFY
   hub (the runtime still publishes to whichever replica). And a reload
   mid-reply, or a reply the page did not start, never streams.
6. **Sticky routing** of runtime and browser to one replica: depends on
   ingress features and breaks on a pod restart; NOTIFY already works
   across replicas.
7. **Browser talks to the gateway directly:** exposes the model path and
   keys; no.

## Delivery plan

| PR | Scope |
|---|---|
| 1 | CP stream endpoint with pings + chart flag; web proxy passthrough (D4); live check of the Cloudflare path on the k3s test cluster |
| 2 | Runtime streaming + publisher + flush-before-reply + faster cancel (D2); CP publish endpoint, live-turn check, NOTIFY hub, snapshots, `done`/`ended` (D3). Exit: provider parity test (D2) and usage check (D7) pass, or the provider is listed in `disabledModels` |
| 3 | Web live bubble, thinking fold, tool lines, watchdog, 30 s safety poll, fallbacks (D5) |
| 4 | Flip the flag on the k3s test cluster (cluster operator), live checks, docs |

## Resolved questions

1. **Non-owner squad members and the live reply:** unchanged (D1). They
   see no agent replies in history today; changing that is a separate
   product card.
2. **Showing reasoning:** folded while live; not stored; after `done` a
   one-line "Thought for N s" from `thinking_ms` (D2).
3. **Task threads:** chat only; the same publisher can serve tasks later.
