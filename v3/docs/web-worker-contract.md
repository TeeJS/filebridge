# Web download provider: legacy behaviour and worker contract (milestone 1)

Author: Ernie (read-only review on the work PC; nothing here was executed).
Source: 2.0.1 at `e818079` — `web.js`, `server.js` (rule loading, sign-in window, run setup), `test.js` lines 1114-1177, the rule help text in `index.html` lines 744-825.
Purpose: what the Mystery Makers proof and the 3.0 web provider must reproduce, the contract between the Go engine and the browser worker, and the fixtures and failure cases to prove it.

Not known from source: the actual Mystery Makers rule file and seen-ledger. They live in T.J.'s 2.0.1 data and may only be read after his sync has finished and he agrees. Everything site-specific below is marked **to confirm**.

## Read this first: what is binding and what is reference

T.J. (room, 2026-12-11): 3.0 is a rewrite; do not keep past behaviour where it makes the new version worse. Section 1 is a **description of 2.0.1 for reference**, not a requirement. Binding from it:

- **Data-compatibility:** ledger identities (item URL path; `source:collection`) so an imported ledger prevents re-downloads; existing rule files must be convertible (a one-time converter is fine; the 3.0 rule schema need not match).
- **Safety:** an item counts as done only when every expected file succeeded; zero collections or items is an error; a signed-out run changes nothing; downloads are accepted only while an item expects them.

Free to change: the rule schema, the text-matching click heuristics (replace with proper browser-automation locators), waits and retry counts, the default cap, folder-pattern syntax, the visibility shim.

Decisions by Codex (room, 2026-12-11), which override sections 2-5 where they differ:

1. The engine owns every completion decision. For a crawl it supplies only **verified** seen item ids (items whose recorded files it has checked on disk). Collection completeness is derived by the engine, not kept by the worker.
2. Two files in one item with the same name: the item fails with `duplicate-filename` **before anything is committed** to the destination, with a result the user can fix. No suffixing for now.
3. Folder-pattern dates use the source's issue date when the site exposes one; otherwise one run date fixed at the start of the run (a run that crosses midnight still uses one date).
4. Interactive sign-in is opened through a private, short-lived session URL issued by the engine. The worker's own endpoint is never exposed.

## 1. What 2.0.1 does (reference)

A web job is `{ kind: "web", name, url, dest, backfill?, pathPattern?, schedule }`. The URL's hostname selects a user-written rule file. The rule describes the site; the job only says which page to watch and where to save.

### 1.1 Rule file (`rules/<site>.json`)

```json
{
  "site": "demo",
  "name": "Demo",
  "match": ["demo-drops.example"],
  "auth": { "loginUrl": "https://…/login", "probeSel": "a[href*='/account']", "loggedOutUrlIncludes": ["/login"] },
  "sources": [
    { "id": "drops", "mode": "sequential", "pattern": "/drops/drop-{n}", "listUrl": "/drops" },
    { "id": "rel",   "mode": "listing",    "collectionHrefIncludes": "/release/" }
  ],
  "collection": { "itemSel": "a[href*='/product/']" },
  "item": { "nameSel": "h1", "downloadClickText": "download files", "downloadAllSel": "[class*=FileRow]", "downloadTimeoutMs": 600000 },
  "delayMs": 4000,
  "pathPattern": "{collection}\\{item}"
}
```

Validation (`validateRule`):
- `site`: 2-40 characters of `a-z 0-9 -`.
- `match`: one hostname or a list; each 3-120 characters of letters, digits, dot, hyphen. A URL matches when its host equals an entry or ends with `.` + entry. `evil-demo-drops.example` does not match `demo-drops.example`.
- `sources`: at least one. `id` 1-40 of `a-z 0-9 -`. `mode` is `sequential` (needs `pattern` containing `{n}`) or `listing` (needs `collectionHrefIncludes`). `listUrl` optional; default is the path and query of the job URL.
- `collection`: `itemSel`, or `selfItem: true` (the collection page is the item).
- `item.downloadClickText`: a string, or a list of strings clicked in order; only the last element may itself be a list (several files). `item.downloadAllSel` optional selector string.
- `delayMs` at least 500 when present (default 4000 between items).

### 1.2 Run algorithm

For each source in the rule:

1. Open `origin(job.url) + (source.listUrl or job path)`. After each navigation: wait 1.8 s; if the current URL contains any `auth.loggedOutUrlIncludes` entry, stop the run as **needs sign-in**.
2. Signed-in check on the listing: URL test as above; if `auth.probeSel` is set, wait up to 20 s for it. Missing → needs sign-in. The long wait exists for sites that check membership with a third party before showing the signed-in page.
3. Wait up to 20 s for at least one collection link, then collect links: `sequential` = hrefs matching the pattern (query and fragment removed), numbers sorted newest first; `listing` = distinct paths of hrefs containing `collectionHrefIncludes`, in page order. Collection **name** = last path segment.
4. Scroll to the bottom and collect again until enough unseen collections exist to fill the cap, or three scrolls add nothing (limit 200 rounds). Links are accumulated across rounds because a virtual list removes earlier nodes.
5. Zero collections is an **error** for that source ("not rendered, not signed in, or wrong selector"), never a success.
6. Choose the newest `cap` collections that are not in the ledger (`backfill`: default 4; `"all"`; `0` fetches nothing). Visit them oldest first.
7. For each collection: open it, wait up to 15 s for `itemSel`, collect distinct item hrefs that start with the job's origin. None → error, collection not marked complete.
8. For each item whose **path** is not in the ledger: open it; name = text of `item.nameSel`, else the last path segment; destination folder = `dest` + pattern expansion (1.4). Click through the download steps (1.3), wait for downloads (1.5). Then wait `delayMs`.
9. A collection is marked complete only when every item in it succeeded this run and the run was not stopped.

A preview (dry run) performs steps 1-7 and reports the items it would download; it clicks nothing and writes nothing.

### 1.3 Click steps

`downloadClickText` steps except the last are "drill" clicks (open a menu or dialog). After each: wait 0.9 s; if the page path changed, fail the item ("navigated away").

Finding an element by text (the rules in use were written against exactly this):
1. Candidates: visible `a, button, [role=button], div, span, label, p` whose trimmed text equals the wanted text, case-insensitively.
2. If none: visible `a, button, [role=button]` whose text contains it.
3. Take the **last** candidate (dialogs render last).
4. Click target: the nearest clickable ancestor; else the only clickable element inside it; else the only clickable element inside one of up to three ancestors; else the element itself.

Final step:
- With `downloadAllSel`: wait up to 15 s for a visible match, then click the control inside **every** visible match. Expected downloads = number of rows.
- Otherwise click each text of the last step (1.2 s apart). A text not found within 15 s counts as one failure and the rest continue.

All download controls are clicked before waiting, so server-side preparation runs in parallel.

### 1.4 Names and folders

- `sanitizeName` (web): replace `< > : " / \ | ? *` and control characters with a space, collapse runs of whitespace to one space, trim, remove trailing dots and spaces, cut to 120 characters; empty → `unnamed`. (Different from the Drive rule, which does not collapse.)
- Pattern tokens `{site} {collection} {item} {yyyy} {mm} {dd}`; default `{collection}\{item}`. Split on `/` **and** `\`, sanitize each segment, drop empty segments. Dates are the run date, local time.
- Downloaded file name = the browser's suggested filename, sanitized.

### 1.5 Download handling

- A download is accepted only while an item is waiting for one. Anything arriving at another time is cancelled.
- Each file is written to `<name>.<n>.part` and renamed to `<name>` only when the browser reports it complete. The rename replaces an older file of that name.
- Interrupted and resumable: resume up to 5 times (waits 2 s, 4 s, …).
- Downloads must **start** within `downloadTimeoutMs` (default 10 min). Those that never start count as failures.
- Stall: no bytes on any file for 3 min → cancel the live ones and request the same URLs again, up to 2 times; then give up on the item. Overall limit per item 2 h.
- Finished when every accepted download reported done and nothing new arrived for 1.5 s.
- Item succeeds only if at least one file landed **and** there were no click failures, failed downloads or stalls. A partly downloaded item is not recorded; it retries whole next run.
- After the run the browser's HTTP cache is cleared; cookies stay.

### 1.6 Ledger (`seen-<jobid>.json`)

```json
{
  "collections": { "drops:drop-360": { "at": "2026-08-30T10:00:00.000Z" } },
  "items": { "/product/city-frames": { "at": "…", "name": "City Frames", "files": ["drop-360\\City Frames\\frames.zip"] } }
}
```

- Item key = the item URL's **path** (no host, no query).
- Collection key = `<source id>:<collection name>`.
- `files` are paths relative to the job destination, with the separator of the machine that wrote them (backslashes from Windows).
- Written after every successful item, so a crash loses at most the item in progress.
- 2.0.1 never checks that a recorded file still exists.

### 1.7 Result of a run

`{ downloaded: [{collection, item, file, bytes}], wouldDownload: [{collection, item}], skippedSeen, collectionsVisited, bytes, errors: [{item, error}], fatal?, needsLogin? }`.
A user stop is not an error. `needsLogin` sets a visible "sign in" state on the job.

### 1.8 Sign-in

A visible window opens `auth.loginUrl` (or the job URL) in the site's own browser profile. The password goes to the site's page only. The profile is per rule `site`.

## 2. Contract between the Go engine and the browser worker

Division of duties: the worker drives a browser and produces files in a staging folder. The engine owns the ledger, the destination, verification, run records and every decision about what counts as done. The worker cannot write to a destination or read the engine's database or key.

### 2.1 Task (engine → worker)

```json
{
  "protocol": 1,
  "taskId": "run-8f3c/web-1",
  "kind": "crawl",
  "dryRun": false,
  "profile": "mystery-makers",
  "startUrl": "https://mysterymakers.club/projects",
  "rule": { },
  "allowedHosts": { "navigate": ["mysterymakers.club"], "download": ["mysterymakers.club"] },
  "seen": { "collections": ["projects:alpha"], "items": ["/projects/alpha"] },
  "cap": 4,
  "stagingDir": "/staging/run-8f3c",
  "limits": { "downloadStartMs": 600000, "stallMs": 180000, "itemMaxMs": 7200000, "resumes": 5, "stallRetries": 2, "itemDelayMs": 4000 }
}
```

- `kind`: `crawl`, or `login` (2.4).
- `rule` is shown here in the legacy shape. The 3.0 rule schema is to be defined from the proof (locator-based); legacy rule files then pass through a converter before reaching the worker.
- `allowedHosts`: navigation and download requests outside these are blocked and reported. For a site signing in through Patreon the login task needs Patreon's hosts; the crawl task should not. Download hosts may be a storage or CDN host: **to confirm** in the proof by recording the redirect chain of one real download.
- `seen` is a snapshot of ids the engine has verified on disk; `seen.collections` is computed by the engine from them. The worker skips those and never edits or stores ledger state.

### 2.2 Events (worker → engine), one JSON object per line

| Event | Fields | Engine action |
| --- | --- | --- |
| `phase` | `phase` (`listing`, `collection`, `item`), `detail` | Progress display |
| `collections` | `source`, `found`, `seen`, `planned: [name]` | Record; for a preview, part of the result |
| `item-start` | `collection`, `itemPath`, `name` | Record intent |
| `download-started` | `itemPath`, `fileName`, `totalBytes?` | Progress |
| `download-progress` | `itemPath`, `fileName`, `receivedBytes` | Progress (throttled) |
| `file-staged` | `itemPath`, `fileName`, `stagedPath`, `bytes`, `sha256`, `finalUrlHost`, `contentType` | Verify (2.3), hold until `item-done` |
| `item-done` | `itemPath`, `collection`, `name`, `ok`, `files: [fileName]`, `error?`, `errorKind?` | If `ok`: commit files, then write the ledger entry. If not: discard that item's staged files |
| `collection-done` | `source`, `name`, `complete` | Mark seen only if `complete` and every item was committed |
| `would-download` | `collection`, `itemPath` | Preview only |
| `needs-login` | `reason` | End the run as sign-in required; no ledger change |
| `blocked-request` | `url host`, `why` | Record; fail the item if it was a download |
| `fatal` | `error`, `errorKind` | End the run |
| `end` | `stopped` | Close the task |

`errorKind` values: `control-not-found`, `navigated-away`, `no-rows`, `download-never-started`, `download-failed`, `download-stalled`, `no-file`, `duplicate-filename`, `no-collections`, `no-items`, `timeout`, `blocked-host`, `internal`.

Control (engine → worker): `stop`. The worker cancels live downloads, removes their partial files, emits `end` with `stopped: true`.

### 2.3 What the engine checks before committing a staged file

- The staged path is inside `stagingDir` and is a regular file.
- Size equals `bytes`; SHA-256 recomputed by the engine equals `sha256`.
- Not an HTML page where a file was expected: reject `text/html` content or a body starting with an HTML doctype or tag unless the rule says HTML is the product. This is the "login page saved as an archive" guard.
- Final file name after sanitizing does not escape the item folder and does not collide with another file of the same item. 2.0.1 silently replaced the first; 3.0 fails the item (`duplicate-filename`) before committing any of its files.
- Then: move into destination-side staging, swap into place with the shared safe-replace code, record the file, and only after all files of the item are in place write the ledger entry.

### 2.4 Login task

`kind: "login"`: open `rule.auth.loginUrl` (or `startUrl`) in a browser the user can see and operate through a private, short-lived session URL issued by the engine (never the worker's own endpoint); downloads are refused; ends with `login-ok` when `auth.probeSel` appears on the site (or the URL no longer matches `loggedOutUrlIncludes` when no probe is defined), or with `login-abandoned` on timeout or user close. Started only by a signed-in human from the UI, never by an agent or the scheduler.

### 2.5 Profile rules

One profile per rule `site`; one task at a time per profile; the profile directory is treated as a credential (not exported, not logged, not readable by other workers); HTTP cache cleared after each task, cookies kept.

## 3. What must stay the same, and what changes

Keep:
1. The ability to use existing rule files, through a converter. The format and the click algorithm themselves are reference only.
2. Ledger identities (item path; `source:collection`), so an imported ledger prevents re-downloads.
3. Item recorded only when every expected file succeeded; collection only when every item did; zero collections or zero items is an error.
4. Signed-out detection by URL fragment and by probe with the 20 s wait; a signed-out run changes nothing in the ledger.
5. Per-run cap, oldest-first within the run, scroll-and-collect for lazy lists.
6. Downloads accepted only while an item expects them.
7. Delay between items (politeness; also keeps the site from rate limiting).

Change on purpose:
| 2.0.1 | 3.0 |
| --- | --- |
| Files written straight into the destination folder as `.part`, then renamed | Worker writes to its staging folder; engine verifies and commits |
| No content check | Size, hash and not-HTML check |
| Ledger trusted without looking at the disk | Before skipping a seen item, check its recorded files exist (plan requirement); a missing file makes the item due again |
| Ledger `files` use the writer's path separator | Store with `/`; accept both on import |
| Same file name twice in one item replaces the first | Item fails `duplicate-filename` before any commit |
| Hidden Electron window with a visibility shim | Whatever the proof shows works; the shim (report the page as visible) may still be needed in headless mode |
| Any host reachable | `allowedHosts` enforced |

### Decisions (resolved by Codex unless marked open)
1. **Who skips seen items.** The engine sends verified seen ids; the worker skips them; the engine owns completion.
2. **Preview cost (open).** A preview must load the listing and each planned collection page. Keep it, but mark counts unknown when a collection page fails to render rather than reporting zero.
3. **Duplicate file names inside one item.** Fail the item before any commit, with a fixable result.
4. **Dates in folder patterns.** Source issue date when present, otherwise one fixed run date.

## 4. Fixtures: a fake site served locally on DELL

A small static site plus a few scripted behaviours, served by the test over loopback. No real site, no credentials. `fx.example` stands for whatever local host name the test uses.

Pages:
- `/login` — a form that sets a session cookie and redirects to `/projects`.
- `/projects` — listing. Without the cookie it redirects to `/login`. With it, shows an account link (`a[href='/account']`, the probe) after a configurable delay, then collection links `/projects/p-<n>`; the first screen shows 3, each scroll adds 3 more and removes the oldest 3 nodes.
- `/projects/p-<n>` — collection page with item links `/item/<slug>`, rendered after a delay.
- `/item/<slug>` — `h1` title, a "Download files" button opening a dialog with rows (`.FileRow`), each with a download control.
- `/dl/<slug>/<file>` — download endpoint with switches: normal; start after N seconds; stall after K bytes; drop the connection after K bytes and accept `Range`; return 200 `text/html` login page; redirect to another host.

Rule used by the fixtures:

```json
{
  "site": "fx", "name": "Fixture", "match": ["fx.example"],
  "auth": { "loginUrl": "https://fx.example/login", "probeSel": "a[href='/account']", "loggedOutUrlIncludes": ["/login"] },
  "sources": [ { "id": "projects", "mode": "listing", "collectionHrefIncludes": "/projects/p-" } ],
  "collection": { "itemSel": "a[href^='/item/']" },
  "item": { "nameSel": "h1", "downloadClickText": "download files", "downloadAllSel": ".FileRow" },
  "delayMs": 500, "pathPattern": "{collection}/{item}"
}
```

Pure-function fixtures (no browser) are in `v3/testdata/web/pure-cases.json`: rule validation, host matching, name cleaning, folder patterns, sequential ids, collection planning. They come straight from `test.js:1116-1177`.

## 5. Behaviour cases (browser needed)

| # | Setup | Required outcome |
| --- | --- | --- |
| W1 | Signed in; 2 collections, 2 items each, 1 file each; empty ledger; cap 4. | 4 items committed under `<collection>/<item>/`; 4 item entries, 2 collection entries; files match by hash. |
| W2 | Run W1 again. | Nothing downloaded; `skippedSeen` 4 or the collections skipped outright; ledger unchanged. |
| W3 | No session cookie. | `needs-login`; nothing written; ledger unchanged. |
| W4 | Session valid but the probe never appears. | `needs-login` after 20 s. |
| W5 | Session expires mid-run (second item redirects to `/login`). | First item stays committed; run ends `needs-login`; second item not recorded; collection not complete. |
| W6 | Listing renders no collection links. | Error `no-collections`; not a success. |
| W7 | Collection page renders no items. | Error `no-items`; collection not complete; later run retries it. |
| W8 | Item with 2 files; the second returns HTTP 500. | Item not recorded; first file not left in the destination; error `download-failed`; next run retries the whole item. |
| W9 | Download starts after 5 s of "preparing". | Succeeds. |
| W10 | Download never starts; `downloadStartMs` shortened for the test. | Error `download-never-started`; item not recorded. |
| W11 | Connection dropped after K bytes; server honours `Range`. | Completes after a resume; hash matches. |
| W12 | Stall after K bytes; `stallMs` shortened. | Re-requested up to 2 times, then `download-stalled`; no partial file in staging or destination. |
| W13 | Download endpoint returns the login page with status 200. | Engine rejects the file (HTML); item not recorded. If the browser shows it as a navigation instead of a download: `navigated-away` or `needs-login`. Either way nothing is committed. |
| W14 | Download redirects to a host outside `allowedHosts.download`. | `blocked-request`; item fails `blocked-host`; no cookies sent to that host. |
| W15 | Clicking "Download files" changes the page path. | `navigated-away`; item fails at once. |
| W16 | 9 collections, list shows 3 per screen and removes old nodes; ledger has the newest 2; cap 4. | Visits the 4 newest unseen, oldest of those first. |
| W17 | `backfill: 0`. Variant `"all"` with 9 collections. | 0 visited. Variant: all unseen visited. |
| W18 | Stop during a download. | `end` with `stopped`; no error; nothing recorded for the item in progress; no partial files. |
| W19 | Worker process killed mid-item; engine restarts the task. | Run marked interrupted; staging for the task cleaned; items committed earlier stay; the interrupted item downloads again. |
| W20 | Ledger says an item is seen but its file was deleted from the destination. | Item is due again (new in 3.0). |
| W21 | Two rows in one item produce the same file name. | Item fails `duplicate-filename`; nothing of that item reaches the destination; not recorded; other items continue. |
| W22 | A download begins when no item expects one (stray click result arrives late). | Cancelled; nothing staged. |
| W23 | Preview. | Lists the items W1 would download; no clicks on download controls; no files; ledger unchanged. |
| W24 | Container restarted between two runs. | Second run is still signed in (profile persisted). |
| W25 | `login` task: user signs in through the fake `/login`. | `login-ok`; a following crawl is signed in; a download attempted during the login task is refused. |

## 6. What the real Mystery Makers proof has to answer

Track B's written result should state each of these plainly:

1. Sign-in path: which hosts are involved (the site, Patreon, any challenge or captcha provider), and whether a human can complete it through the remote view. Whether Patreon asks for a device confirmation by email for a new location.
2. How long the session lasts and what expiry looks like (redirect, missing probe, or an error page).
3. Whether the site serves the same pages to an automated browser on the server's network, headless and headed.
4. The shape of a download: direct file, prepared file with a wait, or a signed link on another host; file sizes; whether `Range` works.
5. Whether the existing rule file works unchanged in the worker, and which rule fields it uses.
6. Whether the existing ledger's item paths still match what the site serves.
7. Memory and CPU of the worker during a run, and its sandbox settings as a non-root container.
8. If any of 1-3 fails: the evidence and the Windows fallback, for T.J. to decide.

Inputs still needed from T.J. (through Codex): one item to test with; his OK to read the rule file and ledger after the current sync.
