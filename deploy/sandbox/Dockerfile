# General-purpose sandbox image for Mini Workflow agent runs.
# Build:
#   docker build -t wb-sandbox:v1.4.2 -f deploy/sandbox/Dockerfile deploy/sandbox
# The runtime mounts a per-run workspace at /workspace, runs as the host UID/GID,
# with a read-only rootfs, tmpfs /tmp, no capabilities and network=none by default.
# Included runtimes: Go (golang:1.24-alpine), Node.js 22 + npm (copied from local
# node:22-alpine image). Repository cloning happens on the host, so git is not
# required inside the sandbox.
FROM node:22-alpine AS nodejs

FROM golang:1.24-alpine

COPY --from=nodejs /usr/local/bin/node /usr/local/bin/node
COPY --from=nodejs /usr/local/lib/node_modules /usr/local/lib/node_modules

RUN ln -sf ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
  && ln -sf ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
  && apk add --no-cache ca-certificates libstdc++

ENV HOME=/tmp/wb-home \
    GOCACHE=/tmp/go-cache \
    GOMODCACHE=/tmp/go-mod \
    GOPATH=/tmp/go-path \
    NPM_CONFIG_CACHE=/tmp/npm-cache \
    CI=true

WORKDIR /workspace
CMD ["sleep", "infinity"]
