# syntax=docker/dockerfile:1
# FileBridge 3.0 browser worker: Node, Playwright and Chromium.
# Build context is the v3 directory:  docker build -f deploy/worker.Dockerfile v3
#
# Chromium runs with its own sandbox off (the usual way to run it in Docker); this
# container, which holds no database and none of the owner's files, is the boundary.
#
# Moving base tag on purpose (owner's decision). Playwright supports a fixed list of
# Debian releases; if "playwright install --with-deps" fails after node:latest moves
# to a new Debian, that is a build failure to fix, not a reason to skip the step.

FROM node:latest AS build
WORKDIR /app
COPY worker/package.json worker/package-lock.json ./
RUN npm ci
COPY worker/tsconfig.json ./
COPY worker/src/ src/
RUN npm run build

FROM node:latest
ENV NODE_ENV=production \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright \
    HOME=/tmp
WORKDIR /app
COPY worker/package.json worker/package-lock.json ./
# Chromium and its system libraries, plus the X server and VNC bridge used only for
# interactive sign-in. The VNC server listens on loopback inside the container.
RUN npm ci --omit=dev \
 && npx playwright install --with-deps chromium \
 && apt-get update \
 && apt-get install -y --no-install-recommends xvfb x11vnc \
 && rm -rf /var/lib/apt/lists/* /root/.npm \
 && chmod -R a+rX /opt/playwright /app
COPY --from=build /app/dist/ dist/
# Sign-in profiles and the shared token under /config; downloads in progress under /spool.
ENV FILEBRIDGE_WORKER_HOST=0.0.0.0 \
    FILEBRIDGE_WORKER_TOKEN_FILE=/config/worker.token \
    FILEBRIDGE_PROFILE_DIR=/config/profiles \
    FILEBRIDGE_STAGING_DIR=/spool
COPY --chmod=755 deploy/entrypoint.sh /usr/local/bin/entrypoint.sh
# Starts as root only long enough to prepare the mounted folders, then runs the
# worker as PUID:PGID (default 99:100, Unraid's nobody:users).
EXPOSE 17332
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["node", "dist/server.js"]
