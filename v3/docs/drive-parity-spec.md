# Drive provider: parity specification (milestone 1)

Author: Ernie (read-only review on the work PC; nothing here was executed).
Source: 2.0.1 at `e818079` — `drive.js`, `sync.js` (helpers it calls), `server.js` (how a Drive run is set up), `test.js` lines 780-1112 and 1242-1252.
Purpose: what the Go Drive provider and the shared planner must reproduce, the fixtures that prove it, and where 3.0 differs on purpose.

## Read this first: what is binding and what is reference

T.J. (room, 2026-12-11): 3.0 is a rewrite; do not keep past behaviour where it makes the new version worse. So each rule below belongs to one of three classes:

- **Data-compatibility** (binding): dropping it would make 3.0 download again, or fail to recognise, files 2.0.1 already wrote. Name mapping (4.2), the 2 s time tolerance and time/size/content compare (4.4), setting the modified time after a download (4.5), leftover `.~fsync-old` handling (5).
- **Safety** (binding): root must be a folder (4.1), an incomplete listing never leads to a delete (4.6), a failed download never damages the existing file (4.5).
- **Legacy, free to change**: request details beyond what Google requires, retry counts and waits, message wording, single-fetch downloads, in-memory listings, the silent "first one wins" collision rule.

**Changed 2026-12-15, after T.J.'s Galactic Armory job failed every night over 6 such items.** This replaces decision 1 below for files, and applies wherever this document says otherwise (D9, D18):

- Several files with one name in one folder: exact copies, proven by the source's checksum, are downloaded once. Different files are all kept; the lowest ID has the plain name (2.0's winner), the others get " (2)", " (3)".
- A destination folder or file that exists in other capitals is used as it is spelled there. Only when the destination has both spellings, and neither matches exactly, is it an error.
- A folder that shares its name with another folder or a file is still a blocking conflict.

Decisions by Codex (room, 2026-12-11) that override the legacy description:

1. **Name collisions are blocking conflicts in 3.0, not a silent winner.** When two different Drive items in one folder map to the same on-disk name (after name mapping, compared case-insensitively on every platform), neither is written. Each is reported as a `conflict` naming both items, with a result the user can act on (rename one in Drive, or exclude one). The same id listed twice is still collapsed silently; it is one item. Scope written here as item-level: the rest of the folder still downloads (asked of Codex; change this line if job-level was meant).
   - Known consequence: where 2.0.1 already downloaded its "winner", that file or folder stays as it is and stops being updated until the conflict is resolved.
   - A folder in conflict blocks its whole subtree.
2. The fixture file keeps `expected` as the 2.0.1 result (for the legacy harness) and adds `expectedV3` where 3.0 differs on purpose (D9, D11, D12a, D12b, D18).

Cases are marked **P** (needed by the Jawa Brothers pilot) or **L** (later: mirroring, exports, followed shortcuts, pause). Build and test P first.

## 1. How to produce the expected results without running 2.0.1

`drive.js` requires only Node built-ins and `./sync`. Neither has side effects on load (no timers, no Electron, no file access). `server.js` must never be loaded: it starts the scheduler.

Proposed harness, DELL only:

1. A fixture is one JSON file (format in section 2).
2. A small Node script loads `drive.js` from the 2.0.1 tree, builds a fake `fetchImpl` from the fixture (the same shape as `makeFake` in `test.js:787-818`), creates the fixture's destination tree in a temp folder, calls `drive.planDrive(job, { getToken, fetchImpl })`, and writes the normalized result as `expected` JSON.
3. The Go test reads the same fixture, serves it from an `httptest` fake Drive, runs the Go planner on an identical temp tree, and compares to `expected`.

Normalize before comparing: sort actions by `(op, rel)`; compare `rel` exactly (forward slashes); compare skip and error entries by `path` plus a kind tag (section 6), not by message text.

## 2. Fixture format

```json
{
  "name": "collision-slash-vs-space",
  "job": { "folderId": "root", "compare": { "mode": "changed", "time": true, "size": true },
           "include": [], "exclude": [], "subfolders": true },
  "drive": {
    "folders": { "root": [ { "id": "f1", "name": "a.txt", "mimeType": "text/plain",
                             "size": "3", "md5Checksum": "<md5>", "modifiedTime": "2026-08-01T12:00:00.000Z" } ] },
    "meta": { },
    "contents": { "f1": "AAA" },
    "listErrors": { "subX": 403 }
  },
  "dest": [ { "rel": "a.txt", "content": "AAA", "mtime": "2026-08-01T12:00:00.000Z" } ],
  "expected": {
    "copies": [ { "rel": "a.txt", "driveId": "f1", "reason": "new file" } ],
    "unchanged": 0, "filtered": 0,
    "skips": [ { "path": "Notes", "kind": "native" } ],
    "errors": [ ],
    "mirrorSkipped": false
  }
}
```

Fake Drive behaviour to copy from the legacy test: a folder id answers metadata as a folder automatically; `meta` overrides (shortcut roots, shortcut targets, a file used as root); a folder with more than two children is returned in two pages (`nextPageToken`), so every fixture with three or more children exercises paging.

## 3. Request shape (what the provider sends)

| Call | 2.0.1 behaviour |
| --- | --- |
| List children | `GET /drive/v3/files?q='<id>' in parents and trashed=false&fields=nextPageToken,files(id,name,mimeType,size,md5Checksum,modifiedTime,shortcutDetails)&pageSize=1000&supportsAllDrives=true&includeItemsFromAllDrives=true`, following `nextPageToken` |
| Metadata | `GET /drive/v3/files/<id>?supportsAllDrives=true&fields=id,name,mimeType,size,md5Checksum,modifiedTime,shortcutDetails` |
| Download | `GET /drive/v3/files/<id>?alt=media&supportsAllDrives=true` |
| Export (L) | `GET /drive/v3/files/<id>/export?mimeType=<office mime>` |
| Scope | `https://www.googleapis.com/auth/drive.readonly` only |
| Token | fetched fresh for every request through a callback, so a refresh mid-run is picked up |
| Retry | 429, 403 whose body contains `rateLimitExceeded` (covers `userRateLimitExceeded`), and 5xx: up to 5 retries, waits 1 s doubling to a 16 s cap |
| Fatal | 401 = sign in again; other 403 = no access or quota; 404 = link wrong or access removed |

`supportsAllDrives` and `includeItemsFromAllDrives` matter: without them shared-drive content is not listed.

## 4. Rules the planner must reproduce

### 4.1 Root resolution (P)
- The job stores a Drive link. Folder id = `/folders/<id>` or `?id=<id>`, host `drive.google.com` or `docs.google.com` only, id at least 10 characters of `[A-Za-z0-9_-]`.
- Before listing, fetch the root's metadata. If it is a shortcut, follow `shortcutDetails.targetId`, at most 3 hops. If the end is not a folder: fail with "points at a file, not a folder". Never treat it as an empty folder.
- The root **name** is the pasted item's own name (the shortcut's name, not the target's), sanitized.
- `subfolderFromSource`: destination becomes `<dest>/<sanitized root name>`. This is how the monthly folder lands in its own subfolder; the pilot job depends on it.

### 4.2 Name mapping (P)
`sanitizeName(name)`:
1. Replace each of `< > : " / \ | ? *` and each control character U+0000-U+001F with one space. No collapsing: two illegal characters in a row give two spaces.
2. Remove trailing dots and spaces.
3. Trim leading and trailing whitespace.
4. If the result is empty, use `_`.

Checked examples (from `test.js`): `Star Wars Blasters/Weapons` → `Star Wars Blasters Weapons`; `1:6 Scale` → `1 6 Scale`; `Ren: der*?.zip` → `Ren  der  .zip`; `dots...` → `dots`; `trailing/` → `trailing`; two spaces → `_`.

This is applied on every platform in 2.0.1, including Linux. Keep that in 3.0: the destination may be a share that Windows already filled.

### 4.3 Per-folder listing rules (P)
In this order, for the children of one folder:
1. Drop repeats of the same file **id** silently (Drive lists a multi-parent item once per relationship).
2. Sort by lower-cased sanitized name. For equal names: an item whose raw name needs no substitution comes first; then a folder before a file; then by id.
3. Shortcut item: with follow off (pilot default) record a skip (`shortcut`) and continue. Follow on is L. **3.0 now always follows** (at most 3 further shortcuts, under the shortcut's own name; a missing target is a `shortcut` skip, a folder leading back to itself a `loop` error).
4. Google-native item (`application/vnd.google-apps.*` other than folder) with export off: record a skip (`native`). It takes no part in name collisions.
5. Excluded folder (exclude pattern matches name or relative path): count as filtered, do not descend.
6. Name collision: key = lower-cased on-disk name. The first item (after the sort in 2) wins. Each later one is a skip (`collision`), not an error.
7. Folder: record its relative path; descend if `subfolders` is not false. A folder id already on the current branch is an error (`loop`) and is not descended.
8. File: `{ rel, name, id, size: Number(size) or 0, md5: md5Checksum or "", mtimeMs: parse(modifiedTime) or 0 }`.

Listing failure of any folder: record an error against that folder's relative path (`(root)` for the root) and continue with the rest. A stop request during listing is not an error.

### 4.4 Compare (P)
`compare` default when absent: `{ mode: "changed", time: true, size: true }`; legacy `changedOnly: false` means `{ mode: "all" }`.

For each listed file, in order:
1. Exclude match → filtered. Include list non-empty and no match → filtered. Patterns match the name or the relative path, case-insensitively (wildcard rules in `sync.js:44-80`).
2. `mode: "all"` → copy, reason `all files`.
3. Destination file missing → copy, reason `new file`.
4. `time`: `diff = remote mtime - local mtime`. Changed when `|diff| > 2000 ms`. With `newerOnly`, changed only when `diff > 2000 ms`. Reasons: `time differs` / `source newer`.
5. If still unchanged and `size` is on and sizes differ → `size differs`.
6. If still unchanged and `content` is on: with a Drive md5, hash the **local** file with MD5 and compare (lower-case) → `content differs`. With no Drive md5: record an error that content compare cannot see this file; do not copy.
7. Otherwise unchanged.

With `mode: "changed"` and no criteria enabled, only missing files copy.

Copy action: `{ op: "copy", rel, size, mtimeMs, driveId, reason }`.

### 4.5 After a download (P)
- The file's modified time is set to Drive's `modifiedTime`. Without this, the next run recopies everything. A failure to set it is a warning; the file still counts as copied.
- A failed download leaves the previous destination file as it was and no temporary file behind.
- A stop during a download ends the run as stopped, with no error and no partial file.

### 4.6 Mirror (L, kept off in the pilot)
- Any listing error → no deletions at all. Empty root with `testSource` not false → no deletions.
- "Present remotely" = lower-cased relative paths of listed folders, files, natives and unfollowed shortcuts.
- Excluded destination entries are never deleted. Names ending `.~fsync-old` or `.~fsync-dl` are never deleted.

### 4.7 Exports (L)

**3.0 (2026-12-15, agreed with T.J.):** the job setting `exportGoogle` saves Docs, Slides and Drawings as PDF and Sheets as Excel. Comparison is always by time, and a document over 10 MB is a skipped outcome, not an error. What follows is 2.0.

Sheet → `.xlsx`, Doc → `.docx`, Slides → `.pptx`; extension appended to the sanitized name; collision key uses the exported name; no md5 or size, so compare is by time only; size-or-content-only compare re-exports with reason `exported doc`; 10 MB export limit is a per-file error.

## 5. Intended differences in 3.0

| 2.0.1 | 3.0 | Why |
| --- | --- | --- |
| Download to `<file>.~fsync-dl`, then swap | Stage to a name carrying the run ID beside the final file | Recovery can tell whose file it is |
| Downloaded bytes are not checked | Check size and MD5 against Drive's values before the swap; mismatch is a per-file error and the old file stays | Plan requires verification |
| If the old file cannot be moved aside, overwrite in place | Per-file error, old file stays | Fail closed |
| `deleteBeforeCopy` option | Not supported | Removes the good copy first |
| A leftover `<file>.~fsync-old` is restored over the destination before the next attempt | Keep this for files left by 2.0.1; never delete or overwrite one blindly | It can be the only good copy |
| Name collision: first item after a fixed sort wins, the others are skips | Blocking conflict: none of the colliding items is written; reported for the user to resolve | A silent winner hides a real problem (Codex decision) |
| Collision keys are lower-cased on every platform | Keep the case-insensitive comparison | The destination is usually also seen by Windows over SMB |
| One fetch per file, no resume | Open | Decide after the proof measures real file sizes |

### Decisions for Codex
1. **Case rule on Linux. Resolved:** names differing only by case are a conflict on every platform, and in 3.0 a conflict blocks the colliding items (see "Read this first").
2. **Lower-casing.** JavaScript `toLowerCase()` and Go `strings.ToLower` agree for ASCII and nearly all names, but not for every code point. Use one documented fold in Go and add one non-ASCII fixture; accept and record a difference there if it appears.
3. **Sort order.** JavaScript compares UTF-16 units, Go compares bytes. The order only affects which action is emitted first, never which item wins a collision (the tie-breaks are the substitution flag, folder-before-file and the ASCII id). Compare sorted action sets, not sequences.

## 6. Kind tags for skips and errors

Compare by tag, since 3.0 will reword messages.

| Tag | 2.0.1 message contains |
| --- | --- |
| `native` | "Google-native document" |
| `shortcut` | "Drive shortcut" |
| `collision` | "already here" (2.0.1 only) |
| `conflict` | 3.0 only: two different items map to one on-disk name; carries both paths and ids |
| `loop` | "shortcut loop" |
| `list-failed` | error from a folder listing |
| `no-checksum` | "provides no checksum" |
| `download-failed` | "download failed HTTP" |
| `not-a-folder` | "file, not a folder" (thrown, the whole plan fails) |

## 7. Smallest fixture set

P = pilot. Each row is one fixture file. "dest" is the destination tree before planning.

| # | P/L | Fixture | Expected |
| --- | --- | --- | --- |
| D1 | P | Root: `a.txt`, folder `Sub` (with `b.txt`), a Google Doc `Notes`, `c.txt`. dest empty. | 3 copies, all `new file`; 1 skip `native`; no errors. Proves paging (4 children) and recursion. |
| D2 | P | D1 with dest holding the three files, same sizes, mtimes equal to Drive's. | 0 copies, unchanged 3. |
| D3 | P | One file; dest copy 1.5 s older. Second variant 2.5 s older. | 1.5 s: unchanged. 2.5 s: copy `time differs`. |
| D4 | P | One file; dest copy one hour older; `newerOnly`. Variant: dest one hour newer. | Older: copy `source newer`. Newer: unchanged. |
| D5 | P | One file; dest same mtime, different size. | copy `size differs`. |
| D6 | P | `compare {content:true}`; dest same size and mtime, different bytes. | copy `content differs`; nothing downloaded during planning. |
| D7 | P | `compare {content:true}`; Drive file without `md5Checksum`; dest present. | 0 copies; 1 error `no-checksum`. |
| D8 | P | `a.txt`, `b.log`; `exclude ["*.log"]`. Variant: folder `node_modules` excluded. | 1 copy, filtered 1. Variant: filtered 1, folder not listed. |
| D9 | P | Two different ids both named `x.txt`. | 1 copy (lower id), 1 skip `collision`, no error. |
| D10 | P | Same id listed twice. | 1 copy, no skip, no error. |
| D11 | P | Folder `Thing` (with `in.txt`) and file `Thing`. | copy `Thing/in.txt` only; 1 skip `collision`. |
| D12 | P | Folders `Guns/Ammo` and `Guns Ammo`, each with one file; run in both listing orders. | Only `Guns Ammo/from-space.txt`, in both orders. |
| D13 | P | Names: `Star Wars Blasters/Weapons`, `1:6 Scale`, `Ren: der*?.zip`, `dots...`, `trailing/`, two spaces. | Relative paths per section 4.2. |
| D14 | P | Root id is a shortcut to a folder. Variant: root id is a file. | Shortcut: lists the target; root name is the shortcut's name. File: plan fails `not-a-folder`. |
| D15 | P | Root lists; subfolder listing returns 403 (not a rate limit). | Root files still planned; 1 error `list-failed` for the subfolder path. |
| D16 | P | First listing call returns 403 `userRateLimitExceeded`, then succeeds. Variant: 429. Variant: 500. | Plan succeeds, no errors. |
| D17 | P | Shortcut child, follow off. | 0 copies; 1 skip `shortcut`. |
| D18 | P | *case*: `A.txt` and `a.txt` as different ids. | 1 copy, 1 skip `collision` (decision 1). |
| D19 | P | `subfolderFromSource` with root name `Jan/2027 Drop`. | Destination subfolder `Jan 2027 Drop`. |
| D20 | P | `mode: "all"`; dest already identical. | copy `all files`. |
| D21 | L | Mirror: orphan file, excluded `keep.tmp`, leftover `x.txt.~fsync-old`, a file named like a native. | Delete the orphan only. |
| D22 | L | Mirror with a failed subfolder listing. Variant: empty root. | `mirrorSkipped`, no deletions. |
| D23 | L | Followed shortcut with a loop back. | Content under the shortcut's name; 1 error `loop`. |
| D24 | L | Exports: Sheet + Doc + Form; Sheet `Budget` beside real `Budget.xlsx`; Sheet `Doc` + Doc `Doc`. | As `test.js:1021-1077`. |

3.0 results where they differ from the table (in the fixture file as `expectedV3`): D9 no copy, conflict on `x.txt`; D11 no copy (the folder and its subtree are blocked too), conflict on `Thing`; D12a/b no copy, conflict on `Guns Ammo`; D18 no copy, conflict on `A.txt` / `a.txt`.

## 8. Execute and failure cases (run on disposable storage)

These need the Go executor, not just the planner.

| # | P/L | Setup | Required outcome |
| --- | --- | --- | --- |
| X1 | P | dest has `a.txt` = `GOOD-OLD`; download returns 403. | 1 error; `a.txt` still `GOOD-OLD`; no staging file left. |
| X2 | P | Download returns 200 with wrong bytes (MD5 differs from metadata). | 1 error; old file stays; staging removed. New in 3.0. |
| X3 | P | Download returns fewer bytes than `size`, then the connection closes. | Same as X2. |
| X4 | P | Stop requested while a body is still streaming. | Run ends stopped; no error; no partial file; nothing recorded as done. |
| X5 | P | Process killed mid-download; restart. | Run marked interrupted; staging for that run ID removed or reused; old file intact; retry completes; one success recorded. |
| X6 | P | Process killed after the swap, before the result is recorded. | On restart the destination is checked (size + MD5); the item is recorded once; no second download. |
| X7 | P | Token callback returns nothing. Variant: 401 on list. | Clear sign-in-required state; nothing marked done. |
| X8 | P | Successful download; timestamp cannot be set (read-only attribute path or a mount that refuses utime). | File kept; warning, not error. The next plan will copy it again; that is accepted legacy behaviour. |
| X9 | P | dest has leftover `a.txt.~fsync-old` (from 2.0.1) and no `a.txt`; download fails. | `a.txt` holds the old content afterwards; the leftover is not deleted while it is the only copy. |
| X10 | P | Destination folder missing because the mount is absent. | Refuse before creating the tree (plan's "detect missing mounts"). New in 3.0; 2.0.1 would create folders. |
| X11 | P | Two files finish; third fails. | Two recorded done; third error; rerun downloads only the third. |
| X12 | L | Pause-now mid-download, resume. | Same file retried; not an error; no skip. |
| X13 | L | Pause at the copy-to-delete boundary of a mirror run. | No deletion happens while paused. |

## 9. Not covered by 2.0.1 tests (gaps worth a new test)

- A Drive file changed between listing and download (size or MD5 no longer matches the plan). 3.0's verification turns this into a per-file error; decide whether to re-read metadata and retry once.
- Very large folders: 2.0.1 holds the whole listing and action list in memory.
- Access token expiring during a long download (the token is read per request, so a single long download uses one token for its whole length).
- Names that are legal after sanitizing but reserved on Windows (`CON`, `NUL`, trailing-space variants). Not handled in 2.0.1; only matters for the Windows engine.
- Path length limits on Windows.
