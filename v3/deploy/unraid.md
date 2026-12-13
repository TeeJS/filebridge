# FileBridge 3 on Unraid

An ordinary Compose Manager stack: two published images from `ghcr.io`, one compose
file and one env file. Nothing is built on the server and nothing needs to be created
by hand.

> Status: the images and the first-start behaviour described here are being finished.
> Until the first image is published and tested, this page is the target, not a
> tested install.

## What runs

| Container | What it does | Port |
|---|---|---|
| `filebridge3-engine` | The app: web UI, jobs, schedules, history | 17331 |
| `filebridge3-worker` | Headless Chromium for sites that need a browser sign-in (Patreon and similar) | none |

The worker is separate so a web site it visits can never reach FileBridge's database
or your files. Chromium runs with `--no-sandbox`; the separate container is the
boundary, as in most images that run a browser.

## Folders

| Host | In the container | Holds |
|---|---|---|
| `/mnt/user/appdata/filebridge3` | engine `/config` | database, keys, settings |
| `/mnt/user/appdata/filebridge3/worker` | worker `/config` | browser sign-ins |
| `/mnt/user/appdata/filebridge3/spool` | worker `/spool` | downloads in progress |
| `/mnt/user/homedirs/tschmitz` | engine `/destinations/home` | where downloaded files go |

Docker creates the app-data folders on first start. The containers start as root only
long enough to give those folders to `PUID`/`PGID` (99:100, Unraid's `nobody:users`),
then run as that user.

Each job chooses a folder inside the destination, for example `Models/Mystery Makers`.
On first start FileBridge writes one small marker file, `.filebridge3-root`, at the top
of the destination, so it can tell later if the share is missing or a different folder.

## Install

1. **Docker > Compose Manager > Add New Stack**, name it `filebridge3`.
2. **Edit Stack > Compose File**: paste [compose.unraid.yaml](compose.unraid.yaml).
3. **Edit Stack > ENV File**: paste [filebridge.unraid.env.example](filebridge.unraid.env.example).
   The values are already the ones for this server.
4. **Compose Up.**
5. Open the engine's log in the Docker tab. On first start it prints the sign-in token
   once. Open `http://192.168.1.25:17331` and sign in with it.

## Updates

Compose Manager **Update Stack** (or the Docker tab's update check) pulls the newest
`latest` images. Your data stays in the app-data folder.

## Later: HTTPS through NPM Plus

Needed before connecting a Google account: Google only accepts sign-in return
addresses that are HTTPS.

1. In NPM Plus, add a proxy host for the chosen name, forwarding to
   `http://192.168.1.25:17331`, with **Websockets Support** on.
2. Set `FILEBRIDGE_PUBLIC_URL` in the ENV file to that `https://` address, then
   **Compose Up** again.
