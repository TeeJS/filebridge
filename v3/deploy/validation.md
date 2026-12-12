# Local deployment prerequisites, 2026-12-12

These are development checks on DELL, against application source at local checkpoint
765f19a and the deployment draft through db65362. No image was built and no container
or Docker host was changed. Real destinations and installed 2.0.1 state were unused.

| Check | Observed result |
| --- | --- |
| Linux engine compilation | Go 1.27.5, GOOS=linux, GOARCH=amd64, CGO_ENABLED=0, go build -trimpath: passed. The binary was not executed. |
| Worker build | npm run build (TypeScript compilation used by its image stage): passed. |
| Worker fixtures | 141/141 passed locally with sandboxed Chromium, including adoption, spool budget and item release. |
| Compose model | Official compose-go v2.18.0 parsed and schema-validated normal destination and init overrides with explicit dummy environment values, without a daemon. |
| Normal model | Two services, three networks; engine five bind mounts and one published port; worker three bind mounts and no published port. All bindings refuse host-path creation; both users 99:100 with readonly roots and ALL capabilities dropped. |
| Init model | Engine secret directory becomes writable and published ports are cleared; worker mounts and port isolation remain unchanged. |
| Build contexts | Official Moby patternmatcher v0.6.1 admitted the required source and excluded node_modules, profiles and local state. Engine filtering initially admitted a hypothetical ui/.env.local; .env, key and token files are now excluded. Recheck passed. No build context was sent anywhere. |

These checks do not prove image dependencies, Linux Chromium/VNC, seccomp, arbitrary
UID runtime behavior, disk-free reporting inside a bind mount, or Unraid publication.
The real-host gates in README remain open. These initial local checks preceded source
publication; current source and cross-platform runs are on `codex/filebridge3-feasibility`.
CI does not substitute for the actual Unraid/container gates.

Destination verification is also a release blocker: create_host_path:false detects a
missing path, while an unmounted share can leave a directory in its place. Runtime
held-handle checks detect root replacement after startup, but the current draft still
needed an explicitly enrolled destination identity for startup and automatic restart.
The subsequent local enrollment implementation passes crash/restart, stale authority,
publication, recovery and independent CLI fixtures, including empty mountpoint refusal.
Actual Docker/Unraid proof remains pending. No implicit marker creation or real-root
enrollment was performed.

Reference behavior was checked against [Docker bind mounts](https://docs.docker.com/engine/storage/bind-mounts/),
[Compose container attributes](https://docs.docker.com/reference/compose-file/container-spec/)
and [Playwright container sandbox guidance](https://playwright.dev/docs/docker).

## Lifecycle and one-shot overlays

Rechecked on DELL on 2026-12-12 after owner-controls code `9b39e36` and peer guide /
lifecycle merges `6274853` and `752a0d0`. The official compose-go 2.18.0 loader parsed
and schema-validated each model using explicit dummy paths and settings only. No
Docker CLI, daemon, image, container or real host directory was used.

| Model | Observed configuration |
| --- | --- |
| Normal + destination example | Engine defaults `serve`, 5 binds, 1 published port, read-only secrets, 60-second stop grace and the exact loopback health command with 5-second timeout. |
| Init | Defaults `init`, 4 binds, no ports/restart/probe; only the engine secret bind becomes writable. A mistaken `up` cannot default to `serve`. |
| Backup/verify | Defaults `state-verify` (explicit `run` commands supply required flags), 6 binds, no ports/restart/probe, `/backup` uses only the explicit backup path; original `/state` remains selected and secrets stay read-only. |
| Restore | Defaults `state-restore`, 6 binds, no ports/restart/probe; `/state` is replaced by the explicit separate restore target with no duplicate target bind, while `/backup` remains available and secrets stay read-only. |
| Hardening in all four | Two services / three networks; both users `99:100`, read-only root filesystems, no privilege or added capabilities, `ALL` dropped. Every bind has `create_host_path:false`. Worker remains exactly three allowed mounts and zero published ports. |
| Missing explicit offline paths | Omitting `FILEBRIDGE_BACKUP_DIR` or `FILEBRIDGE_RESTORE_STATE_DIR` fails interpolation before runtime. No default host location is chosen. |

The validator also checks the default command and exact mount targets, not just YAML
syntax. This proves configuration shape only: it does not prove that a host directory
exists/is empty, that two mounts alias the same tree, or that UID/ACL, stop timing,
directory flush, Chromium sandbox and filesystem behavior work. Gates 15–16 in the
deployment README require disposable-host rehearsal. Application backup/restore and
owner API/UI behavior retain their separately recorded Go/IAB fixture evidence.

The owner guide was checked against actual flag parsers and source error strings.
It distinguishes 30-minute owner/agent previews from seven-day internal scheduled
proposals, cancellation of the current stream, Drive exact-version replacement from
web conflict preservation, terminal review/tombstone states and unchanged normal job
authority after selected forgetting. Rollback requires a tested compatible image/state
pair; the same schema number alone is insufficient. Google's external Testing token
lifetime and Docker lifecycle semantics were rechecked against primary documentation
linked in the guide/README. Actual provider consent, container operation and recovery
against a real installation remain unperformed.

## Standalone Unraid package

On 2026-12-12 the official compose-go 2.18.0 loader/schema validated the standalone
Unraid model and its existing lifecycle overlays with explicit dummy paths/settings.
No Docker daemon, image, container, bind path or provider was used by that validation.

| Model | Engine binds / ports / total networks | Default command |
| --- | --- | --- |
| Standalone | 5 / 1 (loopback) / 3 | `serve` |
| Optional proxy network | 5 / 0 / 4 | `serve` |
| Init | 5 / 0 / 3 | `init` |
| Proxy + init | 5 / 0 / 4 | `init` |
| Backup | 6 / 0 / 3 | `state-verify` |
| Restore | 6 / 0 / 3 | `state-restore` |
| Proxy + restore | 6 / 0 / 4 | `state-restore` |

Every model retains the worker's three allowed binds, two private/outbound networks
and zero published ports. Both services default to `99:100`, read-only roots and
`ALL` capabilities dropped. Every bind refuses host-path creation. Both build contexts
resolve to the explicit source `v3` directory and the intended Dockerfile; local-image
pull policy is `never`. Init alone makes engine secrets writable. Restore selects
only the separate target; normal engine secrets and spool remain read-only. The proxy
overlay uses only the explicitly named existing external network and never attaches
the worker. Twelve missing required settings (including source/destination/seccomp,
proxy, backup and restore paths) fail before runtime. Personal host settings are
supplied separately from this generic source template.
