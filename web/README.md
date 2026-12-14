This is a [Next.js](https://nextjs.org) project bootstrapped with [`create-next-app`](https://nextjs.org/docs/app/api-reference/cli/create-next-app).

## Getting Started

First, run the development server:

```bash
npm run dev
# or
yarn dev
# or
pnpm dev
# or
bun dev
```

Open [http://localhost:3000](http://localhost:3000) with your browser to see the result.

Pages live under `src/app/` (e.g. `src/app/page.tsx`). The page auto-updates as you edit the file.

```bash
npm ci
npm run dev     # http://localhost:3000
npm test        # vitest
npm run build
```

### Reaching the skquad API

- **Dev or token auth mode:** the browser calls the API at
  `NEXT_PUBLIC_SKQUAD_API_BASE_URL` (default `/api/v1`, same origin). The
  chart's ingress routes `/api` to the API server. Under `npm run dev`, set
  `SKQUAD_API_BASE_URL` (e.g. `http://127.0.0.1:8080/api/v1`, a
  `kubectl port-forward` of the api-server) and `next dev` forwards `/api/v1`
  to it (S-394, `src/lib/devApiRewrites.ts`; never in a production build).
  Through a port-forward the API sees a loopback caller, so dev auth mode
  works without `apiServer.devAuth.allowRemote`. Headers and cookies pass
  through unchanged, and only http and https upstreams are accepted. The
  dev server then bridges to a dev-admin API, so anyone who can reach it is
  a platform admin: run `npm run dev -- -H 127.0.0.1`. Without it a bare
  `npm run dev` serves no `/api/v1`, and the control plane sends no CORS
  headers, so a cross-origin API URL does not work from the browser either.
- **OIDC mode** (all of `SKQUAD_OIDC_ISSUER`, `SKQUAD_OIDC_CLIENT_ID`,
  `SKQUAD_OIDC_CLIENT_SECRET` and `SKQUAD_OIDC_REDIRECT_URL` set): the app
  handles the login itself and sends every API call through its server-side
  `/proxy` route, which forwards to `SKQUAD_API_BASE_URL` (default
  `http://localhost:8090/api/v1`; set it to your API, e.g.
  `http://127.0.0.1:8080/api/v1`).

This project uses [`next/font`](https://nextjs.org/docs/app/building-your-application/optimizing/fonts) to automatically optimize and load [Geist](https://vercel.com/font), a new font family for Vercel.

## Learn More

To learn more about Next.js, take a look at the following resources:

- [Next.js Documentation](https://nextjs.org/docs) - learn about Next.js features and API.
- [Learn Next.js](https://nextjs.org/learn) - an interactive Next.js tutorial.

You can check out [the Next.js GitHub repository](https://github.com/vercel/next.js) - your feedback and contributions are welcome!

## Deploy on Vercel

The easiest way to deploy your Next.js app is to use the [Vercel Platform](https://vercel.com/new?utm_medium=default-template&filter=next.js&utm_source=create-next-app&utm_campaign=create-next-app-readme) from the creators of Next.js.

Check out our [Next.js deployment documentation](https://nextjs.org/docs/app/building-your-application/deploying) for more details.
