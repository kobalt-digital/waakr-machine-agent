#!/usr/bin/env bash
# Called only by install.sh in this folder, in its isolated container.
set -euo pipefail
test -f /.dockerenv
test -d /fixture
test -s /install.sh
test ! -e /etc/cron.d/pingpong-machine
test ! -e /etc/pingpong-machine
test ! -e /usr/local/lib/pingpong-machine
test ! -e /var/lib/pingpong-machine
if command -v php >/dev/null; then exit 1; fi
mkdir -p /etc/cron.d /run/systemd/system /etc/systemd/system
cat > /usr/local/bin/systemctl <<'STUB'
#!/usr/bin/env bash
set -eu
case "$1" in
    daemon-reload) exit 0 ;;
    enable|restart)
        if [ "$1" = restart ]; then echo 1 >> /run/restarts; fi
        [ "$1 $2" != "enable --now" ] || shift
        [ ! -e /run/refuse ] || { rm -f /run/mock-service; exit 1; }
        # Some containers refuse what the protection needs.
        if [ -e /run/no-namespaces ] && grep -q '^ProtectSystem=' "/etc/systemd/system/$2"; then exit 1; fi
        echo 1 > /run/mock-service ;;
    disable) rm -f /run/mock-service ;;
    show)
        # Between two attempts of a service that keeps crashing there is no
        # process, and right after one starts it still counts as active.
        if [ -e /run/crashing ] && grep -q '^ProtectSystem=' "/etc/systemd/system/$2"; then echo 0
        elif [ -s /run/mock-service ]; then echo active; else echo inactive; fi ;;
    is-active) [ "$3" = cron.service ] || [ -s /run/mock-service ] ;;
    *) exit 2 ;;
esac
STUB
cat > /usr/local/bin/curl <<'STUB'
#!/usr/bin/env bash
set -eu
while [ "$#" -gt 3 ]; do shift; done
cp "/fixture/${1##*/}" "$3"
STUB
cat > /usr/local/bin/journalctl <<'STUB'
#!/usr/bin/env bash
[[ " $(id -Gn) " == *" systemd-journal "* ]] || exit 1
echo '{"MESSAGE":"Out of memory: Killed process 12 (node) read by '"$(id -un)"'"}'
STUB
chmod 0755 /usr/local/bin/{curl,systemctl,journalctl}
groupadd --system systemd-journal
export WAAKR_DIST=https://fixture.example
# Plain `su` keeps the PATH of the regular account, without the sbin folders.
run_install() {
    PATH=/usr/local/bin:/usr/bin:/bin bash /install.sh "$@"
}

# A machine that installed the agent under its former name, when root still
# ran the collector.
name=pingpong-machine
conf="/etc/$name/config.json"
cron="/etc/cron.d/$name"
touch "$cron"
WAAKR_KEY=fixture-credential run_install --service
test "$(stat -c '%U:%G:%a' "$conf")" = "root:$name:640"
collector="* * * * * $name-journal /usr/local/lib/$name/collect-oom-kills >/dev/null 2>&1"
sed -i "s|^\(.*\) $name-journal |\1 root |" "$cron"
grep -q ' root ' "$cron"
touch "/usr/local/lib/$name/du"
cp -p "$conf" /tmp/config
run_install
cmp "$conf" /tmp/config
test ! -e "/usr/local/lib/$name/du"

# The collector no longer runs as root, and neither account can do more.
test "$(grep 'collect-oom-kills' "$cron")" = "$collector"
if grep -Eq '^[^#]* root ' "$cron"; then exit 1; fi
runuser -u "$name" -- grep -Fq "read by $name-journal" "/etc/$name/oom-kills.jsonl"
if runuser -u "$name" -- journalctl; then exit 1; fi
if runuser -u "$name-journal" -- cat "$conf" 2>/dev/null; then exit 1; fi
if runuser -u "$name-journal" -- test -w "/usr/local/lib/$name/collect-oom-kills"; then exit 1; fi
test "$(grep -c ' self-update ' "$cron")" = 1
grep -Fxq "User=$name" "/etc/systemd/system/$name.service"
if grep -q ' tick ' "$cron"; then exit 1; fi
runuser -u "$name" -- "/usr/local/lib/$name/go/waakr-machine" doctor

# The service of before v1.17.0 is replaced by the protected one, a changed
# one is left alone, and a machine without namespaces keeps the former one.
unit="/etc/systemd/system/$name.service"
grep -Fxq 'ProtectSystem=strict' "$unit"
grep -Fxq "ReadWritePaths=/var/lib/$name /tmp" "$unit"
cp "$unit" /tmp/protected
sed -e '/^NoNewPrivileges/,/^\[Install\]/{/^NoNewPrivileges/!{/^\[Install\]/!{/^$/!d}}}' -e 's/^Type=exec/Type=simple/' /tmp/protected > /tmp/former
cp /tmp/former "$unit"
run_install
cmp "$unit" /tmp/protected
echo '# mine' >> "$unit"
if run_install 2>/tmp/refused; then exit 1; fi
grep -Fq 'systemctl edit' /tmp/refused
grep -Fxq '# mine' "$unit"
run_install --service
cmp "$unit" /tmp/protected
grep -Fxq '# mine' "/usr/local/lib/$name/service.before"
cp /tmp/former "$unit"
touch /run/no-namespaces
run_install 2>/tmp/without
grep -Fq 'It runs without' /tmp/without
cmp "$unit" /tmp/former
test -s /run/mock-service
mv /run/no-namespaces /run/namespaces
run_install
cmp "$unit" /tmp/protected
# A copy is only kept of what someone wrote, also after more runs.
grep -Fxq '# mine' "/usr/local/lib/$name/service.before"

# Whatever happens while the service is replaced, something reports: the
# service, or the tick that cron keeps meanwhile. A second run finishes it.
finished() {
    run_install
    cmp "$unit" /tmp/protected
    test -s /run/mock-service
    if grep -qE ' tick |Temporary' "$cron"; then exit 1; fi
}
for step in 'daemon-reload$/i' 'start_service || fail/i'; do
    cp /tmp/former "$unit"
    case "$step" in
        daemon*) sed '/^write_service() {/,/^}/{/daemon-reload$/i\    trap - EXIT; exit 81
}' /install.sh > /tmp/interrupted.sh ;;
        *) sed '/^        start_service || fail/i\        trap - EXIT; exit 81' /install.sh > /tmp/interrupted.sh ;;
    esac
    if cmp -s /tmp/interrupted.sh /install.sh; then exit 1; fi
    if PATH=/usr/local/bin:/usr/bin:/bin bash /tmp/interrupted.sh; then exit 1; fi
    grep -q ' tick ' "$cron"
    : > /run/restarts
    finished
    test -s /run/restarts
done
# A service that starts and crashes, again and again, does not run.
touch /run/crashing
printf '#!/bin/sh\n' > /usr/local/bin/sleep
chmod 0755 /usr/local/bin/sleep
cp /tmp/former "$unit"
run_install 2>/tmp/without
grep -Fq 'It runs without' /tmp/without
cmp "$unit" /tmp/former
mv /run/crashing /run/steady
mv /usr/local/bin/sleep /tmp/sleep
finished
# When even the former service does not come back, cron keeps reporting.
cp /tmp/former "$unit"
touch /run/refuse
if run_install 2>/dev/null; then exit 1; fi
cmp "$unit" /tmp/former
grep -q ' tick ' "$cron"
mv /run/refuse /run/accept
finished

# Another state folder: the service may write there after --service.
sed -i "s|{|{\"state_dir\": \"/srv/waakr/state\",|" "$conf"
if run_install 2>/dev/null; then exit 1; fi
rm /run/mock-service
run_install --service
grep -Fxq 'ReadWritePaths=/srv/waakr/state /tmp' "$unit"
test "$(stat -c '%U:%a' /srv/waakr/state)" = "$name:750"
cp /tmp/config "$conf"
run_install --service
cmp "$unit" /tmp/protected

# Another job in our cron file belongs to the operator and stays.
echo '0 3 * * * root /usr/local/bin/backup' >> "$cron"
run_install --uninstall
test "$(grep -v '^ *$' "$cron")" = '0 3 * * * root /usr/local/bin/backup'
for path in "/usr/local/lib/$name" "/etc/$name" "/var/lib/$name" "/var/lib/$name-journal" "/etc/systemd/system/$name.service" /run/mock-service; do
    test ! -e "$path"
done
if id "$name" 2>/dev/null || id "$name-journal" 2>/dev/null; then exit 1; fi
rm "$cron"

# A fresh installation leaves nothing behind at all.
name=waakr-machine
WAAKR_KEY=fixture-credential run_install --service
test -s /run/mock-service
run_install --uninstall
if find /etc /usr/local /var /run /home /root -name "*$name*" 2>/dev/null | grep .; then exit 1; fi
if grep -q "$name" /etc/passwd /etc/group /etc/shadow; then exit 1; fi

# Without the killed processes nothing here reads the journal.
WAAKR_KEY=fixture-credential run_install --service --skip killed_processes
test -s /run/mock-service
if id "$name-journal" 2>/dev/null || grep -q journal "/etc/cron.d/$name"; then exit 1; fi
test ! -e "/usr/local/lib/$name/collect-oom-kills"
run_install --uninstall
printf 'System accounts, former paths, OOM export, scheduler and removal passed.\n'
