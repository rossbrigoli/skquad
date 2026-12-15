# skquad — Central LLM Gateway Design

> **Status:** Draft v1 · **Decision:** [ADR-0002](adr/0002-llm-gateway.md)
>
> The LLM gateway is the **single, model-agnostic endpoint** that **all agent
> LLM calls** flow through. It is intended to be the enforcement point for
> **metering, cost, BYOM routing, and agent permissions**. It is implemented
> with the **LiteLLM proxy**.
>
> The LiteLLM proxy, virtual-key provisioning, the metering callback path, and
> key lifecycle enforcement (update/revoke on permission change, drift
> reconciliation) are implemented. Full budget hardening remains follow-up
> work; see [`implementation-status.md`](implementation-status.md).

---

## 1. Why a Central Gateway

If every agent called LLM providers directly, we would:

- Duplicate **metering** logic in every agent.
- Scatter **credential** handling across agents.
- Make agent code **model-specific** (breaking BYOM).

A central gateway solves all three in one place: agents call **one endpoint**
with **one virtual key**, and the gateway handles routing, metering, cost, and
permissions.

---

## 2. Responsibilities

| Responsibility | Detail |
|----------------|--------|
| **Model-agnostic routing** | Agents request a *model*; the gateway routes to the correct upstream provider (OpenAI, Anthropic, Ollama, …). |
| **BYOM** | Routes to the right provider with the right credentials (from the registry / secrets). Users can bring their own provider + key. |
| **Metering** | Counts **input + output tokens** per call and attributes them to the **agent** and **squad**. |
| **Cost** | Computes **monetary cost** when the provider has **per-token pricing** configured. |
| **Permission enforcement** | An agent can only use **providers/models it is permitted** to use (checked against the agent's permission set). |
| **Virtual keys** | Issues a **virtual key per agent** so calls are attributable, rate-limitable, and budgetable. |
| **Rate limiting / budgets** | Per-agent (and per-squad) rate limits and optional spend budgets. |

---

## 3. Architecture

```mermaid
flowchart LR
    A1[Agent Pod 1] -->|virtual key| GW
    A2[Agent Pod 2] -->|virtual key| GW
    B1[Agent Pod 3] -->|virtual key| GW
    subgraph GW["LLM Gateway (LiteLLM proxy) — control plane"]
        R[Router] --> P[Permission check]
        P --> M[Metering + cost]
        M --> U[Upstream provider]
    end
    U --> O1[OpenAI]
    U --> O2[Anthropic]
    U --> O3[Ollama / self-hosted]
    M --> DB[("Postgres<br/>metering")]
    REG[Resource Registry<br/>providers + pricing] --> GW
```

- The gateway runs as a **highly-available Deployment** in the control plane
  (`skquad-system`).
- It is **stateless** — all state (metering, keys, budgets) lives in Postgres.
- It reads **provider definitions** (base URL, models, pricing) from the
  **resource registry** and **credentials** from secrets.
- **S-155:** provider API keys are pasted into Settings → LLM providers
  and stored by the control-plane as Kubernetes Secrets named
  `skquad-provider-key-<provider-id>` (label
  `app.kubernetes.io/managed-by: skquad-control-plane`). The registry
  keeps only the `k8s://` ref plus a display mask (last 5 chars); API
  responses never include the key. The control-plane Role grants
  `secrets` get/create/update/patch/delete in its own namespace. A
  startup migration wraps any pre-existing literal keys automatically.

---

## 4. Virtual Keys

- Each **agent** is issued a **virtual key** by the gateway (via the control
  plane) when the agent identity is created or rotated and the LiteLLM admin
  URL/master key are configured.
- The agent uses **only its virtual key** to call the gateway — it never holds
  upstream provider credentials.
- The virtual key encodes the **agent identity** (and squad), so every call is
  attributable for metering, permissions, and rate limiting.
- Keys can be **rotated** and **revoked** (e.g. when an agent is deleted or its
  permissions change).

Current implementation note: the control plane calls LiteLLM `/key/generate`
with the model names of the agent's bound AI models (primary and optional fallback, ADR-0010), writes
the returned raw key into the generated Kubernetes Secret, and stores the
Secret ref plus the returned key **token** (LiteLLM's hash of the key, never
the raw key) on the agent identity as `gateway_key_token` /
`gateway_key_status`. If LiteLLM admin settings are absent, local development
falls back to a generated opaque token.

### Key lifecycle enforcement (implemented)

- **Model binding change (`PATCH /agents/{id}` with `ai_model_id` /
  `fallback_ai_model_id`)**: the key is the agent's model allow-list
  (ADR-0010 D5), synced **before** the binding commits: `/key/update` with
  the new names, or `/key/delete` when no usable primary remains. A gateway
  failure aborts the change (502). Resource permissions
  (`PUT /agents/{id}/permissions`) no longer decide the allow-list and do
  not touch the key.
- **Model grant revoke, deprecation, delete (ADR-0010 D9)**: every agent
  bound to the model has the slot cleared and its key converged in the same
  request (`aimodel.cascade.*` audit entries).
- **Model rename (S-458)**: `PATCH /ai-models/{id}` with a new `model_name`
  re-publishes the bound agents' CRs in the rename's transaction (the CR
  carries the name the runtime asks for) and then rewrites their keys to
  the new name. The answer adds `key_convergence` (`affected_agents`,
  `key_actions`, `failures`); a failed key update does not undo the rename,
  is audited as `aimodel.cascade.rename` and logged, and the key reconcile
  below repairs it. Before S-458 the keys kept the old name until a
  reconcile or a credential rotation.
- **Re-grant after revocation**: a fresh key is provisioned against the
  existing identity and written to the agent's virtual-key Secret.
- **Agent/squad deletion**: active keys are revoked at the gateway before the
  rows are deleted, so no untracked key survives.
- **Provider deprecation**: all agents granted the deprecated provider are
  re-converged (update, or revoke if no active models remain).
- **Drift reconciliation**: `POST /api/v1/admin/gateway/keys/reconcile`
  (platform admin) re-converges every agent's key against current grants
  and is idempotent; use it after partial failures. The identity-record
  write after a commit failure is audited as
  `*.gateway_key_record_stale` for exactly this repair path.
- **Model-deployment registration (S-GWREG)**: `POST /api/v1/ai-models`
  now provisions the gateway deployment (`/model/new`) **before** writing
  the registry row — see §4a below. `POST /api/v1/admin/gateway/models/reconcile`
  (platform admin) repairs drift between ACTIVE `ai_models` rows and the
  gateway's deployment list.
- **Runtime behavior on revoked keys**: LiteLLM rejects calls with revoked
  keys (auth error), which fails the task — fail-closed by design.

---

## 4a. Model-deployment registration (S-GWREG)

Registering an AI Model in the Settings UI fully provisions the gateway;
LiteLLM stays invisible to users. The control plane owns the gateway's
`model_list` (persisted via `store_model_in_db=true`; the ConfigMap
`model_list` is intentionally empty).

**Create (`POST /api/v1/ai-models`)** — fail-loud ordering:

1. Validate pricing/fields, provider existence, duplicate name.
2. Resolve the provider's kind → LiteLLM model prefix (`openai`,
   `anthropic`, `gemini`, `ollama_chat`, `ollama`, `azure` — identity
   mapping; unknown kinds are rejected) and its live API key (S-155
   Secret store; never logged).
3. `POST /model/new` with
   `{"model_name": "<ai_models.model_name>", "litellm_params": {"model": "<prefix>/<model_name>", "api_base": "<provider.base_url>", "api_key": "<resolved key>"}}`.
   A gateway failure returns **502 `gateway_provision_failed`** and **no
   registry row is written** — a model that exists in the UI but has no
   gateway deployment (the old "dead model" failure mode) cannot happen.
4. Write the `ai_models` registry row, with the deployment id
   `/model/new` returned (`gateway_deployment_id`, S-437). If that
   fails, the just-created deployment is deleted again (compensate) and
   the gateway is reloaded.
5. Trigger a gateway rollout restart (§4b) so the router picks it up.

**Update (`PATCH /ai-models/{id}`)** — only when `provider_id` or
`model_name` changed (the routing identity):

- Same `model_name`, new provider/credentials → `/model/update` in place.
- Renamed → create the new deployment **first**, then delete the old one
  (no window without a deployment; no reliance on rename semantics).
  If the old deployment cannot be deleted, the new one is rolled back.
- Gateway failure → 502, the registry keeps its old working config.
- After a rename, the bound agents' keys and CRs follow (S-458, §4).
- The model's deployment is found by its stored id (see "Deployment id"
  below). A row without an id whose deployment cannot be told apart
  from another one of the same name is refused with 409
  `gateway_deployment_ambiguous` (a conflict with gateway state, not a
  gateway failure; before S-437's follow-up it was 502); the reconcile
  gives it a deployment of its own, then the PATCH works. The new
  deployment id is stored with the row.
- Display-only changes (display_name, pricing, context window) never
  touch the gateway, and neither does a PATCH of a deprecated model.

**Deprecate and delete (`POST /ai-models/{id}/deprecate`, `DELETE
/ai-models/{id}`, S-437)**: after the registry change, the model's own
deployment is deleted with `/model/delete` and the gateway reloads, so
the name no longer routes to it. Best effort: the registry change
stands either way. The deprecate response's cascade report says what
happened in `gateway_deployment` (`"removed"`, `"none"` or `"kept:
<reason>"`) and the Settings page mentions a kept deployment. Every run
is audited as `gateway.models.remove` with the model name, deployment
id and outcome. A deployment is kept when:

- the delete fails. A deprecated row then keeps its id, and the next
  reconcile removes the deployment and clears the id. After a failed
  delete of a row, the deployment is an orphan: the reconcile removes
  it as stale while an active model has the name, else lists it under
  `extras`.
- the deployment cannot be identified (a row from before S-437 that
  shares its name with other deployments). The reconcile removes it as
  stale once every active model of the name has a deployment of its
  own, else it stays under `extras`.

A deprecated row's id is cleared once its deployment is gone. A row
that is already deprecated and has no id never removes anything by
name (an ACTIVE row without one is resolved like in the reconcile
below), and a deprecated row never removes a deployment whose id an
active model stores.

**Deployment fingerprint (S-303, widened by S-430)**: every write of a
deployment stamps `ai_models.gateway_key_fingerprint` with a short
sha256 fingerprint of what it carries: the LiteLLM model (kind prefix +
name), the base URL and the API key (never the key itself). Comparing
it with the provider's current values shows a key rotation, a base URL
change or a kind change that has not reached the deployment. Before
S-430 it covered the key only, so after the upgrade the first model
reconcile rewrites every deployment once (one gateway restart), and
the first provider save that touches the key reports all of that
provider's models as updated. The reconcile also repairs any base URL
change made before S-430, which never reached the gateway.

**Deployment id (S-437)**: model names are unique per provider only,
so one name can have several deployments (two providers serving
`gpt-4o`, or a deployment that a deleted or deprecated model left
behind before S-437), and LiteLLM routes the name to all of them.
`/model/info` does not say which provider wrote a deployment (the key
is redacted and unknown `model_info` fields are dropped), so each
`ai_models` row stores the id of its own deployment in
`gateway_deployment_id` (migration 0083). Create, update, the provider
update and the reconcile find a model's deployment by that id only.
Rows from before S-437 have no id; for them the name is a fallback.
With no deployment of the name the model is missing. Exactly one
deployment of the name that no model claims (a deprecated row's kept
deployment counts as claimed) is adopted: it is rewritten with the
model's own settings and its id stored. The row's fingerprint does not
say whose that deployment is, so adoption always rewrites. Anything
else (several unclaimed deployments, another ACTIVE row without an id
of the same name, or the memory embedder's model name) is ambiguous.
An ambiguous model's deployments are never written, because a guess
could give one provider's key to another provider's deployment. The
provider update reports it as `ambiguous` (or `unchanged` when the
row's fingerprint matches, as nothing needs writing), and the model
PATCH refuses it. The reconcile resolves it: it registers a deployment
of the model's own and then removes the old ones as stale (except
under the embedder's name, see the reconcile below).

**Provider update (`PATCH /registry/ai-providers/{id}`, S-430)**: a
change to what the deployments carry (setting or clearing the API key,
the base URL or the kind) is pushed to the gateway right after the
provider is saved. Every ACTIVE model of the provider whose fingerprint
differs is rewritten with `/model/update` (its own deployment, by
stored id) and re-stamped, then the
gateway reloads once (§4b) if any deployment was written. A cleared
key is sent as an empty `api_key`, because `/model/update` merges `litellm_params` and an
absent field keeps the stored key. Best effort: the provider is
already saved, so a gateway failure does not fail the request. The
response carries `gateway_models`: `{"updated", "unchanged",
"missing", "failed": [{"model", "error"}], "ambiguous": [{"model",
"error"}], "error"}` (`error` when the model or deployment list could
not be read). It is absent when the gateway is not configured or
nothing gateway-relevant changed. The Settings page shows it after the
save, and every run is audited as `gateway.models.provider_sync`. A
failed rewrite leaves the old fingerprint, so the model reconcile below
repairs it. Renaming a provider never touches the gateway.

**Dev mode**: when the gateway is not configured (no
`SKQUAD_LITELLM_ADMIN_URL`/master key), provisioning is skipped with a
warning log — existing dev/test flows keep working, but such models are
not routable.

**Reconcile (`POST /api/v1/admin/gateway/models/reconcile`, platform
admin)**: compares every ACTIVE `ai_models` row against the gateway's
`/model/info`, finding each model's deployment by its stored id (see
"Deployment id" above). Missing models are registered (same shape as
create) and the new id is stored; a row whose stored id is gone from
the gateway is registered again, and so is a row without an id whose
deployment is ambiguous. A row without an id adopts its deployment
when that is unambiguous; the deployment is rewritten (`rekeyed`). A
registered model whose stored
deployment fingerprint (`ai_models.gateway_key_fingerprint`, see
above) differs from its provider's current key, base URL and kind is
rewritten in place and re-stamped (`rekeyed`).
Once every ACTIVE model of a name has its deployment, any other
deployment of that name is stale (left behind before S-437, or by a
failed delete) and is deleted (`removed`). While a model of the name
still has no deployment (its registration failed), nothing of that
name is deleted. A deployment a deprecated row still stores (its
delete failed) is also deleted, and the row's id cleared.
Deployments of a name no ACTIVE model has are reported as `extras`
**without being deleted**, including those that models deprecated or
deleted before S-437 left behind; remove them by hand if nothing
should route that name. The memory embedder's deployment
(`SKQUAD_MEMORY_EMBEDDING_MODEL`) has no `ai_models` row; a deployment
of its name is never adopted or removed, even when a model has the
same name, and every unclaimed deployment of that name is listed under
`extras` for an admin to check.
Returns `{"registered": [...], "already_present": [...], "rekeyed":
[...], "failed": [{"model", "error"}], "removed": [{"model_name",
"deployment_id"}], "extras": [{"model_name", "deployment_id"}]}` and
triggers exactly one rollout restart if anything was registered,
rekeyed or removed.
After the S-437 upgrade, the first reconcile gives every ACTIVE model
a deployment id (adopting and rewriting where that is unambiguous,
registering a new deployment where it is not). It removes the
deployments that deleted and deprecated models left behind under the
name of an ACTIVE model; those under other names are listed as
`extras`.
With more than one gateway replica, a create followed by a delete in
the same pass (a rename, or a reconcile that replaces ambiguous
deployments) can leave a replica that did not serve the create
without the model until its periodic config sync or the rollout
restart that follows (§4b); the rename path has always had this
window.
Audited as `gateway.models.reconcile`.

---

## 4b. Gateway rollout restart

The running litellm router does **not** pick up DB-persisted model
changes until the gateway pod restarts. The control plane now performs
this automatically after every successful model-deployment mutation:
a strategic-merge patch stamping the pod-template annotation
`skquad.io/gateway-reload: <timestamp>` on the gateway Deployment
(`SKQUAD_LLM_GATEWAY_DEPLOYMENT`, default `skquad-llm-gateway`, in the
control-plane namespace) — the same mechanism as `kubectl rollout
restart`. Required RBAC (`apps/deployments` get+patch) is part of the
api-server Role in the chart. Reload failures are logged loudly but do
not fail the originating request: the deployment is persisted and any
restart picks it up; re-running the model reconcile endpoint is the
repair path.

---

## 5. Metering & Cost

- For every completed call, the gateway records:
  - **agent id**, **squad id**, **model**, **provider**
  - **input tokens**, **output tokens**
  - **timestamp**
  - **cost** (if the provider has per-token pricing)
- **Cost calculation:** `cost = input_tokens × price_per_input_token +
  output_tokens × price_per_output_token` (prices from the provider's registry
  entry).
- Records are written to the **metering table** in Postgres (see
  [data-model.md](data-model.md)).
- The **web app** aggregates metering per agent and per squad (and shows cost
  where pricing is configured).
- Current implementation uses a LiteLLM custom callback
  (`skquad_litellm_callbacks.proxy_handler_instance`) loaded by the proxy. The
  runtime attaches agent, squad, and task metadata to every LiteLLM call; the
  callback posts successful usage to the control plane's internal
  `/api/v1/gateway/metering` endpoint. Gateway failures post an audit-only
  event. Callback delivery and audit writes are best-effort; the metering row
  is the durable success record.

```
POST /v1/chat/completions  (agent → gateway)
  → route to provider
  → on response: record {agent, squad, model, in_tokens, out_tokens, cost, ts}
  → return response to agent
```

---

## 6. BYOM Routing

- The registry holds **providers** (`kind`, `base_url`, `api_key_ref` secret)
  and **AI models** (`provider_id`, `model_name`, `display_name`,
  `context_window`, `pricing`) per ADR-0010; agents are bound to an AI model
  (plus optional fallback).
- The provider `id` is registry identity only. Agents send a concrete
  LiteLLM/gateway **model alias** such as `openai/gpt-4o-mini` or
  `ollama/llama3.2`.
- The gateway maps the requested model alias to its **provider** and routes the
  call to the provider's `base_url` using the provider's credentials.
- **Predefined providers** (admin-registered) power the fast onboarding path.
- **BYOM providers** (user-registered, with the user's key) are routed the same
  way — the agent just requests a model.

---

## 7. Permission Enforcement

- Before routing a call, the gateway checks the **agent's permission set**
  (from the control plane): is this agent permitted to use this **provider /
  model**?
- If not → **reject** the call (403) and log the attempt (audit).
- This means an agent can only spend on / use models its **squad owner** allowed.

---

## 8. API Surface (agent-facing)

The gateway exposes an **OpenAI-compatible** API (so LiteLLM and agent code stay
simple):

- `POST /v1/chat/completions`
- `POST /v1/completions`
- `GET /v1/models` (models the calling agent is permitted to use)

Control-plane management endpoints (for the API server, not agents):

- `POST /key/generate` (issue a virtual key for an agent)
- `POST /key/info`, `POST /key/update`, `POST /key/delete`
- `GET /global/spend`, `GET /spend` (metering queries)

Skquad uses `/key/generate` at identity create/rotate and on re-grant,
`/key/update` when a permission change alters the model allow-list, and
`/key/delete` on revocation, agent deletion, squad deletion, and full
provider deprecation. Spend budgets are not set on virtual keys; budget
enforcement is done by the control plane at turn admission (ADR-0017).

---

## 9. High Availability & Operations

- Run as a **Deployment** with ≥2 replicas; it is stateless.
- **Health checks** (`/health/liveliness`, `/health/readiness`).
- **Startup** (litellm 1.113, S-424): each pod checks the baked-in Prisma CLI,
  takes LiteLLM's migration lock in Postgres, runs `prisma migrate deploy`, then
  serves. That takes about 20 s, and every model change pays it once per pod
  through the §4b rollout restart. Two pods starting together queue on the lock;
  the second finds no pending migrations. Migrations only move forward. Rolling
  back from 1.113.2 to 1.103.2 on a migrated `litellm` schema was tested (S-424):
  the old image starts, reports no pending migrations, and keeps serving keys
  issued by the new one. Test the same way before rolling back across other
  versions.
- **Metrics** (Prometheus): requests, tokens, cost, latency, errors, per
  provider/model.
- **Alerts** on error rate, latency, and spend anomalies.
- **Backpressure / rate limiting** per virtual key to protect upstream providers.

---

## 10. Relationship to Other Components

- **Agent runtime** → calls the gateway (the only LLM path).
- **Resource registry** → provides provider definitions + pricing.
- **Identity & AuthZ** → provides the agent's permission set (for enforcement).
- **Postgres** → stores metering, keys, budgets.
- **Web app** → reads metering/cost for display.

---

## 11. Open Points

- **Caching** — semantic/exact caching of repeated calls to cut cost (later).
- **Fallbacks** — shipped (ADR-0010): each agent may bind a fallback AI model;
  the virtual key carries `router_settings.fallbacks`. Known gap: LiteLLM also
  falls back on 400-class errors (see the S-114 drill below).
- **Budgets** — shipped in the control plane, not the gateway: per-user
  monthly USD budgets and an optional platform-wide limit, enforced at turn
  admission (ADR-0017). LiteLLM virtual keys carry no budget;
  per-agent/per-squad caps are not implemented.
- **Streaming** — support streaming responses end-to-end (confirm in
  implementation).

## Fallback drill verification (2026-09-25, S-114)

A live drill was run against the production gateway to verify the ADR-0010
primary→fallback behaviour end-to-end. A throwaway squad + agent (owner =
break-glass) was bound to primary `primary-model` with a synthetic
`drill-fallback-model` (an in-cluster OpenAI-compatible stub) as fallback. The
virtual key was provisioned with `models=[primary, fallback]` and
`router_settings.fallbacks=[{primary:[fallback]}]`.

Results:

| Scenario | Primary state | Reply arrives? | `metering.model_used` | Verdict |
| --- | --- | --- | --- | --- |
| Failover | primary unreachable (dead endpoint) | yes | `drill-fallback-model` | PASS — fallback served + metered |
| 400-class | primary returns HTTP 400 | **yes** | `drill-fallback-model` | **fallback STILL fires** (see below) |
| Restore | primary back on real endpoint | yes | `primary-model` | PASS — primary used again |

**400-class caveat (confirms ADR-0010 L1).** The brief expected a 400 bad-request
to *not* trigger failover. It does. LiteLLM's generic `fallbacks` fire on every
exception class; `BadRequestErrorRetries=0` only suppresses the *retry* of the
primary, not the fallback attempt. This is the documented, accepted gap in
ADR-0010 L1 ("do not claim D7 is fully enforced"). A 400 from the primary is
therefore served once by the fallback. If a future LiteLLM release adds
per-class fallback exclusion, this can be tightened.

**Operational note — gateway model-list reload is automated (S-GWREG).**
`/model/new` and `/model/update` persist to the gateway DB but the running
router does **not** pick up the change until the gateway pod restarts. The
control plane now triggers that restart itself (see §4b) after every model
deployment change, so manual `kubectl rollout restart` is no longer required
for UI-registered models. Manual restart remains the fallback if the
control plane's reloader is unavailable (logged loudly in that case).
