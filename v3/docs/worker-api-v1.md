# Private browser worker API v1

This supersedes the transport and mandatory legacy-rule parts of web-worker-contract.md. Keep its safety/ledger cases as tests, adapting the new declarative schema. `worker/src/protocol.ts` is the exact current task/event/rule shape. No browser library or site-specific rule is considered proved until exercised.

## Isolation and access

The engine owns jobs, approval, final destinations, journal and ledger. The worker only owns private profiles and its download spool. It cannot read the engine database/key or write final destinations. Go mounts the spool read-only and checks each artifact through os.Root and a recomputed size/hash before destination staging. Worker credentials and browser profiles are never exported.

Worker binds 127.0.0.1:17332 by default; Docker may bind 0.0.0.0 on its private network with no published host port. Every route, including health and interactive sessions, requires `Authorization: Bearer` matching FILEBRIDGE_WORKER_TOKEN_FILE. Do not create a default token or print one. Body limit 1 MiB. No CORS grant. There are no host allow-lists (T.J., 2026-12-14): the browser may load and follow any public http/https address, during sign-in and runs alike, and files may come from any public server. Addresses with embedded credentials are refused. Fixture mode must be explicit, bind loopback only and never be selectable by a task/rule.

FILEBRIDGE_PROFILE_DIR and FILEBRIDGE_STAGING_DIR are operator paths, not task fields. Task IDs are 32 lowercase hex characters, profile IDs 2-40 lowercase letters/digits/hyphens; derive all spool paths internally. Lock each profile to one active task/login. Downloads run in a non-root Chromium sandbox (chromiumSandbox:true), with no Docker socket or public browser debugging port. The one network rule: no request, navigation, item link or download may reach a private or local address (the server, the LAN, other containers). Each request's host is resolved and refused if any answer is non-public; this is a request-time check, not DNS pinning. The fixture mode permits only the local fake-site server, never arbitrary private targets.

## Routes

| Route | Behavior |
| --- | --- |
| GET /v1/health | `{status:'ok',protocol:1,browserAvailable:boolean,interactiveAvailable:boolean,spoolMaxBytes:number}`; actual checks, no guessed success; zero quota means unlimited |
| POST /v1/tasks | `Task` -> NDJSON `WorkerEvent`, one object per line; stream heartbeat blank lines allowed. Return initial validation/auth errors as JSON before opening the stream. |
| DELETE /v1/tasks/{id} | Cancel a live task/close its context, or remove only that finished task's derived spool. `{ok:true}`; idempotent. |
| POST /v1/tasks/{id}/release | `{itemId:string}` -> `{ok:true}` after item-done ok and engine publication/seen commit. Worker derives its file index from a bounded completion registry. Unknown, unfinished or failed items cannot authorize removal; no caller filename/index is accepted. Repeats are idempotent while the task registry remains. |
| POST /v1/rules/validate | `{definition:unknown}` -> `{valid:boolean,issues:[{path,message}]}`; no browser execution |
| POST /v1/login-sessions | `LoginRequest` -> `LoginSession`; user-initiated headed browser, no download acceptance |
| GET /v1/login-sessions/{id}/status | `{state:'waiting'|'connected'|'expired'|'failed',message?:string}`; connected only after the configured site-origin/probe succeeds |
| POST /v1/login-sessions/{id}/complete | Probe sign-in and close the browser if confirmed; no password passes through a custom form |
| DELETE /v1/login-sessions/{id} | Close/abandon the login and release the profile |
| /v1/interactive/{id}/... | Authenticated noVNC assets (`viewer.js`, `novnc/core/`, `novnc/vendor/`) and `websockify` WebSocket for that live session. Go requires a short-lived owner browser cookie and supplies the private worker bearer. The URL alone grants no access. Never return a raw debug port. |

Interactive rendering needs Xvfb/x11vnc in Linux Docker. Return a real unavailable state when absent on Windows rather than pretending headed Chrome is remotely visible. Windows local headed sign-in may be supported separately. Only one visible login session per display; fail clearly if busy. Login leases expire and close after ten minutes. Use the packaged noVNC client and ws-to-local-RFB bridge; ports stay private.

## Crawl semantics

1. Open the fixed approved source, check signed-in origin/probe and logged-out redirects. Use Playwright waits and locators, not the old visibility/text heuristics.
2. Collect item links while scrolling up to the configured bound, accumulating links when a virtual list drops older nodes. With collectionSelector/collectionItemSelector, traverse that extra level. Zero discovered items is an error, not successful empty content. Item identity is its provider-origin path; query/fragment are not ledger identity. Preserve collection identity metadata when present.
3. Skip only verified seenItemIds supplied by the engine. maxItems is an item cap from 0 to 10000; 0 fetches none, and the engine sends 10000 for a job without a limit. If itemIds is supplied, fetch only those authorized preview identities and reject changed/unavailable identities. Preview emits item events and end; never click a download control or create files.
4. For crawl, emit item-start. Resolve the configured item name and relativeFolder using issueDate when known, otherwise the single runDate supplied by the engine. Only supported tokens are site/collection/item/yyyy/mm/dd; sanitize every provider-name segment and reject traversal/device/reserved names. Engine revalidates independently.
5. Execute prepare locators. With downloadRows, locate the download control within each row and know the expected count. Otherwise the download locator may match several controls. Attach download listeners before clicking. Unexpected downloads outside an active item/login are refused. A file never starting, cancellation, navigation to login, size overflow or timeout fails the item. Cancel remaining downloads and remove that item's partial spool.
6. Stage each completed download under an internally derived file ID. Emit file-staged with a relative spool path, display filename, size and SHA-256; no signed URL. Validate regular file, non-HTML content and size limits. Reject duplicate normalized filenames for one item before item-done. Do not silently replace the first file or mark any item seen.
7. Emit item-done only after every expected file succeeded; the engine verifies all staged files before committing the item. A failed item can leave earlier *committed items* intact. End always states stopped; needs-login/fatal remain distinct from cancellation.

No secret URL/query/header/cookie in events or logs. Error messages have an errorKind and a scrubbed description. Persistent profiles preserve cookies across runs/restart; clear HTTP cache, not sign-in state. Cancel on engine disconnect. Spool cleanup may remove only validated task-owned paths under the configured spool; stale tasks can be retained with bounded TTL/quota, never delete unknown files.

Finished downloads are adopted with an exclusive hard link inside the same owned task spool, followed by removal of Chromium's scratch name and a single-link check before reporting. Unsupported transfer fails closed, without copying or rename-overwrite fallback. A shared worker budget accounts for finished spools, live staged/in-flight bytes and bounded browser cache. File starts wait for room only until the item deadline, and 250 ms measurements stop growing downloads when logical quota or real disk-free reserve is exhausted. A completed-file check catches fast downloads between polls. This is a measured guard with possible transient overshoot, not a hard filesystem quota; use filesystem quotas or a dedicated volume when a hard ceiling is required.

Operator settings: `FILEBRIDGE_WORKER_SPOOL_MAX_BYTES` defaults to 50 GiB (zero removes the logical cap), `FILEBRIDGE_WORKER_SPOOL_RESERVE_BYTES` defaults to 2 GiB of real free space, and `FILEBRIDGE_WORKER_SPOOL_FLOOR_BYTES` defaults to zero meaning min(64 MiB, quota/8). Browser cache allowance/cap is min(256 MiB, quota/8). Unlimited logical quota retains the 64 MiB floor and 256 MiB cache cap. Admission returns 507 `spool_full` when there is no start budget. Mid-task exhaustion emits failed item `spool-full` and stopped end `spool_full`; completed items remain valid and incomplete items stay unseen.

Only after publishing and committing an item's seen record does Go release its temporary files. A release failure adds a fixed warning and keeps successful publication; final task cleanup and configured retention remain fallback cleanup paths. Live-task DELETE cancels first and removes owned spool after the task finishes, without racing an active download. Abort and finalization await the same browser-close operation before scratch cleanup, so a repeated Playwright close cannot report completion while Chromium still holds files open.

## Tests and real proof

Ernie writes worker source and tests without executing on the work PC; Codex installs/locks dependencies and runs everything on DELL/Linux CI. Use a local fake subscription site with login, delayed listing/download, multiple files, duplicate names, HTML login response, denied redirect, failure and cancellation. Test both native security defaults and the separately enabled loopback fixture mode. Real Mystery Makers/Patreon login, session lifetime, actual CDN hosts, selected item and Unraid sandbox behavior remain a distinct proof with user inputs; do not label fake-site tests as that proof.
