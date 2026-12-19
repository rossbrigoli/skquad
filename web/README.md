# skquad Web App

The skquad console. It is a Next.js app (React, TypeScript) where people
manage squads, agents, tasks, resources and grants, chat with agents, and
review costs, audit and approvals. The design is described in
[`docs/web-app-ux.md`](../docs/web-app-ux.md).

## Pages

| Route | What it shows |
| --- | --- |
| `/dashboard` | Platform overview: usage and spend charts, provider status, platform health (needs attention, services, recent errors, storage). |
| `/inbox`, `/notifications` | Approvals and messages that need the user, and the notification feed. |
| `/squads` | The squads list. |
| `/squads/[id]` | A squad's home. Its sub-pages are `agents`, `board` (the task board), `tasks/[tid]`, `cost`, `prompt` (the squad's layered prompt) and `settings`. |
| `/squads/[id]/agents/[agentId]` | The agent page: chat, inbox, memory, scheduled jobs, routines, tools and grants, workspace, settings. |
| `/settings` | Platform settings: AI providers and models, the organization prompt and prompt templates, permissions, notification preferences, platform settings and diagnostics. `/settings/resources` holds the resource registry (MCP servers, tools, Git, REST, SSH). |
| `/costs` | Spend across squads and agents. |
| `/audit` | The audit log. |
| `/about` | Version and build. |

## Authentication and API access

The control plane can run in dev, token or OIDC auth mode. The web app follows
it.

**OIDC mode** is on when `SKQUAD_OIDC_ISSUER`, `SKQUAD_OIDC_CLIENT_ID`,
`SKQUAD_OIDC_CLIENT_SECRET` and `SKQUAD_OIDC_REDIRECT_URL` are all set.

- The app runs an authorization-code flow with PKCE against any compliant
  provider, such as Dex, Keycloak or Entra. The routes are `/auth/login`,
  `/auth/callback`, `/auth/logout` and `/auth/session`.
- It keeps the session in an encrypted cookie, sealed with
  `SKQUAD_SESSION_KEYS`. Without a usable key it refuses to issue or read
  sessions.
- The browser never calls the API directly. Every call goes through the
  server-side `/proxy` route, which adds the user's token and forwards to
  `SKQUAD_API_BASE_URL`.
- `/auth/breakglass` issues an admin session when break-glass access is
  enabled on the control plane.

**Dev or token mode.** The browser calls the API at
`NEXT_PUBLIC_SKQUAD_API_BASE_URL`, which defaults to `/api/v1` on the same
origin. The chart's ingress routes `/api` to the API server.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SKQUAD_API_BASE_URL` | `http://localhost:8090/api/v1` | Where the server-side proxy, and `next dev`, forward API calls. |
| `NEXT_PUBLIC_SKQUAD_API_BASE_URL` | `/api/v1` | The API base the browser uses outside OIDC mode. |
| `SKQUAD_OIDC_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET`, `_REDIRECT_URL` | unset | Turn on OIDC mode. |
| `SKQUAD_OIDC_SCOPES` | `openid profile email offline_access` | Requested scopes. |
| `SKQUAD_SESSION_KEYS` | unset | Session cookie keys, `kid:base64url-32-bytes[,kid:key...]`. The first key encrypts and every listed key decrypts. To rotate, add the new key first and drop the old one once its cookies have expired. |
| `SKQUAD_PUBLIC_BASE_URL` | unset | The public origin used for redirects. Without it the app falls back to the forwarded headers, the `Host` header, then the redirect URL's origin. |
| `SKQUAD_VERSION`, `SKQUAD_COMMIT` | empty | Build arguments shown on `/about`. |

## Develop

Use Node 22. Regenerate `package-lock.json` with npm 11, because older npm
versions drop fields that `npm ci` needs.

```sh
cd web
npm ci
npm run dev -- -H 127.0.0.1   # http://localhost:3000
npm test                      # vitest
npm run build
```

**Pointing `next dev` at an API server.** Set `SKQUAD_API_BASE_URL`, for
example `http://127.0.0.1:8080/api/v1` from a `kubectl port-forward` of the
api-server. `next dev` then forwards `/api/v1` to it.

- The forwarding happens only in the dev server, never in a production build
  (`src/lib/devApiRewrites.ts`).
- Headers and cookies pass through unchanged. Only http and https upstreams
  are accepted.
- Through a port-forward the API sees a loopback caller, so dev auth mode
  works without `apiServer.devAuth.allowRemote`.
- Anyone who can reach this dev server becomes a platform admin, which is why
  the command above binds to `127.0.0.1`.
- Without `SKQUAD_API_BASE_URL`, `npm run dev` serves no `/api/v1`. The
  control plane sends no CORS headers, so a cross-origin API URL does not
  work from the browser either.

**Tests.** Tests sit next to the code. `*.test.ts(x)` files run in Node, and
`*.jsdom.test.tsx` files render components in jsdom.

**Next.js version.** This app uses a recent Next.js whose APIs differ from
older releases. Read the guides in `node_modules/next/dist/docs/` before
changing framework code; [`AGENTS.md`](AGENTS.md) has the details.

## Layout

```
web/
├── src/app/          # routes (pages, /auth/*, /proxy)
├── src/components/   # UI components and their tests
├── src/lib/          # API client, auth, formatting, domain helpers
├── public/
├── Dockerfile        # production image: next start on port 3000
└── next.config.ts
```

## Build the image

```sh
docker build -t skquad-web web   # run from the repo root
```

## Token auth mode in a cluster

With `SKQUAD_API_FORWARD=true` (set by the chart when
`apiServer.authMode: token`), the web server forwards `/api/v1/*` to
`SKQUAD_API_BASE_URL`, passing the caller's `Authorization` header and adding
no credential of its own. `SKQUAD_TOKEN_HINT` is shown on the sign-in form.
The forwarder is off otherwise, and always off in OIDC mode. See
[ADR-0032](../docs/adr/0032-token-auth-mode.md).
