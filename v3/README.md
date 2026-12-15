# FileBridge 3.0 development build

The independent Go engine and embedded Vue UI run from this directory. This is an integration build, not a replacement for the running 2.0.1 installation. Do not point it at legacy state, browser profiles or live destinations during development.

The [owner guide](docs/owner-guide.md) covers first run, review controls, routine operation and recovery. Docker templates and their remaining host proof are in [deployment](deploy/README.md). The [Unraid package](deploy/unraid.md) provides a standalone Compose file, matching environment example and optional container-proxy overlay for owner installation.

Implemented: management/scoped bearer access, jobs and revisions, Drive OAuth with offline refresh and browser-bound PKCE state, read-only Drive planning, exact preview approval, durable queued runs, verified staging/publication, cancellation, restart reconciliation, history, Inbox, authenticated SSE, scoped MCP tools and durable scheduler dispatch. The browser worker integrates with engine rules, immutable item previews, verified publication, a durable seen ledger and a private interactive login proxy. Real subscription proof, container deployment validation and migration are still in progress.

Previews, the planning step of Run and site sign-ins show what they are doing while they work and can be cancelled. A preview may take up to an hour and continues when the browser or a proxy drops the request; the page collects the result afterwards. Shortcuts inside a Drive folder are followed and saved under the shortcut's own name. Inbox entries can be read, dismissed or cleared, and a failed run leaves the Inbox once the same job succeeds; History keeps every run. A web job can import its fetched-item history from FileBridge 2.0, and fetches every new item unless it has a limit. Jobs can be exported to and imported from JSON files, with the pattern groups and site rules they use. Named groups of file patterns are kept in Settings and chosen per job; jobs follow later changes to a group. The job editor can browse a storage location and create folders in it, and converts folders pasted from Windows to forward slashes. The UI fills a 1920x1080 window and stacks on a phone; long paths shorten their folders and keep the file name.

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
./bin/filebridge3.exe root-enroll --data-dir .local/state --key-file .local/secrets/state.key --root "pilot=$((Get-Location).Path)\.local\destination" --confirm-root pilot
./bin/filebridge3.exe serve --data-dir .local/state --key-file .local/secrets/state.key --root "pilot=$((Get-Location).Path)\.local\destination"
```

Open `http://127.0.0.1:17331`. Read the management token from `.local/state/admin.token` and enter it on the sign-in screen. FileBridge does not print it. The page then offers to set a username and password, which keep a browser signed in for 30 days; a token is kept in memory only, so a reload ends that sign-in. `.local` and `bin` are ignored by Git. `init` refuses existing state or secrets; `serve` never creates a replacement key. The encryption key must stay outside the state directory and every destination root. On Windows generated secret files have a protected owner/SYSTEM DACL; on Unix they use mode 0600. Existing destination directories are opened, never created as a substitute for a missing mount.

Environment equivalents are `FILEBRIDGE_DATA_DIR`, `FILEBRIDGE_KEY_FILE`, `FILEBRIDGE_ADMIN_TOKEN_FILE`, `FILEBRIDGE_LISTEN`, `FILEBRIDGE_PUBLIC_URL` and `FILEBRIDGE_TIME_ZONE`. Repeat `--root id=absolute-path` for independent non-overlapping destinations, or pass `--roots-json` / `FILEBRIDGE_ROOTS_JSON` as an array of `{id,label,path}` objects. Root IDs start with a lower-case letter and contain at most 40 lower-case letters, digits or hyphens. Schedules use explicit IANA time zones. The same state directory has one engine owner; separate machines/installs have distinct job sets.

Every root also needs offline owner enrollment. `serve` never creates or repairs its reserved marker; an empty mountpoint cannot acquire an old destination's authority on restart. Proposals, writes and journal recovery bind to the verified enrollment. Replacement invalidates old queue/approval snapshots and preserves unknown recovery files. See [destination enrollment](docs/destination-enrollment.md); never enroll a live or legacy destination during development.

An optional owner-configured public HTTPS [notification webhook](docs/notifications.md) delivers bounded JSON attention alerts. Inbox remains the source of truth, and notification delivery cannot authorize work.

Owner [recovery review](docs/recovery-review.md) records acknowledgement without changing preserved files or root availability. Owner [fetched-item history](docs/web-seen.md) lists the current web-job context and permits deliberate selected forgetting; future previews retain normal job authority. The isolated [health command](docs/health.md) checks engine liveness without reading state or secrets.

Offline [state backup, verification and restore](docs/backups.md) use an encrypted SQLite snapshot plus an authenticated manifest. Restore keeps history and destination bindings, disables jobs, pauses schedules, revokes agents and requires sign-in/configuration review. Keep keys and tokens separately; never run the original and restored copy together.

Non-loopback binding requires the canonical HTTPS reverse-proxy origin through `--public-url`. The proxy must preserve that exact Host and provide HTTPS to clients. Restrict the engine port to the proxy host or a private container network; the Host gate does not encrypt the proxy-to-engine connection. Only the configured canonical Host is accepted remotely. Literal loopback/localhost also requires a loopback peer address. No unauthenticated API is provided beyond health and the browser-bound OAuth callback. Twenty failed bearer attempts from the direct peer address in one minute temporarily block that peer; forwarded-address headers are not trusted, so users behind one proxy share this limit.

Back up the encryption key and management token separately with their protected permissions. The management token defaults inside the state directory, but the provided backup command includes only the encrypted database and manifest. Never restore a key from another installation. Actual host/provider recovery rehearsal and legacy migration remain release gates.

## MCP access

Use the Streamable HTTP endpoint `https://YOUR-HOST/mcp` with `Authorization: Bearer <scoped-agent-token>`. Create the credential in Settings and grant only the required scopes/jobs. The management token is refused at this endpoint. Tool discovery follows the token scopes; tools include permitted job reads, immutable previews, pending proposals, approved apply, autonomous configured runs, cancellation, run status and account status. Source capabilities and secrets stay redacted.

Agents need no separate skill or briefing: on connecting they receive short instructions for the usual task, and the `how_to_use` tool gives them the full guide ([agent-guide.md](internal/api/agent-guide.md)).

Credential creation requires selected job IDs or an explicit `allJobs:true` with an empty selection. That option also grants access to future jobs. A disabled job refuses agent proposals/runs; the owner may still run it explicitly. Agents cancel only runs they initiated. An override preview reads through the owner's Drive access; on a job that requires approval, item details stay hidden from scoped tokens until then.

**Hands-off monthly links:** set a Drive job to run without approval and give an agent `jobs:read`, `jobs:propose`, `jobs:run` and `runs:read` for it. The agent calls `run_job` with the new folder link and issue month; FileBridge saves them on the job and downloads the files. Nobody has to approve anything. On a job kept on approval, the owner has seven days to approve an agent's update.

Agents cannot approve proposals or change roots, credentials, filters, deletion or authority policies. Preview and run requests require stable request IDs; reuse them after a lost response. The endpoint is stateless and rechecks the credential on every HTTP request, including revocation. See [API v1](docs/api-v1.md).

## Schedules

Schedules start only with the explicit engine runtime. Enabled jobs owned by this installation use durable occurrence claims and an internal job-bound identity that survives management-token rotation and is never accepted as a bearer. Approval jobs create a preview in Inbox; configured autonomous jobs queue the exact preview. Existing work or a current pending preview prevents overlapping scheduled requests. Pause stops new scheduled planning/queueing; already queued/running work retains its authorization. See [scheduler behavior](docs/scheduler.md) for missed runs and daylight-saving changes.

## Browser worker

Configure all three operator settings together: `--worker-url` / `FILEBRIDGE_WORKER_URL`, `--worker-token-file` / `FILEBRIDGE_WORKER_TOKEN_FILE`, and `--worker-spool` / `FILEBRIDGE_WORKER_SPOOL`. The worker origin is private; the token is a protected file, and the spool is an existing read-only mount in the engine. Keep the spool separate from state, secrets and destinations. The worker receives only its own token, profiles and writable spool. Engine keys/database/destinations are never mounted into it. Cancellation waits for the shared browser teardown before removing owned scratch files, including when abort and finalization request close together.

Save declarative site rules in Settings, then pick the rule on a web job. There are no host lists: the worker's browser may go to and download from any public address (sign-in through Patreon, items on other sites, files on a CDN), and never to a private or local network address. Profiles are derived from the installation and rule IDs. Web previews authorize exact items and folders with file counts/bytes unknown until staging. Existing different bytes are preserved as conflicts; identical verified bytes support retry. Agents cannot override web source URLs; their previews have a durable fifteen-minute cooldown, including failed attempts. Owner actions and explicit schedules retain their configured frequency.

In Accounts choose Start sign-in, open the private window in that same browser, sign in there, then choose Finish sign-in. The engine verifies the protected start page before reporting success. The ten-minute HttpOnly viewer cookie authorizes only that window, with a fixed private worker route; it grants no API access. Closing, replacing, completing or expiring the lease closes its WebSocket. A new Start recovers from a reloaded Accounts page by replacing the prior lease for that rule. Windows reports unavailable when the worker has no Linux display service. See [web provider](docs/web-provider.md).

Per-file web downloads default to 32 GiB, configurable with `--web-max-file-bytes` / `FILEBRIDGE_WEB_MAX_FILE_BYTES` (one byte to one TiB). The plan also caps that value at the worker-reported spool quota. A lower current engine limit applies at dispatch. The worker enforces its own per-file quota cap independently. A shared spool budget checks logical quota and real disk-free reserve while downloading; completed items are released only after destination publication and the seen commit. Exclusive hard-link adoption avoids a second full file copy. The 250 ms guard can overshoot between measurements; filesystem quotas or a dedicated volume provide a hard ceiling. See the operator settings in [worker API](docs/worker-api-v1.md).

## Google Drive setup

Create a separate Google web application OAuth client for this installation, enable the Drive API, and register `https://YOUR-HOST/api/v1/oauth/google/callback`. Enter its client ID, secret and exact redirect in Accounts, then connect in that browser. Access is `drive.readonly`. The callback verifies granted access and the Drive identity; disconnect first to switch identities. Blank secret preserves the existing value only with an unchanged client ID.

Google device authorization does not support this scope. External OAuth apps in Testing may issue seven-day refresh tokens, so use an appropriate production/personal-use configuration before treating monthly jobs as unattended. Tokens from a different installation or a connected chat service are never imported. The real Unraid callback, refresh lifetime and provider downloads still need their separate pilot proof.

## OneDrive setup (personal accounts)

Register an app at entra.microsoft.com for "Personal accounts only", with `https://YOUR-HOST/api/v1/oauth/onedrive/callback` as a Web redirect, and enter its client ID and secret value in Accounts. The app registration must live in a directory (since June 2024), for example that of an existing Azure account. FileBridge asks for `Files.Read.All` and `offline_access` and has no call that changes anything. Jobs take the address of an open folder or a Share link; folders others added are followed, OneNote notebooks are skipped, and downloads are checked with QuickXorHash where OneDrive provides it, otherwise by size. Work and school accounts and SharePoint are not supported. Not yet proven against a real account.

## Network folders

A job can read any `\\server\share\folder` on a Windows, Unraid or other SMB 2/3 server. The engine connects to port 445 of the server itself, so nothing has to be mounted or listed in the stack. Each server's sign-in is entered once in Accounts, stored encrypted, and not used again after a refusal until it is re-entered. FileBridge only reads there. Links and junctions are not followed, and checksum comparison is not available.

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

These tests use temporary profiles/spools and a fake subscription site. The Chromium fixture suite runs on Windows and Ubuntu CI with the sandbox enabled; DELL passed the expanded 141-test suite including shared path vectors, spool accounting, exclusive adoption and live/finished item release. Current cross-platform results are recorded in the repository's FileBridge 3 checks workflow. The ephemeral Ubuntu runner uses a binary-specific AppArmor user-namespace allowance; no global sandbox disable is used. This does not prove Patreon membership, real Mystery Makers downloads, Unraid mount semantics, container sandbox configuration or interactive sign-in.
