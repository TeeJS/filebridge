# Unraid Compose deployment

Being rewritten. FileBridge 3.0 on Unraid will be an ordinary Compose stack: published
images from `ghcr.io`, one compose file and one environment file pasted into Compose
Manager, app data under `/mnt/user/appdata`, destinations mapped from user shares. No
build on the server, no preparation script and no separate host folders to create by
hand.

The earlier instructions (local image build on the server, a host preparation script,
seven separate host folders and a custom seccomp profile) were withdrawn on
2026-12-12. Do not follow copies of them.
