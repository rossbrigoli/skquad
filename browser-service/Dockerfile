# syntax=docker/dockerfile:1
# TG-6 browser-service (docs/tg6-browser-protocol.md).
#
# Base: official Playwright image (Chromium + deps preinstalled). Keep the tag
# equal to the playwright-core version in package-lock.json (now 1.65.2).
# A mismatch does NOT fail the launch (BROWSER_EXECUTABLE pins the bundled
# Chromium explicitly); it silently runs an older Chromium than the client
# expects. While Chromium runs without its sandbox (S-375), Chromium patch
# cadence is a primary control, so bump both together.
#
# TODO(TG-6 follow-up): pin the base by digest (@sha256:...) for reproducible
# builds; tracked in WORKLOG.md. Tag pin only for now.
ARG BASE_IMAGE=mcr.microsoft.com/playwright:v1.65.2-noble

# ---------- build: compile TypeScript (needs dev deps) ----------
FROM ${BASE_IMAGE} AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY tsconfig.json ./
COPY src ./src
COPY test ./test
RUN npm run build

# ---------- runtime: production deps only ----------
FROM ${BASE_IMAGE}
ENV NODE_ENV=production \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
    PORT=8090 \
    # playwright-core treats executablePath as a literal path (NOT a PATH
    # lookup), so the app default 'chromium' only works when an absolute
    # path is supplied — point it at the bundled Chromium symlink below.
    BROWSER_EXECUTABLE=/usr/local/bin/chromium
WORKDIR /app

COPY package.json package-lock.json ./
RUN npm ci --omit=dev && npm cache clean --force

COPY --from=build /app/dist ./dist

# The code default is BROWSER_EXECUTABLE=chromium (PATH lookup); expose the
# bundled Chromium that way.
RUN ln -sf "$(ls -d /ms-playwright/chromium-*/chrome-linux64 | head -n 1)/chrome" /usr/local/bin/chromium \
    && test -x /usr/local/bin/chromium

# Non-root runtime user (base image ships pwuser; force uid/gid 1000 so the
# chart's runAsUser: 1000 is deterministic).
RUN usermod -u 1000 pwuser && groupmod -g 1000 pwuser || true \
    && chown -R 1000:1000 /app

# S-375: make the node binary execute-only (root-owned, mode 0111). A
# process that execs a binary it cannot read is marked non-dumpable by the
# kernel, so other uid-1000 processes in the pod (e.g. a compromised
# Chromium renderer) cannot read Node's /proc/1/environ (which holds
# BROWSER_INTERNAL_TOKEN), memory or fds, nor ptrace it, even with
# kernel.yama.ptrace_scope=0. Nothing at runtime reads the binary; npm is
# only used above, as root, before this line.
RUN node_bin="$(readlink -f "$(command -v node)")" \
    && chown root:root "$node_bin" && chmod 0111 "$node_bin" \
    && ls -l "$node_bin"
USER pwuser

EXPOSE 8090
ENTRYPOINT ["node", "dist/src/server.js"]
