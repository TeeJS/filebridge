#!/bin/bash
# FileBridge 3.0: prepare a NEW installation tree on an Unraid host.
#
# HOST - Unraid terminal, as root. Run it from anywhere:
#
#   bash /path/to/checkout/v3/deploy/prepare-unraid.sh --check /path/to/settings.env
#   bash /path/to/checkout/v3/deploy/prepare-unraid.sh --apply /path/to/settings.env
#
# --check validates everything and writes nothing.
# --apply validates again, then creates, and only creates:
#   - the state, secrets/engine, secrets/worker, profiles and spool directories,
#     owned by FILEBRIDGE_UID:FILEBRIDGE_GID, mode 0700;
#   - the worker token (64 random hex characters), mode 0600, never printed;
#   - the reviewed Chromium seccomp profile, copied from the checkout;
#   - the pilot destination directory, owned by FILEBRIDGE_UID:FILEBRIDGE_GID, mode 0770;
#   - the project directory with docker-compose.yml (copied from the checkout) and
#     .env (copied from the settings file). The CLI and Compose Manager both use
#     these two files; there is no second copy.
#
# Missing parent directories (for example /mnt/cache/appdata/filebridge3) are
# created one at a time, root-owned 0755, and listed like everything else.
#
# It never builds, pulls, starts or stops anything, never reads or writes an
# existing FileBridge 2.0.1 installation, and never overwrites, removes or reuses
# anything. Each directory is created with a plain mkdir and each file with an
# exclusive create, so a name that appeared since the check makes it stop. Paths
# are checked for symbolic links before anything is written; the check cannot
# guard against someone replacing a parent directory while the script runs, so do
# not change these paths during the run. If it stops part way, it lists everything
# it had created, in order, and leaves it in place.
#
# The settings file is read as plain NAME=value lines. It is never executed.

set -Eeuo pipefail
umask 077

readonly DOCKER_VERSION_REQUIRED="29.8.2"
readonly COMPOSE_MIN_MINOR=24
readonly PROFILE_NAME="docker-29.8.2-chromium.json"
# SHA-256 of the reviewed profile as committed (LF line endings). Any other bytes are refused.
readonly PROFILE_SHA256="a56088be014410f3dd45eeb88431ff274d65c024b6dbcc86e499b9120cd10a7a"

created=()

refuse() {
	printf 'REFUSED: %s\n' "$*" >&2
	if ((${#created[@]})); then
		printf 'Created before stopping (left in place for review):\n' >&2
		printf '  %s\n' "${created[@]}" >&2
	else
		printf 'Nothing was created.\n' >&2
	fi
	exit 1
}

stopped() {
	local status=$?
	trap - ERR
	printf 'STOPPED: a command failed (exit %s).\n' "$status" >&2
	if ((${#created[@]})); then
		printf 'Created before stopping (left in place for review):\n' >&2
		printf '  %s\n' "${created[@]}" >&2
	else
		printf 'Nothing was created.\n' >&2
	fi
	exit 1
}
trap stopped ERR

usage() {
	printf 'Usage: bash prepare-unraid.sh --check|--apply /absolute/path/to/settings.env\n' >&2
	exit 2
}

# ---------------------------------------------------------------- arguments
(($# == 2)) || usage
mode=$1
settings=$2
[[ $mode == --check || $mode == --apply ]] || usage
((EUID == 0)) || refuse "run this as root in the Unraid terminal"
[[ $settings == /* ]] || refuse "give the settings file as an absolute path"
[[ -f $settings && ! -L $settings ]] || refuse "the settings file must be an existing regular file: $settings"
for tool in realpath stat mountpoint sha256sum cut od tr head wc cmp cat mkdir chown chmod docker; do
	command -v "$tool" >/dev/null || refuse "the host command '$tool' is missing"
done

# ---------------------------------------------------------------- settings
readonly KNOWN=" FILEBRIDGE_UID FILEBRIDGE_GID FILEBRIDGE_SOURCE_DIR FILEBRIDGE_PROJECT_DIR FILEBRIDGE_STATE_DIR FILEBRIDGE_SECRETS_DIR FILEBRIDGE_PROFILE_DIR FILEBRIDGE_SPOOL_DIR FILEBRIDGE_CHROMIUM_SECCOMP FILEBRIDGE_DESTINATION_DIR "
declare -A cfg=()
single_quoted="^'(.*)'$"
double_quoted='^"(.*)"$'
assignment='^([A-Za-z_][A-Za-z0-9_]*)=(.*)$'
skip='^[[:space:]]*(#.*)?$'
number=0
while IFS= read -r line || [[ -n $line ]]; do
	number=$((number + 1))
	line=${line%$'\r'}
	[[ $line =~ $skip ]] && continue
	[[ $line =~ $assignment ]] || refuse "settings line $number is not NAME=value"
	key=${BASH_REMATCH[1]}
	value=${BASH_REMATCH[2]}
	[[ $KNOWN == *" $key "* ]] || continue
	if [[ $value =~ $single_quoted || $value =~ $double_quoted ]]; then
		value=${BASH_REMATCH[1]}
	fi
	[[ -z ${cfg[$key]+set} ]] || refuse "$key is set twice in the settings file"
	cfg[$key]=$value
done <"$settings"

for key in $KNOWN; do
	[[ -n ${cfg[$key]:-} ]] || refuse "$key is missing or empty in the settings file"
done

uid=${cfg[FILEBRIDGE_UID]}
gid=${cfg[FILEBRIDGE_GID]}
source_dir=${cfg[FILEBRIDGE_SOURCE_DIR]}
project_dir=${cfg[FILEBRIDGE_PROJECT_DIR]}
state_dir=${cfg[FILEBRIDGE_STATE_DIR]}
secrets_dir=${cfg[FILEBRIDGE_SECRETS_DIR]}
profile_dir=${cfg[FILEBRIDGE_PROFILE_DIR]}
spool_dir=${cfg[FILEBRIDGE_SPOOL_DIR]}
seccomp_file=${cfg[FILEBRIDGE_CHROMIUM_SECCOMP]}
destination_dir=${cfg[FILEBRIDGE_DESTINATION_DIR]}

[[ $uid =~ ^[0-9]+$ && $gid =~ ^[0-9]+$ ]] || refuse "FILEBRIDGE_UID and FILEBRIDGE_GID must be numbers"
((uid != 0 && gid != 0)) || refuse "the containers never run as root; use 99 and 100 on Unraid"

# ---------------------------------------------------------------- path checks
plain_path() { # NAME PATH
	local name=$1 path=$2
	[[ $path == /* ]] || refuse "$name must be an absolute path"
	[[ $path =~ ^[A-Za-z0-9._/-]+$ ]] || refuse "$name may contain only letters, digits, '.', '_', '-' and '/'"
	case $path in
	*/ | *//* | */./* | */../* | */. | */..) refuse "$name must have no trailing '/', no '//', '.' or '..'" ;;
	esac
	[[ $(realpath -m -- "$path") == "$path" ]] || refuse "$name passes through a symbolic link; give the real path"
}

# Direct pool or disk paths only. /mnt/user goes through Unraid's user-share layer,
# whose file identities and placement (mover) can change under a running engine.
local_pool() { # NAME PATH
	local name=$1 path=$2 rest pool kind
	case $path in
	/mnt/user | /mnt/user/* | /mnt/user0 | /mnt/user0/* | /mnt/remotes | /mnt/remotes/* | /mnt/rootshare | /mnt/rootshare/*)
		refuse "$name must be on a direct pool or disk path such as /mnt/cache/..., not $path"
		;;
	esac
	[[ $path == /mnt/*/* ]] || refuse "$name must be below a pool or disk, /mnt/<pool>/..."
	rest=${path#/mnt/}
	pool=/mnt/${rest%%/*}
	mountpoint -q -- "$pool" || refuse "$pool is not a mounted pool or disk"
	kind=$(stat -f -c %T -- "$pool")
	case $kind in
	xfs | btrfs | zfs | ext2/ext3) ;;
	*) refuse "$pool has file system '$kind'; use a local xfs, btrfs, zfs or ext4 pool" ;;
	esac
}

fresh() { # NAME PATH
	[[ ! -e $2 && ! -L $2 ]] || refuse "$1 already exists: $2. Choose a new path; existing files are never reused or changed"
}

legacy_name() { # NAME PATH
	local base=${2##*/}
	case ${base,,} in
	filebridge | filebridge-dev | file-bridge) refuse "$1 is named like a FileBridge 2.0.1 data directory; choose another name" ;;
	esac
}

inside() { # PARENT CHILD
	[[ $2 == "$1" || $2 == "$1"/* ]]
}

declare -A new_dirs=(
	[FILEBRIDGE_PROJECT_DIR]=$project_dir
	[FILEBRIDGE_STATE_DIR]=$state_dir
	[FILEBRIDGE_SECRETS_DIR]=$secrets_dir
	[FILEBRIDGE_PROFILE_DIR]=$profile_dir
	[FILEBRIDGE_SPOOL_DIR]=$spool_dir
	[FILEBRIDGE_DESTINATION_DIR]=$destination_dir
)

plain_path FILEBRIDGE_SOURCE_DIR "$source_dir"
plain_path FILEBRIDGE_CHROMIUM_SECCOMP "$seccomp_file"
for name in "${!new_dirs[@]}"; do
	path=${new_dirs[$name]}
	plain_path "$name" "$path"
	local_pool "$name" "$path"
	fresh "$name" "$path"
	legacy_name "$name" "$path"
done
local_pool FILEBRIDGE_CHROMIUM_SECCOMP "$seccomp_file"
fresh FILEBRIDGE_CHROMIUM_SECCOMP "$seccomp_file"

# No directory may contain another, the checkout or the profile file.
for a in "${!new_dirs[@]}"; do
	for b in "${!new_dirs[@]}"; do
		[[ $a == "$b" ]] && continue
		! inside "${new_dirs[$a]}" "${new_dirs[$b]}" || refuse "$b must not be inside $a"
	done
	! inside "${new_dirs[$a]}" "$source_dir" || refuse "the checkout must not be inside $a"
	! inside "$source_dir" "${new_dirs[$a]}" || refuse "$a must not be inside the checkout"
	! inside "${new_dirs[$a]}" "$seccomp_file" || refuse "FILEBRIDGE_CHROMIUM_SECCOMP must not be inside $a"
done
! inside "$source_dir" "$seccomp_file" || refuse "FILEBRIDGE_CHROMIUM_SECCOMP must not be inside the checkout"

# ---------------------------------------------------------------- checkout
[[ -d $source_dir && ! -L $source_dir && ${source_dir##*/} == v3 ]] ||
	refuse "FILEBRIDGE_SOURCE_DIR must be the existing checkout's v3 directory"
profile_source=$source_dir/deploy/seccomp/$PROFILE_NAME
compose_source=$source_dir/deploy/compose.unraid.yaml
for file in deploy/engine.Dockerfile deploy/worker.Dockerfile deploy/compose.unraid.yaml deploy/compose.init.yaml "deploy/seccomp/$PROFILE_NAME"; do
	[[ -f $source_dir/$file && ! -L $source_dir/$file ]] || refuse "the checkout has no regular file $file"
done
profile_sha=$(sha256sum -- "$profile_source" | cut -d' ' -f1)
[[ $profile_sha == "$PROFILE_SHA256" ]] ||
	refuse "the checkout's seccomp profile is not the reviewed one (SHA-256 $profile_sha, expected $PROFILE_SHA256); check that the checkout was not changed and has LF line endings"

# ---------------------------------------------------------------- docker
# Command substitutions here never fail on their own, so a failure is reported once.
docker_version=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)
[[ -n $docker_version ]] || refuse "Docker is not running"
[[ $docker_version == "$DOCKER_VERSION_REQUIRED" ]] ||
	refuse "the seccomp profile in this checkout is for Docker $DOCKER_VERSION_REQUIRED; this server runs Docker $docker_version. A matching profile is needed first"
compose_version=$(docker compose version --short 2>/dev/null || true)
[[ -n $compose_version ]] ||
	refuse "Docker Compose v2 is not available (the Compose Manager plugin installs it)"
compose_version=${compose_version#v}
IFS=. read -r compose_major compose_minor _ <<<"$compose_version"
[[ $compose_major =~ ^[0-9]+$ && $compose_minor =~ ^[0-9]+$ ]] ||
	refuse "could not read the Docker Compose version '$compose_version'"
((compose_major > 2 || (compose_major == 2 && compose_minor >= COMPOSE_MIN_MINOR))) ||
	refuse "Docker Compose $compose_version is too old; 2.$COMPOSE_MIN_MINOR or later is needed"

# The stack must resolve with exactly these settings before anything is created.
# Only reads files; Compose's own messages are shown if it refuses.
docker compose --project-name filebridge3 --project-directory "$source_dir/deploy" \
	--env-file "$settings" -f "$compose_source" config --quiet ||
	refuse "docker compose does not accept the stack with these settings (its message is above)"

# ---------------------------------------------------------------- plan
printf 'Docker %s, Docker Compose %s. Settings: %s\n' "$docker_version" "$compose_version" "$settings"
printf 'Owner for container directories: %s:%s\n' "$uid" "$gid"
printf 'Will create:\n'
printf '  %-44s 0700 %s:%s\n' "$state_dir" "$uid" "$gid"
printf '  %-44s 0700 %s:%s\n' "$secrets_dir" "$uid" "$gid"
printf '  %-44s 0700 %s:%s\n' "$secrets_dir/engine" "$uid" "$gid"
printf '  %-44s 0700 %s:%s\n' "$secrets_dir/worker" "$uid" "$gid"
printf '  %-44s 0600 %s:%s (random, not shown)\n' "$secrets_dir/worker/worker.token" "$uid" "$gid"
printf '  %-44s 0700 %s:%s\n' "$profile_dir" "$uid" "$gid"
printf '  %-44s 0700 %s:%s\n' "$spool_dir" "$uid" "$gid"
printf '  %-44s 0770 %s:%s\n' "$destination_dir" "$uid" "$gid"
printf '  %-44s 0644 root:root (copy of %s)\n' "$seccomp_file" "$PROFILE_NAME"
printf '  %-44s 0755 root:root\n' "$project_dir"
printf '  %-44s 0644 root:root (copy of compose.unraid.yaml)\n' "$project_dir/docker-compose.yml"
printf '  %-44s 0644 root:root (copy of the settings file)\n' "$project_dir/.env"

if [[ $mode == --check ]]; then
	printf 'Check passed. Nothing was created.\n'
	exit 0
fi

# ---------------------------------------------------------------- apply
# Creates each missing ancestor of PATH separately (root 0755) and records each one.
make_parents() { # PATH
	local parent=${1%/*} current="" component
	local -a parts
	IFS=/ read -r -a parts <<<"${parent#/}"
	for component in "${parts[@]}"; do
		current+=/$component
		if [[ ! -e $current && ! -L $current ]]; then
			mkdir -m 0755 -- "$current"
			created+=("$current (parent, root 0755)")
		elif [[ -L $current || ! -d $current ]]; then
			refuse "$current is no longer a plain directory"
		fi
	done
}

# Plain mkdir: fails if anything appeared at that name since the check.
new_dir() { # PATH MODE OWNER
	local path=$1 mode=$2 owner=$3
	make_parents "$path"
	mkdir -m "$mode" -- "$path"
	created+=("$path")
	chown -- "$owner" "$path"
	chmod -- "$mode" "$path"
}

# Reserves PATH with an exclusive create (noclobber = O_EXCL), records it, and
# leaves it open on descriptor $fd. Content is written through that descriptor,
# so a failure while writing still lists the file.
fd=
open_new() { # PATH
	make_parents "$1"
	set -C
	exec {fd}>"$1" || refuse "could not create $1 as a new file"
	set +C
	created+=("$1 (until verified below, possibly incomplete)")
}

close_new() { # PATH OWNER MODE
	exec {fd}>&-
	chown -- "$2" "$1"
	chmod -- "$3" "$1"
	created[${#created[@]}-1]=$1
}

new_copy() { # SOURCE TARGET MODE
	open_new "$2"
	cat -- "$1" >&"$fd"
	close_new "$2" root:root "$3"
	cmp -s -- "$1" "$2" || refuse "the copy at $2 does not match $1"
	return 0
}

owner=$uid:$gid
new_dir "$state_dir" 0700 "$owner"
new_dir "$secrets_dir" 0700 "$owner"
new_dir "$secrets_dir/engine" 0700 "$owner"
new_dir "$secrets_dir/worker" 0700 "$owner"

token=$secrets_dir/worker/worker.token
open_new "$token"
{ head -c 32 /dev/urandom | od -An -v -tx1 | tr -d ' \n' && printf '\n'; } >&"$fd"
close_new "$token" "$owner" 0600
[[ $(wc -c <"$token") -eq 65 ]] || refuse "the worker token at $token was not written completely"

new_dir "$profile_dir" 0700 "$owner"
new_dir "$spool_dir" 0700 "$owner"
new_dir "$destination_dir" 0770 "$owner"
new_copy "$profile_source" "$seccomp_file" 0644
new_dir "$project_dir" 0755 root:root
new_copy "$compose_source" "$project_dir/docker-compose.yml" 0644
new_copy "$settings" "$project_dir/.env" 0644

copied_sha=$(sha256sum -- "$seccomp_file" | cut -d' ' -f1)
[[ $copied_sha == "$PROFILE_SHA256" ]] || refuse "the copied seccomp profile does not have the reviewed SHA-256"
trap - ERR
printf 'Done. Created, in order:\n'
printf '  %s\n' "${created[@]}"
printf 'Seccomp profile SHA-256: %s (the reviewed one)\n' "$copied_sha"
printf 'Nothing was built or started. Next: "Build, initialize and enroll" in unraid.md.\n'
printf 'Exclude %s, %s and %s from any appdata backup job.\n' "$secrets_dir" "$profile_dir" "$spool_dir"
