FROM node:22-alpine AS build
WORKDIR /app

# S-141: release identity (e.g. 0.1.100 + commit SHA) passed in by the Images
# workflow. next.config.ts re-exports these as NEXT_PUBLIC_* so they are inlined
# into the bundle at build time.
ARG SKQUAD_VERSION=""
ARG SKQUAD_COMMIT=""

ENV NEXT_TELEMETRY_DISABLED=1 \
    SKQUAD_VERSION=${SKQUAD_VERSION} \
    SKQUAD_COMMIT=${SKQUAD_COMMIT}

COPY package.json package-lock.json ./
RUN npm ci

COPY . .
RUN npm run build

FROM node:22-alpine
WORKDIR /app

ENV NODE_ENV=production \
    NEXT_TELEMETRY_DISABLED=1 \
    PORT=3000

COPY package.json package-lock.json ./
# S-441: after installing the app's dependencies, drop the package managers
# the runtime never uses (npm, npx, corepack, yarn): npm's bundled packages
# (tar, cross-spawn, ...) were most of the image scan's findings for web. The
# container starts `next` directly instead of through `npm run start`.
# --ignore-scripts: no runtime dependency has an install script (only the
# dev-only fsevents does), so this changes nothing today and keeps a
# future dependency's install script out of the runtime image.
RUN npm ci --omit=dev --ignore-scripts && npm cache clean --force \
    && apk upgrade --no-cache \
    && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack \
              /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack \
              /opt/yarn-v* /usr/local/bin/yarn /usr/local/bin/yarnpkg /root/.npm

COPY --from=build /app/.next ./.next
COPY --from=build /app/src ./src
# S-123: public/ holds the brand logo + favicon assets served by next start;
# without this COPY they 404 in the runtime image.
COPY --from=build /app/public ./public
RUN addgroup -S skquad -g 65532 \
    && adduser -S skquad -u 65532 -G skquad

USER 65532:65532
EXPOSE 3000
CMD ["node_modules/.bin/next", "start"]
