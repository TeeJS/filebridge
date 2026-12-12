#!/bin/bash
# Fixture test for v3/deploy/prepare-unraid.sh.
#
# Linux CI only, as root (sudo), on a throwaway runner. Never run it on an Unraid
# host or on any machine with data under /mnt.
#
# Only three things are replaced, through PATH:
#   docker      answers 'version', 'compose version' and 'compose ... config --quiet'
#               and logs every call; any other call (build, up, run, pull, start...)
#               fails and is reported.
#   mountpoint  says "mounted" only for the test pool created here.
#   chown       real chown, except that one test makes it fail for one file name.
# Everything else is real: directories, modes, owners, the token, the profile hash,
# exclusive creates and refusals. Each test gets its own pool,
# /mnt/filebridge3-prep-test.XXXXXX, removed at the end.
#
#   sudo bash v3/deploy/test/prepare-unraid-test.sh

set -Eeuo pipefail

((EUID == 0)) || { printf 'Run as root (CI: sudo).\n' >&2; exit 2; }
[[ $(uname -s) == Linux ]] || { printf 'Linux only.\n' >&2; exit 2; }
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_OS:-} == Linux ]] || {
	printf 'Ephemeral GitHub Linux runner only; never run this fixture on an Unraid host.\n' >&2
	exit 2
}

here=$(cd -- "$(dirname -- "$0")" && pwd)
deploy=$(cd -- "$here/.." && pwd)
v3=$(cd -- "$deploy/.." && pwd)
script=$deploy/prepare-unraid.sh
profile=$deploy/seccomp/docker-29.8.2-chromium.json
[[ -f $script && -f $profile ]] || { printf 'Run from a checkout with deploy/prepare-unraid.sh and the profile.\n' >&2; exit 2; }

case $(stat -f -c %T /mnt) in
xfs | btrfs | zfs | ext2/ext3) ;;
*) printf '/mnt is not xfs, btrfs, zfs or ext4 on this runner; the test needs one.\n' >&2; exit 2 ;;
esac

work=$(mktemp -d /tmp/filebridge3-prep-work.XXXXXX)
pools=()
cleanup() {
	local p
	for p in "${pools[@]}"; do
		if [[ $p == /mnt/filebridge3-prep-test.?????? && -d $p && ! -L $p && $(realpath -- "$p") == "$p" ]]; then
			rm -rf -- "$p"
		else
			printf 'Refusing cleanup of unexpected fixture path: %s\n' "$p" >&2
		fi
	done
	if [[ $work == /tmp/filebridge3-prep-work.?????? && -d $work && ! -L $work && $(realpath -- "$work") == "$work" ]]; then
		rm -rf -- "$work"
	else
		printf 'Refusing cleanup of unexpected fixture work directory: %s\n' "$work" >&2
	fi
}
trap cleanup EXIT

# ---------------------------------------------------------------- mocks
real_chown=$(command -v chown)
mkdir "$work/bin"

cat >"$work/bin/docker" <<'MOCK'
#!/bin/bash
printf '%s\n' "$*" >>"$MOCK_DOCKER_LOG"
case $* in
'version --format {{.Server.Version}}') printf '%s\n' "${MOCK_DOCKER_VERSION:-29.8.2}" ;;
'compose version --short') printf '%s\n' "${MOCK_COMPOSE_VERSION:-5.1.2}" ;;
compose\ *\ config\ --quiet) exit "${MOCK_CONFIG_STATUS:-0}" ;;
*) printf 'mock docker: unexpected call: %s\n' "$*" >&2; exit 97 ;;
esac
MOCK

cat >"$work/bin/mountpoint" <<'MOCK'
#!/bin/bash
for last; do :; done
[[ -n ${MOCK_POOL:-} && $last == "$MOCK_POOL" ]]
MOCK

{
	printf '#!/bin/bash\n'
	printf 'for last; do :; done\n'
	printf 'if [[ -n ${MOCK_CHOWN_FAIL:-} && $last == *"$MOCK_CHOWN_FAIL" ]]; then\n'
	printf '\tprintf "mock chown: failing for %%s\\n" "$last" >&2\n\texit 1\nfi\n'
	printf 'exec %q "$@"\n' "$real_chown"
} >"$work/bin/chown"
chmod 0755 "$work/bin/docker" "$work/bin/mountpoint" "$work/bin/chown"

# ---------------------------------------------------------------- helpers
pool=
new_pool() {
	pool=$(mktemp -d /mnt/filebridge3-prep-test.XXXXXX)
	pools+=("$pool")
	chmod 0755 "$pool"
	: >"$work/docker.log"
}

# write_settings FILE [KEY=VALUE ...]; KEY= removes the key.
write_settings() {
	local file=$1 kv key
	shift
	local -A s=(
		[FILEBRIDGE_UID]=99
		[FILEBRIDGE_GID]=100
		[FILEBRIDGE_SOURCE_DIR]=$v3
		[FILEBRIDGE_PROJECT_DIR]=$pool/appdata/filebridge3/compose
		[FILEBRIDGE_STATE_DIR]=$pool/appdata/filebridge3/state
		[FILEBRIDGE_SECRETS_DIR]=$pool/appdata/filebridge3/secrets
		[FILEBRIDGE_PROFILE_DIR]=$pool/appdata/filebridge3/profiles
		[FILEBRIDGE_SPOOL_DIR]=$pool/appdata/filebridge3/spool
		[FILEBRIDGE_CHROMIUM_SECCOMP]=$pool/appdata/filebridge3/chromium-seccomp.json
		[FILEBRIDGE_DESTINATION_DIR]=$pool/filebridge3-pilot
		[FILEBRIDGE_PUBLIC_URL]=https://filebridge.example.test
		[FILEBRIDGE_ROOTS_JSON]="'[{\"id\":\"pilot\",\"label\":\"Pilot\",\"path\":\"/destinations/pilot\"}]'"
	)
	for kv; do
		key=${kv%%=*}
		if [[ $kv == *= ]]; then unset "s[$key]"; else s[$key]=${kv#*=}; fi
	done
	: >"$file"
	for key in "${!s[@]}"; do printf '%s=%s\n' "$key" "${s[$key]}" >>"$file"; done
}

out=
status=
mock_env=()
run_prepare() { # ARGS...
	set +e
	out=$(env PATH="$work/bin:$PATH" MOCK_POOL="$pool" MOCK_DOCKER_LOG="$work/docker.log" \
		"${mock_env[@]}" bash "$script" "$@" 2>&1)
	status=$?
	set -e
}

snapshot() { # DIR
	(cd -- "$1" && find . -printf '%p %y %m %U:%G %s %l\n' | LC_ALL=C sort &&
		find . -type f -exec sha256sum {} + | LC_ALL=C sort)
}

failures=0
current=
check() { # DESCRIPTION COMMAND...
	if "${@:2}"; then
		printf 'ok    %s: %s\n' "$current" "$1"
	else
		printf 'FAIL  %s: %s\n' "$current" "$1"
		printf '%s\n' "$out" | sed 's/^/      | /'
		failures=$((failures + 1))
	fi
}

has() { grep -qF -- "$1" <<<"$out"; }
has_line() { grep -qx -- "$1" <<<"$out"; }
same() { [[ $1 == "$2" ]]; }
mode_owner() { [[ $(stat -c '%a %u:%g' -- "$1") == "$2" ]]; }
only_read_calls() {
	! grep -v -E '^(version --format \{\{\.Server\.Version\}\}|compose version --short|compose .* config --quiet)$' "$work/docker.log"
}

# Refused before any write: exit 1, a REFUSED line, "Nothing was created",
# the pool exactly as before, and no docker call beyond the read-only ones.
refused_before_writes() { # BEFORE-SNAPSHOT
	check "exit status 1" same "$status" 1
	check "REFUSED message" grep -q '^REFUSED: ' <<<"$out"
	check "reports nothing created" has_line 'Nothing was created.'
	check "pool unchanged" same "$(snapshot "$pool")" "$1"
	check "only read-only docker calls" only_read_calls
}

# ---------------------------------------------------------------- tests
settings=$work/settings.env

current="check writes nothing"
new_pool
write_settings "$settings"
before=$(snapshot "$pool")
run_prepare --check "$settings"
check "exit status 0" same "$status" 0
check "says Check passed" has_line 'Check passed. Nothing was created.'
check "pool unchanged" same "$(snapshot "$pool")" "$before"
check "compose config was consulted" grep -q ' config --quiet$' "$work/docker.log"
check "only read-only docker calls" only_read_calls

current="apply creates exactly the plan"
run_prepare --apply "$settings"
base=$pool/appdata/filebridge3
token=$base/secrets/worker/worker.token
check "exit status 0" same "$status" 0
check "says Done" has 'Done. Created, in order:'
for d in state secrets secrets/engine secrets/worker profiles spool; do
	check "$d is 0700 99:100" mode_owner "$base/$d" "700 99:100"
done
check "pilot destination is 0770 99:100" mode_owner "$pool/filebridge3-pilot" "770 99:100"
check "parent appdata is 0755 root" mode_owner "$pool/appdata" "755 0:0"
check "parent filebridge3 is 0755 root" mode_owner "$base" "755 0:0"
check "parents are listed" has "$pool/appdata (parent, root 0755)"
check "token is 0600 99:100" mode_owner "$token" "600 99:100"
check "token is 64 hex plus newline" grep -qxE '[0-9a-f]{64}' "$token"
check "token is 65 bytes" same "$(wc -c <"$token")" 65
check "token is not printed" bash -c '! grep -qF -- "$1" <<<"$2"' _ "$(head -c 64 "$token")" "$out"
check "token not marked incomplete" bash -c '! grep -qF "possibly incomplete" <<<"$1"' _ "$out"
check "profile is 0644 root" mode_owner "$base/chromium-seccomp.json" "644 0:0"
check "profile matches the checkout" cmp -s "$profile" "$base/chromium-seccomp.json"
check "project dir is 0755 root" mode_owner "$base/compose" "755 0:0"
check "docker-compose.yml is the unraid file" cmp -s "$deploy/compose.unraid.yaml" "$base/compose/docker-compose.yml"
check ".env is the settings file" cmp -s "$settings" "$base/compose/.env"
check ".env is 0644 root" mode_owner "$base/compose/.env" "644 0:0"
check "nothing else in the pool" same "$(cd "$pool" && find . | LC_ALL=C sort | tr '\n' ' ')" \
	". ./appdata ./appdata/filebridge3 ./appdata/filebridge3/chromium-seccomp.json ./appdata/filebridge3/compose ./appdata/filebridge3/compose/.env ./appdata/filebridge3/compose/docker-compose.yml ./appdata/filebridge3/profiles ./appdata/filebridge3/secrets ./appdata/filebridge3/secrets/engine ./appdata/filebridge3/secrets/worker ./appdata/filebridge3/secrets/worker/worker.token ./appdata/filebridge3/spool ./appdata/filebridge3/state ./filebridge3-pilot "
check "only read-only docker calls" only_read_calls

current="second apply changes nothing"
before=$(snapshot "$pool")
: >"$work/docker.log"
run_prepare --apply "$settings"
refused_before_writes "$before"
check "names the existing path" has 'already exists'

current="second check also refuses"
run_prepare --check "$settings"
refused_before_writes "$before"

refusal() { # NAME EXPECTED-TEXT [KEY=VALUE ...]
	current=$1
	local expected=$2
	shift 2
	new_pool
	local value
	local -a scoped=()
	for value; do scoped+=("${value//@POOL@/$pool}"); done
	write_settings "$settings" "${scoped[@]}"
	local snap
	snap=$(snapshot "$pool")
	run_prepare --apply "$settings"
	refused_before_writes "$snap"
	check "says: $expected" has "$expected"
}

mock_env=(MOCK_DOCKER_VERSION=29.8.1)
refusal "wrong Docker version" "this server runs Docker 29.8.1"
mock_env=(MOCK_COMPOSE_VERSION=v2.23.0)
refusal "old Compose" "too old"
mock_env=(MOCK_CONFIG_STATUS=1)
refusal "compose config rejects" "docker compose does not accept"
mock_env=()

refusal "spool inside state" "must not be inside" \
	'FILEBRIDGE_SPOOL_DIR=@POOL@/appdata/filebridge3/state/spool'
refusal "checkout outside any pool path" "must be below a pool or disk" \
	"FILEBRIDGE_DESTINATION_DIR=$v3/pilot-test"
refusal "user share path" "direct pool or disk path" \
	"FILEBRIDGE_STATE_DIR=/mnt/user/appdata/filebridge3-test/state"
refusal "legacy 2.0.1 name" "named like a FileBridge 2.0.1" \
	'FILEBRIDGE_STATE_DIR=@POOL@/appdata/FileBridge'
refusal "relative path" "must be an absolute path" \
	"FILEBRIDGE_PROFILE_DIR=appdata/profiles"
refusal "dot-dot in path" "no trailing" \
	'FILEBRIDGE_PROFILE_DIR=@POOL@/appdata/../profiles'
refusal "missing key" "FILEBRIDGE_SPOOL_DIR is missing" "FILEBRIDGE_SPOOL_DIR="
refusal "root uid" "never run as root" "FILEBRIDGE_UID=0"
refusal "pool not mounted" "is not a mounted pool" \
	"FILEBRIDGE_SECRETS_DIR=/mnt/filebridge3-prep-unmounted/secrets"

current="duplicate key"
new_pool
write_settings "$settings"
printf 'FILEBRIDGE_STATE_DIR=%s/elsewhere\n' "$pool" >>"$settings"
before=$(snapshot "$pool")
run_prepare --apply "$settings"
refused_before_writes "$before"
check "says set twice" has "is set twice"

current="symbolic link in a path"
new_pool
mkdir "$pool/real"
ln -s "$pool/real" "$pool/link"
write_settings "$settings" "FILEBRIDGE_STATE_DIR=$pool/link/state"
before=$(snapshot "$pool")
run_prepare --apply "$settings"
refused_before_writes "$before"
check "says symbolic link" has "symbolic link"

current="existing destination"
new_pool
mkdir "$pool/filebridge3-pilot"
printf 'keep me\n' >"$pool/filebridge3-pilot/file.txt"
write_settings "$settings"
before=$(snapshot "$pool")
run_prepare --apply "$settings"
refused_before_writes "$before"
check "says already exists" has "already exists"

current="profile hash mismatch"
new_pool
fake=$work/fake-source/v3
mkdir -p "$fake/deploy/seccomp"
cp "$deploy/engine.Dockerfile" "$deploy/worker.Dockerfile" "$deploy/compose.unraid.yaml" "$deploy/compose.init.yaml" "$fake/deploy/"
{ cat "$profile"; printf ' '; } >"$fake/deploy/seccomp/docker-29.8.2-chromium.json"
write_settings "$settings" "FILEBRIDGE_SOURCE_DIR=$fake"
before=$(snapshot "$pool")
run_prepare --apply "$settings"
refused_before_writes "$before"
check "says not the reviewed one" has "is not the reviewed one"

current="destination inside the checkout"
new_pool
pool_source=$pool/source/v3
mkdir -p "$pool_source/deploy/seccomp"
cp "$deploy/engine.Dockerfile" "$deploy/worker.Dockerfile" "$deploy/compose.unraid.yaml" "$deploy/compose.init.yaml" "$pool_source/deploy/"
cp "$profile" "$pool_source/deploy/seccomp/"
write_settings "$settings" "FILEBRIDGE_SOURCE_DIR=$pool_source" "FILEBRIDGE_DESTINATION_DIR=$pool_source/pilot"
before=$(snapshot "$pool")
run_prepare --apply "$settings"
refused_before_writes "$before"
check "says inside the checkout" has "must not be inside the checkout"

current="relative settings path"
new_pool
before=$(snapshot "$pool")
run_prepare --check settings.env
refused_before_writes "$before"

current="failure part way is listed honestly"
new_pool
write_settings "$settings"
mock_env=(MOCK_CHOWN_FAIL=worker.token)
run_prepare --apply "$settings"
mock_env=()
check "exit status 1" same "$status" 1
check "STOPPED message" grep -q '^STOPPED: ' <<<"$out"
check "lists the state directory" has "$pool/appdata/filebridge3/state"
check "lists the token as possibly incomplete" has "worker.token (until verified below, possibly incomplete)"
check "does not claim nothing was created" bash -c '! grep -qx "Nothing was created." <<<"$1"' _ "$out"
check "stopped before the profile copy" bash -c '[[ ! -e $1 ]]' _ "$pool/appdata/filebridge3/chromium-seccomp.json"
check "only read-only docker calls" only_read_calls

# ---------------------------------------------------------------- result
if ((failures)); then
	printf '\n%d check(s) failed.\n' "$failures"
	exit 1
fi
printf '\nAll checks passed.\n'
