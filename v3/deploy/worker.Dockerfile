# syntax=docker/dockerfile:1
# FileBridge 3.0 browser worker: Node, Playwright and Chromium.
# Build context is the v3 directory:  docker build -f deploy/worker.Dockerfile v3
#
# Chromium always runs with its own sandbox. Nothing here passes --no-sandbox and
# nothing may be added that does. The container must therefore be allowed to create
# user namespaces; see "Chromium sandbox" in deploy/README.md.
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
# Never root. Compose overrides this with the host UID:GID that owns the mounts.
USER 65532:65532
EXPOSE 17332
CMD ["node", "dist/server.js"]
