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

The restore command and its authority reset are the next implementation slice.
Do not copy a snapshot directly over live state or start a duplicate installation:
backups carry the same scheduler identity, credentials and destination enrollment.
A safe restore must pause schedules, invalidate old plans/runs/recovery actions,
revoke agent credentials and clear provider sign-in and webhook state before any
engine can start. Browser membership must be verified separately after recovery.
No production backup, restore or migration is implied by the disposable tests.
