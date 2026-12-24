#!/usr/bin/env bash
# The test key exists only in this private, disposable build directory.
# No production release, scheduler, account or machine is used.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
work="$(mktemp -d)"
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$work"' EXIT
[ "$(id -u)" != 0 ] || { echo "Run the fixture as a regular account." >&2; exit 1; }
sed -n '/^-----BEGIN PUBLIC KEY-----/,/^-----END PUBLIC KEY-----/p' install.sh | cmp - internal/update/release.pub
mkdir "$work/bin" "$work/go"
cp -R cmd internal scripts go.mod go.sum "$work/go"
openssl genpkey -algorithm ED25519 -out "$work/test.key"
openssl pkey -in "$work/test.key" -pubout -out "$work/go/internal/update/release.pub"
sed -e "/^-----BEGIN PUBLIC KEY-----/r $work/go/internal/update/release.pub" \
    -e '/^-----BEGIN PUBLIC KEY-----/,/^-----END PUBLIC KEY-----/d' install.sh > "$work/install.sh"
bash "$work/go/scripts/build.sh" 1.14.0 "$work/release"
openssl pkeyutl -sign -inkey "$work/test.key" -rawin -in "$work/release/waakr-machine.manifest" -out "$work/release/waakr-machine.manifest.sig"
rm "$work/test.key"

# As root, in a container of its own beside the tests below.
system=""
if [ -n "${WAAKR_TEST_SYSTEM_IMAGE:-}" ]; then
    docker run --rm --network none --pull=never --entrypoint /bin/bash \
        --mount "type=bind,source=$work/release,target=/fixture,readonly" \
        --mount "type=bind,source=$work/install.sh,target=/install.sh,readonly" \
        --mount "type=bind,source=$PWD/tests/system.sh,target=/test-system.sh,readonly" \
        "$WAAKR_TEST_SYSTEM_IMAGE" /test-system.sh > "$work/system" 2>&1 &
    system=$!
fi

# Expose only the installer dependencies, excluding real schedulers.
for tool in bash env id date uname cp mkdir rm chmod cat grep printf cmp timeout flock mktemp awk sha256sum openssl sleep pgrep install mv sed head; do
    ln -s "$(type -P "$tool")" "$work/bin/$tool"
done
cat > "$work/bin/crontab" <<'STUB'
#!/usr/bin/env bash
set -eu
if [ "$1" = -l ]; then cat "$HOME/cron"; else cat > "$HOME/cron"; fi
STUB
cat > "$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
while [ "$#" -gt 3 ]; do shift; done
[ "$2" = -o ]
cp "$FIXTURE/release/${1##*/}" "$3"
STUB
cat > "$work/bin/loginctl" <<'STUB'
#!/usr/bin/env bash
echo "${LINGER:-no}"
STUB
cat > "$work/bin/systemctl" <<'STUB'
#!/usr/bin/env bash
# FAULT plays a service manager that refuses, or changes the state and still
# reports a failure.
set -eu
[ "$1" = --user ]
case "$2" in
    show-environment|daemon-reload) exit 0 ;;
    enable|restart)
        [ "$FAULT" != refuse ] || exit 1
        echo 1 > "$HOME/running"
        [ "$FAULT" != unconfirmed-start ] ;;
    disable)
        [ "$FAULT" != unconfirmed-start ] || exit 1
        : > "$HOME/running"
        [ "$FAULT" != unconfirmed-stop ] ;;
    show) if [ -s "$HOME/running" ]; then echo active; else echo inactive; fi ;;
    is-active) [ -s "$HOME/running" ] ;;
    *) exit 2 ;;
esac
STUB
chmod +x "$work/bin/"{crontab,curl,loginctl,systemctl}
run_install() {
    env -i TMPDIR="$work" HOME="$work/$area" FIXTURE="$work" PATH="${first:-}$work/bin" WAAKR_DIST=https://fixture.example \
        LINGER="${linger:-no}" FAULT="${fault:-}" WAAKR_KEY="${test_key:-}" WAAKR_MACHINE_TAG="${WAAKR_MACHINE_TAG:-}" WAAKR_MACHINE_CONFIG="${conf:-}" PINGPONG_MACHINE_CONFIG="${oldconf:-}" \
        bash "${installer:-$work/install.sh}" "$@" > "$work/output" 2>&1 || { cat "$work/output" >&2; return 1; }
    ! grep -Fq 'fixture-credential' "$work/output"
}
reject() {
    if run_install "$@" 2>"$work/denied"; then echo "Unsafe installation accepted" >&2; exit 1; fi
}
area=fresh
mkdir "$work/$area"
printf '@daily backup\n' > "$work/$area/cron"
test_key=fixture-credential
run_install --cron
cron="$work/$area/cron"
entry="$work/$area/.local/lib/waakr-machine/go/waakr-machine"
[ "$("$entry" version)" = 1.14.0 ]
test "$(stat -c '%a' "$work/$area/.config/waakr-machine/config.json")" = 600
grep -Fq '"url": "https://ping.waakr.com"' "$work/$area/.config/waakr-machine/config.json"
cp "$cron" "$work/once"
run_install
cmp "$cron" "$work/once"
[ "$(grep -c ' tick ' "$cron")" = 1 ]
[ "$(grep -c ' self-update ' "$cron")" = 1 ]
grep -Fxq '@daily backup' "$cron"
test_key=fixture-credential-rotated
reject
run_install --rotate-key
grep -Fq '"key": "fixture-credential-rotated"' "$work/$area/.config/waakr-machine/config.json"
test_key=""
run_install --check
# Another run repairs, but never changes the version or the address.
run_install --url https://elsewhere.example
grep -Fq 'stays at version 1.14.0' "$work/output"
grep -Fq 'keeps reporting to https://ping.waakr.com' "$work/output"
grep -Fq '"url": "https://ping.waakr.com"' "$work/$area/.config/waakr-machine/config.json"
export WAAKR_MACHINE_TAG=v1.13.0
reject
grep -Fq 'already installed' "$work/denied"
unset WAAKR_MACHINE_TAG

# The agent of before the split ran on PHP. Nothing of it changes until its
# owner removes it, and then the same key works for a new installation.
php_fixture() {
    local home="$work/$area"
    mkdir -p "$home/.config/pingpong-machine" "$home/.local/lib/pingpong-machine" "$home/state"
    conf="$home/.config/pingpong-machine/config.json"
    printf '{"key":"fixture-credential","url":"https://custom.example","mode":"user","state_dir":"%s/state"}\n' "$home" > "$conf"
    printf 'previous package' > "$home/.local/lib/pingpong-machine/pingpong-machine.phar"
    printf '@daily backup\n* * * * * /usr/bin/php8.2 %s/.local/lib/pingpong-machine/pingpong-machine.phar tick >/dev/null 2>&1\n13 4 * * * /usr/bin/php8.2 %s/.local/lib/pingpong-machine/pingpong-machine.phar self-update >/dev/null 2>&1\n' "$home" "$home" > "$home/cron"
    cp "$home/cron" "$home/original"
}
area=php
php_fixture
conf=""
test_key=fixture-credential
reject
grep -Fq 'Remove it with --uninstall' "$work/denied"
cmp "$work/$area/cron" "$work/$area/original"
run_install --uninstall
run_install --cron
[ "$(grep -c ' tick ' "$work/$area/cron")" = 1 ]
if grep -Fq .phar "$work/$area/cron"; then exit 1; fi

start_area() {
    area="$1"
    conf="" oldconf="" fault="" test_key=fixture-credential
    mkdir "$work/$area"
    printf '@daily backup\n' > "$work/$area/cron"
}

# Without a key nothing on the machine changes.
start_area no-key
test_key=""
reject
grep -Fq 'Set WAAKR_KEY' "$work/denied"
[ "$(ls -A "$work/$area")" = cron ]

# The owner decides before the first report what is left out, and whether the
# agent updates itself. Later that is a matter of the configuration.
start_area choices
run_install --cron --skip processes --skip killed_processes --no-updates
python3 - "$work/$area/.config/waakr-machine/config.json" <<'CHECK'
import json, sys
config = json.load(open(sys.argv[1]))
assert config["skip"] == ["processes", "killed_processes"] and config["updates"] is False, config
CHECK
grep -Fq 'Left out processes, killed_processes' "$work/output"
entry="$work/$area/.local/lib/waakr-machine/go/waakr-machine"
env -i HOME="$work/$area" PATH="$work/bin" "$entry" self-update | grep -Fq 'Automatic updates are off'
test_key=""
run_install
grep -Fq 'Automatic updates are off.' "$work/output"
reject --skip live
grep -Fq 'already has its settings' "$work/denied"
start_area nothing
reject --cron --skip ,
grep -Fq 'needs one or more parts' "$work/denied"
start_area misspelt
reject --cron --skip proceses
grep -Fq 'unknown part "proceses"' "$work/denied"
grep -Fxq '@daily backup' "$work/$area/cron"
test ! -e "$work/$area/.config/waakr-machine/config.json"

# An installation from before the rename keeps its paths.
start_area former-name
mkdir -p "$work/$area/.local/lib/pingpong-machine"
run_install --cron
test -x "$work/$area/.local/lib/pingpong-machine/go/waakr-machine"
test ! -e "$work/$area/.local/lib/waakr-machine"
test_key=""
run_install --check
grep -Fq '.config/pingpong-machine/config.json' "$work/output"

start_area custom
oldconf="$work/$area/alternate.json"
run_install --cron
test "$(grep -Fc "PINGPONG_MACHINE_CONFIG=$oldconf " "$work/$area/cron")" = 2
test_key=""
run_install

number=0
for line in '* * * * * another/waakr-machine tick' '*/5 * * * * waakr-machine tick >/dev/null 2>&1' \
    '* * * * * waakr-machine tick --other >/dev/null 2>&1'; do
    number=$((number + 1))
    start_area "unknown-$number"
    echo "$line" >> "$work/$area/cron"
    cp "$work/$area/cron" "$work/original"
    reject --cron
    cmp "$work/original" "$work/$area/cron"
done

# Only our own PHP agent is in the way, not every program that ends alike.
start_area other-phar
echo '* * * * * /usr/bin/php /srv/vending-machine.phar' >> "$work/$area/cron"
run_install --cron
grep -Fxq '* * * * * /usr/bin/php /srv/vending-machine.phar' "$work/$area/cron"

# A first attempt that stopped halfway can go on with another key.
start_area halfway
installer="$work/halfway.sh"
# shellcheck disable=SC2016 # The script's own text.
sed '/^        if \[ "$existing" = 0 \]; then$/i\        trap - EXIT; exit 81' "$work/install.sh" > "$installer"
if cmp -s "$installer" "$work/install.sh"; then exit 1; fi
reject --cron
unset installer
test_key=""
reject --cron --skip live --no-updates
test_key=fixture-credential-second
run_install --cron --skip live
grep -Fq '"key": "fixture-credential-second"' "$work/$area/.config/waakr-machine/config.json"
grep -Fq 'Left out live' "$work/output"

# What the first attempt left out stays out, whatever the second one says.
start_area halfway-choices
reject_halfway() {
    installer="$work/halfway.sh"
    reject "$@"
    unset installer
}
reject_halfway --cron --skip processes --url https://own.example
conf_file="$work/$area/.config/waakr-machine/config.json"
grep -Fq processes "$conf_file"
reject --cron --url https://other.example
grep -Fq 'Give --skip again' "$work/denied"
reject --cron --skip proceses
run_install --cron
grep -Fq 'Left out processes' "$work/output"
grep -Fq '"url": "https://own.example"' "$conf_file"
start_area halfway-replaced
reject_halfway --cron --skip processes
run_install --cron --skip live
grep -Fq 'replaces the settings' "$work/output"
grep -Fq 'Left out live' "$work/output"

# Once the program is there, a choice is never ignored without a word.
start_area halfway-installed
linger=yes
fault=refuse
reject --service
fault=""
reject --service --skip processes --no-updates
grep -Fq 'already has its settings' "$work/denied"
linger=no

# Without OpenSSL 3 the reason is not a rejected signature.
start_area former-openssl
mkdir "$work/former"
# shellcheck disable=SC2016 # Written for the stand-in to expand.
printf '#!/usr/bin/env bash\nif [ "$1" = version ]; then echo "OpenSSL 1.1.1n"; fi\n' > "$work/former/openssl"
chmod +x "$work/former/openssl"
first="$work/former:"
reject --cron
unset first
grep -Fq 'needs OpenSSL 3. This machine has OpenSSL 1.1.1n' "$work/denied"
grep -Fxq '@daily backup' "$work/$area/cron"

# A service that does not start leaves the cron tick as it was.
start_area service
linger=yes
run_install --cron
test_key=""
cp "$work/$area/cron" "$work/original"
fault=refuse
reject --service
cmp "$work/$area/cron" "$work/original"
fault=""
run_install --service
run_install
test -s "$work/$area/running"
grep -Fq 'Restart=always' "$work/$area/.config/systemd/user/waakr-machine.service"
if grep -q ' tick ' "$work/$area/cron"; then exit 1; fi
[ "$(grep -c ' self-update ' "$work/$area/cron")" = 1 ]
reject --cron

finish_guarded() {
    test "$(grep -c ' tick ' "$work/$area/cron")" = 1
    test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
    grep -Fq 'Temporary' "$work/$area/cron"
    run_install --check
    run_install --service
    test -s "$work/$area/running"
    test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
    grep -Fxq '@daily backup' "$work/$area/cron"
    if grep -qE ' tick |Temporary' "$work/$area/cron"; then exit 1; fi
}

# Interrupt before and after the service starts, without any cleanup. A
# second invocation finishes the switch and removes the guard.
for step in 'write_service$/i' 'start_service /a'; do
    start_area "interrupted-${step%%_*}"
    run_install --cron
    test_key=""
    installer="$work/interrupted.sh"
    sed "/^        $step\\        trap - EXIT; exit 81" "$work/install.sh" > "$installer"
    if cmp -s "$installer" "$work/install.sh"; then exit 1; fi
    reject --service
    unset installer
    finish_guarded
done

# When the service manager cannot confirm what happened, the guard stays.
start_area unconfirmed
run_install --cron
test_key=""
fault=unconfirmed-start
reject --service
test -s "$work/$area/running"
fault=""
finish_guarded

# Reads who holds the lock. Trying to take it could turn away the very
# process this waits for.
holds_lock() {
    local inode
    inode="$(stat -c %i "$1" 2>/dev/null)" && grep -Eq "FLOCK .*:$inode " /proc/locks
}
# Without a service manager cron keeps one continuous process alive. This
# starts it as cron does, and leaves nothing running after each switch.
start_run() {
    env -i HOME="$work/$area" PATH="$work/bin" "$name=$conf" "$entry" run > /dev/null 2>&1 &
    for _ in {1..50}; do
        if pgrep -f "^$entry run$" >/dev/null && holds_lock "$1/machine.lock"; then return 0; fi
        sleep 0.1
    done
    return 1
}
running() { pgrep -f "^$entry run$" >/dev/null; }
start_area continuous
linger=no
name=WAAKR_MACHINE_CONFIG
conf="$work/$area/.config/waakr-machine/config.json"
state="$work/$area/.local/state/waakr-machine"
entry="$work/$area/.local/lib/waakr-machine/go/waakr-machine"
cron="$work/$area/cron"
run_install --cron-live
test_key=""
if grep -q ' tick ' "$cron"; then exit 1; fi
[ "$(grep -c ' run >/dev/null 2>&1$' "$cron")" = 1 ]
[ "$(grep -c ' self-update ' "$cron")" = 1 ]
grep -Fxq '@daily backup' "$cron"
start_run "$state"
if env -i HOME="$work/$area" PATH="$work/bin" "$name=$conf" "$entry" run 2>"$work/second"; then exit 1; fi
grep -Fq 'another machine agent holds the state lock' "$work/second"
cp "$cron" "$work/once"
run_install
cmp "$cron" "$work/once"
running
run_install --check
grep -Fxq 'Runs from cron 1' "$work/output"
grep -Fxq 'Cron runs 1' "$work/output"

# An interrupted stop leaves the minute tick in charge, and a retry works.
installer="$work/stop.sh"
sed '/^    for pid in .*ENTRY run/i\    trap - EXIT; exit 81' "$work/install.sh" > "$installer"
reject --cron
unset installer
running
[ "$(grep -c ' tick ' "$cron")" = 1 ]
if grep -q ' run ' "$cron"; then exit 1; fi
pkill -f "^$entry run$"

# It can change to and from minute reports and move on to a service.
run_install --cron-live
start_run "$state"
run_install --cron
if running; then exit 1; fi
[ "$(grep -c ' tick ' "$cron")" = 1 ]
if grep -q ' run ' "$cron"; then exit 1; fi
run_install --cron-live
start_run "$state"
linger=yes
run_install --service
if running; then exit 1; fi
test -s "$work/$area/running"
if grep -qE ' tick | run |Temporary' "$cron"; then exit 1; fi
reject --cron-live

# Only an incomplete fresh install can reactivate an absent service.
start_area new-service
fault=refuse
reject --service
grep -Fxq '@daily backup' "$work/$area/cron"
fault=""
run_install --service
test -s "$work/$area/running"
test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
# A service someone stopped stays stopped, unless it is asked for by name.
: > "$work/$area/running"
reject
grep -Fq 'Run this again with --service' "$work/denied"
test ! -s "$work/$area/running"
run_install --service
test -s "$work/$area/running"

# Uninstalling stops what runs, removes only what the installer added and
# finds nothing the second time.
removed() {
    for path in .local/lib .config .local/state; do
        test ! -e "$work/$area/$path/$1"
    done
    if grep -q -- '-machine' "$work/$area/cron"; then exit 1; fi
    grep -Fxq '@daily backup' "$work/$area/cron"
}
test_key=""
echo 1 > "$work/$area/running"
fault=unconfirmed-stop
reject --uninstall
test -f "$work/$area/.config/waakr-machine/config.json"
fault=""
run_install --uninstall
removed waakr-machine
test ! -s "$work/$area/running"
test ! -e "$work/$area/.config/systemd/user/waakr-machine.service"
run_install --uninstall
grep -Fq 'No machine agent found' "$work/output"

# State kept elsewhere is named and left in place.
start_area uninstall-running
linger=no
conf="$work/$area/.config/waakr-machine/config.json"
state="$work/$area/state"
entry="$work/$area/.local/lib/waakr-machine/go/waakr-machine"
run_install --cron-live
sed -i "s|{|{\"state_dir\": \"$state\",|" "$conf"
start_run "$state"
run_install --uninstall
if running; then exit 1; fi
removed waakr-machine
test -d "$state"
grep -Fq "Left $state in place" "$work/output"

# The PHP installation, with its configuration on a path of its own.
area=uninstall-php
php_fixture
oldconf="$work/$area/alternate.json"
mv "$conf" "$oldconf"
conf=""
sed -i "s|/usr/bin/php8.2|PINGPONG_MACHINE_CONFIG=$oldconf /usr/bin/php8.2|g" "$work/$area/cron"
run_install --uninstall
removed pingpong-machine
test -s "$oldconf"
grep -Fq "Left $oldconf in place" "$work/output"
linger=yes

if [ -n "$system" ]; then
    if ! wait "$system"; then cat "$work/system" >&2; exit 1; fi
    tail -n 1 "$work/system"
fi

if [ -n "${WAAKR_TEST_JOURNAL:-}" ]; then sudo CI=true bash "$PWD/tests/journal.sh" "$work"; fi

start_area corrupt
printf 'changed' >> "$work/release/waakr-machine.manifest"
reject --cron
grep -Fxq '@daily backup' "$work/$area/cron"
test ! -e "$work/$area/.config/waakr-machine/config.json"
printf 'Installation, reinstallation, rotation, schedules, conflicts, failed services, uninstall and signature checks passed.\n'
