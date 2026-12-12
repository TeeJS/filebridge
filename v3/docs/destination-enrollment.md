# Destination enrollment

Every configured destination requires an explicit offline owner enrollment. `serve`
opens existing directories but never enrolls, repairs, creates or replaces a marker.
An unmounted share whose empty mountpoint remains present is unavailable after startup
and after automatic restart. A bad root does not prevent other enrolled roots or the
owner UI from working.

First verify the intended mount with the host's own storage tools. Stop the engine,
then use the same state, key, management-token file and root configuration as `serve`:

```text
filebridge root-enroll --data-dir STATE --key-file KEY --admin-token-file TOKEN --root pilot=ABSOLUTE_DESTINATION --confirm-root pilot
```

The root must already exist and be a plain directory, with no overlap with state,
secrets, spool or another configured root. The command requires the existing initialized
database and its exclusive lock; it refuses while the engine owns that state. There is
no enrollment API, MCP tool or browser action. Repeat once for every configured root.

Enrollment first commits an encrypted pending binding, then creates the reserved
`.filebridge3-root` file exclusively, flushes it, reads it back and activates the
binding. The marker contains format, installation/root identifiers, a random identifier
and a UTC enrollment time; it contains no path, password, key or bearer. Its bytes and
generation are protected in the database. A repeated verified enrollment changes no
marker bytes or modification time. An exact completed pending marker can finish activation;
an absent pending marker can be written. Empty, torn, foreign, oversized, symbolic-link or
otherwise different markers are preserved for owner review. A directory-flush failure
is reported as a power-loss durability limit; marker loss still fails closed.

The engine checks the exact marker through its held root handle on every root check,
alongside filesystem identity checks. A failure stays unavailable until restart or an
explicit offline completion. Proposals, queued runs, publication and journal recovery
carry the verified binding snapshot. Reenrollment invalidates old previews and queued
authority; legacy records with no snapshot are never silently upgraded. Old recovery
artifacts with another binding remain untouched and appear in the owner's recovery list.
The new root can still accept fresh previews.

## Missing markers and replacement destinations

An active binding with a missing marker may mean the share is unmounted. Plain
`root-enroll` refuses to restore it. Check the mount and backups first. If the owner
deliberately replaces the binding while its marker is absent:

```text
filebridge root-reenroll --data-dir STATE --key-file KEY --admin-token-file TOKEN --root pilot=ABSOLUTE_DESTINATION --confirm-root pilot
```

This creates a new random marker/generation and an encrypted audit record. It never
removes or overwrites a present marker. Preserve and review a torn or mismatched marker
before deliberately moving it out of the way; the application cannot infer that unknown
bytes are safe to remove. Keep a verified backup for a real recovery operation.

Web seen history is preserved across reenrollment. Review it before using an empty
replacement destination; reenrollment does not request a subscription re-download.
Interrupted runs stay interrupted. Generate fresh previews for subsequent work.

A marker identifies an approved folder tree, not a physical disk: a complete replica
that carries the same marker is accepted. Choosing and mounting that replica remains
host-owner authority. No actual host enrollment, real subscription proof or production
cutover is implied by the disposable development fixtures.
