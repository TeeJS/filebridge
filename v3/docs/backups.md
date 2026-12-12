# Encrypted state backups

Stop the 3.0 engine before making a backup. Use its existing data and key paths:

```text
filebridge state-backup --data-dir STATE --key-file KEY --admin-token-file TOKEN --out NEW_BACKUP_DIRECTORY
filebridge state-verify --from NEW_BACKUP_DIRECTORY --key-file KEY
```

The backup parent must already exist. The output directory must be new, outside
state, secret directories, spool and saved/configured destinations. Supply the
same `--root` or `--roots-json` configuration when a current destination differs
from its saved enrollment path. Existing output and missing state are refused.
Missing saved paths fail closed. Symlink aliases and matching protected-root
identities in output ancestors are refused. Nested bind mounts, separate network
mappings and filesystem case aliases cannot all be identified portably; the owner
must select a separate backup location. Actual mount-alias proof remains a host gate.
The command takes the exclusive engine lock; opening SQLite may checkpoint an
existing WAL, so byte-for-byte source immutability is not promised. It never starts an engine, provider,
scheduler or transfer and never calls the old 2.0.1 application.

A finished backup contains exactly `state.db` and `manifest.json`. SQLite creates
the consistent snapshot, including committed data still in the write-ahead log.
The application flushes it, verifies SQLite integrity, decrypts every record and
checks record indexing fields. The manifest records the installation identifier,
schema, counts, creation time, byte length and SHA-256. An HMAC using the separate
key, through a distinct derived MAC key, authenticates all manifest metadata and the database digest. The finished
pair is verified again before success is printed. Any partial output remains for
owner review and refuses reuse; no cleanup deletes unknown files.

Finished archive files carry inert application/schema markers. Normal engine
opens refuse them even when copied to another directory; older 3.0 schema guards
also refuse the archive marker. A private preparing file is stamped and verified
before its inert bytes enter the final backup filename. Partial/preparing files
are not backups and must never be hand-copied into live state. Use state-restore.

The key, management/worker token files, browser profiles, spool, downloaded files
and destination markers are not bundled. Record payloads stay encrypted; SQLite
index metadata remains visible as described in [storage](storage.md). On Windows,
backup files inherit their parent's ACL; choose a private parent because Unix file
modes do not establish a Windows DACL. The manifest identifiers/counts are readable.
Back up the
key and management token through a separate private procedure. Losing the key
makes this backup unreadable. Keep another independently verified copy.

Verification needs only the backup directory and key. It opens SQLite read-only
and immutable, creates no lock or journal, and refuses companion/unknown files,
links, incompatible schema, wrong key, tampering or changes during verification.
It can run while the original installation is open. Its command ignores unrelated
deployment settings; it never initializes missing application state. Checks include
held-file identity and a second hash after the database was read. These checks
detect ordinary replacement/modification, not a malicious host administrator.

File flush and read-back do not establish universal power-loss durability. A
directory-flush limitation is reported, including on Windows filesystems that do
not support it. Actual Unraid storage behavior remains a pilot validation gate.

## Restore the same installation

Keep the original 3.0 engine stopped. Verify the backup and inspect the printed
creation time and version; an older authentic backup remains authentic. Keep its
key and an existing management-token file in private locations outside the new
state directory. Then select a new or completely empty local state directory:

```text
filebridge state-restore --from BACKUP_DIRECTORY --data-dir NEW_EMPTY_STATE --key-file KEY --admin-token-file EXISTING_TOKEN --confirm-restore INSTALLATION_ID
```

The confirmation identifies the installation; it is not a secret or proof of
ownership. The existing key authenticates the backup. Verification compares the
manifest identity with the actual settings record before target creation. Targets
overlapping the source backup, secret directories, configured/saved destinations
or spool are refused. Supply current roots when their mount paths changed. Existing
state, companions, unknown files, partial restores and linked target directories
are preserved and refused. There is no overwrite, clone or automatic resume mode.
That includes a lock-only directory left by an interruption before the marker;
preserve it and select another empty target. Restore needs an existing token file
outside the target, so the usual `DATA/admin.token` default is unsuitable here.

The command holds the target engine lock and writes a `restore.pending` interlock.
It copies verified bytes into a new private staging directory, performs the reset
in one transaction and creates a fresh SQLite snapshot. Publication uses a hard
link to a new `state.db` name; unsupported filesystems fail without a fallback.
Only verified reset state can reach that name. The original backup, destination
markers/files and worker profiles are never changed. The interlock is removed
only after final verification; normal opens and init refuse incomplete restores.
The inert archive markers clear in the same transaction as authority reset. A
failed transaction remains inert; the published state must be live and unstamped.

The reset keeps job configuration, history, installation/scheduler identity,
destination bindings and web seen history, with these deliberate changes:

- Jobs become disabled and approval-required, their revisions advance, schedule
  anchors refresh and global schedules remain paused. Review each job before
  enabling it or granting autonomy again.
- Pending/approved previews become stale and lose their plans. Queued/running
  runs become interrupted; pending schedule claims are cancelled and cursors reset.
- Non-cleaned transfer intents become `needs_review`. Startup never reconciles
  their old filesystem assumptions or moves/deletes their stage and backup files.
  Existing review faults remain intact. Terminal run/claim history is excluded
  from active reset scans and does not consume their capacity limit.
- All agent/viewer credentials are revoked. Current management authority comes
  from the separately supplied file. Reissue limited credentials after review.
- Google tokens/client secret, pending sign-in leases and the webhook/outbox are
  cleared. Google identity is retained to prevent silent account switching. Check
  client settings and sign in again; verify web membership/profile state separately.

Private staging is retained for inspection and consumes additional disk space.
It is blocked from every normal engine open by both its marker and reserved name,
including if the marker is lost. Only the internal offline operation with matching
staging/parent request markers can open it. No server route exposes that operation.
Preserve a failed target and retry into another empty directory from the verified
source; do not clear unknown markers or delete files by a name prefix.
After the restored installation is verified healthy, the owner may archive or
remove the exact retained staging directory identified by the command. Keep the
source backup and separate secrets. If compromise prompted recovery, replace the
management-token file through the private secret procedure before starting; the
engine loads that file at startup, and the old value must no longer be used.

A restored database describes the past. Later destination enrollment will make
an older binding unavailable. Later web downloads absent from the backup's seen
ledger can be fetched again: identical destination bytes are accepted only after
SHA verification; differing files remain conflicts. Review seen/history and storage
before re-enabling jobs. A whole replica carrying the same enrollment marker is
accepted as the same approved tree; choosing that replica remains host authority.

The original and restored copy have the same scheduler identity. Never run both,
even on separate machines; a local lock cannot detect another copy elsewhere.
This restores current 3.0 state, not 2.0.1 data. Legacy migration, actual Unraid
filesystem/power-loss proof and a real provider restore rehearsal remain release
gates. No production backup, restore or migration is implied by disposable tests.
