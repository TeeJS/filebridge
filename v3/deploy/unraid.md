# Unraid Compose deployment

Use [compose.unraid.yaml](compose.unraid.yaml) as the stack and
[filebridge.unraid.env.example](filebridge.unraid.env.example) for its settings.
This keeps the reviewed engine/worker boundary and adds Unraid `99:100` defaults,
Docker-tab labels, one pilot destination and an absolute source build path.
These are configuration drafts; no image, container or Unraid runtime has been
proven yet. The runtime gates in [README](README.md#pending-gates) still apply.

Every command below is labelled **HOST** (the Unraid terminal, as root). None runs
inside a container.

## What goes where

| Setting | Example | Notes |
|---|---|---|
| `FILEBRIDGE_SOURCE_DIR` | `/mnt/cache/appdata/filebridge3-source/v3` | the reviewed checkout's `v3` directory |
| `FILEBRIDGE_PROJECT_DIR` | `/mnt/cache/appdata/filebridge3/compose` | the one `docker-compose.yml` and `.env` used by the CLI and Compose Manager |
| `FILEBRIDGE_STATE_DIR` | `/mnt/cache/appdata/filebridge3/state` | database |
| `FILEBRIDGE_SECRETS_DIR` | `/mnt/cache/appdata/filebridge3/secrets` | `engine/` key and management token, `worker/` worker token |
| `FILEBRIDGE_PROFILE_DIR` | `/mnt/cache/appdata/filebridge3/profiles` | web-site sign-in profiles |
| `FILEBRIDGE_SPOOL_DIR` | `/mnt/cache/appdata/filebridge3/spool` | downloads in progress |
| `FILEBRIDGE_CHROMIUM_SECCOMP` | `/mnt/cache/appdata/filebridge3/chromium-seccomp.json` | copied from the checkout |
| `FILEBRIDGE_DESTINATION_DIR` | `/mnt/cache/filebridge3-pilot` | new, disposable pilot destination |

All of these are **direct pool or disk paths** (`/mnt/<pool>/...`), never `/mnt/user`.
State and spool need a local file system; the spool also needs hard links. The
destination is held by its file identity: on `/mnt/user` (Unraid's user-share layer)
that identity is not guaranteed to stay the same, and the mover can move the files
to another disk, so a healthy destination could turn unavailable. A real destination
on a user share needs its own proof first (README, pending gates).

`appdata` must stay pool-only throughout: in the Shares tab its Primary storage is
the pool and its **Secondary storage is None**. A top-level folder on a pool is also a
user share, so the pilot destination becomes a new share when the preparation script
creates it. Do not create or configure that share beforehand (the script refuses a
path that already exists). After the script has run and before the first container
start, open the new share in the Shares tab and set Primary storage to the pool and
**Secondary storage to None**, so the mover never moves its files.

**Appdata backup.** If an appdata backup job covers this tree, exclude
`FILEBRIDGE_SECRETS_DIR`, `FILEBRIDGE_PROFILE_DIR` and `FILEBRIDGE_SPOOL_DIR`. Otherwise
the state key ends up in the same archive as the database it unlocks, and every
archive carries the logged-in web-site sessions. State itself is backed up with
`state-backup` (see [Stop and offline recovery](#stop-and-offline-recovery)).

## Prepare the host

1. **Docker Compose 2.24 or later** and **Docker 29.8.2**. The seccomp profile in the
   checkout was made for exactly that Docker version; the preparation script refuses
   any other, and a different version needs its own reviewed profile.
2. **The source.** A reviewed checkout of `codex/filebridge3-feasibility` at the pinned
   commit, on a local pool, at `FILEBRIDGE_SOURCE_DIR`. The owner's setup packet gives
   the exact download command for that commit.
3. **The settings file.** The owner's setup packet writes it with the Megaplex values
   already filled in. Never put a password, token or key in it.
4. **Check, then create.** The script reads the settings file as plain `NAME=value`
   lines and never executes it.

   **HOST**

   ```bash
   bash /mnt/cache/appdata/filebridge3-source/v3/deploy/prepare-unraid.sh --check /root/filebridge3.env
   ```

   It checks Docker and Compose, every path (absolute, direct pool, local file system,
   new, no symbolic links, none inside another, none inside the checkout) and the
   checkout, prints exactly what it would create, and writes nothing. When it says
   `Check passed`, run it again to create:

   **HOST**

   ```bash
   bash /mnt/cache/appdata/filebridge3-source/v3/deploy/prepare-unraid.sh --apply /root/filebridge3.env
   ```

   It creates the state, secrets, profile and spool directories (`99:100`, `0700`),
   the worker token (`0600`, never printed), the pilot destination (`99:100`, `0770`,
   so members of the `users` group can open it over SMB), the seccomp profile, and the
   project directory holding `docker-compose.yml` and `.env`, plus any missing parent
   folders (root, `0755`). It refuses to reuse, overwrite or remove anything. Paths are
   checked for symbolic links before anything is written; do not change them while it
   runs. If it stops part way, it lists everything it had created, in order, and
   leaves it in place.

   From here on, `FILEBRIDGE_PROJECT_DIR` is the only copy of the stack. To change a
   setting later, edit `.env` there (or in Compose Manager, which edits the same file).
5. **The new pilot share.** In the Shares tab, open the share the script just created
   for the pilot destination and set Primary storage to the pool and Secondary storage
   to None. Do this before the first container start.

## Pick the reverse-proxy connection

The engine expects the exact HTTPS hostname in `FILEBRIDGE_PUBLIC_URL`. A direct
`http://SERVER:17331` visit is not its UI entry point. The proxy must preserve that
Host, support WebSocket upgrade (the sign-in window uses it) and allow streaming
responses. The engine sends a heartbeat on its event stream every 20 seconds and asks
proxies not to buffer it.

- **Proxy container that forwards to the host's LAN address** (Nginx Proxy Manager,
  NPM Plus and similar): set `FILEBRIDGE_PUBLISH` to the host's LAN IP and a port
  checked as free in both `docker ps` and `ss -ltn`, for example `192.0.2.10:17331`
  (a documentation address; the owner's setup packet has the real one).
  In the proxy, forward `http` to that address and port, turn **Websockets Support on**,
  and use the certificate setup the proxy already uses for its other hosts. A proxy
  container cannot reach the host through its own `127.0.0.1`.
- **Proxy running on the host itself:** keep `FILEBRIDGE_PUBLISH=127.0.0.1:17331`.
- **Shared proxy network:** add [compose.unraid.proxy.yaml](compose.unraid.proxy.yaml)
  and set `FILEBRIDGE_PROXY_NETWORK` to the proxy's existing user-defined bridge
  network. This removes the engine's host port and attaches only the engine to that
  network; route to `http://filebridge3-engine:17331`.

Never bind `0.0.0.0`. Host validation is not a firewall: a LAN binding is reachable
from the LAN, and the engine refuses any request whose Host is not the public name.
Neither the worker API nor VNC gets a published port in any of these.

## Build, initialize and enroll

All commands use the project directory and take the checkout path from its `.env`,
so the CLI and Compose Manager always use the same files.

**HOST**

```bash
P=/mnt/cache/appdata/filebridge3/compose
SRC=$(sed -n 's/^FILEBRIDGE_SOURCE_DIR=//p' "$P/.env")
fb=(docker compose --project-name filebridge3 --project-directory "$P" --env-file "$P/.env" -f "$P/docker-compose.yml")
"${fb[@]}" config --quiet && echo "configuration OK"
```

Only if you use the shared proxy network, add the overlay to the same array before
the steps below:

**HOST**

```bash
fb+=(-f "$SRC/deploy/compose.unraid.proxy.yaml")
```

Then build, initialize once and enroll the pilot destination:

**HOST**

```bash
"${fb[@]}" build --pull
"${fb[@]}" -f "$SRC/deploy/compose.init.yaml" run --rm --no-deps engine init
"${fb[@]}" run --rm --no-deps engine root-enroll --confirm-root pilot
```

`init` creates the database, the state key and the management token once; it prints
no secret and refuses to run again. Root enrollment writes the reserved marker into
the new pilot destination; the engine must not be running. See
[destination enrollment](../docs/destination-enrollment.md).

The stack uses `pull_policy: never`: `filebridge3-engine:local` and
`filebridge3-worker:local` are built here, not pulled from a registry. Do not point
an automatic image updater at them. After a rebuild, rerun the checks.

### First start: disposable only

The runtime gates in [README](README.md#pending-gates) can only be proven with the
containers running, so the first start is a disposable one: the state and pilot
folders the script just created, still empty apart from `init` and the enrollment
marker. No Google or web-site sign-in, no job, no paid source.

**HOST**

```bash
"${fb[@]}" up -d --no-build
"${fb[@]}" ps
```

The `fb` array lasts only for that terminal session. In a new session, run the first
**HOST** block of this section again.

Open the public HTTPS address and sign in with the management token from
`FILEBRIDGE_SECRETS_DIR/engine/admin.token`. Then work through the runtime gates:
worker isolation, the sandbox, free-space behaviour, a missing or unmounted
destination, stop and health, and interactive sign-in on a test site. Only when they
have passed and are recorded: connect real accounts, create real jobs and download
from paid sources.

## Compose Manager

Compose Manager is optional. If you use it, the `filebridge3` stack must use
`FILEBRIDGE_PROJECT_DIR` as its folder, so it reads and edits the same
`docker-compose.yml` and `.env` as the commands above; most plugin versions offer a
stack-directory setting when adding a stack. If the installed plugin cannot point a
stack at an existing folder, do not create a Compose Manager stack for FileBridge and
use the **HOST** commands instead. Never keep a second copy of the YAML or the
settings.

Keep stack autostart off until the runtime gates have passed on the disposable start. Only the normal
file (plus the shared-proxy overlay, if used) belongs in the stack. The init, backup
and restore overlays are never part of it. The Docker-tab WebUI link opens the
public HTTPS address; the worker has none.

## Stop and offline recovery

**HOST**

```bash
"${fb[@]}" stop engine
```

Keep the engine stopped for every offline command. The
[backup](compose.backup.yaml) and [restore](compose.restore.yaml) overlays work with
this stack, for that one command only:

- backup and verify: `-f "$SRC/deploy/compose.backup.yaml"`;
- restore: **both**, in this order:
  `-f "$SRC/deploy/compose.backup.yaml" -f "$SRC/deploy/compose.restore.yaml"`.
  The backup overlay supplies the backup mount; the restore overlay replaces `/state`
  with `FILEBRIDGE_RESTORE_STATE_DIR`.

Restore always writes into that separate, empty state directory; after review, point
`FILEBRIDGE_STATE_DIR` at it and never run the original and the restored engine
together. Keep partial output for review. The [owner guide](../docs/owner-guide.md)
and [backup boundaries](../docs/backups.md) give the full review and
reauthorization steps.

For a full stop, **HOST** `"${fb[@]}" down`. Files on the host stay where they are.
