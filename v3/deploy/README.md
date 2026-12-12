# Deploying FileBridge 3.0 with Docker

**Status: draft.** These files were written without building an image or starting a
container. Nothing here has run on any host. Do not point it at real destinations, real
sign-in profiles or the 2.0.1 installation until the gates at the end of this page are
passed and recorded.

## What runs

| Container | What it is | Reaches | Sees on disk |
|---|---|---|---|
| `engine` | Go core, web UI, API, MCP, scheduler | Google, the worker, your reverse proxy | state, its two secrets, the worker token, the spool (read-only), destinations |
| `worker` | Node + Playwright + Chromium, for web-site jobs | the allowed web sites, the engine (replies only) | sign-in profiles, the spool, the worker token |

The worker never sees the database, the encryption key, the management token or any
destination. The engine never writes to the spool. Neither runs as root.

Files in this directory:

- `engine.Dockerfile`, `worker.Dockerfile` (and their `.dockerignore` files). Build context is `v3/`.
- `compose.yaml`: both services, three networks, all hardening.
- `compose.destinations.example.yaml`: copy to `compose.destinations.yaml` and list your destination mounts.
- `compose.init.yaml`: one-time creation of state, key and management token.
- `filebridge.env.example`: copy to `filebridge.env`. Paths and settings only, never a secret.

Base images use moving tags (`node:latest`, `golang:latest`, `debian:stable-slim`) by the
owner's decision. A rebuild can therefore change the Node, Go, Debian and Chromium
versions. Treat every rebuild as a new build: rerun the checks before using it.

## Networks and ports

- `private` is an internal Docker network with a fixed small subnet. Only the engine and
  the worker are on it. The worker listens on its address on this network and nowhere else.
- `engine_out` and `worker_out` are separate outbound networks, so no other container
  shares a network with either service.
- **The worker publishes no port.** Its API, the browser's debug port and VNC are never
  reachable from the host or the LAN. Interactive sign-in is shown through the engine,
  which proxies it behind a short-lived link.
- The engine publishes one port, bound to the address in `FILEBRIDGE_PUBLISH`. Only the
  HTTPS reverse proxy should connect to it. The engine refuses any request whose Host is
  not the one in `FILEBRIDGE_PUBLIC_URL`, so opening `http://<host>:17331` directly does
  not work, by design. The proxy must pass the original Host header through unchanged.
- If the reverse proxy is itself a container, attach the engine to the proxy's Docker
  network instead of publishing a port (remove `ports`, add that network as `external`).
  The proxy-to-engine hop is plain HTTP; keep it on the host or a private network.

## Host directories

Create these before the first start. All must be owned by `FILEBRIDGE_UID:FILEBRIDGE_GID`.
Compose refuses to start if any is missing; it never creates one for you.

| Setting | Purpose | Mode | Notes |
|---|---|---|---|
| `FILEBRIDGE_STATE_DIR` | database | 0700 | local disk only |
| `FILEBRIDGE_SECRETS_DIR/engine` | `state.key`, `admin.token` | 0700 | outside the state directory |
| `FILEBRIDGE_SECRETS_DIR/worker` | `worker.token` | 0700 | read by both containers |
| `FILEBRIDGE_PROFILE_DIR` | browser sign-in profiles | 0700 | worker only |
| `FILEBRIDGE_SPOOL_DIR` | finished downloads awaiting publication | 0700 | local disk, sized for the largest run |

Rules that matter:

- **Use a new directory tree for 3.0.** The engine refuses a directory named like the old
  installation or containing `jobs.json` / `oauth.json`. Never mount 2.0.1's data,
  browser profiles or `%APPDATA%\FileBridge` into either container.
- **State and spool go on a local disk.** On Unraid use the pool path
  (`/mnt/cache/appdata/...`), not `/mnt/user/...`. SQLite on the union file system or a
  network share risks corruption and lock errors.
- **Destinations are existing mounts.** List each in `compose.destinations.yaml`. If a
  share is not mounted, the container must fail to start rather than write into an empty
  directory on the wrong disk.
- **Back up the key and tokens separately from the state directory**, and keep their
  permissions. A state backup without the key cannot be read; a key from another
  installation must never be restored here.

## First-time setup

Run these on the Docker host, in this directory. They are for the host that will run
FileBridge, not for a development PC.

1. Copy `filebridge.env.example` to `filebridge.env` and fill it in.
2. Copy `compose.destinations.example.yaml` to `compose.destinations.yaml` and list the
   destination mounts. Make `FILEBRIDGE_ROOTS_JSON` name the same container paths.
3. Create the five host directories above with the right owner and mode 0700.
4. Create the worker token: a single line of at least 32 random characters in
   `FILEBRIDGE_SECRETS_DIR/worker/worker.token`, owner `FILEBRIDGE_UID:FILEBRIDGE_GID`,
   mode 0600. The operator creates this file by hand until the engine's `init` can.
   Do not paste the token into chat, a ticket, the env file or the repository.
5. Put the reviewed Chromium seccomp profile where `FILEBRIDGE_CHROMIUM_SECCOMP` points
   (next section).
6. Build both images:
   `docker compose --env-file filebridge.env -f compose.yaml build`
7. Initialize once:
   `docker compose --env-file filebridge.env -f compose.yaml -f compose.init.yaml run --rm --no-deps engine init`
   This writes `state.key` and `admin.token` into the engine secrets directory and
   creates the database. It prints no secret and refuses to run a second time.
8. Start:
   `docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml up -d`
9. Open the public HTTPS address and sign in with the contents of `admin.token`.

`compose.init.yaml` needs Docker Compose 2.24 or later (`!reset`). `create_host_path`
needs Compose 2.x with the long volume syntax, which this file uses throughout.

## Chromium sandbox

The worker runs Chromium with its sandbox on, always. There is no `--no-sandbox`
anywhere, and none may be added to make a start-up error go away. A browser that opens
arbitrary web pages without its sandbox is one bug away from the worker's files.

Chromium's sandbox creates user namespaces. Docker's default seccomp profile blocks that
for an unprivileged container, so the worker is given its own profile:

- It is Docker's default seccomp profile **for the Docker version on the host**, with one
  change: the namespace system calls Chromium needs (`clone`, `clone3`, `unshare`,
  `setns`) are allowed without `CAP_SYS_ADMIN`. Playwright's Docker documentation
  describes the same change.
- It applies to the worker container only (`security_opt: seccomp=...`). No host-wide
  sysctl is changed, no AppArmor profile is loaded or disabled, the container is not
  privileged, and no capability is added. `cap_drop: ALL` and `no-new-privileges` stay.
- The profile is not shipped in this repository yet. It has to be produced from the
  host's own Docker default and reviewed, which is a pending gate below. `compose.yaml`
  has no default for it on purpose: without the file the worker does not start.

If the host kernel does not allow unprivileged user namespaces at all, the sandbox cannot
start and neither will web-site jobs. That is a stop, to be raised with the owner. It is
not solved by `--no-sandbox`, `--privileged`, `seccomp=unconfined`, `SYS_ADMIN` or a
host-wide setting.

## Hardening already in the compose file

- Both containers: non-root `user`, read-only root file system, all capabilities
  dropped, `no-new-privileges`, a process limit, bounded logs.
- Engine: `/tmp` is a small `noexec` tmpfs. Secrets and spool are mounted read-only.
- Worker: `/tmp` tmpfs for Chromium scratch, the X socket and `HOME`; 1 GB `/dev/shm`;
  an init process to reap browser children.
- Health checks are not defined. The engine image has no HTTP client and the worker's
  every route needs its bearer token; adding either just for a probe was not worth it.
  The engine's `GET /api/v1/health` is available to the reverse proxy.

## Updating and stopping

- Update: rebuild, rerun the checks, then `up -d` again with the same three files.
  State, secrets, profiles and spool are on the host and are kept.
- Stop: `docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml down`.
  Queued work stays queued; a transfer that was running is not resumed automatically.
- Never run two engines against the same state directory.

## Pending gates

None of these has been done. Each needs a recorded result on the real host before 3.0
is used for real work there.

1. **Images build** from a clean checkout with the moving tags, including
   `playwright install --with-deps chromium` on the current `node:latest` Debian.
2. **Seccomp profile** produced from the host's Docker default, diffed against it, and
   reviewed. Confirm the diff is only the namespace calls.
3. **Sandbox proof on the host**: the worker starts Chromium with the sandbox enabled as
   the configured UID, with `cap_drop: ALL`, `no-new-privileges` and a read-only root.
   Record the kernel version, Docker version, and whether unprivileged user namespaces
   are permitted. Confirm no `--no-sandbox` appears in the browser's command line.
4. **Mount proof on the host**: with one destination share deliberately unmounted,
   `up` fails instead of creating the directory. With it mounted, the engine reports the
   root as available and writes with the expected owner and permissions.
5. **Isolation proof**: from the worker, the state directory, key, management token and
   destinations do not exist; the spool is writable. From the engine, the spool is
   read-only and profiles do not exist. From the host and the LAN, port 17332 and any
   VNC or debug port are closed.
6. **Network proof**: the worker answers only on the private address; the engine
   answers only for the public Host through the proxy; a direct LAN request is refused.
7. **Interactive sign-in**: Xvfb and x11vnc start as the non-root user under the
   read-only root, and the view works through the engine's link only.
8. **Arbitrary UID**: both containers run correctly as the host UID:GID (99:100 on
   Unraid), which has no passwd entry in either image.
9. **Local disk check**: state and spool paths are on a pool or disk path, not the
   union file system.
10. **Disposable first run**: a test destination folder and a throwaway job, before any
    real destination or sign-in is configured. 2.0.1 keeps running untouched throughout.
