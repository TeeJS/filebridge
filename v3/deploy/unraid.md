# Unraid Compose deployment

Use [compose.unraid.yaml](compose.unraid.yaml) as the standalone stack and
[filebridge.unraid.env.example](filebridge.unraid.env.example) for its settings.
This keeps the reviewed engine/worker boundary and adds Unraid `99:100` defaults,
Docker-tab labels, an existing pilot destination and an absolute source build path.
It works from a source checkout or a Compose Manager stack directory. These are
configuration drafts; no image/container or Unraid runtime has been proven yet.

## Before the first start

1. Use Docker Compose **2.24 or later** (the one-shot and proxy overlays use `!reset`).
   `docker compose version` checks the installed CLI. Compose Manager is optional;
   use the Compose integration already installed on the server, not another manager.
2. Put a reviewed checkout of branch `codex/filebridge3-feasibility` on a local pool.
   `FILEBRIDGE_SOURCE_DIR` must be its absolute `v3` directory. The Dockerfiles are
   resolved within that context, so moving the stack YAML does not change the build.
   The example `/mnt/cache/...` assumes a pool named `cache`; replace it with the real
   pool name. No checkout, pool path, share, proxy network or hostname is auto-detected.
3. Use a **new 3.0 tree** for state/secrets/profiles/spool. Keep state and spool on the
   direct local pool path; use a hard-link-capable filesystem for the whole spool.
   Configure the corresponding share with Primary storage = that pool and Secondary
   storage = None so mover does not relocate its files. Never mount old 2.0.1 data.
   Exclude the live spool from appdata backup jobs that stop/move/relink its files;
   use the application state-backup/state-restore procedure for the database.
4. Create the state, profiles, spool, `secrets/engine` and `secrets/worker` directories
   deliberately, owned by `99:100` (or the configured IDs), mode `0700`. Create a
   protected random worker token as described in [first-time setup](README.md#first-time-setup).
   Compose refuses missing bind directories rather than creating them.
5. Create and verify a **separate disposable pilot destination**. Set its host path
   in `FILEBRIDGE_DESTINATION_DIR`; keep the initial root JSON targeting
   `/destinations/pilot`. Do not substitute the installed application's real output.
   The host destination must allow writes by the configured IDs. Missing paths fail;
   an empty unmounted mountpoint still needs the engine's enrolled-identity check.
6. Supply the reviewed host-specific Chromium seccomp file. Its path is required.
   See [Chromium sandbox](README.md#chromium-sandbox). Do not use an unconfined profile,
   extra capabilities, root or `--no-sandbox` to work around a failed host proof.
7. Copy the environment example to `filebridge.unraid.env` and fill the paths and
   public HTTPS hostname. It contains settings only; secrets remain protected files.
   Check the private subnet is unused on the host before choosing the example range.

Unraid documents [primary/secondary storage and user-share paths](https://docs.unraid.net/unraid-os/using-unraid-to/manage-storage/shares/).
Docker documents [absolute build contexts](https://docs.docker.com/reference/compose-file/build/).
The paths above are explicit deployment choices; a named pool need not be `cache`.

## Pick the reverse-proxy connection

The engine expects the exact HTTPS hostname in `FILEBRIDGE_PUBLIC_URL`. A direct
`http://SERVER:17331` visit is not its UI entry point. The proxy must preserve that
Host, support WebSocket upgrade for the private sign-in window and allow streaming
responses for server events. Keep its HTTP connection to the engine on this host.

- **Proxy on the host:** normal compose publishes only `127.0.0.1:17331`. Route the
  chosen HTTPS hostname to that address.
- **Existing proxy container that forwards to the host LAN IP:** retain that setup.
  Set `FILEBRIDGE_PUBLISH` to the host's explicit LAN IP and a verified available port,
  and route the HTTPS hostname to the same host IP/port. A proxy container cannot
  reach a host service through its own `127.0.0.1`. This publishes a LAN endpoint;
  preserve the existing network access controls. Host validation is not a firewall.
- **Optional shared proxy network:** add [compose.unraid.proxy.yaml](compose.unraid.proxy.yaml)
  after the standalone file, and set `FILEBRIDGE_PROXY_NETWORK` to that proxy's
  existing user-defined bridge network. This clears the engine's host port and
  attaches only the engine to the proxy network. Route to `http://filebridge3-engine:17331`,
  retaining the public Host. Neither the worker API nor VNC gets a published port.

Never use `0.0.0.0` as the host bind. Check both Docker port allocations and host
listeners before selecting a port; this template does not prove the example is free.
SSE sends a flushed heartbeat every 20 seconds and requests `X-Accel-Buffering: no`;
the real proxy path and private sign-in WebSocket still need their host check.

The host and containers on the selected proxy network remain trusted. Do not create
a new broadly shared network to work around an unknown existing proxy configuration.

## Build, initialize and enroll

Run from this deployment directory on Unraid. The Bash array keeps the project and
files consistent. If the proxy is containerized, uncomment the second line and keep
that same selection only when using the optional shared proxy network. Existing
LAN-IP/host-port forwarding uses just the standalone file.

**HOST — Unraid terminal (Bash), after the prerequisites above:**

```bash
fb=(docker compose --project-name filebridge3 --env-file filebridge.unraid.env -f compose.unraid.yaml)
# fb+=(-f compose.unraid.proxy.yaml)
"${fb[@]}" config --quiet
"${fb[@]}" build --pull
"${fb[@]}" -f compose.init.yaml run --rm --no-deps engine init
"${fb[@]}" run --rm --no-deps engine root-enroll --confirm-root pilot
```

`init` creates the database, key and management token once and refuses existing
files. The init overlay temporarily makes only engine secrets writable, removes
ports and disables its restart/probe. Root enrollment deliberately writes the
reserved marker only to the verified pilot destination; the normal engine must be
stopped. Use the [enrollment checks](../docs/destination-enrollment.md) before running it.

The normal file uses `pull_policy: never`: `filebridge3-engine:local` and
`filebridge3-worker:local` are locally built tags, not published registry images.
Build explicitly before `up`; repeat build/validation after a moving base tag changes.
Do not configure an automatic image updater for these tags.

After the disposable-host runtime gates in [README](README.md#pending-gates) pass:

**HOST — the same Unraid terminal:**

```bash
"${fb[@]}" up -d --no-build
"${fb[@]}" ps
```

Open the configured public HTTPS address and use the new management token locally.
Verify worker isolation, sandbox, local disk/free-space behavior, missing/unmounted
destinations and interactive sign-in before enabling jobs or using paid sources.

## Compose Manager

Create a stack named `filebridge3`. Paste the standalone YAML into its Compose editor
and the filled example into its ENV editor. Because the source path is absolute, the
stack files can live separately from the checkout. If using a container proxy, add
the optional proxy overlay as the second normal source file. Use the same project
name and settings for CLI initialization and the UI; do not create a second stack.

Keep stack autostart off until the disposable runtime proof passes. Only normal
compose (plus the optional proxy overlay) belongs in the saved startup configuration.
Do not save init/backup/restore overlays as normal startup files. Manager UI labels
open the public HTTPS URL and expose no worker WebUI. Menu names vary by plugin;
the maintained [Compose Manager documentation](https://github.com/mstrhakr/compose_plugin/blob/main/docs/getting-started.md)
describes its stack editor.

## Stop and offline recovery

**HOST — the same Unraid terminal:**

```bash
"${fb[@]}" stop engine
```

Keep the original engine stopped for every offline command. Restore uses the separate
empty target; after successful review, promote it through normal `FILEBRIDGE_STATE_DIR`
and omit both recovery overlays. Never run original and restored engines together.
Keep partial failure output for review. The [owner guide](../docs/owner-guide.md) and
[backup boundaries](../docs/backups.md) give the full review and reauthorization steps.
The existing `compose.backup.yaml` and `compose.restore.yaml` overlays work with the
Unraid standalone file and optional proxy overlay; keep them out of normal startup.
For a full stack stop, in the same HOST terminal use `"${fb[@]}" down`; persistent
host files remain in place.
