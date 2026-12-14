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
# The base is pinned by digest for reproducible builds (S-414): the digest
# of the tag's multi-arch index (amd64 + arm64). The tag stays for readers;
# with a digest present it is not used to resolve. On a bump, take the new
# index digest with:
#   skopeo inspect --raw docker://mcr.microsoft.com/playwright:<tag> | sha256sum
ARG BASE_IMAGE=mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5

# ---------- build: compile TypeScript (needs dev deps) ----------
FROM ${BASE_IMAGE} AS build
WORKDIR /app
COPY package.json package-lock.json ./
# No dependency needs an install script (package-lock: no hasInstallScript),
# so none may run.
RUN npm ci --ignore-scripts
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
RUN npm ci --omit=dev --ignore-scripts && npm cache clean --force

COPY --from=build /app/dist ./dist

# One RUN for the runtime hardening below (fewer layers); each step keeps
# its reasoning.
#
# 1. The code default is BROWSER_EXECUTABLE=chromium (PATH lookup); expose
#    the bundled Chromium that way.
#
# 2. Non-root runtime user (base image ships pwuser; force uid/gid 1000 so
#    the chart's runAsUser: 1000 is deterministic).
#
# 3. S-375: make the node binary execute-only (root-owned, mode 0111). A
#    process that execs a binary it cannot read is marked non-dumpable by
#    the kernel, so other uid-1000 processes in the pod (e.g. a compromised
#    Chromium renderer) cannot read Node's /proc/1/environ (which holds
#    BROWSER_INTERNAL_TOKEN), memory or fds, nor ptrace it, even with
#    kernel.yama.ptrace_scope=0. Nothing at runtime reads the binary; npm
#    is only used above, as root, before this point. Non-dumpable alone is
#    not enough: see the ENTRYPOINT for the two other same-uid paths into
#    Node.
#
# 4. S-375 step 2: Chromium's binaries execute-only too. Chromium runs
#    without its sandbox, all as uid 1000; a readable binary makes every
#    Chromium process dumpable, so native code in one session's renderer
#    could read or write another session's browser through /proc/<pid>/mem
#    or ptrace (ptrace_scope=0 on the nodes). Non-dumpable is inherited by
#    the zygote's forked renderers. Tested: pages render and screenshot
#    normally, and a same-uid process gets EACCES on /proc/<pid>/maps and
#    /mem of the browser and of its renderers.
#
# 5. S-375 step 2: tini as PID 1 reaps orphaned Chromium processes (Node is
#    not an init) and forwards SIGTERM to Node, which then closes every
#    Chromium and exits instead of sitting out the grace period. tini holds
#    the container env (BROWSER_INTERNAL_TOKEN included) for the pod's
#    lifetime, so it gets the same execute-only treatment as node.
RUN chrome_dir="$(ls -d /ms-playwright/chromium-*/chrome-linux64 | head -n 1)" \
    && ln -sf "$chrome_dir/chrome" /usr/local/bin/chromium \
    && test -x /usr/local/bin/chromium \
    && { usermod -u 1000 pwuser && groupmod -g 1000 pwuser || true; } \
    && chown -R 1000:1000 /app \
    && node_bin="$(readlink -f "$(command -v node)")" \
    && chown root:root "$node_bin" && chmod 0111 "$node_bin" \
    && ls -l "$node_bin" \
    && for f in "$chrome_dir/chrome" "$chrome_dir/chrome_crashpad_handler"; do \
         chown root:root "$f" && chmod 0111 "$f"; \
       done \
    && ls -l "$chrome_dir/chrome" "$chrome_dir/chrome_crashpad_handler" \
    && apt-get update \
    && apt-get upgrade -y \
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
