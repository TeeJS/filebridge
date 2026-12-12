# Drive planner fixtures

`plan-pilot.json` holds the pilot (P) planning cases D1-D20 from `v3/docs/drive-parity-spec.md`.

These were written by hand from reading `drive.js` and `test.js` at `e818079`. The `expected` blocks are what the 2.0.1 code should produce by my reading; they have **not** been produced by running it. First job for the harness on DELL: run the 2.0.1 planner over each fixture and report every mismatch with `expected` before any Go code is compared against it.

## Conventions

- Base time `T` = `2026-08-01T12:00:00.000Z`.
- A Drive entry is shorthand. The harness expands it:
  - `{ "id", "name", "content" }` → a file: `mimeType: "text/plain"`, `size` = byte length of `content` (as a string), `md5Checksum` = MD5 of `content`, `modifiedTime` = `T`. Its bytes are `content`.
  - `"noMd5": true` → omit `md5Checksum`.
  - `{ "id", "name", "folder": true }` → `mimeType: "application/vnd.google-apps.folder"`.
  - `{ "id", "name", "mimeType": … }` → used as given (natives, shortcuts). `"shortcutTarget": "<id>"` becomes `shortcutDetails.targetId`.
- `drive.folders`: folder id → children. A folder id listed here answers a metadata request as a folder named `F-<id>` unless `drive.meta` gives it something else.
- `drive.meta`: id → entry, for roots and targets that need a specific name or type.
- A folder id that is referenced as a child but missing from `drive.folders` answers its listing with HTTP 403 and body `forbidden folder`.
- `drive.transient`: failures to inject before succeeding: `{ "call": "list", "folder": "<id>", "status": 403, "body": "…", "times": 1 }`. Make the retry wait injectable; 2.0.1 waits one real second.
- Listing with more than two children is paged (two, then the rest), as in the legacy fake.
- `dest`: files present before planning. `mtimeOffsetMs` is relative to `T` (0 = same instant).
- `job.folderId` defaults to `root`. `job.compare` absent means the legacy default (time + size).
- `expected.copies` is a set: compare after sorting by `rel`. `expected.skips` and `expected.errors` compare `path` and `kind` (kinds are listed in the spec, section 6).
- `expected.rootName` is the result of the root-name lookup (`drive.folderName` in 2.0.1), used for `subfolderFromSource`.
- `expectedV3`, where present, is the 3.0 result that differs from 2.0.1 on purpose (name collisions are blocking conflicts). The Go planner is checked against `expectedV3` when it exists, otherwise against `expected`. `conflicts[].ids` is a set; `path` is the mapped on-disk name of the first id in sorted order.
- `expected.planError` means the whole plan must fail with that kind.
