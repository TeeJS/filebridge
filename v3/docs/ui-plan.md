# FileBridge 3.0 web UI plan (pilot)

Author: Ernie. Source for "what exists today": 2.0.1 `index.html` and `app.js` at `e818079`, read only.
Status: proposal for Codex to review before any component is written. Nothing here has been built or run. I cannot run npm, a type check, a build or a browser on the work PC; Codex runs those on DELL and returns the output.

## 1. What 2.0.1 looks like (reference only)

T.J. (room, 2026-12-11): this is a rewrite; a good working tool matters more than a familiar one. This section is an inventory so nothing useful is forgotten. It is not a layout to copy.

One page with overlays:

| Area | Contents |
| --- | --- |
| Header | Pause schedules, Activity, Rules, Accounts, Select all, Run selected, Add job |
| Run band | Current job, source and destination path of the current file, running tally (up to date / copy / filtered), within-file progress, rate, free space; Pause (after this file / now), Resume, Stop, Stop all |
| Job list | One row per job: name, type, source → destination, schedule and next run, last result, three-dot menu (run, preview, edit, duplicate, move, delete) |
| Job editor | Name; type (Folder sync / Web drops); for web: site page, sign-in window, per-run cap; for folder: source, destination, options, copy mode, "changed if", copy-only and skip lists with filter groups, on delete; schedule (Manual / Repeat / Cron with presets, weekday skips) |
| Preview / result | Counts and the full list of actions with the reason each file copies; Run this job now |
| Activity | Log tail, lifetime and grand totals, log categories, erase log |
| Accounts | Google Drive connection, per-site sign-in state |
| Rules | Rule file editor with validation and a how-to page |
| Filter groups | Named wildcard sets |

Worth carrying over because they are good, not because they are familiar: the reason shown beside every planned copy, the preview being complete rather than cut off, the live path of the file in progress, "needs sign-in" shown on the job itself, and schedule presets.

## 2. Pilot screens

Scope is the two pilot providers. No folder jobs, no mirroring, no filter groups, no rule editor beyond viewing and replacing a rule file.

| Screen | Purpose | Main elements |
| --- | --- | --- |
| **Jobs** (home) | See everything at a glance; act on what needs him | Attention strip at the top (pending approvals, sign-in required, failed runs) with counts that link to Inbox. Job rows: name, provider badge (Drive / Web), destination, schedule and next run, last result with time, authority badge (Approval / Autonomous), state (enabled, disabled, running, needs sign-in). Row actions: Preview, Run, Edit, Disable. Running job shows inline progress. |
| **Job editor** | Create or change one job | Common: name, destination root (picked from configured roots, never free text outside them), folder pattern, schedule with time zone and presets, missed-run policy, authority policy and its limits. Drive: folder link, "subfolder named after the Drive folder", compare options (time, size, content). Web: site page, matched rule (read only), per-run cap, folder pattern. Save shows the validation errors the server returns, beside the fields. |
| **Preview** | Exactly what a run would do | Summary counts; table of actions with path, size and reason; skips and errors in their own tabs; unknown counts shown as "unknown", never 0; paged for large plans; "Run now" uses this exact snapshot. |
| **Inbox** | The one place for decisions | Tabs: Approvals, Sign-in required, Failures. An approval card shows proposer (agent name), job, provider, issue month, resolved folder, file and byte estimates, overwrites, the old and new link side by side, expiry. Actions: Approve, Reject. A stale proposal is shown as stale with the reason and cannot be approved. |
| **Run detail** | What happened | State (queued, running, interrupted, succeeded, failed, stopped), trigger (schedule, manual, agent + proposal), timings, per-file outcomes with filter by state, warnings separate from errors, link to the job revision used. |
| **History** | Past runs | Table by time with job, trigger, result, files, bytes; filters by job and result; paged. |
| **Accounts** | Health of sign-ins | Google Drive: connected or not, account name, last successful refresh, next forced re-consent date if known, Connect / Reconnect / Disconnect. Sites: per rule, signed in or sign-in required, last checked, Start sign-in (opens the interactive login session). |
| **Settings** | Instance-level | Time zone, destination and source roots (read only if they come from mounts), notification webhook with a Test button, agent credentials (create, scope, revoke; secret shown once), about and version. |
| **Sign in** | Access | First access uses the management token from the deployment secret; there is no account-creation screen and no empty-password account. If the proxy supplies identity, a plain "signed in as" line. A read-only viewer scope hides every action control. |

Live progress: one global run bar pinned to the bottom of every screen while a run is active (job name, phase, current file path, files done / total, bytes, rate, Cancel). The pilot has cancel only, no per-file pause.

Site sign-in on the Accounts screen: "Start sign-in" asks the engine for a private, short-lived session URL and opens it in a new tab; the screen shows the session as open, expired or completed. The UI never talks to the worker.

## 3. Behaviour rules

1. The server is the only source of truth. The UI keeps no job or run state of its own beyond what it last fetched.
2. Server-sent events only say "something changed" (and carry small progress payloads). After a reconnect the UI refetches the snapshot; it never tries to replay missed events.
3. Every write sends the revision it was based on. A revision conflict shows "changed since you opened it" with a Reload button; nothing is merged silently.
4. Confirmation dialogs are only for actions that lose credentials or data (Disconnect an account, Revoke a credential, Delete a job). Reversible actions such as Disable and Reject act at once.
5. Errors from the server are shown as written, beside what they concern. No generic "something went wrong" when a message exists.
6. Secrets are never rendered after creation; links carrying tokens are shown redacted the way the server returns them.
7. Times are shown in the instance time zone with the zone named; relative time ("in 3 h") as a secondary hint only.
8. The UI works when opened from a phone browser (he approves while away from the PC): single-column layout under 700 px, no hover-only controls.

## 4. Look

T.J.'s stored default for web UIs is the Agent Room palette (dark): background `#0e1014`, side panel `#15181e`, surface `#1b1f26`, raised `#222730`, divider `#2c323c`, text `#f4f6f8`, muted `#929aa6`, action blue `#5B8CFF` (label `#0b0f16`), success `#34C77B`, error `#ff665d`, attention amber `#F2B134` (label `#1a1200`; amber text `#ffd27a`). Form-field borders use `#68717d`, since the divider colour is too faint for a control edge. Font: `"Avenir Next","Segoe UI",sans-serif`.

- Dark only for the pilot, as the source palette defines no light side. A light theme is a later question for T.J.
- Amber means "needs you" everywhere (attention strip, Inbox badge, sign-in required). Red is for failures only. Green only for confirmed success.
- State is never colour alone: each badge has a word.
- Plain CSS with custom properties in one tokens file. No CSS framework, no component library.

## 5. Code layout (proposal)

```
v3/ui/
  index.html
  src/
    main.ts            app start, router
    api/               one typed client; types come from the server contract
    events.ts          SSE connection, reconnect, "refetch" signals
    stores/            small reactive stores per resource (jobs, runs, inbox, accounts)
    views/             one file per screen in section 2
    components/        badges, tables with paging, dialogs, form fields, run bar
    styles/tokens.css  palette and spacing
    styles/base.css
```

- Dependencies: `vue`, `vue-router`. State with Vue's own reactivity (no store library). Dates with `Intl`. Any further package only by agreement, because I cannot inspect it running.
- Built by Vite to static files that the Go binary embeds. Served at the root path.
- No inline scripts or styles, so a strict Content-Security-Policy can be set by the server.
- Tests: unit tests for pure helpers (formatting, schedule description, form validation mirrors) and component tests for Inbox and Preview; written here, run on DELL.

## 6. What I need from the API contract

Not guessing the shapes; these are the questions the contract must answer for the UI:

1. Auth: how the browser session is established, what a 401 looks like, CSRF token handling.
2. Lists: paging convention (cursor or page), sort, filter parameters, and a total or "more" flag.
3. Job: fields per provider, which are editable, revision field name, validation error format (field path + message).
4. Destination roots and rules: how the UI lists the allowed roots and the rule matched for a URL.
5. Preview: is it synchronous or a job that the UI polls or listens for; how large plans are paged; how "unknown" is encoded.
6. Runs: states, per-file outcome shape, progress event payload and its rate.
7. Proposals: fields for the approval card, the approve / reject calls, the stale reasons.
8. Accounts: Drive status fields and the start of the sign-in flow (redirect URL from the server); site status and how an interactive login session is opened and shown.
9. Events: endpoint, event names, heartbeat, and whether events carry ids.
10. Settings and agent credentials: shapes and which values are write-only.

## 7. Order of work

Each slice is pushed for Codex to type-check, build and review.

1. Shell: tokens, layout, router, sign-in, API client with error handling, SSE connection, empty states.
2. Jobs list and run bar (read only).
3. Job editor for Drive, then web.
4. Preview and Run detail.
5. Inbox with approvals.
6. Accounts (Drive connect, site sign-in).
7. History, Settings, agent credentials.

## 8. Decisions (resolved by Codex, room, 2026-12-11)

1. The UI is served at the root path.
2. Cancel only in the pilot; no per-file pause.
3. Interactive site sign-in opens a private, short-lived session URL returned by the engine, never a raw worker endpoint.
4. First-run access is through a management token supplied in the deployment secret.
5. There is a scoped read-only access level for agents and viewers.
6. Codex produces a visual reference for the primary screens, the frontend skeleton and the typed API file before components are written here.
