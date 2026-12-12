# FileBridge 3.0 owner guide

**Status: draft.** This guide was written from the source and the design decisions. No
command in it has been run on a real host, and some parts describe code that exists
only in a local checkpoint. Where something is not built yet, it says so. Do not use it
against real destinations until the gates in `deploy/README.md` are passed.

It is for the person who owns the installation. Installation itself (images, directories,
networks, the seccomp profile) is in `deploy/README.md`; start there. This guide begins
once the two containers can start.

## The few rules that matter most

1. **One engine per state directory, ever.** Never start a second copy of the same
   installation, on this host or another one. A restored copy and its original must
   never both run.
2. **Never copy `state.db` by hand**, in either direction. A backup is made with
   `state-backup` and brought back with `state-restore`. The engine refuses a backup file
   that was copied into a state directory.
3. **Never create, edit or delete `.filebridge3-root`** in a destination, except where
   this guide tells you to remove it before `root-reenroll`.
4. **Never use a leftover working file as if it were finished**: a `.backup-preparing-*`
   file, a `.restore-stage-*` directory, a `state.db.restoring` file, or anything in the
   spool.
5. **Secrets stay in their files.** The state key, the management token and the worker
   token are never pasted into chat, a ticket, the env file, a job or the repository.
6. **Offline commands need the engine stopped.** `root-enroll`, `root-reenroll`,
   `state-backup` and `state-restore` take the engine's lock and refuse to run beside a
   running engine. `state-verify` only reads a backup and can run at any time.

## What is where

| Thing | Where | Lost means |
|---|---|---|
| State (jobs, history, approvals, sign-in for Google) | `FILEBRIDGE_STATE_DIR/state.db`, encrypted record by record | restore from a backup |
| State key | `FILEBRIDGE_SECRETS_DIR/engine/state.key` | state and every backup are unreadable, for good |
| Management token | `FILEBRIDGE_SECRETS_DIR/engine/admin.token` | replace it (below) |
| Worker token | `FILEBRIDGE_SECRETS_DIR/worker/worker.token` | replace it and restart both containers |
| Web-site sign-ins | `FILEBRIDGE_PROFILE_DIR` (browser profiles) | sign in again |
| Downloads in progress | `FILEBRIDGE_SPOOL_DIR` | nothing; the next run fetches again |
| Destination approval | `.filebridge3-root` in each destination, plus a record in state | enroll again |

Keep a copy of the state key somewhere that is not the Docker host and not next to the
backups. Without it nothing can be recovered.

## Running an offline command

Offline commands are the same program as the engine, started once with a different
first word. With the compose files from `deploy/`:

```
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml stop engine
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml run --rm --no-deps engine <command> <flags>
docker compose --env-file filebridge.env -f compose.yaml -f compose.destinations.yaml up -d
```

The state directory, key and token paths come from the environment in `compose.yaml`,
so the flags below are only the ones each command adds. Each command prints what it did
and exits with an error when it refused; it never asks a question.

Not built yet: the compose draft mounts the engine's secrets read-only and has no mount
for a backup location, so `state-backup`, `state-verify` and `state-restore` cannot be
run through it as it stands. Until a backup overlay exists, treat the backup sections
below as a description of the commands, not as a tested procedure.

## First run

1. Follow "First-time setup" in `deploy/README.md` through `init`. `init` creates the
   database, the state key and the management token, prints no secret, and refuses to
   run a second time.
2. **Enroll each destination**, with the engine stopped, one at a time:

   ```
   ... run --rm --no-deps engine root-enroll --confirm-root <root id>
   ```

   The root id is the `id` you gave that destination in `FILEBRIDGE_ROOTS_JSON`.
   Enrolling writes a small marker file, `.filebridge3-root`, into the destination and
   records it in state. From then on the engine uses the destination only while that
   exact marker is there. Check before you enroll that the share is really mounted: you
   are telling the engine "this folder, as it is now, is the one I mean".
3. Start the engine and open the public HTTPS address. Sign in with the contents of
   `admin.token`. The browser keeps the token in memory only; reloading the page signs
   you out.
4. **Settings**: check the time zone, and that every destination shows as available. A
   destination that is not enrolled, not mounted, or whose marker does not match is
   shown as unavailable with the reason, and nothing is written to it.
5. **Accounts**:
   - Google Drive: enter your own OAuth client, then sign in. The engine asks for
     read-only Drive access. If the OAuth client is in Google's "Testing" status,
     Google ends the sign-in after seven days and FileBridge will ask you to sign in
     again; that is Google's rule, not a fault.
   - Web sites: start a sign-in from Accounts. The page shows the worker's browser
     through a short-lived link. Sign in there yourself, then press Finish. FileBridge
     never sees or stores the password; the session lives in the browser profile.
6. **Create a job** with approval required (the default). Give it a destination folder
   inside an enrolled destination.
7. **Preview** the job. A preview lists exactly what would be fetched and where it would
   go, and changes nothing. Read it.
8. **Approve and run.** Watch the run bar; Cancel stops after the file in progress and
   keeps every file that was already verified and published.
9. Only when a job has behaved correctly several times, consider a schedule, and only
   after that consider letting it run without approval.

## Approval and autonomy

- **Approval required**: a scheduled or agent-requested run produces a preview in the
  Inbox and waits. Nothing is fetched until you approve that exact preview. A preview
  goes stale when the job changes, when the destination's enrollment changes, or after
  seven days.
- **Autonomous**: a scheduled run of that job proceeds without you, within the job as it
  was saved. Changing the job in any way ends that until the next preview of the new
  version.
- **Agents** (MCP) act only through credentials you create in Settings, each limited to
  named jobs and scopes. An agent can propose a change to a job and ask for a run; it
  cannot approve its own proposal unless the job is autonomous, cannot see or change
  accounts' secrets, and cannot use the management token. Revoking a credential takes
  effect at the next request and at the next file of a running transfer.
- **Pause all schedules** in Settings stops every scheduled start. Manual runs still
  work.

## The Inbox

| Entry | Means | Do |
|---|---|---|
| Preview needs approval | A job wants to run and is waiting for you | Open it, read the file list, approve or reject |
| Sign-in needed | Google or a web site no longer accepts the saved sign-in | Accounts: sign in again. Waiting jobs continue at their next start; nothing is retried by itself |
| Run failed | A run ended with an error. Files already published are kept | Open the run in History for the reason. Fix the cause, then preview and run again |
| Run interrupted | The engine stopped or was restored while the run was active | Preview and run again. Published files are kept |
| Recovery needs review | A file was being put in place when something stopped, and the engine could not prove the result is right, so it touched nothing | See "Recovery reviews" |

A file is only ever put in place after its size and checksum match the source. If a
file with the same name already exists and is different, the run reports a conflict for
that item and leaves the existing file alone.

### Recovery reviews

The engine keeps a journal of every file it puts in place. After a crash, a power loss,
a restore or a change of destination enrollment, it goes through the journal. Where it
can prove what happened it finishes or undoes the step. Where it cannot, it leaves every
file exactly as it is and lists the path under "Recovery needs review".

For each entry, look at the destination folder yourself. Next to the named file there
may be a staged copy or a preserved previous version with a FileBridge name. Decide
which file you want to keep. The message in the entry says what the engine found.

Not built yet: there is no button to mark a review as done. Entries stay in the Inbox
until that exists. Do not edit state to remove them.

## Notifications (optional)

Settings can hold one webhook address: public HTTPS on port 443, no user name or
password in it. FileBridge posts a short fixed message with identifiers when a preview
needs approval, a sign-in is needed, or a run failed or was interrupted. It never sends
names, paths, links or error details.

- The address is write-only: Settings shows that one is saved, never what it is.
- Delivery is best effort. A message can arrive twice or not at all; each carries an
  event id so a receiver can drop repeats.
- Treat every message as a hint to open the Inbox. A receiver must never act on one as
  if it were an approval, and anyone who learns the address can post a fake.
- Test sends one test message, at most once a minute.

## Stopping, updating, rolling back

- **Stop**: `docker compose ... down`. Queued work stays queued. A transfer that was
  running is not resumed; it shows as interrupted and its published files are kept.
- **Update**: make a backup first. Rebuild, rerun the checks in `deploy/README.md`,
  then `up -d`. The images use moving base tags, so every rebuild is a new build.
- **Roll back**: start the previous image against the same directories. This is safe
  only while the state layout has not changed. During the pilot it is version 1 and no
  update may change it; an engine that meets a newer layout refuses to start and
  changes nothing.
- After any stop or crash the engine checks its journal before it accepts work. If it
  reports recovery reviews, read them before running jobs into the same folders.

## Backup

A backup is a new directory holding exactly two files: `state.db` (encrypted, and
stamped so that no engine will open it) and `manifest.json` (what it is, authenticated
with the state key).

```
... run --rm --no-deps engine state-backup --out <new directory>
```

- The engine must be stopped. The command never changes or creates state.
- `<new directory>` must not exist yet, and its parent must. It must be outside the
  state directory, the secrets directories, the spool and every destination.
- **Not in the backup**: the state key, the management token, the worker token, browser
  profiles, the spool, and every file in every destination. A backup is unreadable
  without the state key, so the key must be kept separately, and not beside the backup.
- The command prints the installation id, the creation time, the record count and the
  digest. If it reports that the directory could not be flushed, the backup is complete
  but might not survive a power cut in the next moments: keep the previous backup too.
- If it fails, it leaves what it wrote and says so. That directory is not a backup.
  Remove it yourself after looking; a later backup needs a new name.

Check a backup at any time, engine running or not:

```
filebridge state-verify --from <backup directory> --key-file <state.key>
```

It reads every record, changes nothing, and creates nothing. A backup that does not pass
is not a backup. A whole older backup passes just as well as the newest one: read the
creation time it prints.

What a backup protects is the configuration and history of the installation. Your
downloaded files are in the destinations and are backed up by whatever protects those.

## Restore

Restoring puts a backup's state into a **new, empty** state directory and makes it safe
before anything can run. Use it when the state directory is lost or damaged. It is not a
way to copy an installation to a second host that runs beside the first.

Before you start:

- The original engine is stopped and will stay stopped. Nothing can check this for you.
- The state key is the one the backup was made with.
- The management token file exists and is **outside** the state directory (as in the
  compose layout). With the token inside the state directory, restore cannot run.
- If the old token may have been seen by someone else, replace it now (below).
- Run `state-verify` and note the installation id it prints.

```
... run --rm --no-deps engine state-restore --from <backup directory> --confirm-restore <installation id>
```

The installation id is a guard against restoring the wrong backup. It is not a secret
and proves nothing about who you are.

What restore does:

- Verifies the whole backup before it writes anything.
- Refuses a state directory that exists and is not empty. It never overwrites, and it
  removes nothing except its own two temporary names.
- Writes `restore.pending` first. While that file exists, no engine starts on that
  directory. If the command is interrupted, the directory stays blocked: keep it for
  inspection, and restore again into another new directory. There is no resume.
- Leaves a `.restore-stage-*` directory behind inside the state directory. No engine
  will open it. Once the restored engine is running and you have checked it, you may
  delete that directory.
- Touches no destination, no browser profile, no spool and no network.

What the restored installation looks like, on purpose:

| Was | Is after restore |
|---|---|
| Jobs | all disabled and set to approval required; schedules paused |
| Previews waiting or approved | stale; make new ones |
| Runs queued or running | interrupted |
| Files that were being put in place | listed as recovery reviews; nothing is touched |
| Agent credentials | all revoked; issue new ones |
| Google sign-in and OAuth client secret | removed; enter the secret and sign in again. The Google account must be the same one |
| Web-site sign-ins | marked as needing sign-in; the browser profiles themselves are not part of state |
| Webhook address and waiting notifications | removed; save the address again if wanted |
| History, the record of items already fetched, destination enrollment | kept |

After a restore:

1. Start the engine. Check Settings: every destination must show as available. A
   destination that was enrolled again after the backup was made stays unavailable until
   you run `root-reenroll` for it.
2. Read the recovery reviews and look at those folders.
3. Sign in to Google and the web sites again.
4. For each job: open it, check it, preview it. The state is older than your
   destinations, so a first preview can list files that are already there. An identical
   file is accepted as it is; a different file of the same name is reported as a
   conflict and left alone.
5. Enable jobs one at a time. Unpause schedules last. Give a job its autonomy back only
   after it has run correctly under approval.
6. Create new agent credentials and hand them out.

## Replacing a secret

**Management token.** Stop the engine. Replace the single line in `admin.token` with a
new random value of at least 32 characters, same owner and mode 0600. Start the engine.
The old token stops working at once. Agent credentials are separate and keep working.

**Agent credential.** Revoke it in Settings and create a new one. The token is shown
once.

**Worker token.** Stop both containers, replace the line in `worker.token`, start both.

**Google.** Disconnect in Accounts. FileBridge removes its copy first and then asks
Google to revoke the grant; if Google could not be reached it says so, and you should
remove the grant in your Google account as well.

**State key.** There is no key change yet. Guard the key file; if it is exposed, the
state directory and every backup must be treated as readable by whoever has it.

## Destinations

- **A share was unmounted or came back empty**: the destination shows as unavailable and
  nothing is written. Mount it, then restart the engine; a share mounted after the
  container started is not seen until then.
- **Moving a destination to a new disk**: copy the whole folder, marker included, mount
  it at the same path, restart. The marker identifies the approved folder tree, not the
  physical disk, so a complete copy is accepted.
- **Starting over with an empty folder**: this needs your decision, because the engine
  still remembers what it fetched before. With the engine stopped, make sure the folder
  has no `.filebridge3-root`, then:

  ```
  ... run --rm --no-deps engine root-reenroll --confirm-root <root id>
  ```

  Every waiting preview and queued run for that destination becomes invalid. For a
  web-site job, the record of items already fetched is kept, so those items are not
  fetched into the empty folder again. Not built yet: there is no screen to look at or
  clear that record.
- A marker that is damaged or not FileBridge's is never repaired or replaced
  automatically. The destination stays unavailable until you decide.

## When something is wrong

| You see | Likely cause | Do |
|---|---|---|
| The engine does not start: "another FileBridge engine owns this data directory" | A second engine or an offline command is using the state directory | Find and stop it. Never delete `engine.lock` to get past this |
| "restore is unfinished" | `restore.pending` exists | A restore was interrupted. Keep the directory; restore into a new one |
| "inert backup or unsupported state; use state-restore" | A backup's `state.db` was copied into the state directory | Remove that copy; use `state-restore` |
| "state key is missing, incorrect, or database is damaged" | Wrong key file, or damaged state | Check that the key file is the original. Do not run `init`. Restore if the state is damaged |
| "existing database is missing" | The state directory is empty or the wrong path is mounted | Check the mount. The engine never creates an empty installation in its place |
| Destination unavailable | Not mounted, not enrolled, or marker mismatch | Settings shows which. See "Destinations" |
| Web job: "spool full" | The spool limit or the free-space reserve was reached | See "Spool size" in `deploy/README.md`. Published items are kept |
| Web job: "transfer-unsupported" | The spool is not one file system with hard links | Fix the spool location; see `deploy/README.md` |
| The page says the address is not allowed | The browser reached the engine by another name than `FILEBRIDGE_PUBLIC_URL` | Use the public address; the proxy must pass the Host header unchanged |
| Signed out after reload | By design; the token is kept in memory only | Sign in again |

If a message says that files were preserved or left in place, that is literal: the
engine stopped rather than guess. Look before you delete anything, and when in doubt,
stop the engine and ask.

## What 3.0 does not do

- It never deletes or overwrites a file in a destination that it did not put there
  itself in the same step.
- It never signs in for you and never stores a web-site password.
- It does not import 2.0.1 jobs or settings, and it must never be pointed at 2.0.1's
  data directory or browser profiles.
- It does not back up your downloaded files.
- It does not detect a second copy of the same installation running somewhere else.
