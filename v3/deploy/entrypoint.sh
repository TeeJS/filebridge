#!/bin/sh
# Shared start script for the engine and worker images.
#
# Started as root (the normal case on Unraid): make sure the folders this container
# writes to exist and belong to PUID:PGID, then run the program as that user.
# Docker creates missing bind-mount folders as root, so without this the app could
# not write to a fresh appdata folder. Defaults are Unraid's nobody:users (99:100).
#
# Started as any other user (compose "user:"): run the program as is.
set -e

if [ "$(id -u)" != "0" ]; then
  exec "$@"
fi

PUID="${PUID:-99}"
PGID="${PGID:-100}"

own() {
  [ -n "$1" ] || return 0
  mkdir -p "$1"
  chown "$PUID:$PGID" "$1"
}

# Engine folders (unset in the worker).
own "${FILEBRIDGE_DATA_DIR:-}"
# Backups made with "state-backup --out /config/backups/<name>" go beside the state folder.
[ -z "${FILEBRIDGE_DATA_DIR:-}" ] || own "$(dirname "$FILEBRIDGE_DATA_DIR")/backups"
[ -z "${FILEBRIDGE_KEY_FILE:-}" ] || own "$(dirname "$FILEBRIDGE_KEY_FILE")"
[ -z "${FILEBRIDGE_ADMIN_TOKEN_FILE:-}" ] || own "$(dirname "$FILEBRIDGE_ADMIN_TOKEN_FILE")"
own "${FILEBRIDGE_WORKER_SPOOL:-}"
# Worker folders (unset in the engine).
own "${FILEBRIDGE_PROFILE_DIR:-}"
own "${FILEBRIDGE_STAGING_DIR:-}"
# Both: the folder holding the shared worker token.
[ -z "${FILEBRIDGE_WORKER_TOKEN_FILE:-}" ] || own "$(dirname "$FILEBRIDGE_WORKER_TOKEN_FILE")"

exec setpriv --reuid "$PUID" --regid "$PGID" --clear-groups "$@"
