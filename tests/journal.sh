#!/usr/bin/env bash
# Installs the agent on this machine, has the kernel kill a process and
# checks who reads that. Only for a disposable machine with systemd and cron,
# such as a CI runner. install.sh in this folder calls it.
set -euo pipefail
work="${1:?pass the work folder of tests/install.sh}"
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
trap 'journalctl --no-pager --unit waakr-machine.service --lines 40 >&2' ERR
systemctl start cron
export WAAKR_DIST=https://fixture.example

systemd-run --quiet --wait -p MemoryMax=16M -p MemorySwapMax=0 tail /dev/zero || true
journalctl --sync
# A loopback address: this must never report to Waakr.
PATH="$stubs:$PATH" WAAKR_KEY=fixture-credential WAAKR_URL=http://127.0.0.1:9 bash "$work/install.sh" --service
kills=/etc/waakr-machine/oom-kills.jsonl
runuser -u waakr-machine -- grep -q 'Killed process [0-9]* (tail)' "$kills"
[ "$(stat -Lc '%U:%G:%a' "$kills")" = waakr-machine-journal:waakr-machine:640 ]
if runuser -u waakr-machine -- journalctl --quiet --lines=1 _TRANSPORT=kernel 2>/dev/null | grep .; then exit 1; fi
if runuser -u waakr-machine-journal -- cat /etc/waakr-machine/config.json 2>/dev/null; then exit 1; fi
if grep -Eq '^[^#]* root ' /etc/cron.d/waakr-machine; then exit 1; fi

# The protection may take nothing away from a report. Compare what the
# service sends with what the same agent sends without any of it.
exposure="$(systemd-analyze security --no-pager waakr-machine.service | tail -n 1)"
echo "$exposure"
[ "$(sed -E 's/.*: ([0-9]+)\.[0-9]+ .*/\1/' <<< "$exposure")" -lt 3 ]
[ "$(systemctl show waakr-machine.service --property ProtectSystem --value)" = strict ]
cat > "$stubs/receiver.py" <<'RECEIVER'
import http.server, json, sys

class Receiver(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        open(sys.argv[1], "wb").write(body)
        answer = b'{"status":"recorded"}'
        self.send_response(200)
        self.send_header("Content-Length", str(len(answer)))
        self.end_headers()
        self.wfile.write(answer)

    def log_message(self, *_):
        pass

http.server.HTTPServer(("127.0.0.1", int(sys.argv[2])), Receiver).serve_forever()
RECEIVER
python3 "$stubs/receiver.py" "$stubs/protected.json" 8917 &
receivers=$!
python3 "$stubs/receiver.py" "$stubs/plain.json" 8918 &
receivers="$receivers $!"
trap 'kill $receivers 2>/dev/null || true; rm -rf "$stubs"' EXIT
sed -i 's#http://127.0.0.1:9#http://127.0.0.1:8917#' /etc/waakr-machine/config.json
for _ in {1..75}; do
    if [ -s "$stubs/protected.json" ]; then break; fi
    sleep 1
done
systemctl is-active --quiet waakr-machine.service
install -d -o waakr-machine "$stubs/plain"
chmod 0711 "$stubs"
sed 's#8917#8918#; s#"mode"#"state_dir": "'"$stubs"'/plain", "mode"#' /etc/waakr-machine/config.json > "$stubs/plain/config.json"
cp -L "$kills" "$stubs/plain/oom-kills.jsonl"
chown -R waakr-machine "$stubs/plain"
runuser -u waakr-machine -- env WAAKR_MACHINE_CONFIG="$stubs/plain/config.json" /usr/local/lib/waakr-machine/go/waakr-machine tick
python3 - "$stubs/protected.json" "$stubs/plain.json" <<'COMPARE'
import json, sys

protected, plain = (json.load(open(path)) for path in sys.argv[1:])


def shape(report):
    signals, host = report["signals"], report["host"]
    return {
        "keys": sorted(signals) + sorted(host),
        "disks": [(d["mount"], d["type"], d["total_bytes"]) for d in signals["disks"]],
        "disk": signals["disk"]["total_bytes"],
        "readable": sorted(key for key, value in host.items() if value is not None),
        "updates": (host["updates_pending"], len(host["update_packages"] or [])),
        "scope": report["processes"]["scope"],
        "same": [report[key] for key in ("server", "machine_id", "os_name", "kernel", "cores", "unix_user")],
        "kills": len(report["oom_kill_events"]),
        "root": any(user["user"] == "root" for user in report["processes"]["users"]),
    }


assert shape(protected) == shape(plain), (shape(protected), shape(plain))
print("The protected service sends the same report:", len(protected["signals"]["disks"]), "disks,", protected["host"]["updates_pending"], "updates")
COMPARE

# A server from before v1.17.0 has the service without protection. It gets
# the new one, restarts and keeps reporting, and cron does nothing extra.
unit=/etc/systemd/system/waakr-machine.service
cp "$unit" "$stubs/protected.service"
sed -e '/^ProtectSystem=/,/^SystemCallErrorNumber=/d' -e 's/^Type=exec/Type=simple/' "$stubs/protected.service" > "$unit"
systemctl daemon-reload
systemctl restart waakr-machine.service
[ "$(systemctl show waakr-machine.service --property ProtectSystem --value)" = no ]
former="$(systemctl show waakr-machine.service --property MainPID --value)"
PATH="$stubs:$PATH" bash "$work/install.sh"
cmp "$unit" "$stubs/protected.service"
[ "$(systemctl show waakr-machine.service --property ProtectSystem --value)" = strict ]
[ "$(systemctl show waakr-machine.service --property MainPID --value)" != "$former" ]
if grep -q ' tick ' /etc/cron.d/waakr-machine; then exit 1; fi

# A new hostname has to reach Waakr without a restart, and another state
# folder has to work after the installer ran.
receive() {
    : > "$stubs/protected.json"
    for _ in {1..75}; do
        if [ -s "$stubs/protected.json" ]; then return 0; fi
        sleep 1
    done
    return 1
}
former="$(hostname)"
hostnamectl set-hostname waakr-renamed
receive
grep -Fq '"server":"waakr-renamed"' "$stubs/protected.json"
hostnamectl set-hostname "$former"
sed -i 's#"mode"#"state_dir": "/srv/waakr/state", "mode"#' /etc/waakr-machine/config.json
# As the tick of cron can do, something holds the lock when the service starts.
install -d -m 0750 -o waakr-machine -g waakr-machine /srv/waakr/state
runuser -u waakr-machine -- flock /srv/waakr/state/machine.lock sleep 4 &
PATH="$stubs:$PATH" bash "$work/install.sh" --service
receive
test -s /srv/waakr/state/state.json
[ "$(systemctl show waakr-machine.service --property ProtectSystem --value)" = strict ]
sed -i 's#"state_dir": "/srv/waakr/state", ##' /etc/waakr-machine/config.json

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
