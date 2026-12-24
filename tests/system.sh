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
printf 'System accounts, former paths, OOM export, scheduler and removal passed.\n'
