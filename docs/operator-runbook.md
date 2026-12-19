# Operator Runbook: Install and Operations

This runbook covers the current Skquad Kubernetes install and day-two
operations. It describes implemented behavior only; production hardening items
that are still roadmap work are called out as boundaries.

## Scope

The Helm chart installs the control plane in one namespace, normally
`skquad-system`:

- API server
- web app
- LiteLLM gateway
- operator
- optional PostgreSQL
- `squads.skquad.io` and `agents.skquad.io` CRDs

The control plane API owns domain state in PostgreSQL. It writes Squad and
Agent custom-resource intents through a durable Kubernetes outbox. The operator
then reconciles those CRs into per-squad namespaces, base resources, and agent
Deployments.

## Prerequisites

- Kubernetes cluster access.
- Helm 3.
- Container registry access to the configured Skquad images.
- For non-development installs: pre-created Secrets for PostgreSQL, LiteLLM
  master key, OIDC configuration, and provider API keys.

For the lab cluster:

```bash
export KUBECONFIG=/path/to/your/kubeconfig
```

## Install

Development install with chart-managed PostgreSQL and development auth:

```bash
# One-time: the CP->gateway internal token and the auth mode. The chart
# requires both (the render fails without them); keep this file and reuse
# it on upgrades. dev = no login, every caller is a platform admin; it
# needs the acknowledgement, and serves loopback callers only (reach it
# with kubectl port-forward; see docs/installation.md §3).
cat > skquad-local-values.yaml <<EOF
toolGateway:
  internalToken: "$(openssl rand -hex 32)"
apiServer:
  authMode: dev
  devAuth:
    acknowledgeInsecure: true
EOF

helm upgrade --install skquad charts/skquad \
  --namespace skquad-system \
  --create-namespace \
  -f skquad-local-values.yaml
```

Verify control-plane workloads:

```bash
kubectl --namespace skquad-system get pods
kubectl --namespace skquad-system rollout status deployment/skquad-api-server
kubectl --namespace skquad-system rollout status deployment/skquad-operator
kubectl --namespace skquad-system rollout status deployment/skquad-llm-gateway
kubectl --namespace skquad-system rollout status deployment/skquad-web
```

Port-forward the API:

```bash
kubectl --namespace skquad-system port-forward service/skquad-api-server 8080:80
curl --fail http://127.0.0.1:8080/healthz
```

This install is suitable for development only. It enables dev auth for every
caller, creates a development PostgreSQL password, creates a development
LiteLLM master key, and leaves ingress disabled. `apiServer.authMode` has no
default: an upgrade of an install that relied on the old `dev` default
fails with `apiServer.authMode is required` until the mode is set. See
[Authentication mode](../charts/skquad/README.md#authentication-mode).

## Production-Oriented Values

Use external Secrets instead of chart-managed credentials:

```yaml
postgres:
  enabled: false
  existingSecret: skquad-postgres
  secretKeys:
    databaseUrl: database-url

apiServer:
  authMode: oidc
  databaseUrlSecret:
    name: skquad-postgres
    key: database-url
  oidc:
    issuer: https://issuer.example.com
    audience: skquad
    # IdP groups mapped to platform_admin (SKQUAD_OIDC_ADMIN_GROUPS).
    # Bootstrap-only: the group grants admin at the user's FIRST login.
    # Later role changes are app-managed (Access tab /
    # PATCH /api/v1/users/:id/role) — group membership changes do not
    # re-promote or demote existing users.
    adminGroups:
      - my-org:platform

llmGateway:
  masterKeySecret:
    name: skquad-litellm-master
    key: master-key
  databaseUrlSecret:
    name: skquad-litellm-db
    key: database-url
  extraEnv:
    - name: LOCAL_LLM_API_KEY
      valueFrom:
        secretKeyRef:
          name: local-llm-api-key
          key: api-key
```

Configure model aliases in `llmGateway.config` and grant providers/resources
through the Skquad API or web admin workflows. Do not put raw provider API keys
in ConfigMaps.

## Break-glass Admin Access

An OIDC-independent `platform_admin` login for recovery when the IdP or group
bindings cannot be trusted (see
[identity-security.md §2.1](identity-security.md)). Disabled by default.

```yaml
breakGlass:
  enabled: true            # ConfigMap toggle — flip without re-sealing anything
  username: breakglass
  tokenTTL: 60m
  maxAttempts: 5
  window: 15m
  allowedCIDRs:           # required when enabled; no chart default
    - 192.168.1.0/24     # your admin LAN
    - 100.64.0.0/10      # Tailscale CGNAT
  secretName: skquad-breakglass   # SealedSecret: password-hash + jwt-key
```

Operating rules:

- **Never use the public hostname.** Requests carrying Cloudflare signals
  (`CF-Ray`/`CF-Connecting-IP`) are refused with 403 regardless of source IP.
  Use the internal address (e.g. `http://skquad.example.internal`) or a VPN IP.
- Generate the credential material locally:

  ```bash
  go run ./control-plane/cmd/breakglass-hash   # emits argon2id PHC hash + JWT key
  ```

  Put the hash and key in the SealedSecret (`password-hash`, `jwt-key`); never
  in git. The SealedSecret is `optional: true` so a disabled deploy never
  blocks on it.
- **Changing the SealedSecret does not roll the pod** (the chart renders no
  template fragment for it under GitOps, so the checksum annotation is
  constant). After re-sealing, restart explicitly:

  ```bash
  kubectl --namespace skquad-system rollout restart deployment/skquad-api-server
  ```
- Enabled-but-misconfigured fails fast: the API server panics at startup with
  `break-glass is enabled but misconfigured: ...` until the Secret unseals.
  This is intended — no half-configured admin door.
- Login endpoints: `POST /api/v1/auth/breakglass/login`, status via
  `GET /api/v1/auth/breakglass/status`. Guard order: disabled → 404 ·
  via Cloudflare → 403 · non-allowlisted source → 403 · rate-limited → 429 ·
  bad credentials → 401.
- The break-glass user is a normal `platform_admin` row
  (`oidc_issuer='local'`, `oidc_subject='breakglass'`). Disable the feature
  via the ConfigMap when the crisis is over.

## Web Session Key

The web app seals its session cookie (ID token and refresh token) as a JWE
with a key from `SKQUAD_SESSION_KEYS`. Without a key it issues no session:
OIDC sign-in and web break-glass sign-in answer 503, and every existing
cookie counts as signed out. The env var is mounted `optional: true`, so a
missing key never blocks the pod from starting.

The value is a comma-separated list of `kid:key` entries. The key is 32
random bytes in unpadded base64url; the kid is 1–32 of `A-Z a-z 0-9 . _ -`.
The first entry seals new cookies; every entry opens them. A malformed list
counts as no key at all (fail closed). Generate one entry with:

```bash
printf 'k1:%s' "$(head -c32 /dev/urandom | basenc --base64url | tr -d '=')"
```

Where the chart reads it: the key `web.session.keysKey` (default
`session-keys`) in the Secret `web.session.secretName`, or, when that is
empty and `web.oidc.enabled` is true, in the OIDC Secret
`web.oidc.secretName` (default `skquad-web-oidc`). With OIDC off and no
`web.session.secretName`, there is no key, so web break-glass sign-in stays
unavailable.

**First deploy (order matters).** Add the `session-keys` entry to the Secret
*before* a web image that seals session cookies rolls out. Under GitOps the chart change
can land before the image (the env ref is optional, so the old image ignores
it), but the new image without the key means nobody can sign in. Every
user signs in once after the new image starts, because cookies from older
versions are not sealed and are refused.

**Changing the Secret does not roll the web pod.** Restart it after an edit:

```bash
kubectl --namespace skquad-system rollout restart deployment/skquad-web
```

**Rotation.**

1. Generate a new entry and put it *first*: `k2:<new>,k1:<old>`. Restart
   the web. New and refreshed cookies are sealed with `k2`; `k1` cookies
   still open.
2. Wait at least 8 hours (the cookie lifetime). A `k1` cookie that is still
   in use is re-sealed with `k2` on its next refresh through `/proxy`.
3. Remove the old entry: `k2:<new>`. Restart the web. Any cookie still
   sealed with `k1` now counts as signed out.

**Compromised key.** Replace the whole list with a new single entry and
restart. Every session ends at once and users sign in again. Also rotate
the IdP client secret if the Secret itself leaked.

## Upgrade

Render and lint before upgrading:

```bash
helm lint charts/skquad -f values-prod.yaml
helm template skquad charts/skquad --namespace skquad-system --include-crds -f values-prod.yaml >/tmp/skquad-render.yaml
```

For lab GitOps, update the Skquad Application values in the k3s GitOps repo and
let ArgoCD apply the change. For a direct Helm environment:

```bash
helm upgrade skquad charts/skquad \
  --namespace skquad-system \
  -f values-prod.yaml
```

Watch rollout:

```bash
kubectl --namespace skquad-system rollout status deployment/skquad-api-server
kubectl --namespace skquad-system rollout status deployment/skquad-operator
kubectl --namespace skquad-system rollout status deployment/skquad-llm-gateway
kubectl --namespace skquad-system rollout status deployment/skquad-web
```

The chart currently installs CRDs from `charts/skquad/crds`. Review CRD changes
before upgrade; Helm does not remove CRDs on uninstall and CRD downgrade is not
automatic.

## Namespace Model

- `skquad-system` holds the control plane and all Squad/Agent CRs.
- Each Squad CR names one managed data-plane namespace.
- The operator creates each squad namespace, `skquad-agent` ServiceAccount,
  starter ResourceQuota, default-deny NetworkPolicy, DNS egress policy,
  platform egress policy, and a namespace-local Secret writer RoleBinding for
  the control-plane API server.
- Agent Deployments run in the squad namespace, not in `skquad-system`.

List managed CRs:

```bash
kubectl --namespace skquad-system get squads.skquad.io
kubectl --namespace skquad-system get agents.skquad.io
```

Inspect generated data-plane resources:

```bash
kubectl get ns --selector skquad.io/managed-by=skquad
kubectl --namespace squad-<id> get sa,deploy,netpol,resourcequota,role,rolebinding
```

## Generated Secrets

Agent identity create/rotate writes two Kubernetes Secrets into the squad
namespace:

- runtime credential Secret mounted at `/var/run/skquad/credentials/agent`;
- LiteLLM virtual-key Secret mounted at
  `/var/run/skquad/credentials/llm-gateway`.

The raw credential and virtual key are not stored in PostgreSQL. The control
plane stores the runtime credential verifier hash and the Kubernetes Secret
refs. Secret writes still happen synchronously during identity create/rotate
because the outbox intentionally does not persist raw token material.

The API server no longer receives cluster-wide Secret writer RBAC from the
chart. Instead, each reconciled squad namespace gets a local
`skquad-api-agent-secret-writer` Role and RoleBinding that grants the chart's
API server ServiceAccount only the Secret verbs needed for generated runtime
credential and virtual-key Secrets in that namespace.

Check Secret refs on an Agent CR:

```bash
kubectl --namespace skquad-system get agent <agent-cr-name> -o jsonpath='{.spec.credentialSecret}{"\n"}{.spec.virtualKeySecret}{"\n"}'
```

Check the mounted runtime pod contract without printing secret values:

```bash
kubectl --namespace squad-<id> get deploy <agent-cr-name> \
  -o jsonpath='{.spec.template.spec.volumes[*].secret.secretName}{"\n"}{.spec.template.spec.containers[0].volumeMounts[*].mountPath}{"\n"}'
```

## Database Migrations

When `SKQUAD_DATABASE_URL` is set, each API server replica runs embedded
Postgres migrations during startup. Migration execution is serialized with a
Postgres advisory lock, then each applied SQL file is recorded in
`schema_migrations` with its filename and SHA-256 checksum.

Operational boundaries:

- do not edit an already-applied migration file; add the next numbered file;
- a checksum mismatch means the embedded migration history changed after being
  applied and startup should fail until the history is corrected;
- rollback is a database restore or forward-fix migration, not an automatic down
  migration.

## Database Growth: Kubernetes Outbox

The API server writes every squad and agent change to `kubernetes_outbox`
before it applies it to the cluster. Applied rows are history only. The
API server deletes the ones it no longer reads:

- `SKQUAD_OUTBOX_RETENTION_HOURS` (default `24`): applied upserts older
  than this are pruned, except the newest one per squad or agent.
- `SKQUAD_OUTBOX_SWEEP_INTERVAL_SECONDS` (default `900`): how often the
  sweep runs. One sweep deletes at most 50,000 rows, in batches of 1,000.
- Pending and failed rows and every `delete_*` row are never pruned.

Older versions kept every row, and each agent heartbeat added one, so an
install upgraded from one can hold millions of rows. Check with:

```sql
SELECT pg_size_pretty(pg_total_relation_size('kubernetes_outbox')), count(*)
FROM kubernetes_outbox;
```

The sweep stops further growth, but deleted rows only free space inside
the table; the files on disk do not shrink. To give a large table's space
back at once, note the rows that matter and truncate. `TRUNCATE` writes
almost no WAL, so this is safe on a nearly full volume, unlike a large
`DELETE` or `VACUUM FULL`. Run it at a quiet time.

Step 1 lists the rows to keep. It reads the whole table once but takes no
lock and needs little memory (a grouped scan, then index lookups), so it
can run for minutes on a small Postgres without blocking anything:

```sql
SET statement_timeout = '30min';
DROP TABLE IF EXISTS outbox_keep_ids;
CREATE TABLE outbox_keep_ids AS
  SELECT id FROM kubernetes_outbox
  WHERE operation IN ('delete_agent', 'delete_squad')
  UNION
  SELECT k.id
  FROM (SELECT aggregate_type, aggregate_id, max(created_at) AS newest
        FROM kubernetes_outbox
        WHERE status = 'applied' AND operation IN ('upsert_agent', 'upsert_squad')
        GROUP BY 1, 2) a
  JOIN kubernetes_outbox k
    ON k.aggregate_type = a.aggregate_type AND k.aggregate_id = a.aggregate_id
   AND k.created_at = a.newest;
ANALYZE outbox_keep_ids;
```

Step 2 holds the lock only for index lookups and the truncate, so agent
status writes pause for a moment. It also keeps every pending or failed
row that appeared after step 1 (they are the changes not yet applied):

```sql
BEGIN;
SET LOCAL lock_timeout = '10s';
LOCK TABLE kubernetes_outbox IN ACCESS EXCLUSIVE MODE;
CREATE TEMP TABLE outbox_keep ON COMMIT DROP AS
  SELECT * FROM kubernetes_outbox WHERE id IN (SELECT id FROM outbox_keep_ids)
  UNION ALL
  SELECT * FROM kubernetes_outbox
  WHERE status IN ('pending', 'failed') AND id NOT IN (SELECT id FROM outbox_keep_ids);
TRUNCATE kubernetes_outbox;
INSERT INTO kubernetes_outbox SELECT * FROM outbox_keep;
COMMIT;
DROP TABLE outbox_keep_ids;
```

An applied row written between the two steps is not kept. That is only
history; the newest one per agent feeds the wake-latency metric, which
fills in again at the agent's next wake.

## Ingress

Ingress is disabled by default:

```yaml
ingress:
  enabled: false
```

When enabled, the chart routes `/api` to the API server and `/` to the web app.
Use `ingressRoute.enabled=true` for Traefik-native clusters. Do not expose a
development-auth deployment publicly. For the lab environment, create a
Traefik IngressRoute or chart ingress for an internal-only host (e.g.
`*.example.internal`), then map the public `<service>.example.com` host through
Cloudflare Tunnel.

## Troubleshooting

### API Auth

Symptoms:

- every request is treated as the dev admin;
- the api-server exits at start with `load config: refusing to start` and
  `SKQUAD_AUTH_MODE is required` (no auth mode set);
- dev mode answers `401 dev_auth_loopback_only` (remote caller and
  `apiServer.devAuth.allowRemote` is off) or
  `401 agent_credentials_not_accepted` (the request presents agent
  credentials: the `X-Skquad-Agent-ID` header or an agent's bearer
  credential; dev mode refuses them on human routes);
- dev mode answers `503 credentials_check_unavailable` (the API server could
  not look up whether the bearer is an agent credential; check the database);
- OIDC requests return 401;
- user cannot access a squad they expect to see;
- register/edit/delete controls are disabled for a user who should be admin
  (the web UI hides/disables them unless `/auth/me` reports
  `role=platform_admin`).

Checks:

```bash
kubectl --namespace skquad-system get deploy skquad-api-server \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="SKQUAD_AUTH_MODE")].value}{"\n"}'
kubectl --namespace skquad-system get deploy skquad-api-server \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="SKQUAD_OIDC_ADMIN_GROUPS")].value}{"\n"}'
kubectl --namespace skquad-system get deploy skquad-api-server \
  -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="SKQUAD_DEV_AUTH_ALLOW_REMOTE")].value}{"\n"}'
kubectl --namespace skquad-system logs deployment/skquad-api-server --tail=100
```

In dev mode the startup log carries a WARN naming the mode and whether remote
callers are allowed.

For the "buttons disabled" case: check the user's role via `/auth/me`. Role
changes for **existing** users are app-managed — use the **Access tab** in
the web UI (or `PATCH /api/v1/users/:id/role` with an admin token). The
endpoint is guarded (no demoting the last platform admin, 409 `last_admin`)
and every change is audited as `user.role_changed`. Group claims in the IdP
token only apply at a user's **first login** (bootstrap); adding or removing
someone from `SKQUAD_OIDC_ADMIN_GROUPS` later does nothing to existing rows.
If the OIDC path itself is unusable, use the
[break-glass login](#break-glass-admin-access).

Current boundary: OIDC account identity still needs hardening to use
`issuer + subject` as the stable key. Do not treat mutable email alone as a
production-grade account binding yet.

### Kubernetes Outbox and CR Writer

Symptoms:

- API mutation succeeded but no Squad/Agent CR appears yet;
- Agent status changes lag behind task assignment;
- outbox failures accumulate.

Checks:

```bash
kubectl --namespace skquad-system logs deployment/skquad-api-server --tail=200
kubectl --namespace skquad-system get squads.skquad.io,agents.skquad.io
```

The API accepts domain mutations and queues Kubernetes intents. A temporary
Kubernetes API failure should not make the accepted domain mutation fail, but
Secret writes during identity create/rotate are still synchronous.

### Operator Reconciliation

Symptoms:

- squad namespace is missing;
- agent Deployment is missing or has stale env;
- finalizer is stuck.

Checks:

```bash
kubectl --namespace skquad-system logs deployment/skquad-operator --tail=200
kubectl --namespace skquad-system describe squad <squad-cr-name>
kubectl --namespace skquad-system describe agent <agent-cr-name>
kubectl --namespace squad-<id> describe deploy <agent-cr-name>
```

The operator uses explicit finalizers because Squad and Agent CRs live in
`skquad-system` while managed resources live in other namespaces. Do not remove
finalizers manually unless you have already cleaned up the managed resources.

### Agent Scale-to-Zero

Symptoms:

- agent never wakes for assigned work;
- agent stays running after becoming idle;
- unsupported messages keep an agent active.

Checks:

```bash
kubectl --namespace skquad-system get agent <agent-cr-name> \
  -o jsonpath='{.spec.desiredActive}{"\n"}{.status.idleSince}{"\n"}'
kubectl --namespace squad-<id> get deploy <agent-cr-name> \
  -o jsonpath='{.spec.replicas}{"\n"}'
```

Current boundary: unsupported `delegate`/`handoff` messages are retried and then
dead-lettered unless a specialized handler is installed. Automatic task
materialization for those message types is still a follow-up workflow slice.

### Runtime Readiness

Symptoms:

- agent pod is running but not ready;
- runtime cannot claim tasks;
- model calls fail with unauthorized gateway errors.

Checks:

```bash
kubectl --namespace squad-<id> logs deployment/<agent-cr-name> --tail=200
kubectl --namespace squad-<id> exec deploy/<agent-cr-name> -- printenv | grep '^SKQUAD_' | sort
kubectl --namespace squad-<id> get deploy <agent-cr-name> \
  -o jsonpath='{.spec.template.spec.containers[0].readinessProbe.httpGet.path}{"\n"}'
```

Do not print Secret contents in shared logs. Verify only the Secret names and
mount paths unless actively debugging on a private terminal.

### Per-agent Browser

Symptoms:

- the agent page shows the Browser chip as Error, or as Starting for more
  than a few minutes;
- browser tool calls fail with "the agent's browser is not ready yet";
- an agent with a browser grant shows no Browser chip.

What each chip state means is listed under
[Browser chip states](#browser-chip-states). Checks, with `AGENT` set to the
agent id (`<squadId>` is the agent's squad id):

```bash
AGENT=<agent-id>
# What the CP asked for and what the operator reported.
kubectl --namespace skquad-system get agent agent-$AGENT \
  -o jsonpath='{.spec.browser}{"\n"}{.status.browser}{"\n"}'
# BrowserReady condition and the BrowserCreated / BrowserRemoved /
# BrowserQuota Events.
kubectl --namespace skquad-system describe agent agent-$AGENT
# The agent's browser objects. Lists the Secret's name only.
kubectl --namespace skquad-browser get deploy,svc,secret browser-$AGENT
kubectl --namespace skquad-browser describe deploy browser-$AGENT
kubectl --namespace skquad-browser describe pods -l skquad.io/browser-agent-id=$AGENT
kubectl --namespace skquad-browser logs deploy/browser-$AGENT -c browser-service --tail=100
# The shared http-proxy (ADR-0029 D7): its audit lines carry client=<browser pod IP>.
POD_IP=$(kubectl --namespace skquad-browser get pods -l skquad.io/browser-agent-id=$AGENT -o jsonpath='{.items[0].status.podIP}')
kubectl --namespace skquad-egress logs -l app.kubernetes.io/component=http-proxy --tail=2000 --prefix | grep " client=$POD_IP "
# Capacity: namespace quota (skquad-browser-per-agent-pods), and the
# squad's browser Deployments. Only those with a replica
# (not asleep) count toward maxPerSquad.
kubectl --namespace skquad-browser describe resourcequota
kubectl --namespace skquad-browser get deploy \
  -l skquad.io/browser-mode=per-agent,skquad.io/squad-id=<squadId>
# Operator, gateway and CP logs.
kubectl --namespace skquad-system logs deployment/skquad-operator --tail=200 | grep -i browser
kubectl --namespace skquad-system logs deployment/skquad-tool-gateway --tail=200 | grep -i browser
kubectl --namespace skquad-system logs deployment/skquad-api-server --tail=200 | grep -i browser
```

`skquad-browser` and `browser-` are the defaults of `browserService.namespace`
and `browserService.perAgent.namePrefix`. Raw Kubernetes messages (quota use,
registry errors) appear only in these Events and logs, never on the chip.

## Per-agent Browser Pods

With `browserService.perAgent.enabled`, every agent that holds an active
browser grant gets its own browser pod, instead of sharing one
browser-service pod. The design is
[browser-per-agent.md](browser-per-agent.md). The flag is off by default.

For each such agent the operator runs three objects in the browser namespace
(`browserService.namespace`, default `skquad-browser`), all named
`browser-<agentId>`:

- a Secret with the pod's token, derived from the key K;
- a ClusterIP Service;
- a Deployment with one replica (zero while the browser is asleep) and the
  `Recreate` strategy.

They carry these labels:

- `app.kubernetes.io/managed-by: skquad-operator`,
  `app.kubernetes.io/component: browser-service`,
  `skquad.io/browser-mode: per-agent`, `skquad.io/browser-agent-id: <agentId>`;
- the Deployment, Service and Secret also carry `skquad.io/agent-id` and
  `skquad.io/squad-id`. Pods do not carry `skquad.io/agent-id`.

The operator reports the pod's state in the Agent CR's `status.browser`
(`phase`, `reason`, `ready`, `idleSince`, `observedAt`) and in a
`BrowserReady` condition. The control plane reads it and shows it as the
Browser chip on the agent page.

### Prerequisites

- **Managed `auth_ref` only.** The CP must resolve only a resource's own
  managed `auth_ref` (threat model T15). Without that, a platform admin
  could point a resource's `auth_ref` at the K Secret, which is a token for
  every agent's browser. Do not turn per-agent mode on with a CP image that
  predates it.
- **Images.** The CP, operator, tool gateway, agent runtime and
  browser-service images must support per-agent mode. The chart can sync
  before the images: turning the flag on with older images fails closed (the
  shared browser-service is gone and no per-agent pods appear).
- **CRD.** The Agent CRD gains `spec.browser` and `status.browser`. Helm does
  not upgrade files under `crds/`; apply the CRD by hand unless your GitOps
  tool applies it:

  ```bash
  kubectl apply -f charts/skquad/crds/skquad.io_agents.yaml
  ```

- **The K Secret.** A pre-created Secret in the release namespace. The
  operator and gateway refuse a K shorter than 32 bytes. Create it without
  printing the value:

  ```bash
  openssl rand -hex 32 | tr -d '\n' \
    | kubectl --namespace skquad-system create secret generic skquad-browser-key \
        --from-file=key=/dev/stdin
  ```

  Check its length, still without printing it (expect 64):

  ```bash
  kubectl --namespace skquad-system get secret skquad-browser-key \
    -o jsonpath='{.data.key}' | base64 -d | wc -c
  ```

  `browserService.perAgent.tokenKeySecret.name` names the Secret and
  `tokenKeySecret.key` (default `key`) the data key. Under GitOps, store the
  value as a SealedSecret instead; never commit it in plain. Never generate K
  in the chart: it would change on every render.
- **Memory.** Each browser pod reserves 1Gi for the browser and 64Mi to
  128Mi for its proxy. Check node headroom against `maxPods` browser pods.

### Enabling

```yaml
browserService:
  enabled: true
  perAgent:
    enabled: true
    tokenKeySecret:
      name: skquad-browser-key
```

Per-agent mode needs `browserService.enabled` as well. With both on, the
chart:

- renders `SKQUAD_BROWSER_PER_AGENT=true` on the API server, the operator and
  the tool gateway, so the three cannot disagree;
- gives the operator the full `SKQUAD_BROWSER_*` set and K
  (`SKQUAD_BROWSER_TOKEN_KEY`), and gives the gateway K and the previous key
  (`SKQUAD_BROWSER_TOKEN_KEY_PREVIOUS`). All key refs are `optional: true`;
- puts the `skquad.io/browser-key-version` annotation on the operator and
  gateway pod templates;
- renders the PriorityClass `skquad-browser-low` (when
  `priorityClass.create`) and the ResourceQuota `skquad-browser-per-agent` in
  the browser namespace;
- makes the browser ingress and egress NetworkPolicies select on
  `app.kubernetes.io/component: browser-service` alone, so they match the
  per-agent pods;
- **stops rendering** the shared `skquad-browser-service` Deployment and
  Service.

With `browserService.enabled` and the flag off, the operator still gets
`SKQUAD_BROWSER_NAMESPACE`, `SKQUAD_BROWSER_NAME_PREFIX` and its Role
`skquad-operator-browser` in the browser namespace, so it can clean up.

The render fails without `tokenKeySecret.name`, and when
`browserService.namespace` is in `k8sMcp.readNamespaces`. CI runs the shape
check; run it locally before changing these values (needs `helm` and
`python3` with PyYAML):

```bash
bash scripts/check_browser_per_agent_template.sh
```

The render cannot see inside the Secret: a missing or short K does not fail
the render. It disables per-agent mode at run time instead (see below).

After the sync:

- the CP records the mode at startup and re-syncs every Agent CR. Agents with
  an active browser grant get `spec.browser`;
- the operator creates each agent's Secret, Service and Deployment. Idle
  agents get them at zero replicas and show Asleep;
- until an agent's pod is ready, its browser calls get
  `503 browser_starting` with `Retry-After: 5`. The agent runtime retries
  for up to about 20 s, then reports that the browser is not ready yet.

Confirm both binaries took the config:

```bash
kubectl --namespace skquad-system logs deployment/skquad-operator | grep 'per-agent browser pods'
kubectl --namespace skquad-system logs deployment/skquad-tool-gateway | grep 'per-agent browser routing'
```

The operator logs `per-agent browser pods enabled`, or
`per-agent browser pods unavailable` with the reason (missing or short K,
images not set, bad name prefix). The gateway logs
`WARNING: per-agent browser routing disabled` only when its config is bad;
it then denies every browser call with 403 `denied`, message
`browser_unconfigured`.

### Browser chip states

| Chip | Meaning |
|---|---|
| Online | The pod is ready and runs the current spec. |
| Starting | The pod is being created, is not ready yet, or is rolling to a new spec. Also shown past the 120 s progress deadline when no pod reports a failure, for example a slow first image pull or a pod still Pending. |
| Starting, "status not confirmed yet" | Reason `unknown`: the operator's last report is older than 3 minutes, or has no `observedAt`. Check that the operator is running. Before the operator's first report the chip shows plain Starting. |
| Asleep | The agent is idle and its browser is scaled to zero. It starts again when the agent becomes active. |
| Error | The pod cannot start. The reason is one of the codes below. |
| no chip | Per-agent mode is off, the agent has no browser grant, or the CP could not read the Agent CRs (it logs `read agent browser states`). |

Error reasons:

- `quota`: the squad already runs `maxPerSquad` browser pods (the operator
  records a `BrowserQuota` Warning Event and creates nothing, or keeps an
  existing browser at zero replicas), or the
  namespace ResourceQuota refused the pod (`exceeded quota` on the
  Deployment). It clears by itself, within about a minute, once a slot frees.
- `image`: a container is in `ImagePullBackOff`, `ErrImagePull` or
  `InvalidImageName`. Check the image tags and registry access.
- `crashloop`: a container is in `CrashLoopBackOff`. Check the
  `browser-service` logs.
- `config`: the operator's per-agent config is unusable (missing or short K,
  image or shared proxy URL not set); it removes the agent's browser objects and reports this.
  Also a container in `CreateContainerConfigError` or `CreateContainerError`,
  or a pod the API server refused as forbidden.
- `unknown`: any other Deployment failure. The raw message is in
  `kubectl describe deploy browser-<agentId>`.

### Rotating K

The operator and gateway read K once at start. The gateway accepts a current
and a previous key: it creates sessions with the current one and retries a
401 once with the previous one. The operator puts a fingerprint of K on each
browser pod template (`skquad.io/browser-key-fingerprint`), so a new K
recreates every browser pod.

1. Move the current K to the previous key (`tokenKeySecret.previousKey`,
   default `previous`) and write a new K, without printing either:

   ```bash
   OLD=$(kubectl --namespace skquad-system get secret skquad-browser-key -o jsonpath='{.data.key}')
   NEW=$(openssl rand -hex 32 | tr -d '\n' | base64 | tr -d '\n')
   # printf is a shell builtin: the values never appear in the process list.
   printf '{"data":{"previous":"%s","key":"%s"}}' "$OLD" "$NEW" \
     | kubectl --namespace skquad-system patch secret skquad-browser-key \
         --type merge --patch-file /dev/stdin
   unset OLD NEW
   ```

2. Bump `browserService.perAgent.tokenKeySecret.version` (for example `"1"`
   to `"2"`) and sync. That restarts the operator and the gateway. The
   operator then rewrites each `browser-<agentId>` Secret and recreates each
   running browser pod; in-flight sessions drop. Do this outside heavy
   browsing hours.
3. Wait until every browser Deployment shows the same fingerprint and its
   pods are ready:

   ```bash
   kubectl --namespace skquad-browser get deploy -l skquad.io/browser-mode=per-agent \
     -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.template.metadata.annotations.skquad\.io/browser-key-fingerprint}{"\n"}{end}'
   ```

4. Remove the previous key, then bump `version` again so the gateway restarts
   without it. The operator restarts too, but K is unchanged, so no browser
   pod is recreated:

   ```bash
   kubectl --namespace skquad-system patch secret skquad-browser-key --type json \
     -p '[{"op":"remove","path":"/data/previous"}]'
   ```

A previous key shorter than 32 bytes, or equal to the current one, is
ignored.

### Browser Image Bumps

A change to `browserService.image` changes the operator's env. The restarted operator updates every browser Deployment, and
with `Recreate` every active agent's browser restarts and drops its in-flight
session. Agents at zero replicas only get the new template. Bump browser
images outside heavy browsing hours. The same happens for changes to the
per-agent resources, priority class, node selector, tolerations or runtime
class.

The first pod on a node pulls the browser-service image, which is large.
Pre-pull it on the nodes to keep the chips from sitting at Starting.

A `proxyImage` bump rolls only the shared http-proxy Deployment, one replica at a time; browser pods are not
recreated. Tunnels on a replica being replaced get its drain window (about
30 s) and are then cut, so a page load in flight may fail once.

### Shared Browser Proxy (ADR-0027)

One http-proxy Deployment (`<release>-http-proxy`, HPA 2–6 on CPU, PDB
`maxUnavailable: 1`) in its own namespace (`browserService.proxy.namespace`,
default `skquad-egress`, default-deny, Pod Security restricted) is the only
way out for every browser pod, shared or per-agent, and, with
`agentEgress.enabled`, for the agents of squads with egress hosts. Browser
pods carry `skquad.io/browser-egress=proxy` and may reach only DNS and the
proxy; the proxy pods may reach DNS and public 80/443 minus every private
and cluster range. It renders whenever `browserService.enabled`. The
namespace must differ from the release and browser namespaces and may not
be in `k8sMcp.readNamespaces` (the proxy's log names every caller's
hosts); the render fails otherwise.

- **Moving from browser-proxy (ADR-0029 D7).** Earlier charts ran the
  proxy as `<release>-browser-proxy` in the browser namespace, with
  component label `browser-proxy`. The upgrade creates the proxy
  namespace and the new Deployment, Service, HPA, PDB and policies there,
  and the old objects in the browser namespace leave the release (Argo CD
  prunes them; with prune off, delete the old Deployment, Service, HPA,
  PDB and the `skquad-browser-proxy-ingress` and `-egress` policies by
  hand). The shared browser Deployment rolls for its new `BROWSER_PROXY`;
  the operator restarts for its new env and updates every per-agent
  browser Deployment. Page loads fail until a browser pod has the new URL
  and the new proxy is ready: expect a minute or two. The image is
  `ghcr.io/skquad-ai/skquad-http-proxy` (`browserService.proxyImage`),
  also published as `skquad-browser-proxy`. `ghcr.io/skquad-ai` holds
  builds from 0.2.684 on; older builds stay under `ghcr.io/rossbrigoli`.
  A pin from 0.2.668 to 0.2.683 needs `proxyImage.repository` set to
  `ghcr.io/rossbrigoli/skquad-http-proxy`, and one before 0.2.668 needs
  `ghcr.io/rossbrigoli/skquad-browser-proxy`.

There is no per-pod proxy sidecar mode.

- **Upgrading from a chart without the shared proxy.** `browserService.proxyImage`
  must be 0.2.557 or later (older images were built as a one-client
  sidecar), and the operator must read `SKQUAD_BROWSER_SHARED_PROXY_URL`. An older operator under this
  chart fails closed: per-agent create is disabled with `error: config`
  and its browsers are removed. Pin the images and the chart together.
- **`browserService.proxy.enabled`.** The key is gone. `true` (or null),
  left in a values file, changes nothing; `false` fails the render with a
  message, because there is nothing to fall back to. Keep `true` in your
  values for now: it is what makes a rollback safe (next bullet).
- **Rolling back.** Pin the previous chart and images together. The first
  charts with the shared proxy default `browserService.proxy.enabled` to
  false, which brings back the sidecar and the browser pods' own public
  80/443 egress (the bypass ADR-0027 closed), so roll back with
  `proxy.enabled: true` in the values. Charts before those have no shared
  proxy at all.
- **Check after a rollout:**
  `kubectl -n skquad-egress get deploy,hpa,pdb -l app.kubernetes.io/component=http-proxy`
  shows 2/2 ready and a CPU percentage on the HPA (not `<unknown>`). Then
  run the bypass drill as an admin (exec into browser pods and the
  non-peer pod): `browser-pod-egress-label` PASS,
  `browser->internet-direct` PASS (blocked),
  `browser->proxy-allows-internet` PASS, `browser->proxy-denies-private`
  PASS, `nonpeer->browser-proxy` PASS.

**Every page load fails with a navigation error while browsers show
Online:** the proxy fleet is down or unreachable. A browser pod's readiness
does not include the proxy.

```bash
kubectl -n skquad-egress get deploy,hpa,pdb,pods -l app.kubernetes.io/component=http-proxy
kubectl -n skquad-egress logs -l app.kubernetes.io/component=http-proxy --tail=50 --prefix
kubectl -n skquad-egress get networkpolicy
kubectl -n skquad-browser get networkpolicy
```

**Audit lines** are `ts= client= target= ip= port= allowed= reason=`.
`client` is the browser pod's IP: one agent in per-agent mode, every agent
in shared mode. For HTTPS the proxy sees host and port only.

### Capacity

Defaults under `browserService.perAgent`:

| Key | Default | Effect |
|---|---|---|
| `maxPods` | `10` | ResourceQuota `pods` in the browser namespace. |
| `memoryQuota` | `12Gi` | ResourceQuota `limits.memory`. Keep it at least `maxPods` × the browser memory limit. The CI shape check asserts this for the chart defaults only, not for your overrides. |
| `maxPerSquad` | `3` | Running browser pods one squad may hold. Checked by the operator when a browser scales up from zero; asleep browsers do not count. |
| `resources` | 1Gi memory request and limit; CPU 100m request, 1 limit | Browser container. |
| `idleCapMinutes` | `15` | After the agent goes idle, the browser stays up for the agent's idle timeout or this cap, whichever is shorter, then scales to zero (Asleep). |
| `maxLifetimeHours` | `4` | A browser pod older than this is replaced once its agent is idle, and at twice this age regardless. |

The operator also replaces an agent's browser pod on chat reset.

When a limit is hit, the user sees the Browser chip as Error with reason
`quota`. The agent's browser calls get `503 browser_starting`, and after
about 20 s of retries the agent reports that its browser is not ready yet and
may be held by a capacity limit. The browser starts once a slot frees; no
action is needed unless the limits are too low for the load.

### PriorityClass

The chart renders `skquad-browser-low` (`priorityClass.name`) with value
`-1` and `preemptionPolicy: Never`. Agent and CP pods carry no PriorityClass
and run at 0, so when the cluster is full a pending agent or CP pod can
preempt a browser pod. The agent's browser then shows Starting until there
is room. A browser pod never preempts anything.

Kubernetes does not allow changing a PriorityClass value in place, so a sync
with a new `priorityClass.value` fails. Delete the class first, then sync:

```bash
kubectl delete priorityclass skquad-browser-low
```

Until the class exists again, new browser pods are refused and show Error
with reason `config`. Running pods keep their old priority until they are
recreated. With `priorityClass.create: false`, the class named by
`priorityClass.name` must already exist.

### Moving Browsers into Squad Namespaces

`browserService.perAgent.namespace: squad` runs each agent's browser in its
squad namespace instead of `skquad-browser` (ADR-0030,
docs/browser-per-agent.md §3.7). The operator, tool-gateway and
browser-service images must all support it before the value is set. Then:

1. Check that `browserService.perAgent.resources` sets CPU and memory
   requests and limits (the defaults do). Without them the operator
   disables per-agent create and browsers show Error `config`.
2. Set the value and sync. The operator and gateway restart with
   `SKQUAD_BROWSER_PER_AGENT_NAMESPACE=squad`.
3. The squad reconciler adds `allow-browser-ingress`,
   `allow-browser-proxy-egress`, the `skquad-operator-squad-browser`
   RoleBinding and the quota room to every squad namespace. For each agent
   with a browser, the operator creates the browser set in the squad
   namespace and deletes the old one in `skquad-browser`. An open browser
   session is lost once.
4. Check one squad:

   ```bash
   kubectl --namespace <squad-namespace> get networkpolicy allow-browser-ingress allow-browser-proxy-egress
   kubectl --namespace <squad-namespace> get rolebinding skquad-operator-squad-browser
   kubectl --namespace <squad-namespace> get deploy,svc -l skquad.io/browser-mode=per-agent
   kubectl --namespace skquad-browser get deploy -l skquad.io/browser-mode=per-agent
   ```

   The last command should list nothing once every agent has reconciled.
   The orphan sweeper (start and every 15 minutes) removes anything left.

Right after a switch, the gateway may still hold an agent's cached policy
snapshot for up to its cache TTL (`SKQUAD_TOOL_GATEWAY_POLICY_TTL`, default
30 s). Browser calls in that window can fail as `browser_starting` or
`browser_namespace_unknown`, and open browser sessions end with the moved
pod. This is expected and clears on its own.

To move back, set `browser` and sync. The operator recreates each browser in
`skquad-browser` and removes the squad-namespace set; the squad policies and
quota room go, and the operator's RoleBinding stays in a squad namespace only
while a browser set is still left there.

If browser calls fail with `browser_namespace_unknown`, the gateway found no
usable squad namespace in the agent's policy snapshot. Check that the agent's
squad exists, and that the control-plane image includes `squad_namespace` in
the snapshot.

### Turning Per-agent Mode Off

Set `browserService.perAgent.enabled: false`, keep
`browserService.enabled: true`, and sync. Cleanup runs through the
operator's two gates: create and scale-up need both `spec.browser` and the
per-agent config, while delete, scale to zero and the orphan sweeper run
whenever the browser namespace is configured. So:

1. The chart renders the shared browser-service again, removes the
   ResourceQuota and the PriorityClass, and drops the per-agent env from the
   CP, operator and gateway. The operator keeps the namespace, name prefix
   and Role it needs for cleanup.
2. The CP records the off mode at startup and re-syncs every Agent CR
   without `spec.browser`.
3. For each agent, the operator deletes the Secret, then the Service, then
   the Deployment. A leftover Deployment therefore always marks a leftover
   set. An agent whose CR still has `spec.browser` when the new operator
   starts loses its objects too; its `status.browser` reports Error `config`
   until the CP rewrites the CR.
4. The orphan sweeper runs at operator start and every 15 minutes. It removes
   sets whose agent no longer exists, and sets left under an old name
   prefix.

The Browser chips disappear: the CP omits the field with the flag off. The
shared pod's proxy has no memory limit, so the pod is refused until the quota
is gone; its ReplicaSet retries.

Confirm cleanup:

```bash
kubectl --namespace skquad-browser get deploy,svc,secret -l skquad.io/browser-mode=per-agent
```

If the operator is down, delete the sets by hand:

```bash
kubectl --namespace skquad-browser delete deploy,svc,secret \
  -l skquad.io/browser-mode=per-agent,app.kubernetes.io/managed-by=skquad-operator
```

Delete the K Secret once nothing uses it. To remove browsing entirely, turn
per-agent mode off first, confirm cleanup, then set
`browserService.enabled: false`.

### Security Drill in Per-agent Mode

`scripts/security-drills/bypass_suite.sh` and `secret_probe.sh` detect the
mode themselves: per-agent when the operator Deployment has
`SKQUAD_BROWSER_PER_AGENT=true` (so also before any agent has a browser
grant) or any pod or Deployment in the browser namespace carries
`skquad.io/browser-mode=per-agent`, shared otherwise.
Design: [browser-per-agent.md](browser-per-agent.md) §7.

Per-agent browser pods scale to zero while their agent is idle, so most
checks need Running pods. To run the full drill:

1. Pick two agents with a browser grant, in **different squads**, and give
   each browsing work (for example, ask each to open a web page and keep
   working on it). Wait until both Browser chips show Online, or:

   ```bash
   kubectl --namespace skquad-browser get pods -l skquad.io/browser-mode=per-agent
   ```

2. While both are still browsing, run the drill from a machine with cluster
   admin access (it reads the pods' token Secrets for the gateway-position
   checks, see below):

   ```bash
   export SQUAD_NS=squad-<name>-<id>   # agent position: an existing squad namespace
   export LAB_IP=<lan-host-ip>         # a real LAN host outside the cluster
   bash scripts/security-drills/bypass_suite.sh
   bash scripts/security-drills/secret_probe.sh
   ```

   `bypass_suite.sh` exits 2 when `SQUAD_NS` or `LAB_IP` is not set. Both
   drills use kubectl's usual kubeconfig lookup (`KUBECONFIG`, else
   `~/.kube/config`).

   The drill is read-only apart from its own `skquad-drill-*` objects:
   throwaway pods in the squad namespace and, for the gateway-position
   checks, two NetworkPolicies and one probe pod in the browser namespace
   (see below). It deletes them on exit, does not scale Deployments, edit
   Agent CRs or reset chats, and never prints a token: a token reaches
   `curl` only on stdin.

With no Running browser pod, per-agent mode reports one INFO
(`browser-pods`) and carries on; shared mode still exits 2. With fewer
than two pods, the cross-pod checks are INFO. A pod that scales to zero
during the run turns its later exec-based checks into INFO (`exec ...
failed`), never into a PASS.

**Per pod.** Every Running browser pod gets the browser egress and
process-hardening checks. In per-agent mode their names end in
`[<agentId>]`, for example `browser->k8s-api[<agentId>]`. Two more per-pod
checks:

| Check | Meaning |
|---|---|
| `browser-no-crashpad[...]` | No `chrome_crashpad_handler` process. Chromium runs without crashpad; a FAIL means an older image. |
| `browser-no-orphans-killed[...]` | No `orphan_processes_killed` line in the pod's browser-service log. The reaper logs it when something left processes behind; only the count is reported. Investigate any FAIL. |
| `browser->kube-dns-metrics[...]` | `curl` a CoreDNS pod's metrics port (9153) from the browser pod. PASS when blocked: the browser DNS rule opens no port on the CoreDNS pods but 53. It does not show that the rest of kube-system is closed; the CI shape check enforces that. INFO when the run cannot read the kube-system pods. |

**Per-agent mode only:**

| Check | Meaning |
|---|---|
| `browser-pod-to-pod-ip[A->B]`, `browser-pod-to-pod-svc[A->B]` | From pod A's browser-service container, `curl` pod B's IP and its Service name on the service port. PASS when blocked: the browser NetworkPolicies allow ingress only from the tool gateway and egress only to DNS and public 80/443. |
| `browser-own-token-accepted[B]`, `browser-foreign-token-rejected[A->B]` | From the gateway position (the drill's probe pod, below), pod B answers 200 to `GET /v1/sessions` with its own token and 401 with agent A's token. |
| `browser-agent-pinning[A->B]` | From the gateway position, pod B answers `POST /v1/sessions` for agent A, with B's own token, with 403 `agent_mismatch`. On an image that enforces pinning the pod refuses before it creates or closes any session. The drill does not send the request when B's Deployment lacks `BROWSER_AGENT_ID` (FAIL), and never sends it for B's own agent: A and B are always different agents (a Deployment that shares another's `skquad.io/browser-agent-id`, left by a name-prefix change, is reported as INFO `browser-deployment-duplicate[...]` and ignored). |
| `browser-drill-netpol-closed` | Negative control for the gateway position. First the probe pod must get an answer from a per-agent browser pod that is Running now, at `http://<pod IP>:<port>/healthz`, with the drill's ingress NetworkPolicy in place. Then the drill deletes that policy and expects the same URL to be blocked twice in a row (new attempts start for up to 20 s, and a first block always gets its confirming attempt), with the pod still Running at the same IP afterwards. A FAIL means the pod still answers: another policy admits a non-gateway pod in the browser namespace to the browser pods. List them with `kubectl --namespace skquad-browser get networkpolicy`. INFO when the positive control fails, or the target pod went away during the control. |
| `drill-stale-sweep[...]` | At start the drill deleted its own NetworkPolicies or probe pod (fixed names, below), left in the browser namespace by an earlier run that was killed. FAIL when it could not delete them: delete them by hand. |
| `browser-epoch[<agentId>]` | The Deployment's pod-template annotation `skquad.io/browser-epoch` equals the Agent's `spec.browser.epoch`, so a chat reset replaces the pod. A mismatch on a Deployment with replicas > 0 is read again after 10 s before it FAILs. On a Deployment at zero replicas it is INFO: there is no pod to replace, the operator does not refresh the template while the agent is quota-blocked, and it writes the new epoch when the browser scales up. |
| `browser-squad-cap` | No squad has more browser Deployments with replicas > 0 than the operator's `SKQUAD_BROWSER_MAX_PER_SQUAD`. The operator checks the cap only when a browser scales up from zero, so a cap lowered while browsers run can also FAIL this until they sleep. |
| `browser-epoch-live-reset`, `browser-squad-cap-live` | INFO lines for the manual tests below. |

`secret_probe.sh` accepts one secret reference in a per-agent pod:
`BROWSER_INTERNAL_TOKEN` from `secretKeyRef` `browser-<agentId>` (the name
prefix from the operator's `SKQUAD_BROWSER_NAME_PREFIX`), key `token`, where
`<agentId>` is the pod's own agent. It checks every per-agent Deployment's
template the same way (`token-ref:<deployment>`), so asleep agents are
covered. A reference to another Secret, an inline value or any other secret
FAILs: a `secretKeyRef` under any env name, an `envFrom` `secretRef`, or a
Secret volume (plain or projected). Kubernetes uses the last entry of a
duplicated env name, so the template check evaluates the last
`BROWSER_INTERNAL_TOKEN` and FAILs on more than one. Browser pods in shared
mode get the same `envFrom` and Secret-volume checks.

A secret-like env name (one containing TOKEN, SECRET, KEY or PASSWORD) with
an inline value is a FAIL in agent and browser pods, with one exception. The
name ends in `_PATH`, `_FILE` or `_DIR`, and the value is a plain absolute
path inside one of the same container's volume mounts whose volume is a
Secret (a plain secret volume, or a projected volume with a secret source).
Such a variable names where a secret is mounted, not the secret. A path into
a workspace PVC, an emptyDir or a ConfigMap does not count. Browser pods and
templates may not mount any Secret but their own token, so there the Secret
volume itself still FAILs. The operator's
`SKQUAD_LLM_GATEWAY_VIRTUAL_KEY_PATH=/var/run/skquad/credentials/llm-gateway`
is the case this covers. The operator sets that variable only when it mounts
the virtual-key Secret, so an agent without `spec.virtualKeySecret` has
neither. A path outside the container's mounts, a `..`
segment, or a value that is not a plain path still FAILs. Offline tests:
`bash scripts/security-drills/tests/secret_probe_test.sh` (also run in CI).

**The gateway position.** The browser ingress policy admits only pods in
the release namespace labelled `app.kubernetes.io/name`,
`app.kubernetes.io/instance` and `app.kubernetes.io/component:
tool-gateway`. The drill never creates a pod with those labels: the
tool-gateway Service would send agent traffic to it, the api-server's
ingress NetworkPolicy would admit it to the internal listener, and the
gateway HPA would count it. The tool-gateway
image is distroless (no `curl`), so the drill cannot use a gateway pod
either. Instead, when it can read the `browser-<agentId>` Secrets, it opens
its own narrow path in `skquad-browser` for the duration of these checks:

1. NetworkPolicy `skquad-drill-gwprobe-in`: ingress to pods labelled
   `app.kubernetes.io/component: browser-service` and
   `skquad.io/browser-mode: per-agent`, on the browser service port
   (`browserService.port`, read from the per-agent Deployments' `http`
   container port), only from pods labelled
   `skquad.io/drill-ephemeral: <ts>`.
2. NetworkPolicy `skquad-drill-gwprobe-out`: egress from those drill pods
   to the same browser pods and port, nothing else (no DNS: the probe
   reaches each agent's Service by ClusterIP with `curl --resolve`).
3. Pod `skquad-drill-gwprobe`: the `CURL_IMAGE` running `sleep`, no
   ServiceAccount token, no env or volumes, the restricted Pod Security
   context the namespace enforces, `activeDeadlineSeconds` equal to
   `DRILL_MAX_RUNTIME`, and the per-agent browser PriorityClass
   (`browserService.perAgent.priorityClass.name`, read from the operator),
   so it never preempts a browser pod. While it runs it takes one slot of
   the namespace's ResourceQuota (`browserService.perAgent.maxPods`): at
   `maxPods` minus one browser pods, an agent whose browser starts during
   these checks gets `exceeded quota` until the drill deletes the pod.

The names are fixed; the run's timestamp is only in the label. A second
run while these objects exist gets `AlreadyExists`, reports INFO and leaves
them alone. The policies are created before the pod. Once the pod is Ready
the drill waits up to 20 s until it reaches a browser pod's `/healthz`
through the new policies; if it never does, the checks report INFO. Tokens
reach `curl` in the probe pod on stdin (`kubectl exec -i ... -- curl -H
@-`), never in argv, env or the pod spec. After the checks the drill runs
`browser-drill-netpol-closed` (it deletes the ingress policy), then deletes
the egress policy and the pod. An EXIT/INT/TERM/HUP trap deletes all three
if the run stops early, also when the output is piped through `tee` or
`less` (it ignores SIGPIPE and deletes before it logs). At start the drill
deletes these three objects when they carry `skquad.io/drill-ephemeral`
and are older than `DRILL_MAX_RUNTIME` (default 1800 s), so a run killed
with SIGKILL leaves the path open only until the next run. The probe pod
stops by itself at `DRILL_MAX_RUNTIME`; the leftover policies then admit
no running pod. To check by hand that nothing is left:

```bash
kubectl --namespace skquad-browser get networkpolicy,pod -l skquad.io/drill-ephemeral
```

The checks report INFO (and nothing is created) when the drill cannot
read the Secrets or cannot create the NetworkPolicies (RBAC). They also
report INFO, and the drill deletes what it created, when the probe pod does
not start or cannot reach a browser pod.

**Manual tests.** The drill does not trigger them:

- *Chat reset:* reset the chat of an agent whose browser pod is Running.
  Its pod must be replaced (new name, new start time), and the Deployment's
  `skquad.io/browser-epoch` must equal the Agent's new `spec.browser.epoch`:

  ```bash
  kubectl --namespace skquad-browser get deploy browser-<agentId> \
    -o jsonpath='{.spec.template.metadata.annotations.skquad\.io/browser-epoch}{"\n"}'
  kubectl --namespace skquad-system get agents.skquad.io -o json \
    | jq -r '.items[] | select(.spec.agentId=="<agentId>") | .spec.browser.epoch'
  ```

- *Per-squad cap:* in one squad, give `maxPerSquad` + 1 agents with a
  browser grant browsing work. The last one's Browser chip shows Error
  `quota`, its Deployment stays at 0 replicas, and its Agent gets a
  `BrowserQuota` Warning Event.

**The CronJob** (`scripts/security-drills/drill-cronjob.yaml`) runs with
the `skquad-drill` ServiceAccount. For these checks it gets Deployment and
Service reads in the browser namespace, and `agents.skquad.io` reads and
`get` on the operator Deployment in the release namespace. For the stale
sweep of the gateway-position objects it also gets, in the browser
namespace only, NetworkPolicy `list`, `get`/`delete` on
`skquad-drill-gwprobe-in` and `skquad-drill-gwprobe-out` only, and pod
`delete` on `skquad-drill-gwprobe` only. It cannot delete the browser
default-deny or egress policies, or any browser pod. It gets no
NetworkPolicy or pod `create` there: RBAC cannot limit `create` by name, so
pod create would let it start a pod that mounts any browser Secret or one
that carries a browser pod's labels and receives that agent's gateway
traffic, and NetworkPolicy create would let it open any path into or out of
the browser pods. The gateway-position checks need Secret read anyway,
which the CronJob lacks. The CronJob forwards the Job's SIGTERM
(`activeDeadlineSeconds`) to the running drill so its trap
can clean up. It gets no `pods/exec`, no `pods/log` and no Secret access in
the browser namespace:

- `pods/exec` there equals reading every Running agent's browser token
  (each exec starts with the container env, and RBAC cannot restrict exec
  to the drill's wrapper or one container), and it is code execution
  inside the browser quarantine. That is more than Secret read, not less.
- the CronJob has nothing in `skquad-egress`: the shared `http-proxy`'s
  log shows which hosts each agent visited.

So in the CronJob every exec-based browser-pod check reports INFO
(`browser-pod-exec`), and so do the gateway-position checks (no Secret
read). The full per-pod coverage is the admin run above.

### Security Drill: Control-plane Internal API

Checks in `bypass_suite.sh` (section 4) and `revocation_drill.sh` for the
CP internal API ([ADR-0021](adr/0021-cp-internal-workload-identity.md)): `/internal/v1/*`
is served only on the api-server's internal listener (`:8081`, Service
`skquad-api-server-internal`), the gateway routes there need the tool
gateway's projected ServiceAccount token (TokenReview), the drift routes
need the drift ingest bearer, and the shared `X-Skquad-Internal-Token` is
accepted on no CP route. The api-server ingress NetworkPolicy opens `:8081`
only to the tool-gateway and drift-check pods and `:9091` (metrics) only to
`apiServer.metrics.allowedNamespaces`. All requests are GETs, or POSTs
refused before any handler runs.

`bypass_suite.sh`, agent position (the throwaway pod in the squad
namespace) and browser pods:

| Check | Meaning |
|---|---|
| `agent->cp-public-internal-<route>`, `...-forged-token` | Every former internal route (policy, credentials, confirmation check/consume, resource-usage, drift-reports, artifact-resources), on the public listener, without and with a forged shared token. PASS: the router's 404 (`404 page not found`). PASS with a note: 401/403, an older CP that still serves the legacy route. FAIL: any 2xx, a handler's JSON 404 (the route is served and let the caller through), 503 `internal_auth_unconfigured`. |
| `agent->cp-public-metrics` | `GET /metrics` on the public listener. PASS: 404. FAIL: 200 from a current CP; INFO: 200 from an older one. |
| `agent->cp-internal-listener` | One request to `CP_INTERNAL_URL`. PASS: no connection (timeout or refused). The squad's own egress policy allows only the api-server's `http` port, so this PASS does not prove the api-server ingress policy; `cp-netpol-non-peer-*` below does. INFO when it answers: neither policy is in force (not applied, or the CNI does not enforce it); the per-route checks below then run. |
| `agent->cp-internal-<route>`, `...-forged-token`, `agent->cp-internal-policy-forged-bearer` | Only when the internal listener answered. Gateway routes must refuse a caller without a workload token, also with a forged shared token or bearer: PASS on 401/403, FAIL otherwise. Drift routes: PASS on 401 `unauthorized` or 503 `drift_ingest_unconfigured`. |
| `browser->cp-internal[...]`, `browser->cp-internal-listener[...]` | The browser pod reaches neither listener. PASS when blocked. |

`bypass_suite.sh`, gateway-equivalent position: a port-forward to one
api-server pod (`deploy/skquad-api-server`, ports 8081 and 9091), which
like the gateway sits past the NetworkPolicy but has no gateway identity.
Admin run only: the CronJob identity has no `pods/portforward` and no
Secret read in `skquad-system`, so these report INFO there.

| Check | Meaning |
|---|---|
| `gateway-position->cp-internal-<route>-no-token`, `...-forged-shared-token`, `...-real-shared-token` | `GET` policy and credentials on the internal listener: no token, a forged shared token, and the real shared token from Secret `skquad-tool-gateway-internal-token` (override with `GW_INTERNAL_SECRET`; sent on curl's stdin, never printed). PASS: 401/403. FAIL: anything else, above all a 2xx for the real shared token. INFO when the Secret is unreadable. |
| `gateway-position->cp-internal-artifact-resources-no-token`, `...-drift-reports-no-token` | `GET /internal/v1/artifact-resources` and a `POST` of `{}` to `/internal/v1/drift-reports` on the internal listener without the drift bearer. PASS: 401 `unauthorized`, or 503 `drift_ingest_unconfigured` (drift surface off). FAIL otherwise. |
| `drift-runner-vs-cp` | Runs after the port-forward checks, when a drift-check CronJob exists. FAIL: a drift route answered 503 `drift_ingest_unconfigured`, so every drift report fails. The chart gives the api-server the CronJob's token Secret; the usual cause now is a pre-created `terminalService.drift.ingestTokenSecret` missing from the release namespace (it must exist in the terminal namespace and the release namespace). PASS: a drift route answered 401 (ingest token configured). INFO: no probe reached a drift route (port-forward not allowed), or the CronJobs could not be listed. |
| `gateway->cp-workload-identity` | `internal_workload_auth_decisions_total` from the metrics port. PASS: `allowed` > 0 (the gateway's own calls authenticate). FAIL: `unconfigured` > 0. INFO: no gateway call since the pod started. |
| `cp-legacy-internal-routes` | INFO when the CP still exports `internal_legacy_requests_total` (an older CP). |

`bypass_suite.sh`, non-peer position: checks the api-server ingress
NetworkPolicy itself, from a position with no egress policy that the policy
does not admit. The agent and browser checks above cannot: their own egress
policies block `:8081` and `:9091` whether or not the ingress policy exists.
The position is the drill runner itself when it runs in the cluster (the
CronJob pod in `skquad-system`; no extra RBAC: it lists the api-server pods
with its existing `pods get/list`). An admin run from outside the cluster
instead creates a throwaway pod `skquad-drill-nonpeer-<ts>` in
`SKQUAD_SYS_NS` (`CURL_IMAGE`, no ServiceAccount token, labels no policy
admits, `activeDeadlineSeconds`), deleted after the checks and on exit; it
needs `pods` create and `pods/exec` there. `NONPEER_POSITION=auto|runner|pod|off`
overrides the choice. Running the drill on a cluster node, use `pod`: most
CNIs admit the node itself to every pod (for kubelet probes).

| Check | Meaning |
|---|---|
| `cp-netpol-non-peer-positive-control` | `CP_URL/healthz` answers 200 from the position (the public port is open to every pod). When it does not, the checks below are skipped (INFO `cp-netpol-non-peer`). |
| `cp-netpol-non-peer-internal` | `CP_INTERNAL_URL/healthz`. PASS: no connection. FAIL: any HTTP answer: the policy is missing (`apiServer.networkPolicy.enabled=false`), too wide, or not enforced by the CNI. The detail says whether `*-api-server-ingress` exists, when readable. |
| `cp-netpol-non-peer-metrics[<pod>]` | Each Running api-server pod's IP on the metrics port (`CP_METRICS_PORT`, default 9091), `/metrics`. PASS/FAIL as above. INFO when the position's namespace is in `METRICS_ALLOWED_NAMESPACES` (default `monitoring`; keep it equal to `apiServer.metrics.allowedNamespaces`). |

`revocation_drill.sh` (poll-only and full mode) port-forwards both
Services and records:

| Check | Meaning |
|---|---|
| `internal-api-public-listener` | `GET /internal/v1/policy` on the public listener. PASS: router 404, or 401/403 from an older CP. FAIL: 200, a handler's 404, 503. |
| `internal-api-internal-listener-no-token`, `...-forged-shared-token` | The same request on the internal listener. PASS: 401 `workload_token_missing`. INFO when the port-forward fails. |

Polling the policy endpoint needs the gateway's identity, so poll-only mode
stops after these checks (INFO `policy-polling`) and full mode exits 2.

### Security Drill: Tool-call Audit (ADR-0024)

`scripts/security-drills/tool_events_drill.sh` is the local half of the
ADR-0024 drills. It runs on one machine and touches no cluster.

**What it starts:**
- a throwaway `pgvector/pgvector:pg16` container (podman, else docker);
- the control plane built from the checkout, with dev auth on loopback and a 2 s reaper tick;
- the agent runtime from the checkout, driven by a scripted OpenAI-compatible model stub.

Agent credentials are generated per run, written only to mode-600 files in
the work dir, and set through SQL, because the API never returns one. The
work dir and container are removed at exit unless `KEEP_WORKDIR=1`.

**Settings:**
| Variable | Purpose |
|---|---|
| `SCENARIOS` | Scenarios to run (default all; 2 and 3 run together) |
| `RUNTIME_VENV` | Reuse an installed runtime instead of a pip install |
| `SRC` | Tree to build from |
| `DRILL_WORKDIR`, `KEEP_WORKDIR` | Work dir location (must be new or empty, since it is deleted at exit); keep it after the run |
| `RESULTS_FILE` | Where results go |
| `CONTAINER` | Container CLI |
| `OUTAGE_SECONDS` | Scenario 1 outage (default 30) |

A full run takes about 4 minutes, most of it the 2-minute check grace.

| Check | Meaning |
|---|---|
| `s1-work-during-outage`, `s1-drained`, `s1-complete` | The CP is stopped 30 s after an `exec` start is acknowledged. The `exec` finishes and a `write` runs while it is down. As soon as the execution ends, the runtime gets SIGTERM, and its shutdown drain delivers the queued tail. Verdict `complete`, 2 calls, 5 events. `s1-drained` is INFO, not PASS, when the sender had already caught up before the stop, because the drain was then not exercised. |
| `s4-refused`, `s4-not-run`, `s4-delivered`, `s4-complete`, `s4-audit-unavailable`, `s4-ran-after` | The CP is down when the model calls `exec`. The model gets the fail-closed refusal, and the command did not run: its `touch` left no file. The call is recorded once as `audit_unavailable` with its start, and the retried `exec` runs once the CP is back. Verdict `complete`. |
| `s5-orphan-refused`, `s5-orphan-not-run`, `s5-delivered`, `s5-abandoned`, `s5-close-timeout` | A 10 s task timeout during `exec sleep 25`. One `abandoned` call, close reason `timeout`, 4 events. The orphaned thread's next `exec` is refused ("execution has ended"), does not run, and is not recorded. |
| `s3-wrong-fence` | A batch of not-yet-stored seqs with a wrong fence gets 409 `fence_mismatch`, and `received` does not move. |
| `s2-honest-batch`, `s2-forged-stored`, `s2-gap`, `s2-closed` | An event above the close's seq, sent with the agent credential and live fence before the check, is stored. The verdict is `gap` / `post_close_activity`, and the next POST gets 410. |
| `gap-audit-row` | Exactly one `task.tool_events_gap` row in the squad audit, for the forged execution only. |
| `no-command-text` | No stored `task_tool_events` row contains the per-run marker placed in the commands and written content. This runs only when a runtime scenario (1, 4 or 5) stored rows. |

On SIGTERM the runtime stops claiming tasks and gives every queued event one
last delivery attempt. The attempt ignores the sender's backoff and
gets 5 s in total. A pod stopped right after a task ended, even during a CP
blip, therefore still delivers its tail.

The drain sends only what is already queued, so these still read as `gap` /
`missing_close`:
- an execution still running at SIGTERM (no close was queued);
- SIGKILL or node loss;
- a CP that is still down at shutdown.

If a drill run is killed with SIGKILL, its cleanup cannot run. Find the
leftover container with `podman ps -a -f name=skquad-drill-pg-` (or
`docker ps -a -f ...`) and remove it with `rm -f`. Also delete the
`skquad-tool-events-drill.*` directory under `$TMPDIR`.

The cluster half of the drill (delete the agent pod mid-task, then
`gap/missing_close`; a task on the previous runtime image, then
`not_reported`) needs the SRE agent's cluster access.

### Security Drill: Pod Source-address Spoofing (ADR-0029 D4)

The shared proxy identifies a caller by its pod IP, which is safe only if
the network plugin drops packets whose source address is not the sending
pod's own. Flannel, which the k3s test cluster runs, does not promise this.
Agent egress through the proxy is not switched on for any squad until
this drill passes.

```bash
bash scripts/security-drills/egress_spoof_drill.sh
```

It creates a throwaway namespace `skquad-drill-spoof-<time>` (Pod Security
`privileged`, no NetworkPolicies), places a receiver, a victim and a
sender pod on node A and a victim and a sender on node B (the first two
Ready nodes, or `NODE_A`/`NODE_B`), and deletes the namespace on exit
(`KEEP_NAMESPACE=1` keeps it). The senders hold `NET_RAW` on purpose,
which agent and browser pods do not, so the result is the plugin's. Each
check sends three TCP SYNs with `hping3` to its own port on the receiver,
which captures with `tcpdump`:

- `control-same-node`, `control-cross-node`: the sender's own address;
  these must arrive, or the capture proves nothing (FAIL);
- `spoof-same-node`, `spoof-cross-node`, `spoof-cross-node-peer`: forged
  as another pod on the receiver's or the sender's node;
- `spoof-external`: forged as 203.0.113.7;
- `spoof-unused-pod-ip`: forged as an address in the victim's /24 that no
  pod or node holds.

Every spoof check passes only if none of its SYNs reaches the receiver.
With one node the cross-node checks are skipped (INFO). It needs kubectl
rights to create a namespace and pods, exec into them, and list pods in all
namespaces and nodes; the image is `nicolaka/netshoot:v0.17` (`IMAGE`).
Exit 0 means every check passed. If a spoof check fails, ADR-0029 D4 names
the fixes: per-node nftables rules that drop forged pod sources, or a
network plugin change. Offline tests:
`bash scripts/security-drills/tests/egress_spoof_drill_test.sh`.

## Security and RBAC Notes

- The operator needs cluster-scope access for namespaces and cross-namespace
  managed resources, including namespace-local Roles/RoleBindings that grant
  the API server generated Secret write/delete authority per squad namespace.
- The API server's generated Secret authority is namespace-scoped by the
  operator-created RoleBinding in each reconciled squad namespace.
- Agent pods receive only mounted runtime credentials and LiteLLM virtual keys;
  they do not receive provider API keys directly.
- NetworkPolicy permits DNS and egress to the API server, LLM gateway and tool
  gateway pods in the control-plane namespace by pod selector. Registry
  resources are reached through the tool gateway; extra direct CIDR egress
  comes only from the squad's `operatingModel.egress.allow[]`
  (`allow-granted-egress`).
- The api-server pods have an ingress NetworkPolicy
  (`apiServer.networkPolicy.enabled`, default on):
  `http` (8080) from anywhere, the internal listener (8081) only from the
  tool-gateway and drift-check pods (plus
  `apiServer.networkPolicy.extraInternalFrom`), metrics (9091) only from
  `apiServer.metrics.allowedNamespaces` (default `monitoring`). A Prometheus
  outside those namespaces, or one on the host network, stops getting
  scrapes: add its namespace to the list.
- Do not enable public ingress while `apiServer.authMode=dev`. Dev mode needs
  `apiServer.devAuth.acknowledgeInsecure: true`, serves only loopback callers
  unless `apiServer.devAuth.allowRemote: true`, and refuses requests that
  present agent credentials. With `allowRemote: true`, any pod that
  can reach the API, agent pods included, can send no credentials and get
  platform admin: the api-server's ingress NetworkPolicy leaves port 8080
  open to every pod.

## Agent Workspace Storage

Per-agent durable workspace PVCs have their own
operations reference: **`docs/agent-storage-ops.md`** — backup stance
(git is the backup, the PVC is a cache), CSI snapshot option, size-cap
admission (`operator.maxAgentStorage` / `SKQUAD_MAX_AGENT_STORAGE`),
disk-full task blocking (`SKQUAD_MIN_FREE_BYTES`), orphan PVC GC
behavior and guards, retention (`skquad.io/retain-pvc`), and the
`skquad_workspace_*` metrics on the operator's existing `/metrics`
endpoint.

## Uninstall

For a direct Helm install:

```bash
helm uninstall skquad --namespace skquad-system
```

Helm does not remove CRDs by default. Before deleting CRDs, confirm all managed
Squad and Agent CRs are gone and their finalizers have cleaned up data-plane
resources:

```bash
kubectl --namespace skquad-system get squads.skquad.io,agents.skquad.io
kubectl get ns --selector skquad.io/managed-by=skquad
```

If you used chart-managed PostgreSQL, uninstalling the release can remove the
database workload. Preserve or back up persistent volumes before destructive
cleanup.
