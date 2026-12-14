# Python 3.13, not 3.14 (S-424): on 3.14, importing the generated Prisma client
# for litellm 1.113 (prisma/types.py, ~380k lines) takes about 55 s against 4 s
# on 3.13. The proxy, the Prisma toolchain check and `prisma migrate deploy`
# each import it, so a pod took over 3 minutes to start and idled at 1.3 GB.
FROM python:3.13-slim

# PRISMA_NODEENV_CACHE_DIR (S-424): one Node toolchain path for the build
# (root) and the runtime (uid 65532). Without it the build installs Node under
# /root, and every pod start downloads Node again before migrating (about 60 s,
# and it needs internet access).
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PRISMA_HOME_DIR=/home/skquad/.cache/prisma-python \
    PRISMA_NODEENV_CACHE_DIR=/home/skquad/.cache/prisma-python/nodeenv

WORKDIR /app
COPY pyproject.toml ./
COPY config.yaml /etc/skquad/config.yaml
COPY skquad_litellm_callbacks.py /app/skquad_litellm_callbacks.py
COPY vision_gate.py /app/vision_gate.py
# S7031: single RUN layer — apt deps and the pip/prisma build are merged so
# the image has one transient layer instead of two.
#
# S-441: apt-get upgrade takes the Debian security fixes published since the
# base image was built. npm is removed from the Node toolchain once `prisma py
# fetch` has installed the Prisma CLI: at runtime the CLI runs with node alone,
# and npm's bundled packages (tar, cross-spawn, ...) were most of the image
# scan's findings. The CI step "Prisma CLI is ready offline" checks this.
RUN apt-get update \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends ca-certificates libatomic1 \
    && rm -rf /var/lib/apt/lists/* \
    && python -m pip install --upgrade pip \
    && python -m pip install . \
    && useradd --create-home --uid 65532 --shell /usr/sbin/nologin skquad \
    && prisma generate --schema "$(python -c 'import litellm, os; print(os.path.join(os.path.dirname(litellm.__file__), "proxy", "schema.prisma"))')" \
    && HOME=/home/skquad python -m prisma py fetch \
    && rm -rf "$PRISMA_NODEENV_CACHE_DIR/lib/node_modules/npm" \
              "$PRISMA_NODEENV_CACHE_DIR/bin/npm" "$PRISMA_NODEENV_CACHE_DIR/bin/npx" \
    && HOME=/home/skquad prisma --version \
    && chown -R 65532:65532 /home/skquad

USER 65532:65532
EXPOSE 4000
ENTRYPOINT ["litellm"]
CMD ["--config", "/etc/skquad/config.yaml", "--host", "0.0.0.0", "--port", "4000"]
