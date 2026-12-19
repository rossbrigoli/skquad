# ADR-0032: Token sign-in mode with Kubernetes ServiceAccount tokens

- **Status:** Proposed.
- **Date:** 2026-12-19
- **Builds on:** [ADR-0021](0021-cp-internal-workload-identity.md) (TokenReview,
  its cache and rate limit).

## Context

`apiServer.authMode` offers `oidc`, which needs an identity provider, and
`dev`, which has no login. A first install without an identity provider must
pick `dev`. Dev mode serves loopback callers only, so the in-cluster web app
cannot use it without `devAuth.allowRemote`, which makes every pod that
reaches the API a platform admin.

## Decision

Add `token` mode, in the style of Headlamp:

1. The caller presents a ServiceAccount token bound to a dedicated audience
   (`SKQUAD_TOKEN_AUTH_AUDIENCE`, default `skquad-console`), for example from
   `kubectl create token`.
2. The control plane validates it with a TokenReview and admits only the
   exact usernames in `SKQUAD_TOKEN_AUTH_ADMINS`, as `platform_admin`. No
   wildcards, groups or other roles.
3. The chart creates `<fullname>-admin` with no RBAC and lists it.
4. The web forwards `/api/v1` to the API (`SKQUAD_API_FORWARD=true`), passing
   the caller's `Authorization` header and adding no credential, so a
   port-forward of the web Service is enough.

The mode fails closed: it needs Kubernetes, at least one admin and an
audience different from the internal one; a TokenReview error answers 503.
Requests with agent credentials are refused. Break-glass is still checked
first. The chart's existing TokenReview ClusterRole covers the permission.

## Consequences

- Whoever may create `serviceaccounts/token` in the release namespace can
  sign in as platform admin. That is already close to full control of the
  install.
- A token is accepted until it expires. A verified token is cached for up to
  60 s, so deleting the ServiceAccount takes effect within that time.
- The audience keeps the token useless against the Kubernetes API, and keeps
  gateway tokens useless at the console.
- The console keeps the pasted token in browser local storage, as token mode
  in the web already does. Use short durations.
- TokenReview cache misses are rate limited per source. Behind the web
  forwarder all browsers share the web pod's address, so someone who floods
  forged tokens through the web can delay new sign-ins (503). Tokens already
  cached are still served.
- The web forwards every `/api/v1` path, as the chart's ingress does; the API
  authenticates each one.
- One shared ServiceAccount means one user in the audit trail. List one
  ServiceAccount per person with `apiServer.tokenAuth.additionalAdmins`.
- Images older than this change refuse to start in `token` mode. No other
  mode renders anything new.

## Alternatives

- **A static admin token in a Secret:** long-lived and needs its own rotation.
- **Break-glass only:** an emergency path with one password, not for daily use.
- **Widen dev mode:** keeps an unauthenticated admin API.
