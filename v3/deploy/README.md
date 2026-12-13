# Deploying FileBridge 3.0 with Docker

FileBridge 3 runs as two containers from published images:

| Image | What it is | Port |
|---|---|---|
| `ghcr.io/teejs/filebridge3-engine` | Go core: web UI, API, MCP, scheduler, history | 17331 |
| `ghcr.io/teejs/filebridge3-worker` | Node, Playwright and Chromium, for web-site jobs | none published |

For Unraid, follow [unraid.md](unraid.md). The stack is
[compose.unraid.yaml](compose.unraid.yaml) with
[filebridge.unraid.env.example](filebridge.unraid.env.example) as its env file; the same
two files work with plain `docker compose` on any Linux host. The
[owner guide](../docs/owner-guide.md) covers first run, jobs, reviews and recovery.

Files in this directory:

- `engine.Dockerfile`, `worker.Dockerfile` (and their `.dockerignore` files). Build
  context is `v3/`. GitHub Actions builds and publishes both
  (`.github/workflows/filebridge3-images.yml`); nothing is built on the server.
- `entrypoint.sh`: shared start script. Starts as root, creates the mounted folders and
  gives them to `PUID:PGID`, then runs the program as that user.
- `compose.unraid.yaml`, `filebridge.unraid.env.example`, `unraid.md`: the stack and its
  instructions.

Base images use moving tags (`node:latest`, `golang:latest`, `debian:stable-slim`) by the
owner's decision, so a rebuild can change the Node, Go, Debian and Chromium versions.
The `containers` job in `.github/workflows/filebridge3-ci.yml` builds both images and
starts the stack on every push, so a broken rebuild shows up there first.

## How the two containers fit together

- The worker exists so a web site never reaches the database, the keys or your files.
  It sees only its own `/config` (browser sign-ins and its token) and the download
  spool. Chromium runs with its own sandbox off, as in most images that run a browser;
  the container is the boundary.
- The engine reaches the worker by name (`http://worker:17332`) on the stack's default
  network. The worker publishes no port.
- On first start the engine creates its database, encryption key, admin token and the
  worker token, prints the admin token once in its log, and sets up every configured
  destination that has never been used. A restart does none of that again.
- If some of those files exist and others are missing, the engine refuses to start
  rather than create a new installation over an old one.

## Folders

| Host (Unraid default) | Container | Holds |
|---|---|---|
| `FILEBRIDGE_APPDATA` (`/mnt/user/appdata/filebridge3`) | engine `/config` | `state/` database, `keys/` key and admin token, `worker/` and `spool/` below |
| `FILEBRIDGE_APPDATA/worker` | worker `/config` | `profiles/` browser sign-ins, `worker.token` |
| `FILEBRIDGE_APPDATA/spool` | worker `/spool` | downloads in progress and finished downloads waiting to be copied |
| `FILEBRIDGE_DESTINATION` (`/mnt/user/homedirs/tschmitz`) | engine `/destinations/home` | where jobs write; each job picks a folder inside it |

- **Use a new folder for 3.0.** The engine refuses a data folder named like the old
  installation or containing 2.0.1's `jobs.json` / `oauth.json`.
- **The spool needs hard links.** A finished download gets its final name in the spool
  through a hard link, so a file never takes its size twice. Unraid user shares support
  this as long as the spool stays on one disk or pool (keep `appdata` on the cache
  pool). Where a hard link is not possible, web items fail as "transfer-unsupported" and
  nothing is written.
- **The destination marker.** On first start FileBridge writes `.filebridge3-root` at
  the top of each destination. It is how FileBridge notices later that a share is
  missing, empty or a different folder. Leave it in place; see
  [destination enrollment](../docs/destination-enrollment.md).
- **Back up the keys.** `keys/state.key` unlocks the database and every state backup.
  Keep a copy somewhere other than the server.

## Settings

The env file sets `PUID`, `PGID`, `TZ`, `FILEBRIDGE_PORT`, `FILEBRIDGE_APPDATA`,
`FILEBRIDGE_DESTINATION` and `FILEBRIDGE_PUBLIC_URL`. Optional, with their defaults:

| Setting | Default | Meaning |
|---|---|---|
| `FILEBRIDGE_WORKER_SPOOL_MAX_BYTES` | 50 GiB | size limit for the whole spool |
| `FILEBRIDGE_WORKER_SPOOL_RESERVE_BYTES` | 2 GiB | free space on the spool's disk that downloads never use |
| `FILEBRIDGE_WORKER_SPOOL_FLOOR_BYTES` | 0 | room required before a file is started; 0 = the smaller of 64 MiB and an eighth of the limit |
| `FILEBRIDGE_WEB_MAX_FILE_BYTES` | 32 GiB | largest single file a web job may download |

The spool limit is a guard, not a quota: the worker checks every 250 ms while a file
downloads and stops it once the limit or the reserve is reached. When the spool is full
the worker waits for the engine to copy out earlier items, up to the item's time limit,
then ends the run as "spool full"; items already copied are kept and the rest are
fetched on the next run. On a pool shared with app data and Docker, raise the reserve to
about 10 GiB.

## Reaching the web UI

On the LAN: `http://<server>:17331`. No address or Host name is refused.

Through a reverse proxy (needed before connecting a Google account, which only accepts
HTTPS sign-in addresses): forward to `http://<server>:17331` with WebSocket support on,
and set `FILEBRIDGE_PUBLIC_URL` to the `https://` address. Sign-in cookies are marked
Secure when the request arrived over HTTPS (directly or via `X-Forwarded-Proto`).

## Updating and stopping

- **Update:** pull the new images and recreate the containers (Compose Manager
  "Update Stack"). Everything is in the app-data folder and is kept.
- **Stop:** the engine is given 60 seconds to finish the file it is copying. Queued work
  stays queued; a transfer that was running is not resumed automatically. If the engine
  is killed, the next start checks its journal and lists anything it could not settle
  as a recovery review in the Inbox.
- **Never run two engines against the same app-data folder.**

## Still to prove on the real server

The CI job proves the images build, the stack starts from empty folders, files are owned
by 99:100, the admin token is printed once and a restart keeps the installation. These
can only be checked on the real server:

1. The engine and worker start from the published images and the web UI opens at
   `http://192.168.1.25:17331`.
2. The destination on `/mnt/user/homedirs/tschmitz` is set up and stays recognised
   across a container restart and a server reboot.
3. Downloads into the spool on `/mnt/user/appdata` can be hard-linked (a web job
   completes instead of failing as "transfer-unsupported").
4. Interactive sign-in to a web site works through the engine's link.
5. A stop during a copy finishes cleanly within 60 seconds.
