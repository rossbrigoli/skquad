# S-326 (PARITY-P1b): "full" agent flavor — the base agent-runtime
# (python:3.11-slim + git + skquad runtime) plus Node 22 LTS (npm) and a
# Go toolchain, so flavor agents can run npm/go locally instead of
# relying solely on CI.
#
# Per ADR-0018 a flavor image is built FROM the skquad agent-runtime
# image: it carries the skquad runtime, the non-root uid 65532, and the
# gateway git credential helper (~/.gitconfig from the base image).
# Nothing here changes egress or grants — flavor is a capability knob.
#
# BASE_IMAGE is set by CI (.github/workflows/images.yml, job
# build-flavor-full) to the skquad-agent-runtime image of the SAME
# release version (the flavor build runs after the matrix build).
# The default only exists for local/manual builds.
ARG BASE_IMAGE=ghcr.io/rossbrigoli/skquad-agent-runtime:latest
# Toolchain upstream images, pinned by version tag:
#   node:22        - current Node LTS line (npm ships with it).
#   golang:1.26.11 - matches the control-plane go.mod `toolchain`
#                    directive (go 1.26.8 / toolchain go1.26.11), so
#                    `go build` never needs to download a toolchain.
# Supply-chain pinning of the published flavor image itself happens at
# the chart level (agentFlavors entries are digest-pinned), per ADR-0018.
#
# buildkit forbids variable expansion in COPY --from, so the toolchain
# images are pulled as named stages first (workaround per buildkit docs).
ARG NODE_IMAGE=node:22
ARG GO_IMAGE=golang:1.26.11

FROM ${NODE_IMAGE} AS nodeimg
FROM ${GO_IMAGE} AS goimg

FROM ${BASE_IMAGE}

USER 0

# Node 22 LTS + npm, copied from the official node image. COPY from an
# image dereferences symlinks (buildah), and the node image's npm/npx/
# corepack entries in /usr/local/bin are symlinks into
# /usr/local/lib/node_modules — so copy only the real `node` binary and
# (re)create the tool symlinks by hand against the copied module tree.
COPY --from=nodeimg /usr/local/bin/node /usr/local/bin/node
COPY --from=nodeimg /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -sf ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -sf ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
    && ln -sf ../lib/node_modules/corepack/dist/corepack.js /usr/local/bin/corepack

# Go toolchain. /usr/local/go is self-contained (same debian glibc base).
COPY --from=goimg /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:${PATH}

# Git credential helper compatibility shim (S-326 finding): the base
# image configures `credential.helper = skquad-git-credential`, but git
# resolves a bare helper name to the subcommand
# `git-credential-<name>` — which does not exist, so a plain
# `git clone` against the gateway git proxy fails to authenticate
# (base-image bug, affects ALL agents; needs a separate fix in the base
# Dockerfile or pyproject entry point). Until then, expose the helper
# under the name git actually looks for.
RUN ln -s /usr/local/bin/skquad-git-credential /usr/local/bin/git-credential-skquad-git-credential

USER 65532:65532

# Fail the build fast if any copy drifted or the base runtime broke.
# Runs as the unprivileged skquad user (inherited USER 65532).
RUN node -v && npm -v && go version && git --version && python3 --version \
    && command -v skquad-agent-runtime
