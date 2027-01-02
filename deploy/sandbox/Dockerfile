# General-purpose sandbox image for Mini Workflow agent runs.
# Build:
#   docker build -t wb-sandbox:v1.5.0 -f deploy/sandbox/Dockerfile deploy/sandbox
# The runtime mounts a per-run workspace at /workspace, runs as the host UID/GID,
# with a read-only rootfs, tmpfs /tmp, no capabilities and network=none by default.
# Included runtimes: Go (copied from golang:1.24-bookworm), Node.js 24 + npm and
# DeepSeek Harness (dsh) 0.4.0-rc.2 for the development assistant.
# Repository cloning happens on the host; git is included because DSH/bash agents
# may inspect repository metadata or run verification commands that need it.
FROM node:24-bookworm-slim AS runtime

COPY --from=golang:1.24-bookworm /usr/local/go /usr/local/go

RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    bash git ca-certificates libstdc++6 \
  && rm -rf /var/lib/apt/lists/*

# Install DSH in the Linux glibc image so its prebuilt arm64/x64 native
# dependencies are selected at build time. Do not copy host node_modules.
RUN npm install -g @deepseek-ai/dsh@0.4.0-rc.2 --no-audit --no-fund \
  && npm cache clean --force \
  && dsh --version

COPY egress-proxy.mjs /usr/local/bin/wb-egress-proxy.mjs
RUN chmod 755 /usr/local/bin/wb-egress-proxy.mjs

ENV PATH=/usr/local/go/bin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    HOME=/tmp/wb-home \
    TMPDIR=/tmp \
    GOCACHE=/tmp/go-cache \
    GOMODCACHE=/tmp/go-mod \
    GOPATH=/tmp/go-path \
    NPM_CONFIG_CACHE=/tmp/npm-cache \
    DSH_TELEMETRY_DISABLED=1 \
    CI=true

WORKDIR /workspace
CMD ["sleep", "infinity"]
