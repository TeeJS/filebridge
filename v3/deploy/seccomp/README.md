# Chromium profile for Docker 29.8.2

`docker-29.8.2-default.json` is the stock Docker profile vendored in Moby release
`docker-v29.8.2`, immutable commit `8af9fe3a36bab3e039862a2ab1cef1880c9b4d03`:
[upstream JSON](https://github.com/moby/moby/blob/8af9fe3a36bab3e039862a2ab1cef1880c9b4d03/vendor/github.com/moby/profiles/seccomp/default.json).
Its SHA256 is `536529b665dd0972c37bfb569f5d4ac8a53592e7b00752bc39ff063ca9864c74`.
The upstream Apache 2.0 license and notice are retained beside it.

`docker-29.8.2-chromium.json` preserves every baseline field/rule and appends exactly
one unconditional allow rule for `clone`, `setns` and `unshare`, following the
[Playwright container guidance](https://playwright.dev/docs/docker#crawling-and-scraping).
The default action remains `SCMP_ACT_ERRNO`; `clone3` retains its original rules,
including ENOSYS without `CAP_SYS_ADMIN`. No capabilities or host policy are added.
Its SHA256 (LF text) is `a56088be014410f3dd45eeb88431ff274d65c024b6dbcc86e499b9120cd10a7a`.

From the source checkout on the development machine, `node v3/tools/check-seccomp.mjs`
verifies the exact upstream hash and the complete semantic difference. It normalizes
checkout line endings. That check passes on DELL; it does not launch Chromium or prove
that a host kernel allows the required namespaces.

Use this profile only with the reviewed Docker 29.8.2 baseline. If Docker changes,
derive/review the new baseline and repeat the actual host sandbox proof before use.
Do not add `clone3`, an unconfined policy, `SYS_ADMIN`, root or `--no-sandbox` as a
startup workaround. The engine profile is unchanged; only the worker uses this file.
