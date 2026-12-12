# FileBridge 3.0 development build

The independent Go engine and embedded Vue UI run from this directory. This is an integration build, not a replacement for the running 2.0.1 installation. Do not point it at legacy state, browser profiles or live destinations during development.

Implemented: management/scoped bearer access, jobs and revisions, Drive OAuth with offline refresh and browser-bound PKCE state, read-only Drive planning, exact preview approval, durable queued runs, verified staging/publication, cancellation, restart reconciliation, history, Inbox and authenticated SSE. The separate Playwright worker has passing Windows fake-site tests; its Go integration and real subscription proof are still in progress. Scheduler dispatch, MCP, deployment packaging and migration are not yet complete. A saved schedule is configuration only in this build.

## Build and run locally on Windows

Prerequisites: Go 1.26 or later, Node 26 and npm. From the repository root:

```powershell
npm ci --prefix v3/ui
npm run build --prefix v3/ui
Set-Location v3
go test ./internal/... ./cmd/filebridge
go build -o bin/filebridge3.exe ./cmd/filebridge
New-Item -ItemType Directory -Force .local/destination
./bin/filebridge3.exe init --data-dir .local/state --key-file .local/secrets/state.key
./bin/filebridge3.exe serve --data-dir .local/state --key-file .local/secrets/state.key --root "pilot=$((Get-Location).Path)\.local\destination"
```

Open `http://127.0.0.1:17331`. Read the management token from `.local/state/admin.token` and enter it on the sign-in screen. FileBridge does not print it. The UI retains it only in memory; reload signs out. `.local` and `bin` are ignored by Git. `init` refuses existing state or secrets; `serve` never creates a replacement key. The encryption key must stay outside the state directory and every destination root. On Windows generated secret files have a protected owner/SYSTEM DACL; on Unix they use mode 0600. Existing destination directories are opened, never created as a substitute for a missing mount.

Environment equivalents are `FILEBRIDGE_DATA_DIR`, `FILEBRIDGE_KEY_FILE`, `FILEBRIDGE_ADMIN_TOKEN_FILE`, `FILEBRIDGE_LISTEN`, `FILEBRIDGE_PUBLIC_URL` and `FILEBRIDGE_TIME_ZONE`. Repeat `--root id=absolute-path` for independent non-overlapping destinations. The same state directory has one engine owner; separate machines/installs have distinct job sets. Non-loopback binding requires the canonical HTTPS reverse-proxy origin through `--public-url`. No unauthenticated API is provided beyond health and the browser-bound OAuth callback.

## Google Drive setup

Create a separate Google web application OAuth client for this installation, enable the Drive API, and register `https://YOUR-HOST/api/v1/oauth/google/callback`. Enter its client ID, secret and exact redirect in Accounts, then connect in that browser. Access is `drive.readonly`. The callback verifies granted access and the Drive identity; disconnect first to switch identities. Blank secret preserves the existing value only with an unchanged client ID.

Google device authorization does not support this scope. External OAuth apps in Testing may issue seven-day refresh tokens, so use an appropriate production/personal-use configuration before treating monthly jobs as unattended. Tokens from a different installation or a connected chat service are never imported. The real Unraid callback, refresh lifetime and provider downloads still need their separate pilot proof.

## Safety and verification

Deletion and mirroring are disabled. Planning writes no destination bytes. A run consumes one exact approved snapshot, rechecks revisions and permissions, verifies downloaded size/checksums, and publishes without clobbering a newly created or edited destination. Conflicting source names are excluded with their subtrees; safe unrelated files can finish, but the run reports incomplete/failed. Unknown recovery files are preserved for review. See [storage.md](docs/storage.md), [API v1](docs/api-v1.md) and [worker protocol](docs/worker-api-v1.md).

Run the worker's local fixture tests separately:

```powershell
Set-Location worker
npm ci
npx playwright install chromium
npm run typecheck
npm test
```

These tests use temporary profiles/spools and a fake subscription site. They do not prove Patreon membership, real Mystery Makers downloads, Unraid mount semantics or Linux Chromium sandbox/interactive sign-in. CI keeps those failures visible rather than disabling the sandbox.
