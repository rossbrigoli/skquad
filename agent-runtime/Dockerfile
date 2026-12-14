FROM python:3.14-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1

WORKDIR /app
# S-441: apt-get upgrade takes the Debian security fixes published since the
# base image was built.
RUN apt-get update \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY pyproject.toml ./
COPY skquad_runtime ./skquad_runtime
# S7031: the pip/useradd and git-credential-helper setup steps are one
# RUN layer (consecutive RUNs are flagged).
RUN python -m pip install --upgrade pip "setuptools>=83.0.0" \
    && python -m pip install . \
    && python -m pip install --upgrade "setuptools>=83.0.0" \
    && useradd --create-home --uid 65532 --shell /usr/sbin/nologin skquad \
    # S-T6 (2026-11-04): every git invocation in this image authenticates to
    # the tool-gateway's git proxy through the agent-identity credential
    # helper (answers ONLY for the gateway host; upstream PATs stay
    # server-side). See skquad_runtime/git_credential.py.
    && printf '[credential]\n\thelper = skquad-git-credential\n' >> /home/skquad/.gitconfig \
    && ln -s /usr/local/bin/skquad-git-credential /usr/local/bin/git-credential-skquad-git-credential \
    && chown skquad:skquad /home/skquad/.gitconfig

USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["skquad-agent-runtime"]
