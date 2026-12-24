#!/usr/bin/env bash
# Installs the agent on this machine, has the kernel kill a process and
# checks who reads that. Only for a disposable machine with systemd and cron,
# such as a CI runner. test-install.sh calls it with its folder.
set -euo pipefail
work="${1:?pass the folder of test-install.sh}"
[ "${CI:-}" = true ] || [ "${WAAKR_TEST_JOURNAL:-}" = 1 ] || { echo "This changes the machine it runs on." >&2; exit 1; }
[ "$(id -u)" = 0 ]
stubs="$(mktemp -d)"
trap 'rm -rf "$stubs"' EXIT
cat > "$stubs/curl" <<STUB
#!/usr/bin/env bash
while [ "\$#" -gt 3 ]; do shift; done
cp "$work/release/\${1##*/}" "\$3"
STUB
chmod 0755 "$stubs/curl"
systemctl start cron
export WAAKR_DIST=https://fixture.example

systemd-run --quiet --wait -p MemoryMax=16M -p MemorySwapMax=0 tail /dev/zero || true
journalctl --sync
# A loopback address: this must never report to Waakr.
PATH="$stubs:$PATH" WAAKR_KEY=fixture-credential WAAKR_URL=http://127.0.0.1:9 bash "$work/install.sh" --go --service
kills=/etc/waakr-machine/oom-kills.jsonl
runuser -u waakr-machine -- grep -q 'Killed process [0-9]* (tail)' "$kills"
[ "$(stat -Lc '%U:%G:%a' "$kills")" = waakr-machine-journal:waakr-machine:640 ]
if runuser -u waakr-machine -- journalctl --quiet --lines=1 _TRANSPORT=kernel 2>/dev/null | grep .; then exit 1; fi
if runuser -u waakr-machine-journal -- cat /etc/waakr-machine/config.json 2>/dev/null; then exit 1; fi
if grep -Eq '^[^#]* root ' /etc/cron.d/waakr-machine; then exit 1; fi

# Cron itself has to give the account its access to the journal.
runuser -u waakr-machine-journal -- rm /var/lib/waakr-machine-journal/oom-kills.jsonl
for _ in {1..75}; do
    if [ -s "$kills" ]; then break; fi
    sleep 1
done
runuser -u waakr-machine -- grep -q 'Killed process [0-9]* (tail)' "$kills"

bash "$work/install.sh" --uninstall
if id waakr-machine 2>/dev/null || id waakr-machine-journal 2>/dev/null; then exit 1; fi
if find /etc /usr/local /var/lib -name '*waakr-machine*' | grep .; then exit 1; fi
printf 'The kernel journal is read without root, by cron and by the installer.\n'
