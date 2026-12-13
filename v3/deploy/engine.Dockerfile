# syntax=docker/dockerfile:1
# FileBridge 3.0 engine: Go core with the Vue UI embedded.
# Build context is the v3 directory:  docker build -f deploy/engine.Dockerfile v3
#
# Base images use moving tags on purpose (owner's decision); every rebuild picks up
# the current Node, Go and Debian stable. Rebuild and rerun the checks after a
# base image changes rather than assuming the last result still holds.

FROM node:latest AS ui
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci
COPY ui/ ./
# The UI builds into ../internal/webui/dist, where the Go embed expects it.
RUN mkdir -p /src/internal/webui && npm run build

FROM golang:latest AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=ui /src/internal/webui/dist internal/webui/dist
# The SQLite driver is pure Go, so the binary needs no C library.
# The published version (the release tag) is stamped in; a local build says 3.0.0-dev.
ARG VERSION=3.0.0-dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/TeeJS/filebridge/v3/internal/model.Version=${VERSION}" \
    -o /out/filebridge ./cmd/filebridge

FROM debian:stable-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/filebridge /usr/local/bin/filebridge
# Everything FileBridge keeps lives under one mounted folder, /config.
ENV FILEBRIDGE_DATA_DIR=/config/state \
    FILEBRIDGE_KEY_FILE=/config/keys/state.key \
    FILEBRIDGE_ADMIN_TOKEN_FILE=/config/keys/admin.token \
    FILEBRIDGE_WORKER_TOKEN_FILE=/config/worker/worker.token \
    FILEBRIDGE_WORKER_SPOOL=/config/spool \
    FILEBRIDGE_LISTEN=0.0.0.0:17331
COPY --chmod=755 deploy/entrypoint.sh /usr/local/bin/entrypoint.sh
# Starts as root only long enough to prepare the mounted folders, then runs
# FileBridge as PUID:PGID (default 99:100, Unraid's nobody:users).
EXPOSE 17331
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD ["/usr/local/bin/filebridge", "health", "--listen", "127.0.0.1:17331"]
ENTRYPOINT ["/usr/local/bin/entrypoint.sh", "/usr/local/bin/filebridge"]
CMD ["serve"]
