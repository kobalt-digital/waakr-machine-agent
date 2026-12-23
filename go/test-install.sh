#!/usr/bin/env bash
# The test key exists only in this private, disposable build directory.
# No production release, scheduler, account or machine is used.
set -euo pipefail
umask 077
cd "$(dirname "$0")"
work="$(mktemp -d)"
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$work"' EXIT
[ "$(id -u)" != 0 ] || { echo "Run the fixture as a regular account." >&2; exit 1; }
sed -n '/^-----BEGIN PUBLIC KEY-----/,/^-----END PUBLIC KEY-----/p' ../install.sh | cmp - internal/update/release.pub
mkdir "$work/bin"
cp -R . "$work/go"
openssl genpkey -algorithm ED25519 -out "$work/test.key"
openssl pkey -in "$work/test.key" -pubout -out "$work/go/internal/update/release.pub"
sed -e "/^-----BEGIN PUBLIC KEY-----/r $work/go/internal/update/release.pub" \
    -e '/^-----BEGIN PUBLIC KEY-----/,/^-----END PUBLIC KEY-----/d' ../install.sh > "$work/install.sh"
bash "$work/go/build.sh" 1.14.0 "$work/release"
openssl pkeyutl -sign -inkey "$work/test.key" -rawin -in "$work/release/waakr-machine.manifest" -out "$work/release/waakr-machine.manifest.sig"
rm "$work/test.key"

# Expose only the installer dependencies, excluding PHP and real schedulers.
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
set -eu
[ "$1" = --user ]
case "$2" in
    show-environment|daemon-reload) exit 0 ;;
    enable)
        [ ! -f "$HOME/fail" ] && [ ! -f "$HOME/bad-stop" ] || exit 1
        echo 1 > "$HOME/running"
        [ ! -f "$HOME/bad-start" ] ;;
    disable)
        [ ! -f "$HOME/bad-start" ] || exit 1
        rm -f "$HOME/running"
        [ ! -f "$HOME/bad-stop" ] ;;
    show) if [ -s "$HOME/running" ]; then echo active; else echo inactive; fi ;;
    is-active) [ -s "$HOME/running" ] ;;
    *) exit 2 ;;
esac
STUB
chmod +x "$work/bin/"{crontab,curl,loginctl,systemctl}
run_install() {
    env -i TMPDIR="$work" HOME="$work/$area" FIXTURE="$work" PATH="$work/bin" WAAKR_DIST=https://fixture.example \
        LINGER="${linger:-no}" WAAKR_KEY="${test_key:-}" WAAKR_MACHINE_CONFIG="${conf:-}" PINGPONG_MACHINE_CONFIG="${oldconf:-}" \
        bash "${installer:-$work/install.sh}" "$@" > "$work/output" 2>&1 || { cat "$work/output" >&2; return 1; }
    ! grep -Fq 'fixture-credential' "$work/output"
}
reject() {
    if run_install "$@" 2>"$work/denied"; then echo "Unsafe installation accepted" >&2; exit 1; fi
}
# Leave time for both handovers in the same confirmed minute.
slot() {
    local now
    now="$(date +%s)"
    if [ "$((now % 60))" -ge 35 ]; then sleep "$((61 - now % 60))"; fi
    echo "$(( $(date +%s) / 60 ))"
}

area=fresh
mkdir "$work/$area"
printf '@daily backup\n' > "$work/$area/cron"
test_key=fixture-credential
run_install --go --cron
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
reject --go
run_install --go --rotate-key
grep -Fq '"key": "fixture-credential-rotated"' "$work/$area/.config/waakr-machine/config.json"
test_key=""
run_install --check

legacy_fixture() {
    local home="$work/$area"
    mkdir -p "$home/.config/pingpong-machine" "$home/.local/lib/pingpong-machine" "$home/state"
    conf="$home/.config/pingpong-machine/config.json"
    printf '{"key":"fixture-credential","url":"https://custom.example","mode":"user","state_dir":"%s/state","extra":1}\n' "$home" > "$conf"
    printf '{"package_log":{"inode":2,"offset":42},"unknown":1}\n' > "$home/state/state.json"
    printf 'previous package' > "$home/.local/lib/pingpong-machine/pingpong-machine.phar"
    printf '@daily backup\n* * * * * /usr/bin/php8.2 %s/.local/lib/pingpong-machine/pingpong-machine.phar tick >/dev/null 2>&1\n13 4 * * * /usr/bin/php8.2 %s/.local/lib/pingpong-machine/pingpong-machine.phar self-update >/dev/null 2>&1\n' "$home" "$home" > "$home/cron"
    cp "$home/cron" "$home/original"
    cp "$conf" "$home/before.json"
}
area=legacy
legacy_fixture
run_install --check
reject --go
reject --migrate-go --confirmed-slot 1
cmp "$work/$area/cron" "$work/$area/original"
run_install --migrate-go --confirmed-slot "$(slot)"
cmp "$conf" "$work/$area/before.json"
grep -q '"unknown":1' "$work/$area/state/state.json"
grep -q '"go_sent_slot":' "$work/$area/state/state.json"
if grep -Fq .phar "$work/$area/cron"; then exit 1; fi
run_install --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))"
cmp "$work/$area/original" "$work/$area/cron"

area=custom
legacy_fixture
oldconf="$work/$area/alternate.json"
mv "$conf" "$oldconf"
conf=""
sed -i "s|/usr/bin/php8.2|PINGPONG_MACHINE_CONFIG=$oldconf /usr/bin/php8.2|g" "$work/$area/cron"
cp "$work/$area/cron" "$work/$area/original"
run_install --migrate-go --confirmed-slot "$(slot)"
test "$(grep -Fc "PINGPONG_MACHINE_CONFIG=$oldconf " "$work/$area/cron")" = 2
cmp "$oldconf" "$work/$area/before.json"
run_install --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))"
cmp "$work/$area/original" "$work/$area/cron"
oldconf=""

area=unknown
legacy_fixture
sed -i 's| tick | tick --other |' "$work/$area/cron"
reject --check

area=conflict
legacy_fixture
echo '* * * * * another/waakr-machine.phar tick' >> "$work/$area/cron"
cp "$work/$area/cron" "$work/conflicting"
reject --migrate-go --confirmed-slot "$(( $(date +%s) / 60 ))"
cmp "$work/conflicting" "$work/$area/cron"

area=service
linger=yes
legacy_fixture
touch "$work/$area/fail"
reject --migrate-go --service --confirmed-slot "$(( $(date +%s) / 60 ))"
cmp "$work/$area/cron" "$work/$area/original"
rm "$work/$area/fail"
run_install --migrate-go --service --confirmed-slot "$(slot)"
run_install
test -s "$work/$area/running"
grep -Fq 'Restart=always' "$work/$area/.config/systemd/user/pingpong-machine.service"
if grep -q ' tick ' "$work/$area/cron"; then exit 1; fi
[ "$(grep -c ' self-update ' "$work/$area/cron")" = 1 ]
reject --restore-php --service
reject --restore-php --confirmed-slot 1 --service
test -s "$work/$area/running"
run_install --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))" --service
cmp "$work/$area/cron" "$work/$area/original"

# Interrupt just after publishing the guarded cron, without running any
# cleanup. A second invocation finishes the transition and removes the guard.
area=interrupted
legacy_fixture
installer="$work/interrupted.sh"
sed '/^        go_service$/i\        trap - EXIT; exit 81' "$work/install.sh" > "$installer"
reject --migrate-go --service --confirmed-slot "$(slot)"
unset installer
test "$(grep -c ' tick ' "$work/$area/cron")" = 1
test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
grep -Fq 'go/waakr-machine tick ' "$work/$area/cron"
run_install --go
test -s "$work/$area/running"
if grep -qE ' tick |Temporary' "$work/$area/cron"; then exit 1; fi

# When the service manager cannot confirm an operation, the fallback must
# survive both a failed shutdown and a failed restart. A retry resolves it.
finish_guarded() {
    test "$(grep -c ' tick ' "$work/$area/cron")" = 1
    test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
    grep -Fq 'Temporary' "$work/$area/cron"
    grep -Fq 'go/waakr-machine tick ' "$work/$area/cron"
    if grep -Fq .phar "$work/$area/cron"; then exit 1; fi
    run_install --check
    run_install --go --service
    test -s "$work/$area/running"
    test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
    grep -Fxq '@daily backup' "$work/$area/cron"
    if grep -qE ' tick |Temporary' "$work/$area/cron"; then exit 1; fi
}
area=failed-shutdown
legacy_fixture
touch "$work/$area/bad-start"
reject --migrate-go --service --confirmed-slot "$(slot)"
test -s "$work/$area/running"
rm "$work/$area/bad-start"
finish_guarded

area=failed-restart
legacy_fixture
run_install --migrate-go --service --confirmed-slot "$(slot)"
touch "$work/$area/bad-stop"
reject --restore-php --service --confirmed-slot "$(( $(date +%s) / 60 ))"
test ! -e "$work/$area/running"
rm "$work/$area/bad-stop"
finish_guarded

# A Go cron installation can be promoted without a second manual handover.
# Interrupt after activation and retry while the unit is still running.
area=promote
mkdir "$work/$area"
printf '@daily backup\n' > "$work/$area/cron"
conf=""
test_key=fixture-credential
run_install --go --cron
test_key=""
installer="$work/promote.sh"
sed '/^        go_start_service /a\        trap - EXIT; exit 81' "$work/install.sh" > "$installer"
reject --go --service
unset installer
test -s "$work/$area/running"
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
area=continuous
linger=no
name=WAAKR_MACHINE_CONFIG
legacy_fixture
entry="$work/$area/.local/lib/pingpong-machine/go/waakr-machine"
run_install --migrate-go --cron-live --confirmed-slot "$(slot)"
cron="$work/$area/cron"
if grep -qE ' tick |\.phar' "$cron"; then exit 1; fi
[ "$(grep -c ' run >/dev/null 2>&1$' "$cron")" = 1 ]
[ "$(grep -c ' self-update ' "$cron")" = 1 ]
grep -Fxq '@daily backup' "$cron"
start_run "$work/$area/state"
if env -i HOME="$work/$area" PATH="$work/bin" "$name=$conf" "$entry" run 2>"$work/second"; then exit 1; fi
grep -Fq 'another machine agent holds the state lock' "$work/second"
cp "$cron" "$work/once"
run_install
cmp "$cron" "$work/once"
running
run_install --check
grep -Fxq 'Go runs 1' "$work/output"
grep -Fxq 'Cron runs 1' "$work/output"
run_install --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))"
if running; then exit 1; fi
cmp "$cron" "$work/$area/original"

# It can change to and from minute reports and move on to a service.
run_install --migrate-go --cron --confirmed-slot "$(slot)"
run_install --go --cron-live
start_run "$work/$area/state"
run_install --go --cron
if running; then exit 1; fi
[ "$(grep -c ' tick ' "$cron")" = 1 ]
if grep -q ' run ' "$cron"; then exit 1; fi
run_install --go --cron-live
start_run "$work/$area/state"
linger=yes
run_install --go --service
if running; then exit 1; fi
test -s "$work/$area/running"
if grep -qE ' tick | run |Temporary' "$cron"; then exit 1; fi
reject --go --cron-live

# An interrupted stop leaves the minute tick in charge, and a retry works.
area=half-stopped
linger=no
legacy_fixture
cron="$work/$area/cron"
entry="$work/$area/.local/lib/pingpong-machine/go/waakr-machine"
run_install --migrate-go --cron-live --confirmed-slot "$(slot)"
start_run "$work/$area/state"
installer="$work/stop.sh"
sed '/^    for pid in .*ENTRY run/i\    trap - EXIT; exit 81' "$work/install.sh" > "$installer"
reject --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))"
unset installer
running
[ "$(grep -c ' tick ' "$cron")" = 1 ]
if grep -q ' run ' "$cron"; then exit 1; fi
pkill -f "^$entry run$"
run_install --restore-php --confirmed-slot "$(slot)"
cmp "$cron" "$work/$area/original"
linger=yes

# Losing the confirmed minute during drain must leave PHP scheduled.
area=late
legacy_fixture
installer="$work/late.sh"
sed '/^        go_drain .*PHP_FILE"$/a\        CONFIRMED=1' "$work/install.sh" > "$installer"
reject --migrate-go --cron --confirmed-slot "$(slot)"
unset installer
cmp "$work/$area/cron" "$work/$area/original"

# Only an incomplete fresh install can reactivate an absent service.
area=new-service
conf=""
test_key=fixture-credential
mkdir "$work/$area"
printf '@daily backup\n' > "$work/$area/cron"
touch "$work/$area/fail"
reject --go --service
grep -Fxq '@daily backup' "$work/$area/cron"
rm "$work/$area/fail"
run_install --go --service
test -s "$work/$area/running"
test "$(grep -c ' self-update ' "$work/$area/cron")" = 1
rm "$work/$area/running"
reject --go --service
test ! -e "$work/$area/running"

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
area=new-service
echo 1 > "$work/$area/running"
touch "$work/$area/bad-stop"
reject --uninstall
test -f "$work/$area/.config/waakr-machine/config.json"
rm "$work/$area/bad-stop"
run_install --uninstall
removed waakr-machine
test ! -e "$work/$area/running"
test ! -e "$work/$area/.config/systemd/user/waakr-machine.service"
run_install --uninstall
grep -Fq 'No machine agent found' "$work/output"

linger=no
area=uninstall-running
legacy_fixture
entry="$work/$area/.local/lib/pingpong-machine/go/waakr-machine"
run_install --migrate-go --cron-live --confirmed-slot "$(slot)"
start_run "$work/$area/state"
run_install --uninstall
if running; then exit 1; fi
removed pingpong-machine
test -s "$work/$area/state/state.json"
grep -Fq "Left $work/$area/state in place" "$work/output"

# The original PHP installation, with its configuration on a path of its own.
area=uninstall-php
legacy_fixture
oldconf="$work/$area/alternate.json"
mv "$conf" "$oldconf"
conf=""
sed -i "s|/usr/bin/php8.2|PINGPONG_MACHINE_CONFIG=$oldconf /usr/bin/php8.2|g" "$work/$area/cron"
run_install --uninstall
removed pingpong-machine
test -s "$oldconf"
grep -Fq "Left $oldconf in place" "$work/output"
oldconf=""
linger=yes

if [ -n "${WAAKR_TEST_SYSTEM_IMAGE:-}" ]; then
    docker run --rm --network none --pull=never --entrypoint /bin/bash \
        --mount "type=bind,source=$work/release,target=/fixture,readonly" \
        --mount "type=bind,source=$work/install.sh,target=/install.sh,readonly" \
        --mount "type=bind,source=$PWD/test-system.sh,target=/test-system.sh,readonly" \
        "$WAAKR_TEST_SYSTEM_IMAGE" /test-system.sh
fi

if [ -n "${WAAKR_TEST_JOURNAL:-}" ]; then sudo CI=true bash "$PWD/test-journal.sh" "$work"; fi

area=corrupt
legacy_fixture
printf 'changed' >> "$work/release/waakr-machine.manifest"
reject --migrate-go --confirmed-slot "$(( $(date +%s) / 60 ))"
cmp "$work/$area/cron" "$work/$area/original"
cmp "$conf" "$work/$area/before.json"
printf 'Installer, migration, reinstallation, continuous cron, conflict, failed service, rollback, uninstall and signature checks passed.\n'
