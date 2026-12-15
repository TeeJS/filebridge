# Phase 2 plan

**Status: PROPOSED — needs T.J.** Every recommendation, order and design choice below is a proposal.

Plan only. Nothing here is built, and nothing here starts until Phase 1 is in use and the
owner says go. Written 2026-12-14. Items marked **check** are not verified yet.

| | Item | Size | Needs from the owner |
|---|---|---|---|
| 1 | Login page with a username and password | small | pick a username and password |
| 2 | UNC path as a source | medium | a user name and password for each server |
| 3 | Personal OneDrive as a source | large | a Microsoft app registration |

Suggested order: 1, then 2, then 3. Item 2 does most of the groundwork for item 3 (a job
source that is neither Google Drive nor a web site) without a third party's sign-in.

## Shared groundwork for items 2 and 3

The planner, preview, approval, run, writer and Inbox already work through one small
interface, `drive.Source` (`Metadata`, `Children`, `Open`). Both new sources implement it,
so shortcuts aside they get live progress, cancel, filters, groups, comparison and verified
publishing unchanged. What has to become general first:

- `Provider == "drive"` checks (about ten in the engine, about ten in the UI) really mean
  "a folder source, not a web site". Replace them with one helper on each side.
- The single Google account is written into about twenty places (accounts, scheduler,
  restore, read model). Accounts need a provider and an ID, so that a job can name one.
- `driveSource()` takes the job, so it can return the right source.
- Verification: a run checks size, MD5 and SHA-256. The new sources have neither hash.

This groundwork is one PR with no visible change, and the existing tests must pass as they are.

## 1. Login page

**Now:** the page asks for the admin token and keeps it in memory, so every reload signs out.

**Wanted:** a normal sign-in that survives a reload.

- `POST /api/v1/login` with username and password sets a session cookie: HttpOnly,
  SameSite=Strict, Secure when the public address is https. `POST /api/v1/logout` ends it.
- Sessions are random tokens, stored hashed like agent tokens, valid for 30 days and renewed
  by use. Settings gets **Sign out everywhere** and **Change password**.
- The password is stored as an Argon2id or bcrypt hash (`golang.org/x/crypto`, a new
  dependency).
- **First use:** sign in once with the admin token, which then offers to set a username and
  password. **Forgotten password:** sign in with the admin token from the key file and set a
  new one. No email, no recovery questions.
- The admin token keeps working for the API and scripts. Agent tokens and MCP do not change.
- A cookie is sent by the browser on its own, so changing requests with a cookie must also
  carry the page's own Origin. The server already checks Origin; tests must cover this.
- The existing limit on failed sign-ins (20 a minute per address) covers the login too.

Kept out on purpose: more users, roles, two-factor, single sign-on. One owner, own server.

**Done when:** reload stays signed in, sign-out works, a wrong password says so, the token
still works, and changing the password ends other sessions.

## 2. UNC path as a source

**Wanted:** paste `\\server\share\folder` into a job and have it copied like a Drive folder.

FileBridge runs in a Linux container, where a UNC path means nothing by itself. Two ways:

| | A. FileBridge connects to the share itself | B. Unraid mounts the share |
|---|---|---|
| In the job | paste the UNC path | pick a folder under a "source location" |
| Setup | Accounts: server, user name, password, once | mount the share in Unassigned Devices, add a read-only volume to the stack |
| Adding a server later | nothing on the server | edit the stack again |
| Code | an SMB client library | reading a local folder only |
| Risk | depends on a pre-1.0 library | mounts that drop and come back; container paths need the `slave` option |

**Recommendation: A**, because it is what "UNC path as a source" means and needs no stack
changes. Try the library first in a small throwaway test against a real Windows share and an
Unraid share. If it is not reliable, do B; everything after the source is the same code.

Design for A:

- Job source type **Network folder**. `\\server\share\folder` and `//server/share/folder`
  are both accepted and shown the Windows way.
- Accounts gets a card per server with **Test**. The password is stored encrypted, as the
  Google tokens are, and never shown. Guest access is a choice, not a fallback.
- Read only: the source code has no write or delete call at all.
- Same comparison as Drive: size and modified time, optionally content, which then reads the
  whole file over the network.
- The share gives no checksum. A run checks that size and modified time are the same before
  and after the copy and that every byte arrived; a file that changed meanwhile fails and is
  retried at the next run.
- Links and junctions on the share are not followed. Hidden and system files are copied
  unless a pattern leaves them out (**check** with the owner).
- Agents may not change a UNC source. A network path names any server the owner's password
  opens, which is different from a shared Drive link.
- The rule "never into the local network" belongs to the web browser worker and stays. Only
  the engine connects to servers, and only to those with an Accounts card.

**Check:** SMB signing and encryption support in the library; paths longer than 260
characters; names with characters Linux allows and Windows does not; speed on a large tree.

**Done when:** a job copies from a Windows PC and from another Unraid share, a wrong
password and a switched-off server each give a clear message, and a server that goes away
during a run fails that run without leaving a partial file.

## 3. Personal OneDrive as a source

Personal accounts only, not work or school, not SharePoint.

- **App registration:** since June 2024 a new app must belong to a directory, also for a
  personal account [1]. The owner therefore creates a directory first, then registers the app
  for "Personal Microsoft accounts only". **Check** that a directory can be created without a
  paid subscription or a card before anything is built; if not, this item needs a new decision.
- **Sign-in:** the same flow as Google: client ID and secret in Accounts, one Connect button.
  Permissions: read files, and stay signed in. A refresh token normally lasts 90 days and is
  replaced at every use [2], so a job that runs monthly keeps itself signed in. **Check** that
  this holds for personal accounts.
- **Job source:** a OneDrive folder link, either the owner's own or one shared with them.
  Short `1drv.ms` links are resolved through Microsoft's API, never by following a page.
  **Check** which read permission shared folders need.
- **Verification:** Microsoft guarantees only QuickXorHash for personal and business accounts
  [3]; reports from personal accounts after the 2023 change were mixed [4]. FileBridge needs a
  small QuickXorHash implementation, and uses size alone, saying so in the run, when a file
  has no hash.
- **Limits:** Microsoft slows down busy clients and says how long to wait; reuse the Drive
  client's waiting and retry code.
- OneNote notebooks are skipped, like Google documents. Shared folders added to the owner's
  own OneDrive are followed, with the loop check that Drive shortcuts use.
- Agents may bring a new OneDrive link on a job that runs without approval, as for Drive.

**Done when:** one job copies an own folder and one a shared folder, a second run copies
nothing, a disconnected account shows up in the Inbox, and the sign-in survives a month.

## Questions for the owner, when Phase 2 starts

1. UNC: which servers and shares, and is there a user account with read-only rights on them?
2. UNC: copy hidden and system files, or leave them out?
3. OneDrive: whose folders are these, your own or shared with you?

## Sources

1. [Entra breaking changes: apps must be registered in a directory](https://learn.microsoft.com/en-us/entra/identity-platform/reference-breaking-changes)
2. [Refresh tokens in the Microsoft identity platform](https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens)
3. [Graph: hashes resource type](https://learn.microsoft.com/en-us/graph/api/resources/hashes)
4. [Deprecation of sha1Hash on OneDrive Personal](https://devblogs.microsoft.com/microsoft365dev/deprecation-of-sha1hash-on-onedrive-personal/) and [rclone forum](https://forum.rclone.org/t/microsoft-is-switching-onedrive-personal-to-quickxorhash-from-sha1/36296)
5. SMB library candidates: [cloudsoda/go-smb2](https://pkg.go.dev/github.com/cloudsoda/go-smb2), a fork of hirochachacha/go-smb2
6. [Unassigned Devices: remote shares in containers](https://forums.unraid.net/topic/92462-unassigned-devices/)
