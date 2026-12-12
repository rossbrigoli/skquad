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
    BROWSER_EXECUTABLE=/usr/local/bin/chromium \
    # S-375: playwright-core's bundled ws tries require('bufferutil') and
    # require('utf-8-validate') (not installed). Skip them so module
    # resolution never falls through to a writable path.
    WS_NO_BUFFER_UTIL=1 \
    WS_NO_UTF_8_VALIDATE=1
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
# only used above, as root, before this line. Non-dumpable alone is not
# enough: see the ENTRYPOINT for the two other same-uid paths into Node.
RUN node_bin="$(readlink -f "$(command -v node)")" \
    && chown root:root "$node_bin" && chmod 0111 "$node_bin" \
    && ls -l "$node_bin"
USER pwuser

EXPOSE 8090
# S-375, two more same-uid paths into the token-holding Node process:
# - SIGUSR1: kill() needs only a matching uid, not dumpability, and Node
#   answers SIGUSR1 by opening an inspector on 127.0.0.1:9229 that can
#   evaluate code in the process. --disable-sigusr1 turns that off.
# - HOME: the chart sets HOME=/tmp (Chromium used to need it), which puts
#   /tmp/.node_modules and /tmp/.node_libraries on Node's module path, and
#   /tmp is writable by Chromium. Chromium now gets its own per-instance
#   HOME (browser.ts), so Node runs with a HOME nobody can write. Set here,
#   not in the chart, so it holds whichever chart version is deployed.
# env execs node, so node is still PID 1 and still non-dumpable.
ENTRYPOINT ["env", "HOME=/nonexistent", "node", "--disable-sigusr1", "dist/src/server.js"]
