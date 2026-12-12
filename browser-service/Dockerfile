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

# S-375 step 2: Chromium's binaries execute-only too. Chromium runs without
# its sandbox, all as uid 1000; a readable binary makes every Chromium
# process dumpable, so native code in one session's renderer could read or
# write another session's browser through /proc/<pid>/mem or ptrace
# (ptrace_scope=0 on the nodes). Non-dumpable is inherited by the zygote's
# forked renderers. Tested: pages render and screenshot normally, and a
# same-uid process gets EACCES on /proc/<pid>/maps and /mem of the browser
# and of its renderers.
# S-383: chrome_crashpad_handler MUST stay (deleting it, or replacing it
# with a no-op, makes Chromium FATAL-abort at launch: crashpad's
# posix_spawn treats a missing/uncooperative handler as fatal). It is also
# NOT flag-disableable: --disable-crashpad-for-testing aborts every network
# request (the S-375 drill failure) and --disable-crash-reporter is ignored
# by this build. The reaper therefore exempts the handler by exact
# /proc/<pid>/exe path (reaper.ts crashpadExePath); it dies with its
# browser via --monitor-self.
RUN cd /ms-playwright/chromium-*/chrome-linux64 \
    && for f in chrome chrome_crashpad_handler; do chown root:root "$f" && chmod 0111 "$f"; done \
    && ls -l chrome chrome_crashpad_handler

# S-375 step 2: tini as PID 1 reaps orphaned Chromium processes (Node is
# not an init) and forwards SIGTERM to Node, which then closes every
# Chromium and exits instead of sitting out the grace period. tini holds
# the container env (BROWSER_INTERNAL_TOKEN included) for the pod's
# lifetime, so it gets the same execute-only treatment as node.
RUN apt-get update \
    && apt-get install -y --no-install-recommends tini \
    && rm -rf /var/lib/apt/lists/* \
    && chown root:root /usr/bin/tini && chmod 0111 /usr/bin/tini \
    && ls -l /usr/bin/tini
USER pwuser

EXPOSE 8090
# S-375, two more same-uid paths into the token-holding Node process:
# - SIGUSR1: kill() needs only a matching uid, not dumpability, and Node
#   answers SIGUSR1 by opening an inspector on 127.0.0.1:9229 that can
#   evaluate code in the process. --disable-sigusr1 turns that off.
# - Module paths: the chart sets HOME=/tmp (Chromium used to need it),
#   which puts /tmp/.node_modules and /tmp/.node_libraries on Node's global
#   search path, and /tmp is writable by Chromium. --no-global-search-paths
#   drops those (and NODE_PATH).
# No env/sh wrapper anywhere in the chain: a readable wrapper binary would
# be dumpable, with the token in its environ, until it exec'd the next one.
# tini and node are both execute-only.
ENTRYPOINT ["/usr/bin/tini", "--", "node", "--disable-sigusr1", "--no-global-search-paths", "dist/src/server.js"]
