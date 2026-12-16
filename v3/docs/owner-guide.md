# FileBridge 3.0 owner guide

**Status: draft.** This guide was written from the source and the design decisions. No
command in it has been run on a real host, and some parts describe code that exists
only in a local checkpoint. Where something is not built yet, it says so. Do not use it
against real destinations until the gates in `deploy/README.md` are passed.

It is for the person who owns the installation. Installation itself is in
`deploy/unraid.md` (paste the compose and env file into Compose Manager, Compose Up);
`deploy/README.md` explains the containers and folders. This guide begins once the two
containers are running.

## The few rules that matter most

1. **One engine per state directory, ever.** Never start a second copy of the same
   installation, on this host or another one. A restored copy and its original must
   never both run.
2. **Never copy `state.db` by hand**, in either direction. A backup is made with
   `state-backup` and brought back with `state-restore`. The engine refuses a backup file
   that was copied into a state directory.
3. **Preserve `.filebridge3-root`** in each destination. A missing or mismatched marker
   needs offline owner review. Never remove a valid marker merely to silence an error;
   follow [destination enrollment](destination-enrollment.md).
4. **Never use a leftover working file as if it were finished**: a `.backup-preparing-*`
   file, a `.restore-stage-*` directory, a `state.db.restoring` file, or anything in the
   spool.
5. **Secrets stay in their files.** The state key, the management token and the worker
   token are never pasted into chat, a ticket, the env file, a job or the repository.
6. **Offline commands need the engine stopped.** `root-enroll`, `root-reenroll`,
   `state-backup` and `state-restore` take the engine's lock and refuse to run beside a
   running engine. `state-verify` only reads a backup and can run at any time.

## What is where

Paths are inside the app-data folder (`/mnt/user/appdata/filebridge3` on Unraid, `/config`
in the engine container).

| Thing | Where | Lost means |
|---|---|---|
| State (jobs, history, approvals, sign-in for Google) | `state/state.db`, encrypted record by record | restore from a backup |
| State key | `keys/state.key` | state and every backup are unreadable, for good |
| Management (admin) token | `keys/admin.token` | replace it (below) |
| Worker token | `worker/worker.token` | replace it and restart both containers |
| Web-site sign-ins | `worker/profiles/` (browser profiles) | sign in again |
| Downloads in progress | `spool/` | incomplete items need a fresh normal run; keep verified destination files |
| Destination approval | `.filebridge3-root` in each destination, plus a record in state | review the mount, marker and saved binding before offline enrollment |

Keep a copy of the state key somewhere that is not the Docker host and not next to the
backups. Without it nothing can be recovered.

## Running an offline command

Offline commands (backup, restore, re-enrolling a destination) are rare. They are the
same program as the engine, started once with a different first word, using the
engine's own folders:

1. Stop `filebridge3-engine` in the Docker tab. Leave it stopped until you are done.
2. In the Unraid terminal:

   ```
   docker run --rm --volumes-from filebridge3-engine ghcr.io/teejs/filebridge3-engine:latest <command> <flags>
   ```

3. Start `filebridge3-engine` again.

`--volumes-from` gives the one-off container exactly the engine's app-data folder and
destination; the image already knows where the database, key and tokens are inside it.
Each command prints what it did and exits with an error when it refused; it never asks
a question. Commands that name a destination also need the destination list:
add `-e FILEBRIDGE_ROOTS_JSON='[{"id":"home","label":"Home","path":"/destinations/home"}]'`
before the image name.

## First run

1. Install as in `deploy/unraid.md`. On its first start the engine creates the
   database, the state key, the admin token and the worker token, and prints the admin
   token once in its log (Docker tab, engine, Logs). It is also kept in
   `keys/admin.token`.
2. **Destinations are set up on that first start.** For each configured destination
   that has never been used, the engine writes a small marker file, `.filebridge3-root`,
   and records it in state; the log says `Destination home is ready at ...`. From then
   on the engine uses the destination only while that exact marker is there. If the log
   says a destination could not be set up, it gives the reason (often folder
   permissions for user 99, group 100).
3. Open `http://<server>:17331` (or the HTTPS address once a proxy is set up) and sign
   in with the admin token. FileBridge then offers to set a username and password: use
   those from now on. A browser stays signed in for 30 days after you last used it.
4. **Settings**: check the time zone, and that every destination shows as available. A
   destination that is not enrolled, not mounted, or whose marker does not match is
   shown as unavailable with the reason, and nothing is written to it.
5. **Accounts**:
   - Google Drive: enter your own OAuth client, then sign in. The engine asks for
     read-only Drive access. For an external OAuth app in Testing, Google's refresh
     tokens normally expire after seven days for these scopes; Workspace policy may
     alter the behavior. Plan fresh consent when Google refuses refresh rather than
     assuming an endless sign-in. See [Google's token rules](https://developers.google.com/identity/protocols/oauth2#expiration).
   - OneDrive, personal accounts only: register an app once at
     [entra.microsoft.com](https://entra.microsoft.com), App registrations, with
     "Personal accounts only" and the redirect address shown in Accounts as a
     Web redirect. Microsoft requires a directory for this; one that belongs to an Azure
     account you already have is fine. Make a client secret, note its expiry date, and
     enter the client ID and the secret's Value in Accounts, then Connect. FileBridge only
     asks to read files. A job takes the address of the open folder or a Share link.
   - Web sites: start a sign-in from Accounts. The page shows the worker's browser
     through a short-lived link. Enter credentials only in that browser, then press
     Finish. The authenticated browser profile is sensitive and stays with the worker;
     do not put a site password in job settings, chat or source files.
6. **Create a job** with approval required (the default). Give it a destination folder
   inside an enrolled destination: **Browse…** shows the folders there and can make a new
   one. A path pasted from Windows is converted; a network
   path (`\\server\share\...`) is refused, because the folder starts inside the storage
   location. For a web job, leave "Most items per run" empty to fetch every new item.
   On a site that releases its items in drops, set "Drops per run" too: without it, every
   preview and run opens the page of every drop. With it, only the newest few that still
   have something new are opened, and older ones follow in later runs. If you already have some
   of them, open ••• > Fetched items > "Find drops I already have": FileBridge reads the
   drop numbers from your folder names, and leaves the ones you tick alone. "Seconds between
   pages and downloads" slows FileBridge down further. With "Randomize" ticked, each pause runs
   from 1 second to that number, so the average is about half of it. Check that the site's terms allow
   automated downloads; these settings make them gentler, not permitted.
   Under "Which files", **Groups** picks saved sets of patterns from Settings; editing a
   group there changes every job that uses it, and never restarts a web job's history.
7. **Preview** the job. The preview starts as soon as you open it. Drive lists exact file actions and destinations. Web previews
   identify authorized items/folders; file totals remain unknown until staging. A preview
   records an authorization proposal but changes no destination bytes. Read it.
8. **Approve and run.** Watch the run bar; Cancel interrupts the current stream and
   keeps files that were already verified and published.
9. Only when a job has behaved correctly several times, consider a schedule, and only
   after that consider letting it run without approval.

## Approval and autonomy

- **Approval required**: a scheduled or agent-requested run produces a preview in the
  Inbox and waits. Nothing is downloaded until the exact preview is approved and
  applied. Job/rule/enrollment changes can make it stale. A preview waits
  seven days for you. If you preview the job again later, the new one replaces your old
  one. Once applied,
  a download that waits for its turn keeps its approval, however long that takes.
- **Autonomous** ("Scheduled and agent runs may proceed without approval"): scheduled
  runs proceed without you. So does an agent that brings a new Google Drive link or issue
  month for the job: FileBridge saves the link on the job and downloads the files. The
  destination, filters and a web job's start page stay yours to change. A saved edit
  invalidates older snapshots; fresh previews use the current saved policy.
- **Agents** (MCP) act only through credentials you create in Settings, each limited to
  named jobs and scopes. An agent can propose a change to a job and ask for a run; it
  cannot approve a proposal. For hands-off monthly links, set the job to run without
  approval and give the agent `jobs:read`, `jobs:propose`, `jobs:run` and `runs:read`
  for that job. It then calls `run_job` with the new link and month. It cannot read account secrets or use the
  management token at MCP. Revocation is checked on new requests, before each file
  and again before destination publication.
- **Pause all schedules** stops new scheduled planning/queueing. Already queued/running
  work keeps its existing authority; cancel it separately if needed. Manual runs still work.

## Jobs as files

On Jobs, **Export all** saves every job to one JSON file, and ••• > **Export to a file**
saves one. The file holds the job settings and the pattern groups and site rules they use.
It holds no sign-ins, tokens or history, but it does contain the source links, and a
Drive link can be enough to open the folder: share the file with that in mind.

**Import…** lists the jobs in a file and adds the ones you tick, switched off. It never
changes a job, group or site rule you already have: an existing rule with the same ID is
used as it is, and a different group with the same name is added as "(imported)". An
imported web job starts without history, so check its preview before enabling it.

## The Inbox

| Entry | Means | Do |
|---|---|---|
| Preview needs approval | A job wants to run and is waiting for you | Open it, read the file list, approve or reject |
| Sign-in needed | Google or a web site no longer accepts the saved sign-in | Accounts: sign in again. Waiting jobs continue at their next start; nothing is retried by itself |
| Run failed | A run ended with an error. Files already published are kept | Open the run in History for the reason. Fix the cause, then preview and run again |
| Run interrupted | The engine stopped or was restored while the run was active | Preview and run again. Published files are kept |
| Recovery needs review | A file was being put in place when something stopped, and the engine could not prove the result is right, so it touched nothing | See "Recovery reviews" |

The number beside Inbox counts what you have not read. Opening an entry reads it; you can
also mark entries read or unread, one at a time or all at once. **Dismiss** takes a failed
run out of the Inbox and leaves it in History; a failed run also goes away by itself once
the same job succeeds. **Reject** removes a waiting preview. **Clear all…** does both for
everything listed. Sign-ins and recovery reviews stay, and keep counting, until they are done.

Downloaded bytes are verified before publication. Drive may replace an existing file
when the approved plan captured that exact prior version; a later edit is preserved
as a conflict. Web jobs preserve differing existing bytes and can accept verified
identical files for safe retry. Read the preview's replacement count and file actions.

Two previews run at once. Further ones, and the scans that Run starts with, show "Waiting
for its turn" in the bar at the bottom and start by themselves in order. You can cancel a
waiting one. Two jobs download at once; the others follow in order. Jobs on the same web
site take turns, because they share one sign-in. Change these numbers under Settings,
General, **Max scans** and **Max runs** (1 to 10 each). A preview is stopped after an hour;
**Preview time limit** there raises that to as much as 24 hours.

Google documents exist only online and are skipped. To get them too, set **Google
documents** in a Google Drive job to "Save as files": Docs, Slides and Drawings become PDF,
Sheets become Excel. They are compared by date only and saved again when the original
changes, also over a copy you edited. Google gives no checksum for them, and it refuses
documents over 10 MB; those are listed as skipped in the run.

FileBridge's folders and files belong to the user it runs as (`PUID`/`PGID`), with the open
rights (777 and 666) that Unraid's own tools set. So anyone your share settings let in can
also change, move and delete them over the network.

A source folder can hold several files with one name. Exact copies are downloaded once;
different files are all kept, the extra ones as "name (2).jpg". If your folder already has
the name in other capitals, that spelling is used and no second folder is made.

### Recovery reviews

The engine keeps a publication journal. Startup can reconcile its own files under the
same verified enrollment. Restore or a different binding leaves unresolved artifacts
untouched for review; it never assumes an old snapshot describes the current tree.

For each entry, look at the destination folder yourself. Next to the named file there
may be a staged copy or a preserved previous version with a FileBridge name. Decide
which file you want to keep. The message in the entry says what the engine found.

In Inbox choose **Review files** to see the final path, original fault and exact
journal-derived candidate names. Their presence/contents have not been checked by that
screen. After inspecting and preserving the files outside FileBridge, check the review
acknowledgement and choose **Record review**. This removes the attention entry and keeps
its audit; it changes no files, storage availability or run authority. An unavailable
root still needs deliberate offline review and restart. See [recovery review](recovery-review.md).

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

- **Stop**: Compose Manager "Compose Down" (or stop the containers in the Docker tab).
  Still-valid queued work can dispatch on restart; cancel it separately if unwanted. A
  transfer that was running is not resumed; it shows as interrupted and its published
  files are kept.
- **Update**: make a backup first, then Compose Manager "Update Stack". The images use
  moving base tags, so every published image is a new build.
- **Roll back** only to an explicitly tested compatible image/state pair. The same
  schema number alone does not prove that older code understands newer journal or
  ledger states. There is no general migration/downgrade tool. Otherwise keep the
  original stopped and restore a verified compatible backup into a new target using
  its supported image; never open current state with an arbitrary older image.
- After any stop or crash the engine checks its journal before it accepts work. If it
  reports recovery reviews, read them before running jobs into the same folders.

## Backup

A backup is a new directory holding exactly two files: `state.db` (encrypted, and
stamped so that no engine will open it) and `manifest.json` (what it is, authenticated
with the state key).

With the engine stopped (see [Running an offline command](#running-an-offline-command)):

```
docker run --rm --volumes-from filebridge3-engine ghcr.io/teejs/filebridge3-engine:latest state-backup --out /config/backups/2026-12-12
```

- The engine must be stopped. Application records are not changed; opening existing
  SQLite state may checkpoint its WAL. Missing state is never initialized by backup.
- The new directory must not exist yet. Its parent, `backups/` in the app-data folder,
  is created by the engine on start. Copy finished backups off the server;
  a backup next to the key that unlocks it protects against a damaged database, not
  against losing the server.
- **Not in the backup**: the state key, the management token, the worker token, browser
  profiles, the spool, and every file in every destination. A backup is unreadable
  without the state key, so the key must be kept separately, and not beside the backup.
- The command prints the installation id, the creation time, the record count and the
  digest. If it reports that the directory could not be flushed, the backup is complete
  but power-loss durability is limited: keep the previous verified backup too.
- A failed creation preserves its new partial output for inspection; use a new name
  for the next attempt. A partial is not a verified backup. Refusal of a pre-existing
  output directory does not invalidate or authorize deleting its existing contents.

Check a backup at any time, engine running or not:

```
filebridge state-verify --from <backup directory> --key-file <state.key>
```

In the container layout:

```
docker run --rm --volumes-from filebridge3-engine ghcr.io/teejs/filebridge3-engine:latest state-verify --from /config/backups/2026-12-12 --key-file /config/keys/state.key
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
- The admin token file exists in `keys/`, outside the state directory (as in the
  standard layout). With the token inside the state directory, restore cannot run.
- If the old token may have been seen by someone else, replace it now (below).
- Run `state-verify` and note the installation id it prints.

Restore into a new folder next to the current state, here `state-restored`:

```
docker run --rm --volumes-from filebridge3-engine -e FILEBRIDGE_DATA_DIR=/config/state-restored ghcr.io/teejs/filebridge3-engine:latest state-restore --from /config/backups/2026-12-12 --confirm-restore <installation-id>
```

The installation id is a guard against restoring the wrong backup. It is not a secret
and proves nothing about who you are.

What restore does:

- Verifies the whole backup before it writes anything.
- Refuses a state directory that exists and is not empty. It never overwrites, and it
  removes only its own identity-checked publication alias and completion marker on
  success. Failed or unfamiliar output is preserved.
- Writes `restore.pending` first. While that file exists, no engine starts on that
  directory. If the command is interrupted, the directory stays blocked: keep it for
  inspection, and restore again into another new directory. There is no resume.
- Leaves a `.restore-stage-*` directory behind inside the state directory. No engine
  will open it. Once the restored engine is running and you have checked it, you may
  archive or remove only the exact staging directory named by that successful restore.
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

1. In the compose file, add `FILEBRIDGE_DATA_DIR: /config/state-restored` to the
   engine's `environment`, then Compose Up. The old `state` folder stays as it was and
   is no longer used. Check Settings. A destination enrolled after the backup can have a newer valid
   marker: preserve it and review the marker/binding with your backups. Do not delete
   it just to run `root-reenroll`, which deliberately refuses a present marker.
2. Read the recovery reviews and look at those folders.
3. Sign in to Google and the web sites again.
4. For each job: open it, check it, preview it. The state is older than your
   destinations, so a first preview can list files that are already there. An identical
   web file is accepted as it is; differing web bytes remain a conflict. Drive previews
   may authorize exact-version replacement, so review every replacement count first.
5. Enable jobs one at a time. Unpause schedules last. Give a job its autonomy back only
   after it has run correctly under approval.
6. Create new agent credentials and hand them out.

## Replacing a secret

**Your password.** Settings, **Your sign-in**, **Change username or password**. Every other
browser has to sign in again. If you forgot it, choose "Use the admin token" on the
sign-in page and set a new one. **Sign out everywhere** is there too; it does not stop
downloads or agents.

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
  docker run --rm --volumes-from filebridge3-engine -e FILEBRIDGE_ROOTS_JSON='[{"id":"home","label":"Home","path":"/destinations/home"}]' ghcr.io/teejs/filebridge3-engine:latest root-reenroll --confirm-root home
  ```

  Every waiting preview and queued run for that destination becomes invalid. For a
  web-site job, the record of items already fetched is kept, so those items are not
  fetched into the empty folder again. Use Jobs → More → Fetched items to review the
  current context and deliberately forget selected entries if wanted. Forgetting changes
  no files and starts no download; enabled autonomous jobs may fetch them on a later run.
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
| Drive file failed: "destination does not support safe no-replace publication ... a hard link was refused" | The destination's file system has neither a no-replace rename nor hard links (on Unraid user shares FileBridge uses hard links) | On Unraid, turn on Settings > Global Share Settings > Tunable (support Hard Links), then run the job again |
| The page says the address is not allowed | The browser reached the engine by another name than `FILEBRIDGE_PUBLIC_URL` | Use the public address; the proxy must pass the Host header unchanged |
| Signed out after reload | You signed in with the admin token, which the page does not keep | Set a username and password in Settings, Your sign-in |

If a message says that files were preserved or left in place, that is literal: the
engine stopped rather than guess. Look before you delete anything, and when in doubt,
stop the engine and ask.

## What 3.0 does not do

- It performs no mirroring/deletion. Drive replacement needs an approved exact prior
  version; web jobs never overwrite differing existing bytes.
- It does not bypass site sign-in or membership. Authenticated worker profiles are
  sensitive; enter site credentials only in the private browser flow.
- It does not import 2.0.1 jobs or settings, and it must never be pointed at 2.0.1's
  data directory or browser profiles.
- It does not back up your downloaded files.
- It does not detect a second copy of the same installation running somewhere else.
