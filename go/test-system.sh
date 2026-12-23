#!/usr/bin/env bash
# Called only by test-install.sh in its isolated container.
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
    enable) echo 1 > /run/mock-service ;;
    disable) rm -f /run/mock-service ;;
    show) if [ -s /run/mock-service ]; then echo active; else echo inactive; fi ;;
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
name=pingpong-machine
useradd --system --no-create-home --home-dir "/var/lib/$name" --shell /usr/sbin/nologin "$name"
install -d -m 0750 -o "$name" -g "$name" "/var/lib/$name" "/usr/local/lib/$name/agent"
install -d -m 0750 -g "$name" "/etc/$name"
conf="/etc/$name/config.json"
printf '{"url":"https://custom.example","key":"fixture-credential","extra":3}\n' > "$conf"
chown "root:$name" "$conf"
chmod 0640 "$conf"
printf '{"unknown":12,"package_log":{"inode":2,"offset":45}}\n' > "/var/lib/$name/state.json"
chown "$name:$name" "/var/lib/$name/state.json"
chmod 0640 "/var/lib/$name/state.json"
touch "/usr/local/lib/$name/agent/$name.phar"
printf 'existing collector' > "/usr/local/lib/$name/collect-oom-kills"
cron="/etc/cron.d/$name"
cat > "$cron" <<CRON
# The machine agent of PingPong: https://github.com/kobalt-digital/pingpong-agent
* * * * * root /usr/local/lib/$name/collect-oom-kills >/dev/null 2>&1
* * * * * $name /usr/bin/php /usr/local/lib/$name/agent/$name.phar tick --without-sites >/dev/null 2>&1
35 4 * * * $name /usr/bin/php /usr/local/lib/$name/agent/$name.phar self-update >/dev/null 2>&1
CRON
cp -p "$cron" /tmp/original
cp -p "$conf" /tmp/config
cp -p "/var/lib/$name/state.json" /tmp/state
export WAAKR_DIST=https://fixture.example
# Plain `su` keeps the PATH of the regular account, without the sbin folders.
run_install() {
    PATH=/usr/local/bin:/usr/bin:/bin bash /install.sh "$@"
}
run_install --check
now="$(date +%s)"
if [ "$((now % 60))" -ge 35 ]; then sleep "$((61 - now % 60))"; fi
run_install --migrate-go --confirmed-slot "$(( $(date +%s) / 60 ))" --service
run_install
cmp "$conf" /tmp/config
cmp "/var/lib/$name/state.before-go.json" /tmp/state
test "$(stat -c '%U:%G:%a' "$conf")" = "root:$name:640"
test "$(stat -c '%U:%G:%a' "/var/lib/$name/state.json")" = "$name:$name:640"
# The collector no longer runs as root, and neither account can do more.
collector="* * * * * $name-journal /usr/local/lib/$name/collect-oom-kills >/dev/null 2>&1"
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
run_install --restore-php --confirmed-slot "$(( $(date +%s) / 60 ))"
diff <(grep -v collect-oom-kills "$cron") <(grep -v collect-oom-kills /tmp/original)
grep -Fxq "$collector" "$cron"
test ! -f /run/mock-service

# Another job in our cron file belongs to the operator and stays.
echo '0 3 * * * root /usr/local/bin/backup' >> "$cron"
run_install --migrate-go --confirmed-slot "$(( $(date +%s) / 60 ))" --service
run_install --uninstall
test "$(grep -v '^ *$' "$cron")" = '0 3 * * * root /usr/local/bin/backup'
for path in "/usr/local/lib/$name" "/etc/$name" "/var/lib/$name" "/var/lib/$name-journal" "/etc/systemd/system/$name.service" /run/mock-service; do
    test ! -e "$path"
done
if id "$name" 2>/dev/null || id "$name-journal" 2>/dev/null; then exit 1; fi
rm "$cron"

# A fresh installation leaves nothing behind at all.
name=waakr-machine
WAAKR_KEY=fixture-credential run_install --go --service
test -s /run/mock-service
run_install --uninstall
if find /etc /usr/local /var /run /home /root -name "*$name*" 2>/dev/null | grep .; then exit 1; fi
if grep -q "$name" /etc/passwd /etc/group /etc/shadow; then exit 1; fi
printf 'System account, legacy paths, state, OOM export, scheduler, recovery and removal passed.\n'
