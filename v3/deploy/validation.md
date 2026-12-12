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
The real-host gates in README remain open. Publication of newer source checkpoints is
held pending direct owner approval; no cross-platform CI result exists for these local
changes yet.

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
