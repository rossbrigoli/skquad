# skquad LLM Gateway

The central, model-agnostic LLM gateway: a LiteLLM proxy with skquad
callbacks, written in Python. Every agent LLM call goes through it. It
authenticates each agent's virtual key, enforces the agent's model allow-list
and retry policy, meters tokens and cost, and routes bring-your-own-model
calls.

- Design: [`docs/llm-gateway.md`](../docs/llm-gateway.md)
- Decisions: [ADR-0002](../docs/adr/0002-llm-gateway.md) (the gateway) and [ADR-0010](../docs/adr/0010-ai-model-binding.md) (model binding, fallback and retry policy)

## How it works

**Models.** The proxy runs with `store_model_in_db: true`. When an admin adds
a provider model, the control plane registers it at runtime through
`/model/new`. A static `model_list` in the Helm values or in `config.yaml` is
optional. Provider credentials come from env vars or mounted Kubernetes
Secrets that `model_list` entries reference.

**Virtual keys.** LiteLLM checks every call against a virtual key
(`LITELLM_MASTER_KEY` signs the admin calls). The control plane manages each
key:

- It creates an agent's key with `/key/generate`. The key's allow-list holds
  the agent's bound models (primary plus optional fallback), and its
  `router_settings` hold the retry and fallback policy.
- It keeps the key in step with the agent's model binding. When the binding
  changes, a provider is deprecated or an admin runs reconcile, it updates the
  key with `/key/update`, or revokes or provisions it.
- It writes the raw key only to the agent's Secret. Postgres stores a
  reference to the Secret, never the key itself.

**Retry policy.** `config.yaml` sets gateway-wide defaults that match the
per-key policy. Bad requests and upstream auth errors are never retried.
Rate limits and timeouts are retried before falling back.

**Callbacks.** The proxy loads `skquad_litellm_callbacks.proxy_handler_instance`,
which does four things:

- **Metering.** Successful calls post token and cost usage to the control
  plane's internal `/api/v1/gateway/metering` endpoint. Failed calls post an
  audit-only event. Each event carries the agent, squad and task metadata
  that the runtime supplies. The callback authenticates with
  `SKQUAD_GATEWAY_CALLBACK_TOKEN`.
- **Vision gate.** It strips image parts from requests to models whose
  `supports_vision` is false (`vision_gate.py`).
- **Readable errors.** It replaces the client-facing error with a classified,
  OpenAI-compatible error that the UI can show, with secrets redacted. If
  shaping the error fails, LiteLLM's own error goes through unchanged.
- **Upstream auth failures** (401 or 403) raise an alert on the metering
  event.

**Persistence.** `DATABASE_URL` points LiteLLM at Postgres for virtual keys
and spend state. With the bundled database, the chart uses a separate
`litellm` schema.

## Image

- **Python 3.13.** Python 3.14 is avoided because importing the generated
  Prisma client for this LiteLLM version takes about 55 s on 3.14, against
  about 4 s on 3.13. That import happens three times per start, and the pod
  idles at 1.3 GB. Dependabot skips 3.14 for this image.
- **Prisma.** The build installs `prisma`, generates LiteLLM's Prisma client
  and fetches the query engine into the non-root user's cache.
- **Node toolchain.** The build also bakes in the Node toolchain that the
  Prisma CLI needs (`PRISMA_NODEENV_CACHE_DIR`). npm is removed from it after
  the CLI is installed, because nothing uses it at runtime.
- **Startup.** LiteLLM checks the toolchain, runs `prisma migrate deploy`
  under a database lock, then serves on port 4000. The pod needs no internet
  access to start and starts in about 20 s. CI checks that the Prisma CLI runs
  with no network.
- **Migration state.** `LITELLM_MIGRATION_DIR` holds LiteLLM's writable
  migration state.

## Configuration

| Variable | Meaning |
| --- | --- |
| `LITELLM_MASTER_KEY` | Admin key for the proxy; the control plane uses it to manage models and keys. |
| `DATABASE_URL` | Postgres for keys, models and spend. |
| `SKQUAD_CONTROL_PLANE_URL` | Where the callback posts metering events. |
| `SKQUAD_GATEWAY_CALLBACK_TOKEN` | Bearer token for those posts. |
| `LITELLM_MIGRATION_DIR` | Writable directory for migration state. |

## Layout

```
llm-gateway/
├── config.yaml                  # LiteLLM proxy config (the chart injects its own copy)
├── skquad_litellm_callbacks.py  # metering, failure shaping, vision gate hook
├── vision_gate.py               # image-part gate for non-vision models
├── tests/
├── Dockerfile
└── pyproject.toml
```

## Test and build

```sh
cd llm-gateway
pip install -e .
python -m unittest discover -s tests -t tests
docker build -t skquad-llm-gateway llm-gateway   # run from the repo root
```
