# skquad LLM Gateway

The central, model-agnostic LLM gateway (LiteLLM proxy, Python). All agent LLM
calls flow through it. It meters tokens, computes cost, enforces agent
permissions, and routes BYOM calls.

- Design: [`docs/llm-gateway.md`](../docs/llm-gateway.md)
- Decision: [`docs/adr/0002-llm-gateway.md`](../docs/adr/0002-llm-gateway.md)

## Layout
```
llm-gateway/
├── config.yaml                  # LiteLLM proxy bootstrap config
├── skquad_litellm_callbacks.py  # metering/failure callback + vision gate hook
├── vision_gate.py               # S-200 image-part gate
├── tests/
├── Dockerfile
└── pyproject.toml
```

## Current Implementation

- Runs the LiteLLM proxy with `store_model_in_db: true`. The control plane
  registers provider models at runtime through `/model/new` when an admin adds
  them; a static `model_list` in Helm values or this bootstrap config is
  optional.
- Strips image content parts sent to models whose `supports_vision` is false
  (`vision_gate.py`, S-200).
- Enforces LiteLLM virtual-key authentication through `LITELLM_MASTER_KEY`.
- Uses `DATABASE_URL` so LiteLLM can persist generated virtual keys and spend
  state. The Helm chart targets a separate `litellm` Postgres schema when it
  uses the bundled database.
- Includes `prisma` explicitly, generates LiteLLM's Prisma client during the
  image build, and fetches the Prisma query engine into the non-root runtime
  user's cache because persistent virtual-key state requires Prisma binaries at
  proxy startup.
- Bakes the Node runtime the Prisma CLI needs into the image
  (`PRISMA_NODEENV_CACHE_DIR`, S-424). At startup LiteLLM checks the toolchain,
  runs `prisma migrate deploy` under a database lock, then serves. With the
  toolchain baked in, startup needs no internet access and takes about 20 s;
  without it every pod start downloaded Node again (about 60 s). CI checks the
  CLI runs with no network. npm is removed from that toolchain once the CLI is
  installed (S-441): nothing uses it at runtime, and its bundled packages were
  most of the image scan's findings.
- Runs on Python 3.13, not 3.14 (S-424). On 3.14, importing the generated
  Prisma client for litellm 1.113 takes about 55 s instead of 4 s, three times
  per start (proxy, toolchain check, migrate), and the pod idles at 1.3 GB.
  Dependabot skips 3.14 for this image.
- Uses `LITELLM_MIGRATION_DIR` for writable LiteLLM migration/baseline state at
  runtime.
- Keeps provider credentials externalizable via environment variables or
  mounted Kubernetes Secrets referenced from `model_list` entries.

The Skquad control plane provisions agent virtual keys by calling LiteLLM
`/key/generate` with the agent's bound models (primary plus optional fallback,
ADR-0010) as the allow-list and the ADR-0010 D7 retry/fallback policy as
per-key `router_settings`. The raw virtual key is written only to the generated
agent Secret; Postgres stores the Secret ref, not the key value.

The proxy loads `skquad_litellm_callbacks.proxy_handler_instance` as a LiteLLM
custom callback. Successful calls post token/cost usage to the control plane's
internal `/api/v1/gateway/metering` endpoint; failed calls post an audit-only
event. The callback includes agent, squad, and task metadata supplied by the
runtime and authenticates with `SKQUAD_GATEWAY_CALLBACK_TOKEN`.

The control plane keeps each virtual key in step with the agent's model
binding (ADR-0010 D5). When the binding changes, a provider is deprecated or an
admin runs reconcile, it rewrites the key's model allow-list and router
settings with `/key/update`, or revokes or provisions the key.
