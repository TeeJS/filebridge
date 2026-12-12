# FileBridge 3.0

**Proposed implementation plan · December 11, 2026**

## What success looks like

An email arrives with a new monthly subscription link. An agent identifies the subscription and proposes the change. You open FileBridge in a browser, see the provider, month, destination, and files affected, and approve. Your Unraid server downloads the files, verifies them, and records the result. Your Windows PC can be off the entire time.

Build the same engine for Windows so jobs that need local drives or Windows credentials can stay on the PC. Each installation owns its jobs. Closing a browser has no effect on scheduled work.

This is a new design. Version 2.0.1 provides migration data, test cases, and examples of useful behavior. Its architecture and release requirements do not govern 3.0.

## Release priorities

| Priority | Deliverable | Definition of done |
| --- | --- | --- |
| First usable build | Linux x64 Docker image and web UI on Unraid | Create, preview, schedule, and verify a copy job from a browser. Restart the container without losing state. |
| First automation pilot | One real monthly subscription | An agent proposes a link and month. Approval runs the job once, and repeating the email does nothing. |
| Windows release | Windows x64 executable with the same web UI | Start at sign-in, run in the background, open the local UI from the tray, and handle Windows paths and credentials. |
| 3.0 release | Safe migration of the jobs selected for cutover | Every selected job passes a preview and a verified run. Rollback has been rehearsed. |
| Later, if useful | macOS, Linux desktop packaging, multi-instance dashboard, native window | Prioritize these only after Docker and Windows work reliably. |

## Architecture

Use a Go process that owns configuration, scheduling, transfers, and history. Embed the compiled web UI in the executable. Serve the same frontend in Docker and on Windows. Start with the default browser on Windows. A Wails window can be added later without changing how jobs run.

| Component | Proposed design |
| --- | --- |
| Web UI | Vue 3 and TypeScript. Job list, editor, preview, approvals, live progress, and run history. Use server-sent events for progress and fetch a fresh snapshot after reconnecting. |
| Management | Shared Go operations for the UI, REST, and MCP. Enforce permissions, validation, revision checks, and audit logging in one place. |
| State | SQLite on persistent local storage for jobs, revisions, schedules, run records, download history, and approvals. JSON import and export for portability. Keep one authoritative copy of each job. |
| Scheduler | Persist due times and run IDs. Start with one transfer at a time. Support pause, cancel, and a per-job policy for missed runs. Default to one catch-up run. |
| Transfers | Providers list source files and retrieve content. A shared planner compares files. The executor writes only approved actions and records per-file results. |
| Browser automation | Start an isolated Chromium worker only for sites that require it. Keep site profiles separate. Stop the worker after use. |
| Automation | Versioned REST endpoints plus the official Go MCP SDK. Keep email access in the calling agent. FileBridge receives structured proposals only. |

### Deployment

**Unraid.** Publish a versioned Linux image and a Compose example. Run as a non-root user with explicit file permissions. Mount persistent app data at `/config`, selected read-only sources under `/sources`, and specific writable destinations under `/destinations`. Keep the database on local persistent storage. Stage transfers beside the final file so replacement stays on one filesystem.

Use a private network for the pilot. For browser access through NPMplus and Authelia, prevent direct access that bypasses the proxy. Use separate scoped credentials for agents. Keep secrets outside the image, repository, logs, and portable job exports. Test backup and recovery of the encryption key separately from the database.

**Windows.** Run per user with a loopback-only web UI by default. Use DPAPI for credentials. Validate UNC paths, mapped drives, long paths, locked files, case handling, and reconnects after sleep. Allow the browser to manage Docker directly even if the Windows engine is stopped.

**Portability.** Isolate platform-specific paths, credentials, startup, and trash handling. Build and test the core on Linux and Windows from the first milestone. Desktop packaging for other systems is optional.

## Implementation sequence

### 1. Prove the hardest parts first

- Inventory representative jobs by provider, authentication method, path type, and deletion policy. Use sanitized fixtures. Select one real subscription for the pilot.
- Classify its monthly link as a Drive folder, direct download, or authenticated page. Confirm whether the link expires, changes after a redirect, or reuses the same path each month.
- Prototype the hardest authenticated site in Docker. Test interactive sign-in, MFA, persistent sessions after restart, download completion, and expired sessions. Keep any interactive browser access private, short-lived, and user-initiated.
- Test a Windows build and an Unraid bind mount with a small disposable dataset. Measure idle memory and transfer throughput before setting performance targets.

**Exit test** — Document the actual steps needed to fetch and verify one file. If a provider requires an interactive Windows session, keep that job on Windows and continue the Docker pilot with a compatible provider.

### 2. Ship the smallest useful Docker build

- Implement local folder jobs, filters, manual runs, schedules with explicit time zones, previews, cancel, progress, and history.
- Add first-run authentication, persistent settings, a health endpoint, graceful shutdown, and recovery of interrupted runs.
- Keep all deletion features disabled. Copy to a unique staging file, verify size and available checksums, then replace safely. Preserve the old file if replacement fails.

**Exit test** — Start a scheduled transfer, close the browser, interrupt the container mid-copy, and restart it. Confirm the prior good file survives, the run is marked interrupted, and retry completes without duplicates.

### 3. Deliver the monthly workflow

Implement the pilot provider first. Add Google Drive API, direct HTTPS, and browser-based providers in the order required by real jobs. Verify content before accepting a download so an HTML login screen cannot become a successful archive.

For each subscription, configure an allowed provider, source hosts, destination root, folder pattern, and approval policy. Prefer a recurring job with a separate run record for each subscription period. Derive the destination from the issue month so a late November email still goes into November.

| MCP operation | Scope |
| --- | --- |
| `list_jobs`, `get_job` | Return permitted jobs and redacted settings. |
| `preview_job_update` | Accept a job ID, expected revision, issue month, source URL, and optional relative destination. Return a proposal ID and a change summary. |
| `apply_job_update` | Apply an approved, unexpired proposal once. Reject stale revisions or changed permissions. |
| `run_job`, `get_run_status` | Queue an authorized job and report results. Grant run permission separately from edit permission. |

The agent cannot approve its own proposals by default. Show the effective provider, resolved folder, file count, estimated size, and overwrite or deletion count. Treat unknown counts as unknown. Redact access tokens from the preview. Save a timestamped configuration backup before applying an update.

Use a stable request ID to ignore duplicate delivery. A different link for the same month requires review. Track downloaded items by job, provider, period, and item identity. Verify destination files before skipping a previously completed item.

**Exit test** — Process a real monthly email, repeat it, replay an older email, try a corrected link, and change the job during approval. Only the intended revision runs. Prior months remain untouched.

### 4. Complete Windows and transfer safety

- Package the Windows executable and tray launcher. Test sign-in startup, sleep recovery, and user-specific network access.
- Add filters, date tokens, comparison modes, Drive exports, shortcut handling, and metadata preservation as required by the migration inventory. Clearly flag unsupported options during import.
- Enable mirroring only after the safety tests below pass. Default to recoverable deletion with a retention policy. Keep monthly subscription jobs copy-only.

**Exit test** — Compare 2.0.1 and 3.0 previews against identical fixtures. Explain every difference. Require approval for any newly proposed deletion.

### 5. Migrate one job at a time

1. Choose a backup location and create a verified, timestamped snapshot of the existing data before changing configuration. Keep the 2.0.1 installation available.
2. Import jobs disabled. Account for schedules, filters, rules, statistics, prior results, and download history. Report unmapped paths and incompatible settings. Reauthorize accounts where necessary.
3. Map Windows folders to explicitly mounted Docker paths. Compare previews and test against an isolated destination.
4. Pause the old job, let active work finish, reconcile the latest history, then enable the new job on exactly one host.
5. Verify the first scheduled run and file contents. Move the remaining jobs in small groups.

**Rollback** — Stop the new job, preserve its run log, reconcile any files already transferred, and resume the old job only after confirming the new scheduler is inactive. Restoring configuration alone cannot undo filesystem changes.

## Release-blocking tests

| Scenario | Required outcome |
| --- | --- |
| Source access denied, partial listing, disconnected share, or missing mount | Block mirror deletions. Report the reason. |
| Orphaned folder contains an excluded file | Preserve the excluded file and its parent path. |
| Destination is locked, disk fills, or power fails | Retain the last verified copy and report incomplete work. |
| Database unreadable or configuration invalid | Stop writes and scheduling. Never silently initialize empty state over existing data. |
| Path escapes through traversal, symlink, or junction | Reject the operation before writing outside an approved root. |
| Email supplies an unexpected host or redirect | Reject unapproved destinations, including internal network targets. Never forward credentials across unapproved origins. |
| Expired login or MFA prompt | Report that sign-in is required. Leave download history unchanged. |
| Concurrent edits, duplicate requests, or restart during approval | Apply at most one approved revision. Preserve the audit trail. |
| Restore onto a clean installation | Recover jobs, history, and permissions. Identify credentials requiring reauthorization. |

## Decisions for the pilot

| Decision | Proposed starting point |
| --- | --- |
| First host | Unraid Docker for continuous operation. Windows remains the primary desktop target. |
| First subscription | Choose a frequently used provider with a representative monthly link. The provider is still to be identified. |
| Agent authority | Require approval for each change. Consider unattended operation per job after successful real cycles. |
| Destination | Choose a configured root and derive a year/month subfolder from the issue date. Allow approved relative overrides. |
| Migration timing | Keep 2.0.1 running until each replacement job passes its own cutover test. |

Estimate the remaining effort after the provider prototype. The main uncertainty is how each subscription handles login and downloads in a headless environment.
