# gitops-service (GP-1) — ⚠️ RETIRED reference integration (ADR-0019)

> **Status (2026-12-08, ADR-0019): RETIRED from the deploy path.** The platform must be
> CD-tool-agnostic (a client may run Flux, not ArgoCD), so no tool-specific service may
> sit in a critical path. The reference deployment ships `gitopsService.enabled=false`;
> owner steps (PAT secret, CP registration, agent grant) are void — do not provision.
> The governed deploy path is the generic **git resource write grant** (gateway git
> proxy, per-agent credential) + policy at the git boundary (push-ref policy in the
> proxy; repo-side branch protection/CODEOWNERS where the host offers it). Code remains
> in-tree as a reference only; no new features. See `docs/adr/0019` and
> `GOVERNED-PARITY-PLAN.md` §GP-1b.

Governed deploy path for skquad agents: **promote → PR → ArgoCD** —
without giving any agent repo-wide write or host kubectl.

Second instance of the build-service pattern: a small in-cluster
service holding the k3s-cluster write credential (never exposed to
agents), exposed to agents only as the `skquad-gitops-service` rest
resource through the tool-gateway, with per-agent principals (TG-4c).

## Why not just widen github-rest?

A contents:write PAT on k3s-cluster is repo-wide: it cannot express
"only the `toolGateway:` tag line of `apps/app-skquad.yaml`". The
service enforces component→file→key policy, tag format, per-principal
allowlists, auto-merge scope, and audits every decision — a PAT cannot.
(Rejected alternative, see GOVERNED-PARITY-PLAN.md §GP-1.)

## API (via gateway rest resource)

```
POST /promote   {"component":"tool-gateway","tag":"0.1.413"}
GET  /status/{pr}
GET  /healthz
```

Flow: validate component (global allowlist ∧ principal allowlist) →
read the allowlisted file at main → rewrite exactly one `tag:` line
under the component's image key → commit on a `gitops/promote-*`
branch → open PR → squash-merge **only** if the component is
`auto_merge: true`; otherwise the PR waits for owner review. Deny:
unknown component → 403 `unknown_component` + audit event.

v1 promotes by **tag only** (the skquad chart pins images by tag;
`digest` requests are rejected with `digest_unsupported`).

## Governance invariants

- The component allowlist in `config.yaml` IS the policy; empty = boot
  failure (fail-closed). Files/keys are validated (no traversal).
- Principals (`principals.json`, same shape as build-service): token
  hashes (base64 RawStd sha256, gateway-compatible) + per-principal
  `components_allow`. Empty allowlist = deny everything.
- The GitOps PAT lives in a mounted file the service never returns or
  logs. Audit events (stdout JSON) carry decisions, principals,
  components, tags, PR numbers — never secrets.
- The service has no Kubernetes RBAC at all and no inbound path from
  agents except through the gateway.

## Deploy

Chart: `charts/skquad` `gitopsService.*` (namespace `skquad-gitops`).
Out-of-band Secrets (platform admin, like build-service):
- `gitops-service-github-token` key `token` — fine-grained PAT,
  k3s-cluster `contents:write` only.
- `gitops-service-principals` key `principals.json`.

CP registration (owner, UI): register rest resource
`skquad-gitops-service` → `http://skquad-gitops-service.skquad-gitops.svc.cluster.local:8080`,
auth bearer; provision per-agent credentials; grant to agents.
