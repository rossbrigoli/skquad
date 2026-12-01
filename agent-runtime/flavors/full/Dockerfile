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
FROM ${BASE_IMAGE}

# Toolchain upstream images, pinned by version tag:
#   node:22        — current Node LTS line (npm ships with it).
#   golang:1.26.11 — matches the control-plane go.mod `toolchain`
#                    directive (go 1.26.8 / toolchain go1.26.11), so
#                    `go build` never needs to download a toolchain.
# Supply-chain pinning of the published flavor image itself happens at
# the chart level (agentFlavors entries are digest-pinned), per ADR-0018.
ARG NODE_IMAGE=node:22
ARG GO_IMAGE=golang:1.26.11

# Node 22 LTS + npm, copied from the official node image. In that image
# npm/npx/corepack are symlinks into /usr/local/lib/node_modules, so the
# binaries and the module tree must be copied together. /usr/local/bin
# merges with the base image's (python) entries — no name collisions.
COPY --from=${NODE_IMAGE} /usr/local/bin/node /usr/local/bin/
COPY --from=${NODE_IMAGE} /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /usr/local/bin/
COPY --from=${NODE_IMAGE} /usr/local/lib/node_modules /usr/local/lib/node_modules

# Go toolchain. /usr/local/go is self-contained (same debian glibc base).
COPY --from=${GO_IMAGE} /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:${PATH}

# Fail the build fast if any copy drifted or the base runtime broke.
# Runs as the unprivileged skquad user (inherited USER 65532).
RUN node -v && npm -v && go version && git --version && python3 --version \
    && command -v skquad-agent-runtime
