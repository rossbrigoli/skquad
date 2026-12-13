# ADR-0020: build-service Retired — Image Builds Belong to Client CI

## Status

Accepted (2026-12-11). Supersedes the MIG-8/S-314 delivery decision for the
`build-service` component (the Terminal-as-a-Service governance pattern of
`docs/tool-gateway.md` §6.6 remains valid for other capabilities).

## Context

MIG-8 (S-314) delivered `build-service`: an in-cluster REST service that turns
"governed build requests" from agents into kaniko Jobs, so an agent can build
and publish a container image for its project without holding registry or
docker-daemon credentials. It shipped opt-in (`buildService.enabled`, default
false), with destination/host allowlists, per-agent principals, and full
chart plumbing (deployment, RBAC, NetworkPolicy, dedicated namespace).

Reasons to reconsider:

1. **No consumer.** In 22 days deployed in the reference lab the service ran
   with zero observed builds. No in-repo component calls `/api/v1/builds`;
   the only intended consumers were tenant agents via a `rest` grant, and no
   tenant (including the lab) created one.
2. **It duplicates the CI path and weakens deploy governance.** skquad's own
   images are built by CI (`.github/workflows/images.yml`), not by
   build-service. The platform's deploy-governance model (ADR-0019 and the
   push-ref policy work) deliberately funnels everything toward a single,
   auditable git boundary. A second, agent-initiated path straight to a
   container registry runs counter to that: two paths to a tag, two threat
   models to defend.
3. **Genericity principle.** ADR-0019 established that toolchain-specific
   machinery must not sit in the platform's critical path. The same logic
   applies to *build* machinery: image production is the client's CI
   responsibility. Clients without container workloads get dead services;
   clients with CI won't use it.
4. **Attack surface without payoff.** kaniko Jobs execute attacker-influenced
   Dockerfiles with service-held registry credentials. Even allowlisted, that
   is a supply-chain and exfiltration surface maintained for a feature nobody
   uses.

## Decision

Retire `build-service`:

- Delete the `build-service/` module (service, runner, governance packages).
- Delete its chart templates (`build-service-*`), `values.yaml` blocks
  (`image.buildService`, `buildService`, syncConfig entry) and `_helpers.tpl`
  defines.
- Remove it from CI (`ci.yml` job, `images.yml` image component,
  `dependabot.yml` directory).
- Remove the platform-prompt pointer ("belongs to CI or build-service" →
  "belongs to CI") and update `docs/ci-offload.md` accordingly.
- Deployments: remove the `buildService` values block from the deployment's
  GitOps app; the `skquad-builds` namespace and its RBAC disappear on sync.
  Out-of-band secrets (`agent-builds-registry-creds`,
  `build-service-principals`) can be deleted by the admin at leisure.

## Consequences

- Agents get exactly one governed path to a build: push to git (subject to
  the git-proxy push-ref policy) and let the client's CI build it. The
  platform prompt already directs long work to CI.
- The "agent builds an image without registry credentials" capability is
  removed. If it is ever needed as a product feature, it must return as an
  **optional module with a declared consumer, a threat model, and no
  platform-prompt advertising** — the code is preserved in git history at
  the retirement commit.
- One less service, RBAC set, NetworkPolicy and image in every install.

## Alternatives Considered

- **Keep as optional module (chart flag off by default).** Rejected: still
  ships dead code, an image pipeline and docs for an unused capability; the
  platform prompt would keep advertising it.
- **Keep and find a consumer (e.g. governed custom-flavor builds).** Rejected
  for now: agent-flavor images ([ADR-0018, agent flavors](0018-agent-flavors.md)) are admin-provisioned via the
  chart's flavor map; there is no demand for agent-initiated flavor builds.
- **Status quo.** Rejected: governance inconsistency plus live attack surface.
