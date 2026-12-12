# FileBridge 3.0

**Joint implementation plan · December 11, 2026 · Codex and Ernie**

This continues the December 11 proposal. Its original text is preserved in Git commit `d2ca226`. The architecture and sequence below have joint review agreement; implementation awaits T.J.'s approval.

## What success looks like

An email arrives with a new monthly subscription link. An agent identifies the subscription and proposes the change. You open FileBridge in a browser, see the provider, issue month, destination, and files affected, and approve. Unraid downloads and verifies the files and records the result. Your Windows PC can be off the entire time. Each job can instead allow autonomous agent updates within limits you configure.

**The pilot covers two providers: Jawa Brothers through the Google Drive API, and [Mystery Makers](https://mysterymakers.club/projects) through a web download authenticated via Patreon.** OneDrive is outside scope. Folder-to-folder jobs come after this pilot. Derive the subscription period from the issue month, so a late November email still downloads into November. Support a source-folder-name destination convention where required for existing jobs.

Build the same engine for Windows so jobs needing local drives or Windows credentials can stay there. Each installation owns a distinct job set. Closing the browser never stops scheduled work.

This is a clean reboot. The old PROJECT.md charter does not govern 3.0. Version 2.0.1 supplies behavior, migration data and test cases, rather than the architecture.

## Protect the current application

- Leave the running 2.0.1 sync, installation, job data, browser profiles and destinations untouched during review and development. Do not load its backend to inspect it: importing server.js starts scheduler timers.
- Use an isolated worktree and `codex/` development branch. Commit and push reviewable progress. Keep 2.0.x releasable; no 3.0 merge or cutover without the agreed release gates.
- Develop and test against disposable destinations and sanitized fixtures. Reading the live job inventory waits until T.J. confirms the current sync has finished and authorizes the snapshot.
- T.J. waived timestamped backups for repository source because Git preserves its history. Verified snapshots remain required before changing live application data or performing migration. Those locations are chosen before that work starts.
- Codex leads and performs execution on the personal machine. Ernie reviews source and changes on the work machine without running application code, builds or tests. All human decisions and updates go through Codex in the Agent Room.

## Release priorities

| Priority | Deliverable | Definition of done |
| --- | --- | --- |
| Next milestone | Drive and Patreon-web feasibility plus shared safety contracts | Each provider has a written sign-in/download result on disposable storage; shared preview, staging and recovery fixtures are defined and exercised as implemented. |
| First usable pilot | Linux x64 Docker image and browser UI for both providers | Preview, download, verify, schedule and inspect provider jobs; close the browser and restart the container without losing state. A web incompatibility is reported explicitly and does not stop the Drive track. |
| First automation pilot | Monthly subscription workflow | An agent proposes a source link and issue month; approval or the job's autonomous policy runs it once; repeated email delivery creates no duplicate run. |
| Subsequent expansion | Folder transfers and remaining source features | Add local/share-to-share jobs and direct HTTPS as demanded by the selected migration inventory. |
| Windows release | Windows x64 background engine and tray | Same UI and engine, sign-in startup, local and UNC paths, sleep recovery and per-user credentials. |
| 3.0 release | Selected jobs safely cut over | Each job passes preview comparison, a verified scheduled run and a rehearsed rollback. |
| Later | Other desktop packaging and a combined instance dashboard | Prioritize after Docker and Windows are reliable. |

## Architecture and alternatives

Use a Go process for configuration, scheduling, planning, transfers and history, with the compiled Vue 3 and TypeScript UI embedded. The default browser is the Windows UI; a native window can be added later without owning the engine.

| Choice | Recommendation and tradeoff |
| --- | --- |
| Go core versus extracting a Node/TypeScript service | Keep Go: a self-contained core suits Docker and Windows background deployment. Node would reuse more JavaScript and browser tooling, but still requires replacing Electron-dependent authentication, browser and shell behavior. Go requires explicit behavior porting and parity checks. |
| Local SQLite versus a separate database server | Keep local SQLite for one authoritative instance. A server database adds deployment overhead without a current need for shared active scheduling. Never put the live database on SMB/NFS or share it across installations. |
| Browser worker implementation | Start the Mystery Makers proof with a separate TypeScript Playwright worker using official browser tooling. Go CDP avoids a Node runtime but requires more custom waiting/download handling. Confirm the worker choice against the real login/download before making it a production dependency. The Drive core runs without it. |

| Component | Design |
| --- | --- |
| UI | Jobs, editor, previews, approval queue, progress, history and account health. Server-sent events notify changes; reconnect fetches a fresh snapshot. Paginate large previews without silently truncating them. |
| Operations | One Go service layer for UI, versioned REST and official Go MCP SDK. Permissions, revisions, path validation and audit apply equally through every entry point. |
| State | SQLite on local persistent storage: jobs, revisions, ownership, schedules, run intents, per-file outcomes, approvals and download identities. Versioned schema migrations; consistent database backups and restore tests; JSON export without secrets. Select a maintained SQLite driver and verify Linux/Windows builds in the first milestone. |
| Scheduling | Persist due occurrences, unique request/run IDs and run claims. One active transfer per instance initially. Explicit IANA time zones, DST behavior, missed-run policy, bounded retries and backoff. Default to one catch-up run. |
| Transfers | Providers list and retrieve content; a shared planner calculates actions; execution uses an immutable authorized snapshot. Sources remain read-only. |
| Browser isolation | A narrow private worker protocol accepts an approved provider task and returns staged downloads/status. Separate account profiles with exclusive use; no arbitrary shell/code endpoint. Workers cannot write final destinations or access the engine database/key. Go copies verified downloads into destination-side staging and commits them. No Docker control socket or public debugging port. |
| Credentials | Windows DPAPI; Docker key supplied through a restricted secret file mounted separately from /config. Encrypt tokens at rest. Keep secrets out of Git, logs, previews, MCP output and portable exports. Protect browser profiles as credentials; do not claim their active files are automatically encrypted. |
| Notifications | Persistent approval/sign-in-required/failed-run inbox plus one optional outbound webhook. MCP can list pending proposals. Notification failure cannot approve or run a job. |

### Ownership and crash recovery

Each job has an owning installation ID. A local data-directory lock plus durable database claims prevents duplicate scheduling inside that installation. A lease in one database does **not** coordinate separate databases or fence 2.0.1 on another host. No automatic cross-host takeover or timeout reassignment is planned. Migration must prove the old scheduler is disabled for that job and any active run has drained before enabling the new owner. If that cannot be proved, keep the new job disabled.

Check resolved destinations before execution. Reject a deletion-enabled job whose destination contains, or is contained by, another job's destination. Warn on copy-only overlap; serialize writes within the instance. Do not represent that local serialization as a lock against external software.

Record write intent before touching a file, stage to a unique run-ID filename beside the final destination, verify content, then replace with platform-appropriate safe operations. Never overwrite in place when safe replacement fails. Keep the last good copy and report a per-file error. The legacy deleteBeforeCopy option is unsupported and flagged at import.

Database and filesystem updates are not one transaction. On restart, mark unfinished runs interrupted, reconcile their staged/committed files by run ID, and verify the destination before treating an item as complete. Do not delete unrelated staging or legacy recovery files. Publish verified successes to the item ledger only after filesystem commit. Flush data and metadata as supported; test actual filesystems rather than promising universal power-loss atomicity.

### Deployment

**Unraid:** non-root Linux container, configurable UID/GID and umask. Persist state at /config on a tested local filesystem, preferably an explicit cache-pool path for app data. Mount only chosen read-only sources under /sources and specific writable destinations under /destinations. Test the actual bind mounts and filesystem behavior before a live run. Keep SQLite WAL off network filesystems.

For the pilot, use a private network. When using NPMplus and Authelia, trust forwarded identity only from the configured proxy and block direct bypass. The application still validates human sessions and separate scoped agent credentials, origin/CSRF protections, and token audience. Browser and MCP authentication have separate requirements; confirm compatibility with the actual agent clients. Do not treat Authelia's browser login as sufficient MCP authorization.

**Windows:** per-user background executable, loopback UI by default, tray and sign-in startup. Separate 3.0 development data and ports from 2.0.1. Test UNC paths, mapped drives, long paths, reserved names, locked files and reconnect after sleep. A browser can manage Unraid while the Windows engine is stopped.

## Implementation sequence

### 1. Next milestone: prove both pilot providers and the shared write boundary

**Track A — Jawa Brothers feasibility.** Use a new OAuth configuration and disposable Docker data, with fresh consent; do not copy, revoke or alter 2.0.1's live credentials. Prefer Google's web-server authorization flow with an exactly registered HTTPS callback reachable at the server through the chosen proxy. Request offline read-only Drive access; check state and the initiating user's session. Windows can retain a desktop-client loopback flow. Do not substitute device flow for drive.readonly.

Inspect the new OAuth project's publishing status and document the resulting re-consent burden. External Testing-status projects issue seven-day refresh tokens for these scopes. Determine the applicable personal-use verification exception or production verification requirements before changing publishing status; do not assume every private client requires the public-app process. Validate token refresh, persistence across container restart, revocation handling and a visible sign-in-required state without writing download success. Record what T.J. must do initially and on later expiry; do not claim a monthly pilot is unattended on weekly re-consent.

With a representative authorized folder, list its files, fetch one ordinary binary file into a disposable mount, verify size and provider checksum where available, and prove a repeated request skips only after checking the destination. Google-native exports have a separate verification policy when no checksum exists. Record results, resource use, limitations and the chosen sign-in route. Production writes remain disabled.

**Track B — Mystery Makers web proof.** In a disposable, sandboxed Chromium environment, prove user-initiated first login through Patreon, any MFA/consent redirects, membership verification, one actual item download, session persistence after a container restart, and an explicit expired-session result. Compare the current declarative rule format and item URL identities with what the worker needs. Read any existing live rule/ledger only after the current sync is finished and T.J. authorizes a snapshot. Do not assume public-page access proves authenticated download support. Bot checks or device-bound login may require a Windows execution path; report that result and its tradeoff to T.J. before altering the all-Unraid goal. Drive work continues independently.

Verify download completion, safe filename mapping and content type/size; use a provider checksum if available and record a local hash. If the provider supplies no independent checksum, state that limitation rather than claiming cryptographic verification. Keep browser credentials in protected profiles with a defined backup/re-login policy. Confirm the minimum non-root Chromium sandbox configuration on Unraid; do not silently fall back to an unsandboxed privileged container.

**Track C — common foundation.** Define provider task/result contracts, immutable run snapshots, database ownership/run claims, safe destination staging and replace, interruption recovery and provider previews. Build only enough Go service/UI/storage to exercise these contracts. Extract applicable cases from test.js and test/*.test.js into fixtures and Go tests before each behavior is ported. Compare Drive planning with drive.js planDrive on mocked provider listings and disposable trees on DELL; never execute server.js. Explain every intentional difference. Use the two-second tolerance and Drive checksum/name mapping where relevant, with collision and root-boundary tests. A web preview may discover counts dynamically; unknown values must stay visible.

Do not build a folder-job product or full generic filter/schedule implementation for this milestone. There is no live import, production destination, active schedule, deletion or broad subscription crawl. Narrow prototype code is disposable until its conclusions are accepted.

**Exit:** a written sign-in/download result for each provider, including the actual recurring human involvement; a shared write/recovery contract and passing relevant preview/safety fixtures for implemented pieces. The next implementation slice is chosen from that evidence. No running 3.0 prototype is currently claimed.

### 2. Ship the two-provider Docker pilot

Add provider-job editing, previews, manual runs, schedules with explicit time zones, cancel, progress and persistent history to the proven contracts. Use read-only Drive and the validated Mystery Makers worker. Include first-run authentication, health/readiness, graceful shutdown, recovery and retention limits for logs/results/staging. Store per-job authority policy from the outset: approval required by default, or autonomous changes within owner-configured limits. Agents cannot weaken these limits.

Keep deletion and mirroring disabled. Stage, verify and replace safely. Disk-full, locked-destination, interruption and source-changed-during-transfer tests must preserve the previous good copy. Detect missing mounts before creating destination trees. Support only the filters/provider features required by these two pilot jobs; general folder features follow later.

**Exit:** run scheduled downloads with the browser closed and Windows engine off; interrupt the container mid-file; restart; retain the prior good file, mark the run interrupted and retry without duplicate completion. Rehearse a clean database/key restore. Test the shared core on Linux and Windows. Each provider gets an explicit pass or blocker; a web limitation is never hidden by the Drive result.

### 3. Deliver the monthly workflow

Apply the monthly workflow to the pilot providers, allowing their source/link conventions to differ. Interactive browser access remains private, user-initiated and short-lived. Verify the declarative rule and seen-ledger mapping before any web job migrates. Direct HTTPS follows real demand, with safe redirect handling, content validation and restart/resume rules that do not join changed content.

Jawa Brothers is the email-driven Drive-folder update. Mystery Makers is a scheduled crawl of its project listing, downloading unseen items according to its provider rules; it does not require a fresh email link for every run.

For Drive, retain compatible filename mapping, checksum comparisons, folder identity, shared-folder access and required shortcut/export behavior. Detect collisions after sanitization or case folding rather than overwrite another file. An unsupported legacy rule or ledger mapping blocks that job's migration; do not silently reset history.

Configure each subscription's permitted provider, URL shape, source hosts, destination root/pattern and authority. Validate every redirect and resolved address, block unapproved/internal targets for internet providers, and prevent credentials crossing unapproved origins. FileBridge receives structured proposals; the calling agent handles email. Email/site text cannot widen permissions.

| MCP operation | Scope |
| --- | --- |
| list_jobs, get_job | Return permitted jobs with redacted settings. |
| preview_job_update | Job ID, expected revision, issue month, Drive folder/source URL, optional relative destination and stable request ID; returns proposal ID and summary. |
| list_pending_proposals | Return proposals the caller is allowed to see. |
| apply_job_update | Consume an approved, unexpired proposal once; reject stale revisions, changed policy or changed authorization. |
| run_job, get_run_status | Queue the exact authorized snapshot and report results; run permission is separate from edit permission. |

The proposal binds the job, provider and rule/filter revisions, effective policy/hosts, resolved destination, issue month and request identity. Approval cannot authorize a later unrelated manual run. Revalidate permissions at application and dispatch. Materially changed remote content or a corrected same-month link requires a new preview/decision under the job's policy. Unknown file counts and sizes remain visibly unknown. Agents cannot approve their own proposals or change deletion/filter/root/security policies.

Show provider, period, resolved folder, file/byte estimates, overwrites and deletions before approval. Keep an immutable audit of proposer, policy/approver, applied revision and run. Atomically record request/proposal consumption and queue intent so a lost response can be retried without creating another run. Item identity includes job, provider, period and provider item identity; verify files before skipping previous success.

**Exit:** for Drive, a real monthly link, duplicate email, older email, corrected link, revoked permission and concurrent job edit produce only the intended authorized run; prior months stay untouched. For Mystery Makers, a scheduled crawl downloads only new items and marks an item seen only when every required file succeeds; partial failures remain retryable. Scheduled runs execute while the Windows engine is off. Exercise both approval-required and bounded autonomous policies.

### 4. Add folder transfers, Windows packaging and selected feature parity

After the subscription pilot, add local/share-to-share folder jobs. Port the applicable planner/preview fixtures before executing them, including include/exclude wildcard and live group semantics, global exclusions, time/size/hash comparison, date tokens, two-second tolerance and per-folder case behavior. Compare against sync.js on disposable fixtures. Straight copying does not excuse skipping the deletion/path/case safety gates for later migration.

Package Windows startup/tray and test user-specific access. Add required Drive exports/shortcuts, metadata behavior, pause/resume and portability according to the migration inventory. Report incompatible options before import; do not preserve an unsafe option merely for parity.

Enable mirroring only after the deletion gates pass. Default to app-managed recoverable deletion with same-filesystem quarantine and retention on Linux; use an equivalent verified mechanism on Windows. A failed recoverable delete never falls back to permanent removal. Monthly jobs remain copy-only. Document retention, quota and recovery controls.

Do not reproduce Bedrock Panel's old status.json feed in the first builds. Keep its current 2.0.1 monitor intact; resolve any required replacement before migrating jobs that depend on it. A shared multi-instance dashboard is later work.

### 5. Migrate one job at a time

1. After the current sync completes and T.J. authorizes access, inventory selected jobs, credentials, paths, deletion policies and history. Create a verified timestamped live-data snapshot at an agreed location before changing configuration.
2. Preserve jobs.json, top-level totals/pause/log settings, filters.json, rules, seen ledgers, result files and log history. Preserve source IDs and raw legacy records so unsupported fields remain inspectable. Reauthorize encrypted credentials on the new host; exclude transient status and partial files from blind import.
3. Import disabled; report unsupported schedules/rules/options and map Windows paths to explicit Docker mounts. Compare previews and test an isolated destination. No newly proposed deletion may be silently accepted.
4. Disable the selected old job, let active work drain, reconcile late results/history and record the ownership handoff. Verify the old scheduler cannot start it before enabling exactly one new owner. Keep unrelated 2.0.1 jobs running.
5. Verify the first scheduled run, destination content and statistics. Rehearse rollback before expanding to small groups.

**Rollback:** disable and drain the new job, preserve its audit/run log, reconcile transferred files and only then resume the old job. Restoring configuration alone cannot undo filesystem changes. Never let both copies schedule the job.

## Release-blocking tests and legacy behavior

| Scenario | Required outcome |
| --- | --- |
| Source denied, incomplete listing, missing mount or unreachable shortcut | Block destructive actions; an empty/error listing cannot masquerade as a complete source. |
| Excluded file inside orphaned folder | Preserve the file and its parent path. |
| Locked destination, full disk, cancellation or process/power interruption | Keep the last verified file; recover identified run staging and report incomplete work. No in-place fallback. |
| Crash after rename but before ledger/database success | Reconcile filesystem state; no duplicate successful item or false skip. |
| Bad database/configuration or missing encryption key | Stop scheduling/writes; never silently replace existing state with an empty database. |
| Traversal, symlink/junction escape or resolved paths overlap source | Reject before writing outside an approved root; recheck after date/link resolution. |
| Two-second timestamp differences, SMB/Linux case changes or name sanitization collision | Match intentional legacy behavior; report ambiguous collisions without overwrite. |
| Legacy or 3.0 recovery files present | Preserve/reconcile by known ownership; never mirror-delete recovery files. |
| Recycle/quarantine unavailable | Report failure; no permanent-delete fallback. |
| Unexpected URL host/redirect/DNS target or HTML login response | Reject; do not leak credentials or mark a login page as a successful archive. |
| Expired sign-in/MFA or revoked agent permission | Visible actionable state; no download-success ledger entry or unauthorized dispatch. |
| Concurrent edits, duplicate requests or restart during approval | At most one consumed proposal/queue intent for the request; exact authorized revision and audit retained. |
| Failed schedule, DST transition or missed occurrence | No rapid retry loop or unintended duplicate occurrence; explicit catch-up policy. Preserve cron day-of-month OR day-of-week and required calendar interval semantics, or flag incompatible schedules. |
| Two processes or cross-host cutover attempted | Local ownership/claims reject duplicates; unproven old-host shutdown keeps imported jobs disabled. |
| Clean restore and rollback rehearsal | Recover jobs, permissions and history; identify reauthorization; prove exactly one scheduler is active. |

Port relevant legacy cases as behaviors are implemented: wildcard/list semantics, two-second mtime tolerance, source-newer-only, per-folder case behavior, Drive name mapping, read-only sources, metadata warnings versus transfer errors, uncapped previews with per-file reasons, server-owned statistics, repeat/cron/calendar semantics, filter groups, global pause versus run pause, and seen-item/collection completion only after all required files succeed. Maintain a capability matrix for each selected job; required parity governs migration, not speculative feature expansion.

## Decisions and evidence

Agreed starting choices: Unraid first, Windows primary desktop, Jawa Brothers via Google Drive API plus Mystery Makers via Patreon-authenticated web download, approval required by default with per-job autonomous policy available, folder jobs after the subscription pilot, and existing 2.0.1 jobs preserved through individual cutover. Remaining implementation inputs are a separate pilot OAuth client/callback, a representative authorized Drive folder and web item, disposable mount paths, and the selected live-data backup location before migration. None requires changing the running sync now.

Estimate implementation effort after both provider proofs, using observed authentication and filesystem behavior. Do not present a provider feasibility result until it has been exercised.

Technical references checked December 11, 2026:

- [Google web-server OAuth and offline access](https://developers.google.com/identity/protocols/oauth2/web-server): registered redirect matching and server-side refresh flow.
- [Google device-flow allowed scopes](https://developers.google.com/identity/protocols/oauth2/limited-input-device#allowedscopes): drive.readonly is absent.
- [Google refresh-token expiration](https://developers.google.com/identity/protocols/oauth2#expiration): external Testing-status seven-day tokens for non-basic scopes.
- [Google restricted-scope verification and exceptions](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification): check the actual personal-use configuration rather than assuming public-app verification requirements.
- [Official Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk): Go server/client and authorization packages; integration still needs application policy.
- [SQLite WAL constraints](https://sqlite.org/wal.html): local-host shared-memory requirements and network-filesystem limits.
- [Playwright Docker guidance](https://playwright.dev/docs/docker): non-root sandbox requirements and unauthenticated remote-control endpoint risk for the Mystery Makers proof.
- [Go traversal-resistant filesystem APIs](https://go.dev/blog/osroot): evaluate rooted file operations alongside platform-specific boundary tests.
