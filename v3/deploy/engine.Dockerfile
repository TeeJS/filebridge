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
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/filebridge ./cmd/filebridge

FROM debian:stable-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/filebridge /usr/local/bin/filebridge
# Never root. Compose overrides this with the host UID:GID that owns the mounts.
USER 65532:65532
EXPOSE 17331
ENTRYPOINT ["/usr/local/bin/filebridge"]
CMD ["serve"]
