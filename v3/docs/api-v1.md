# FileBridge 3.0 API v1

Initial contract for the independent UI/backend work. Codex owns `ui/src/api/types.ts` and this contract; changes are coordinated in the room before components depend on them. Types are the exact JSON shapes. A server contract test will validate its serialization against this boundary. No endpoint here is claimed implemented until tested.

Serve the UI at `/`, API at `/api/v1`, MCP at `/mcp`. JSON request/response, ISO 8601 UTC timestamps, lower camelCase fields. IDs are opaque strings. All list responses are `Page<T>` with `offset` (default 0), `limit` (default 50, maximum 200), `total`, and `items`. Empty arrays stay arrays. Unknown counts/bytes are `null`.

## Access

Use `Authorization: Bearer <management-or-scoped-token>` for API requests except minimal public health and the browser-bound OAuth callback. Management token is provided through a deployment secret file, or generated into a mode-0600 file in the separate 3.0 data directory. It is never printed to logs. A bearer token typed into the UI stays in memory only. The owner can also sign in with a username and password: `POST /login` sets `fb3_session`, an HttpOnly, SameSite=Strict cookie (Secure over HTTPS) that lasts 30 days and is renewed by use. It stands for the owner, is used only when no `Authorization` header is sent, and needs a same-origin `Origin` header for anything but GET. It is not a bearer token and is refused at `/mcp`. No token in URLs, no localStorage. Fetch uses `credentials: 'same-origin'`; cookies of a front proxy are ignored. A 401 returns `ApiError` with code `unauthorized`; a 403 is `forbidden`. Check `GET /session` after token entry. Viewer/scoped tokens may read permitted resources; pilot UI writes are admin-only while scoped agents use REST/MCP. Origin checks apply to browser mutations; there is no cross-origin API grant by default. SSE uses authenticated fetch streaming, not a token query string.

Other failures use `ApiError`: `validation` (400, optional field-path map), `revision_conflict` (409), `not_found` (404), `stale_proposal` (409), `needs_login` (409), `unavailable` (503). Show the supplied message; never display raw stacks or guess a successful result after a lost response. Reuse request IDs on retries.

The outer Host gate accepts the configured canonical HTTPS origin's Host; literal loopback/localhost additionally requires a loopback peer. Keep the canonical Host through a reverse proxy and restrict the engine port to that proxy/private container network. After twenty failed bearer attempts from one direct peer in a minute, authentication returns 429 until that minute expires; forwarded addresses are ignored, so proxy users share a bucket. SSE overflow produces a `resync` change without identifiers; refetch all visible authorized state. Scoped Config omits destination roots and Google client settings.

Destination enrollment is offline owner authority. No REST or MCP route creates or repairs a root marker. An unverified root reports unavailable, and provider work refuses before downloads. Proposals, runs and journal entries carry internal binding snapshots; reenrollment makes older authority stale and preserves foreign recovery artifacts for review. Marker identifiers and binding hashes/generations are absent from public DTOs. See [destination enrollment](destination-enrollment.md).

## MCP

`/mcp` implements stateless Streamable HTTP through the official Go MCP SDK. Supply a scoped bearer credential on every HTTP request. The management token is refused. A new request receives its current principal; neither SDK sessions nor a token switch preserve earlier authority. Discovery exposes tools only for granted scopes; each call also uses the same engine authorization as REST.

| Scope | Tools |
| --- | --- |
| any | how_to_use |
| jobs:read | list_jobs, get_job |
| jobs:propose | preview_job_update |
| proposals:read | list_pending_proposals, get_preview_actions |
| jobs:run | apply_job_update, run_job, cancel_run |
| runs:read | get_run_status, list_runs |
| accounts:read | list_accounts |

Preview/run inputs include `jobId`, `expectedRevision` and a stable `requestId`. Proposal/run lookups use `id`. Preview overrides are `sourceUrl`, `issueMonth` and `relativeDestination`; `run_job` takes `sourceUrl` and `issueMonth`. On an autonomous Drive job an agent's new link or month needs no approval and is saved on the job when the run is queued; on an approval job it waits up to seven days for the owner. Agents never change the destination. No approval or security-management tool exists. Failures return `isError:true` with a structured `{error:{code,message,fields?}}`; source capabilities and secrets are redacted. Preview work has a one-hour deadline, one active preview per job and three per installation. Scheduling has one reserved slot. Among the other two slots only one may be used by an agent, reserving owner capacity. When both are taken, the owner's further previews and runs wait in line, listed with `waiting:true` and cancellable, and start in order; the one-hour deadline starts with the preview. Agents are told to retry. An agent credential may hold three outstanding proposals per job, within ten per job overall; at capacity the owner or scheduler may replace the oldest unapproved agent preview. Approved snapshots are preserved. Scheduled proposals allow seven days for owner review; their queued authorization is capped at thirty minutes after apply.

Creating a credential requires `allJobs:false` with selected `jobIds`, or explicit `allJobs:true` with an empty `jobIds` array (including future jobs). Omitting jobs cannot silently grant all jobs. Disabled jobs refuse non-admin new previews/runs/apply; the owner may run them explicitly. Scoped cancellation permits only runs initiated by that credential; owner cancellation covers any run. A revoked queued credential is refused before source access, even if its queue row remains visible.

Agent source overrides use the owner's Google read access to plan the requested folder. On a job that requires approval, until the owner approves, scoped responses return counts with item actions/issues and the resolved destination withheld, because the latter may include the source folder's name. `get_preview_actions` also refuses access. The owner sees the exact details for review. Once approved, authorized scoped clients may read those details.

## Endpoints (relative to /api/v1)

| Method/path | Input | Output |
| --- | --- | --- |
| GET /health | Public, no secrets | `{status:'ok',version:string}` |
| GET /session | Bearer or sign-in cookie | `Session` |
| GET /login | Public | `{configured,signedIn,username?}`; which sign-in form to show. `username` only for a browser that is signed in |
| POST /login | Public, same origin, `{username,password}` | `{ok:true}` and the cookie; 401 `wrong_login`, limited like invalid tokens |
| POST /logout | Same origin | `{ok:true}`; ends this browser's sign-in |
| PUT /login | Admin `{username,password}` | `{ok:true}` and a cookie; ends every earlier sign-in |
| DELETE /login/sessions | Admin | `{ok:true}`; signs out every browser. Running work and agents are not affected |
| GET /config | Bearer | `Config`; roots are read-only deployment settings |
| PATCH /config | Admin `{timeZone?,schedulesPaused?,webhookUrl?,maxScans?,maxRuns?,previewHours?}`; webhook is write-only; scans and runs 1-10, hours 1-24 | `Config` |
| GET /jobs | Optional enabled/provider filters and paging | `Page<Job>` |
| GET /jobs/{id} | | `Job` |
| GET /jobs/{id}/seen | Admin, paging; current configuration context only | `WebSeenPage`; item metadata, no per-file paths |
| GET /jobs/{id}/owned | Admin; web jobs whose rule has `{number}` in its first folder | `{jobId,jobRevision,scope,items:[{number,folder?,empty,owned,filling}],unmatched?}`; reads folder names in the destination, opens no site |
| PUT /jobs/{id}/owned | Admin `{expectedRevision,scope,numbers}`; replaces the list | `{owned,stalePreviews}`; those drops are never opened by this job. Changes no files |
| POST /jobs/{id}/seen/import | Admin `{expectedRevision,scope,items:[{itemId,at?}]}`; 1–10,000 items from a FileBridge 2.0 seen file | `{jobId,imported,alreadyFetched,skipped,stalePreviews,at,by}`; marks items fetched for the current context, skips ones already marked, invalidates old previews, changes no files and dispatches nothing |
| POST /jobs/{id}/seen/forget | Admin `{expectedRevision,scope,entries:[{id,version}],requestId,confirmForget:true}`; 1–50 selections | `{jobId,forgotten,stalePreviews,at,by}`; retires entries, invalidates old previews, changes no files/policy and dispatches nothing |
| GET /filters | `jobs:read` | `{id,name,patterns}[]`; seven starting groups until the owner changes the list |
| POST /filters, PUT /filters/{id} | Admin `{name,patterns}` | the saved group; jobs refer to it by ID in `includeGroups`/`excludeGroups`, so their next preview follows the change |
| DELETE /filters/{id} | Admin | `{ok:true}`; refused while a job uses the group |
| GET /roots/{id}/folders?path= | Admin; empty path is the root itself | `{rootId,path,folders:{name,usable}[],truncated}`; folders only, links left out, at most 5,000; 404 when the path does not exist |
| POST /roots/{id}/folders | Admin `{parent,name}` | `{rootId,path}`; makes one folder inside an existing one |
| POST /jobs | Admin `JobDraft` | `Job` with revision 1; validated roots and provider |
| PUT /jobs/{id} | Admin `{expectedRevision:number,job:JobDraft}` | `Job`; stale edits return 409 |
| DELETE /jobs/{id} | Admin `{expectedRevision:number}` | `{ok:true}`; running job cannot be deleted |
| POST /jobs/{id}/preview | `PreviewRequest` | `Proposal` containing first preview page; no destination writes. Continues for up to `previewHours` (one, unless changed) if the connection drops; repeat with the same `requestId` after it leaves `/previews/active` to get the result. A failure or cancellation after the drop is kept 15 minutes for that repeat. The same applies to `/runs` |
| GET /previews/{id}/actions | Paging | `Page<PreviewAction>` |
| GET /proposals | Optional status/jobId, paging | `Page<Proposal>` |
| POST /proposals/{id}/approve | Admin `{}` | `Proposal`; never available to agent credentials |
| POST /proposals/{id}/reject | Admin `{}` | `Proposal` |
| POST /proposals/{id}/apply | `{}` | `Run`; consumes exact authorized snapshot once; repeated call returns same run |
| GET /previews/active | `jobs:read`; previews running now, including the planning step of a run and scheduled ones | `{jobId,jobName,scheduled,startedAt,phase,detail?,done,waiting,cancelling}[]`; `phase` is display text |
| POST /jobs/{id}/preview/cancel | Admin; 404 when none is running | `{ok:true}`; the preview or run request then fails with `cancelled` and downloads nothing |
| POST /jobs/{id}/runs | `{expectedRevision:number,requestId:string,sourceUrl?,issueMonth?}` | `Run`; agent direct runs require autonomous job authority and run scope, and `jobs:propose` to change the link or month |
| GET /runs | Optional jobId/state plus paging | `Page<Run>` newest first |
| GET /runs/{id} | Paging for outcomes | `RunDetail`; failed files come first in `outcomes`, and `issues` lists items the preview had to leave out because of an error |
| POST /runs/{id}/cancel | `{}` | `Run`; no per-file pause in pilot |
| GET /inbox | | `Inbox`; for the owner, failures leave out dismissed ones and those before a later successful run of the same job, and `read` lists `proposal:<id>`/`run:<id>` entries already read |
| POST /inbox/mark | Admin `{action:"read"\|"unread"\|"dismiss",items:[{kind:"proposal"\|"run",id}]}` | `{ok:true}`; dismissing a proposal rejects it, dismissing a run hides it from the Inbox only |
| POST /inbox/clear | Admin `{proposalIds,failuresThrough?}` naming what was shown | `{ok:true}`; rejects those proposals and hides failures that ended by then; runs stay in history |
| POST /recoveries/{id}/reviewed | Admin `{expectedVersion,confirmReviewed:true}` | `{id,reviewedAt,reviewedBy}`; database-only acknowledgement, no filesystem action or root unlatch |
| PUT /accounts/onedrive/config | Admin `{clientId,clientSecret,redirectUrl}`; like Google's, callback `/api/v1/oauth/onedrive/callback` | the saved settings without the secret |
| POST /accounts/onedrive/connect | Admin | `{url,expiresAt}` for a personal Microsoft account |
| DELETE /accounts/onedrive | Admin | `{ok:true}`; forgets the sign-in here. Microsoft has no way for an app to withdraw a personal account's permission |
| GET /accounts | | `Account[]` |
| PUT /accounts/google/config | Admin `{clientId,clientSecret,redirectUrl}` | `GoogleConfig`; secret never returned |
| POST /accounts/google/connect | Admin `{}` | `{url:string,expiresAt:string}` for a new tab |
| DELETE /accounts/google | Admin `{}` | `{ok:true}`; confirm credential loss in UI |
| POST /accounts/web/{ruleId}/login | Admin `{}` | `LoginSession`; open a new tab, URL is private and short-lived |
| GET /accounts/web/{ruleId}/login/{leaseId} | Admin | `WebLoginStatus`; status only, no automatic completion |
| POST /accounts/web/{ruleId}/login/{leaseId}/complete | Admin `{}` | `WebLoginStatus`; verify the protected page, close the browser on confirmation |
| DELETE /accounts/web/{ruleId}/login/{leaseId} | Admin `{}` | `{ok:true}`; revoke the viewer and close the session |
| GET /rules | | `SiteRule[]` |
| GET /rules/{id} | Admin | `{definition:unknown}` for the rule editor |
| PUT /rules/{id} | Admin `{definition:object}` | `SiteRule`; validated declarative provider rule, no arbitrary code |
| GET /credentials | Admin | `AgentCredential[]` |
| POST /credentials | Admin `CredentialDraft` | `{credential:AgentCredential,token:string}`; show token once |
| DELETE /credentials/{id} | Admin `{}` | `{ok:true}`; revoke immediately |
| POST /notifications/test | Admin `{}`; durable one-minute cooldown | `{ok:true}` after receiver acceptance or a fixed actionable failure |
| GET /events | Bearer, fetch stream | SSE `event: changed`, `data: {kind:string,id?:string}`; heartbeat comments every 20 s |

`Issue.blocking` means a proposal-wide refusal: the server refuses approval/apply when any such issue remains. A conflict affecting only specific items removes those items and their subtrees from executable actions; unrelated items can still run. Per-item errors have `blocking:false`, are shown in the preview, and make the final run `failed` with verified successes retained. They never count as unchanged. Roots may include `available:false` and an actionable `reason`; both the UI and server refuse unavailable roots for new or edited jobs. Inbox includes owner-only `recoveries` with `version` and exact journal-derived `artifactPaths` candidates, without claiming those files exist. The [review action](recovery-review.md) records completed owner review and preserves the original fault/audit; it never moves/deletes files or clears the root latch. [Fetched-item history](web-seen.md) is also owner-only; forgetting selected entries keeps tombstones, prevents stale-selection replay after a later completion and preserves normal job authority. Run state filters may contain comma-separated state names (`running,queued`). Web `Account.id` is the site's rule ID. Blank Google client secret preserves the saved value only when the client ID is unchanged. Web maxItems defaults to 4; 0 fetches no items. Non-admin source URLs hide the path as well as query/userinfo because a Drive folder ID may itself grant access.

OAuth callback is `/api/v1/oauth/google/callback`. It validates a single-use expiring state tied to the initiating credential and a ten-minute HttpOnly, Secure, SameSite=Lax browser correlation cookie scoped to that callback path. This cookie authenticates no API request. The callback exchanges the code server-side, verifies Drive access and account identity, stores encrypted tokens, then redirects to `/accounts?connected=google`. Switching Google identity requires disconnecting the existing account first. It does not expose tokens or accept an unbound pasted callback. Disconnect voids pending sign-in states. Token exchange and refresh have a 60-second deadline; valid cached tokens do not rewrite the database per file.

Callback failures redirect to `/accounts?googleError=<static-code>` with no raw provider message. Signed-out tabs show outcome guidance before requiring sign-in; signed-in Accounts also shows the result. Disconnect and OAuth-client replacement commit local token/state removal first, then attempt remote Google grant revocation for at most ten seconds. An `unavailable` warning can follow a successful local change if Google did not confirm revocation; the UI reloads actual account/config state and shows that warning. Neither a lost response nor a failed revocation restores credentials. A concurrent fresh sign-in waits until revocation finishes.

## UI behavior

Use one API client for bearer headers and error handling. Poll/refetch when SSE says changed, and refetch all visible state after reconnect. Server is the source of truth. Do not insert illustrative Jobs reference data into live screens. An empty installation is empty, with an Add job action.

Editor relative destinations use `/`, stay under a configured root, and may use the explicit issue month selected for the run. Unsupported filename/path/host patterns return validation messages. Source URL is redacted for non-admin tokens; `sourceUrlRedacted` blocks editing that field. Raw credentials never appear in previews, audit or agent output.

Preview is synchronous for the first slice, cancellable by closing the request, with a bounded provider timeout. It returns known values or `null`, never fabricated zero counts. Run the exact proposal using approve then apply for a human, or apply when owner-defined autonomous policy permits. Autonomous permission covers the configured job and, for Drive jobs, a new source link or issue month; any other draft override requires human approval. The server rechecks revisions, expiry and permissions. Editing a job or changing its policy can invalidate a preview. A plain run leaves the job revision unchanged. Decisions expose optional `decidedBy` and `decidedAt` audit fields. The immutable full plan is stored separately from small mutable run/proposal records; at most ten unexpired outstanding proposals may exist per job. Queued, unstarted runs may dispatch after restart while their authorization is valid; interrupted runs require a fresh request.

New jobs compare size and modified time by default. Optional content comparison reads existing bytes and is cancellable. Every downloaded file is checked against provider size/checksums independently of that setting. Existing files are SHA-256 fingerprinted for replacement only when the plan will overwrite them; unchanged libraries do not get an unnecessary full content scan.

Changing Enabled is reversible; apply directly with the current revision. Do not add confirmation dialogs for every action. Confirm credential revocation/disconnection and permanent removal, naming the affected item. Owner recovery acknowledgement explicitly confirms completed offline review. Selected fetched-item forgetting confirms no file change and warns that a future autonomous run may download the items again. Cancel interrupts active streaming, preserves already verified files and reports a cancelled run.

Interactive web login is user-started and served through an engine-authorized private session URL. If the worker/login route is unavailable, show that actual state and setup guidance; never expose a raw browser debugging endpoint or pretend a headless sign-in succeeded.

Start sets a thirty-minute HttpOnly, SameSite=Strict viewer cookie scoped to `/interactive/{leaseId}/` (Secure at the canonical proxy origin). It grants no API authentication. Viewer HTTP/WebSocket requests require that cookie, the initiating owner credential still valid and the same rule revision. The proxy strips incoming browser credentials/identity headers and injects the worker bearer only toward its fixed origin/session. Completion/close/replacement/expiry cancel active tunnels. Starting again replaces the prior open lease for that rule, so reloading the owner tab is recoverable. `WebLoginStatus` has `state: waiting|connected|expired|failed` and an optional fixed message. Only an explicit completed source-page probe reports connected.

Agent web source overrides are refused before browsing; Drive monthly links follow the job's approval setting. Web agent preview attempts have a durable fifteen-minute cooldown, failures included; owner and explicit schedule attempts are exempt. Item counts/bytes stay unknown until staging, with no overwrite/deletion authorization. Rules/accounts lists and account SSE events follow job restrictions.
