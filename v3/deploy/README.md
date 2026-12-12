# Deploying FileBridge 3.0 with Docker

**Status: draft.** These files were written without building an image or starting a
container. Nothing here has run on any host. Do not point it at real destinations, real
sign-in profiles or the 2.0.1 installation until the gates at the end of this page are
passed and recorded.

For Unraid, use the [standalone Compose package](unraid.md): normal YAML, matching
environment text, an optional container-proxy overlay and exact owner-run commands.
It keeps the same hardening and can be pasted into Compose Manager. It does not
install itself or inspect a server; pool paths, hostname and proxy remain explicit.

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
- `compose.unraid.yaml`, `filebridge.unraid.env.example`, `unraid.md`: standalone Unraid stack and owner instructions.
- `prepare-unraid.sh`: owner-run preflight/new-directory setup, canonical project files, private worker token and supplied exact-version Chromium profile; no image build or service start.
- `compose.unraid.proxy.yaml`: optional existing proxy-network connection with no engine host port.
- `compose.destinations.example.yaml`: copy to `compose.destinations.yaml` and list your destination mounts.
- `compose.init.yaml`: one-time creation of state, key and management token.
- `compose.backup.yaml`: one-shot backup/verification with an explicit separate backup bind.
- `compose.restore.yaml`: one-shot restore into a separate existing empty state target.
- `filebridge.env.example`: copy to `filebridge.env`. Paths and settings only, never a secret.

The [owner guide](../docs/owner-guide.md) covers first run, Inbox reviews, fetched-item
history, backup/restore and routine operation. Actual-host gates still apply to every
command; the compose models are not a tested deployment.

Base images use moving tags (`node:latest`, `golang:latest`, `debian:stable-slim`) by the
owner's decision. A rebuild can therefore change the Node, Go, Debian and Chromium
versions. Treat every rebuild as a new build: rerun the checks before using it.

## Networks and ports

- `private` is an internal Docker network with a fixed small subnet. Only the engine and
  the worker are on it. The worker listens on its address on this network and nowhere else.
- `engine_out` and `worker_out` are separate outbound networks, so no other container
  shares a network with either service.
- **The worker publishes no port.** Its API, the browser's debug port and VNC are
  therefore not offered on the host's addresses or to the LAN. This is not protection
  from the Docker host itself: anyone with root or Docker access on the host can reach
  the private network, enter either container and read every mounted directory.
  Interactive sign-in is shown through the engine, which proxies it behind a
  short-lived link.
- The engine publishes one port, bound to the address in `FILEBRIDGE_PUBLISH`. Only the
  HTTPS reverse proxy should connect to it. Remote requests require the Host in
  `FILEBRIDGE_PUBLIC_URL`, so opening `http://<host>:17331` directly from the LAN does
  not work. A loopback Host additionally requires a genuine loopback peer, as used by
  the local health command. The proxy must preserve the public Host header.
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
| `FILEBRIDGE_SPOOL_DIR` | downloads in progress and finished downloads awaiting publication | 0700 | one local file system with hard links; see below |

Rules that matter:

- **Use a new directory tree for 3.0.** The engine refuses a directory named like the old
  installation or containing `jobs.json` / `oauth.json`. Never mount 2.0.1's data,
  browser profiles or `%APPDATA%\FileBridge` into either container.
- **State and spool go on a local disk.** On Unraid use the pool path
  (`/mnt/cache/appdata/...`), not `/mnt/user/...`. SQLite on the union file system or a
  network share risks corruption and lock errors.
- **The spool is one file system that supports hard links** (xfs, btrfs, zfs, ext4).
  The whole of `FILEBRIDGE_SPOOL_DIR` must be a single mount with nothing mounted
  inside it: no tmpfs and no second volume for scratch space. Never `/mnt/user`, NFS,
  SMB, exFAT or FAT. A finished download gets its final name in the spool through a
  hard link, not a copy, so a file never takes its size twice. Where a hard link is not
  possible, every web item fails as "transfer-unsupported" and nothing is written.
- **Nothing else may move or add names to files in the spool while a run is active.**
  On Unraid keep the share on the pool only, so the mover never moves spool files to
  the array. Backup or snapshot tools are fine as long as they do not move files or
  create extra hard links inside the spool; a file with a second name is refused.
- **Destinations are existing mounts.** List each in `compose.destinations.yaml`.
  `create_host_path: false` makes Docker refuse to start when the source path does not
  exist. **It does not check that a share is mounted.** When a share is unmounted but
  its mount-point directory is still there, Docker starts normally and the engine sees
  an empty directory on the wrong disk. The same happens when Docker restarts the
  container by itself after a reboot, before the share is back.
- **Every destination requires offline owner enrollment.** The engine checks its
  reserved marker against an encrypted binding on startup and before publication.
  A blank mountpoint cannot acquire a missing marker during serve. The implementation
  passes disposable Windows fixtures; the actual host mount/restart proof remains a
  gate before using real destinations. See [destination enrollment](../docs/destination-enrollment.md).
- A share that is mounted after the container started is not seen by the container.
  Restart the engine after mounting it.
- **Back up the key and tokens separately from the state directory**, and keep their
  permissions. A state backup without the key cannot be read; a key from another
  installation must never be restored here.

## Spool size

What the spool holds at any moment:

- items that are downloaded but that the engine has not yet published and released,
- the download in progress,
- a browser cache allowance for each running task: 256 MiB, or an eighth of the spool
  limit when that is smaller.

Settings (in `filebridge.env`):

| Setting | Default | Meaning |
|---|---|---|
| `FILEBRIDGE_WORKER_SPOOL_MAX_BYTES` | 50 GiB | size limit for the whole spool |
| `FILEBRIDGE_WORKER_SPOOL_RESERVE_BYTES` | 2 GiB | free space on the spool's disk that downloads never use |
| `FILEBRIDGE_WORKER_SPOOL_FLOOR_BYTES` | 0 | room required before a file is started; 0 = the smaller of 64 MiB and an eighth of the limit |
| `FILEBRIDGE_WEB_MAX_FILE_BYTES` | 32 GiB | largest single file a web job may download (engine) |

How it behaves:

- **The limit is a guard, not a file-system quota.** The worker looks at the spool
  every 250 ms while a file downloads and cancels it once the limit or the free-space
  reserve is reached. Usage can pass the limit by what arrives in one interval; the
  reserve is there to absorb that. If you need a hard ceiling, give the spool its own
  dataset or volume with a quota.
- **When the spool is full the worker waits** for the engine to publish and release
  earlier items, up to the item's time limit. If no room appears, the run stops as
  "spool full". Items already published are kept; the rest are fetched on the next run.
- **Sizing is a recommendation, not a formula.** Keep the spool limit comfortably
  above the largest file you expect, with room for the cache allowance, for other
  items waiting to be published and for any task running at the same time. A file
  larger than `FILEBRIDGE_WEB_MAX_FILE_BYTES` is refused as too large. A file within
  that cap that does not fit the room left in the spool is not downloaded.
- **On a shared pool raise the reserve**, for example to 10 GiB, so downloads cannot
  starve app data or the Docker image.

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
8. Verify each intended mount, then enroll every configured root while the engine is
   stopped. For the example root:
   `docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml run --rm --no-deps engine root-enroll --confirm-root example`
   This reads existing secrets and creates the reserved marker only inside the selected
   destination. It starts neither service. Never use an unverified or legacy root.
9. Start:
   `docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml up -d`
10. Open the public HTTPS address and sign in with the contents of `admin.token`.

`compose.init.yaml` needs Docker Compose 2.24 or later (`!reset`). `create_host_path`
needs Compose 2.x with the long volume syntax, which this file uses throughout.

## Chromium sandbox

The worker runs Chromium with its sandbox on, always. There is no `--no-sandbox`
anywhere, and none may be added to make a start-up error go away. A browser that opens
arbitrary web pages without its sandbox is one bug away from the worker's files.

Chromium's sandbox creates user namespaces. Docker's default seccomp profile blocks that
for an unprivileged container, so the worker is given its own profile:

- It is Docker's default seccomp profile **for the Docker version on the host**, with one
  change: the namespace system calls Chromium needs (`clone`, `setns`, `unshare`) are
  allowed without `CAP_SYS_ADMIN`. Playwright's Docker documentation describes this
  change, together with running as a separate non-root user
  (https://playwright.dev/docs/docker).
- `clone3` is not in that list and is not added by default. Add it only if the sandbox
  proof on the real host shows that Chromium cannot start without it there, and record
  the kernel, Docker and runtime versions that made it necessary.
- It applies to the worker container only (`security_opt: seccomp=...`). No host-wide
  sysctl is changed, no AppArmor profile is loaded or disabled, the container is not
  privileged, and no capability is added. `cap_drop: ALL` and `no-new-privileges` stay.
- The [Docker 29.8.2 profile](seccomp/README.md) is supplied with the exact vendored
  upstream baseline, license/notice and a complete-difference checker. It adds only
  the three namespace calls above. Use it for that reviewed Docker version; another
  version requires its own baseline review. The actual host sandbox proof remains
  pending. `compose.yaml` has no profile-path default: the file must be selected.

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
- Engine and worker run as the same UID:GID. Staged files are mode 0640 and task
  directories 0750, so the engine can read what the worker staged. Running the two
  under different users would need a shared group and is not supported by this file.
- The engine has a health check: `filebridge health` asks the engine on its own
  loopback address whether it is alive. It uses no secret and reads no state. It is
  liveness only. A healthy engine can still have an unreachable worker, an unavailable
  destination or an expired sign-in; those are shown in the UI, not here. Docker marks
  the container unhealthy but does not restart it for that.
- The engine's `GET /api/v1/health` needs no token. It accepts the canonical public
  Host or a loopback Host from a genuine loopback peer; the container healthcheck
  uses the latter. A reverse proxy must preserve the public Host. The worker has no
  health check: its health route needs the worker token, and no probe is given one.
- The engine gets 60 seconds to stop (`stop_grace_period`), rather than the default
  10 seconds before a forced kill. Shutdown cancels current work and allows HTTP
  draining plus engine/database closure. The allowance is not a guarantee; real-host
  stop/recovery proof is still required. See [engine liveness](../docs/health.md).

## Updating and stopping

- Update: rebuild, rerun the checks, then `up -d` again with the same three files.
  State, secrets, profiles and spool are on the host and are kept.
- Stop: `docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml down`.
  Queued work stays queued; a transfer that was running is not resumed automatically.
  The engine is given 60 seconds; if it is killed after that, the next start checks
  its journal and lists anything it could not settle as a recovery review.
- Never run two engines against the same state directory.

## One-shot backup and restore overlays

Prepare an existing separate `FILEBRIDGE_BACKUP_DIR`, owned by the configured user,
outside state, secrets, browser profiles, spool and destinations, including host mount
aliases. `compose.backup.yaml` mounts it at `/backup` for one-shot commands, clears
published ports, disables healthcheck/restart and keeps secrets read-only. Its default
command cannot start the management server. Never add this overlay to normal `up`.

With the original engine stopped:

```sh
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml -f compose.backup.yaml run --rm --no-deps engine state-backup --out /backup/NEW-NAME
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml -f compose.backup.yaml run --rm --no-deps engine state-verify --from /backup/NEW-NAME --key-file /secrets/engine/state.key
```

Restore also requires a **separate existing empty** `FILEBRIDGE_RESTORE_STATE_DIR`.
`compose.restore.yaml` replaces only the engine `/state` bind; it never uses the
original state target. Keep the original engine stopped throughout:

```sh
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml -f compose.backup.yaml -f compose.restore.yaml run --rm --no-deps engine state-restore --from /backup/NAME --confirm-restore INSTALLATION-ID
```

After successful restore, review the report and change normal `FILEBRIDGE_STATE_DIR`
to that restored target. Omit both one-shot overlays when starting it, and never run
the original copy alongside it. The application cannot verify that another host has
stopped. Failure preserves partial output; use a different empty target after review.
See [backup/restore boundaries](../docs/backups.md) and the owner checklist before
enabling jobs, signing in or resuming schedules. No real backup/restore Docker command
has been run; actual mount/ACL/power-loss/runtime proof remains open.

The 60-second stop allowance and health status follow the
[Compose container specification](https://docs.docker.com/reference/compose-file/container-spec/)
and [workload specification](https://docs.docker.com/reference/compose-file/workload-spec/).
Docker restart policies react to container exit, not engine/provider readiness;
see [restart policies](https://docs.docker.com/engine/containers/start-containers-automatically/).

## Pending gates

None of these has been done. Each needs a recorded result on the real host before 3.0
is used for real work there.

1. **Images build** from a clean checkout with the moving tags, including
   `playwright install --with-deps chromium` on the current `node:latest` Debian.
2. **Seccomp profile** produced from the host's Docker default, diffed against it, and
   reviewed. Confirm the diff is only `clone`, `setns` and `unshare`. `clone3` needs a
   recorded reason from the sandbox proof.
3. **Sandbox proof on the host**: the worker starts Chromium with the sandbox enabled as
   the configured UID, with `cap_drop: ALL`, `no-new-privileges` and a read-only root.
   Record the kernel version, Docker version, and whether unprivileged user namespaces
   are permitted. Confirm no `--no-sandbox` appears in the browser's command line.
4. **Mount proof on the host**, three cases. (a) Source path missing: `up` fails and
   nothing is created. (b) Share unmounted with its mount-point directory still
   present: the engine must report the root as unavailable and write nothing, after
   `up` and again after Docker restarts the container by itself. Disposable fixtures
   pass this case; the real host result is still required.
   (c) Share mounted: the engine reports the root as available and writes with the
   expected owner and permissions.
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
11. **Hard-link proof on the real spool path**, as the container user: create a file
    under `<spool>/<test>/scratch/downloads`, link it into `<spool>/<test>/`, confirm
    a link count of 2, remove the first name, confirm a link count of 1.
12. **Free-space proof**: the free space the worker reads for `/spool` matches the
    host's figure for the spool path, not the container's own root.
13. **Spool-limit proof on the host**: with a small spool limit, download a file that
    is below the per-file cap but larger than the room left in the spool. The run must
    end as "spool full", earlier items must still be there, and scratch space must be
    empty. (A file above the per-file cap correctly ends as "too large" instead and
    proves nothing about the spool limit.)
14. **Mover and backup proof**: the Unraid mover and any backup or snapshot job are
    confirmed never to move spool files or add hard links to them during a run.
15. **Stop and health proof**: the engine container reports healthy after start and
    unhealthy when its HTTP process is not answering. Stop a deliberately blocked
    disposable transfer before verification: prove clean exit inside the configured
    grace period, no unfinished publication and correct journal handling on restart.
    Also rehearse a forced stop and preserve any ambiguous files for owner review.
16. **Offline overlay proof**: backup/verification mounts only the deliberately chosen
    backup tree, keeps secrets read-only and publishes no port. Restore maps `/state`
    only to the chosen empty replacement target, preserves the original and passes the
    before/after authority-reset checklist. Prove actual UID/ACL, alias/mount and
    directory-flush behavior on disposable host paths before any real backup/restore.
