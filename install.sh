#!/usr/bin/env bash
#
# Installs the Waakr machine agent on a Linux server.
#
#   curl -fsSL https://waakr.com/install.sh | WAAKR_KEY=waakr_machine_... sudo --preserve-env=WAAKR_KEY bash
#
# This is the file `install.sh` of the public repository, unchanged:
#   https://github.com/kobalt-digital/waakr-machine-agent
#
# What it does:
#   1. Downloads the agent from the releases of that repository and checks
#      its signature and checksum. It installs nothing that fails.
#   2. As root: adds the system user waakr-machine, which runs the agent. It
#      has no special rights. A second user, waakr-machine-journal, reads
#      which processes the kernel killed for lack of memory.
#      Without root: installs in your home directory, for your account only.
#   3. Starts the agent as a service, or from cron without a service manager,
#      and adds a daily update check to cron.
#
# Nothing keeps running as root after this script ends.
#
# Options:
#   --check        show what is installed and change nothing
#   --uninstall    remove everything this script installed
#   --service      run as a systemd service
#   --cron-live    let cron keep the agent running, for hosts without services
#   --cron         let cron start it once a minute, without live readings
#   --rotate-key   replace the machine key with the one in WAAKR_KEY
#   --skip PARTS   never send these: processes, packages, killed_processes, live, services
#   --no-updates   do not look for a new version every day
#   --url URL      report to another Waakr than https://ping.waakr.com
#   --key KEY      the machine key. Everyone on the machine can read it in the
#                  process list meanwhile, so rather use WAAKR_KEY as above
#
# WAAKR_MACHINE_TAG=v1.2.3 installs that release instead of the newest one. On
# a machine that has the agent this script never changes its version.

set -euo pipefail

# Plain `su` keeps the PATH of the regular account, without the folders that
# hold useradd and runuser.
if [ "$(id -u)" -eq 0 ]; then
    PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"
fi

RELEASES=https://github.com/kobalt-digital/waakr-machine-agent/releases
BASE="${WAAKR_DIST:-${PINGPONG_DIST:-$RELEASES/latest/download}}"
URL="${WAAKR_URL:-${PINGPONG_URL:-}}"
KEY="${WAAKR_KEY:-${PINGPONG_KEY:-}}"

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

ACTION=install SCHEDULER=auto ROTATE=0 SKIP="" UPDATES_OFF=""
while [ $# -gt 0 ]; do
    case "$1" in
        --check) ACTION=check; shift ;;
        --uninstall) ACTION=uninstall; shift ;;
        --service) SCHEDULER=service; shift ;;
        --cron-live) SCHEDULER=cron-live; shift ;;
        --cron) SCHEDULER=cron; shift ;;
        --rotate-key) ROTATE=1; shift ;;
        --skip)
            [[ "${2:-}" == *[a-z]* ]] || fail "--skip needs one or more parts: processes, packages, killed_processes, live, services."
            SKIP="${SKIP:+$SKIP,}$2"
            shift 2 ;;
        --no-updates) UPDATES_OFF=off; shift ;;
        --url) URL="${2:?--url needs a destination}"; shift 2 ;;
        --key) KEY="${2:?--key needs a machine key}"; shift 2 ;;
        *) fail "Unknown option $1" ;;
    esac
done
CHOSEN="$SCHEDULER"

# Installations from before Waakr had its name keep their pingpong-machine
# paths, so an update never leaves a second agent behind.
resolve_paths() {
    local homebase first second
    NAME=waakr-machine
    CONFIG_VAR=WAAKR_MACHINE_CONFIG
    if [ -n "${PINGPONG_MACHINE_CONFIG:-}" ] && [ -z "${WAAKR_MACHINE_CONFIG:-}" ]; then CONFIG_VAR=PINGPONG_MACHINE_CONFIG; fi
    if [ "$(id -u)" -eq 0 ]; then
        MODE=system
        homebase=/etc
        SYSTEMCTL=(systemctl)
        SERVICE_DIR=/etc/systemd/system
    else
        MODE=user
        homebase="$HOME/.config"
        SYSTEMCTL=(systemctl --user)
        SERVICE_DIR="$HOME/.config/systemd/user"
    fi
    first="$homebase/waakr-machine/config.json"
    second="$homebase/pingpong-machine/config.json"
    if [ -f "$second" ] || { [ "$MODE" = system ] && [ -f /etc/cron.d/pingpong-machine ]; } \
        || { [ "$MODE" = user ] && [ ! -f "$first" ] && [ -d "$HOME/.local/lib/pingpong-machine" ]; }; then
        NAME=pingpong-machine
    fi
    if [ "$MODE" = system ]; then
        LIBRARY="/usr/local/lib/$NAME"
        STATE="/var/lib/$NAME"
        CRON_FILE="/etc/cron.d/$NAME"
    else
        LIBRARY="$HOME/.local/lib/$NAME"
        STATE="$HOME/.local/state/$NAME"
        CRON_FILE=""
    fi
    CONFIG="$homebase/$NAME"
    CONF="${WAAKR_MACHINE_CONFIG:-${PINGPONG_MACHINE_CONFIG:-$CONFIG/config.json}}"
    ROOT="$LIBRARY/go"
    ENTRY="$ROOT/waakr-machine"
    UNIT="$NAME.service"
    FRESH="$LIBRARY/.installing-go"
    GUARD="# Temporary $NAME service handover"
    if [ -n "${WAAKR_MACHINE_CONFIG:-}" ] && [ -n "${PINGPONG_MACHINE_CONFIG:-}" ] && [ "$WAAKR_MACHINE_CONFIG" != "$PINGPONG_MACHINE_CONFIG" ]; then
        fail "Two different configuration overrides found."
    fi
    if [ -f "$first" ] && [ -f "$second" ]; then
        fail "Two machine installations found. Resolve the active scheduler first."
    fi
    for path in "$CONF" "$LIBRARY" "$SERVICE_DIR" "$STATE"; do
        if ! { [[ "$path" =~ ^/[A-Za-z0-9._/-]+$ ]] && [[ "$path" != */../* ]]; }; then fail "Unsupported machine installation path."; fi
    done
    [ ! -L "$CONF" ] || fail "A symlinked configuration needs a manual check."
    if [ "$MODE" = system ] && [ "$CONF" != "$CONFIG/config.json" ] && [ ! -f "$CONF" ]; then
        fail "A configuration elsewhere only works for an installation without root."
    fi
}

as_agent() {
    if [ "$MODE" = system ]; then
        runuser -u "$NAME" -- env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$STATE" \
            "$CONFIG_VAR=$CONF" WAAKR_INSTALL_ROOT="$ROOT" WAAKR_RELEASE_DIR="$TEMPORARY/dist" "$@"
    else
        env "$CONFIG_VAR=$CONF" WAAKR_INSTALL_ROOT="$ROOT" WAAKR_RELEASE_DIR="$TEMPORARY/dist" "$@"
    fi
}

fetch_release() {
    local cpu release item sha version
    case "$(uname -m)" in
        x86_64|amd64) cpu=amd64 ;;
        aarch64|arm64) cpu=arm64 ;;
        *) fail "No machine release for this CPU." ;;
    esac
    [ "$(uname -s)" = Linux ] || fail "The machine service runs on Linux."
    [[ "$BASE" == https://* ]] || fail "A release source must use HTTPS."
    [[ "$(openssl pkeyutl -help 2>&1)" == *-rawin* ]] || fail "Checking the signature needs OpenSSL 3. This machine has $(openssl version 2>/dev/null || echo none)."
    if [ -n "${WAAKR_MACHINE_TAG:-}" ]; then
        [[ "$WAAKR_MACHINE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "Invalid machine release tag."
        BASE="$RELEASES/download/$WAAKR_MACHINE_TAG"
    fi
    release="$TEMPORARY/dist"
    mkdir "$release"
    cat > "$TEMPORARY/release.pub" <<'WAAKR_PUBLIC'
-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAGtd6PbtNE1+upfrN4SAH/DRvpSS4qMqyMv5rNnw+pkQ=
-----END PUBLIC KEY-----
WAAKR_PUBLIC
    for item in waakr-machine.manifest waakr-machine.manifest.sig; do
        curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
            --max-time 45 --max-filesize 1024 "$BASE/$item" -o "$release/$item"
    done
    openssl pkeyutl -verify -rawin -pubin -inkey "$TEMPORARY/release.pub" \
        -in "$release/waakr-machine.manifest" -sigfile "$release/waakr-machine.manifest.sig" >/dev/null \
        || fail "Machine release signature rejected."
    read -r item version < "$release/waakr-machine.manifest"
    if ! { [ "$item" = waakr-machine ] && [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; }; then fail "Invalid machine release."; fi
    [ -z "${WAAKR_MACHINE_TAG:-}" ] || [ "v$version" = "$WAAKR_MACHINE_TAG" ] || fail "Wrong tagged release."
    item="waakr-machine-linux-$cpu"
    sha="$(awk -v file="$item" 'NF == 2 && $2 == file { print $1 }' "$release/waakr-machine.manifest")"
    [[ "$sha" =~ ^[0-9a-f]{64}$ ]] || fail "No verified machine asset for this CPU."
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --max-time 90 --max-filesize 33554432 "$BASE/$item" -o "$release/$item"
    (cd "$release" && printf '%s  %s\n' "$sha" "$item" | sha256sum --check --quiet -)
    VERIFIED="$release/$item"
    chmod 0755 "$VERIFIED"
    [ "$(timeout 10 "$VERIFIED" version)" = "$version" ] || fail "Wrong executable version."
    if [ "$MODE" = system ]; then
        # The unprivileged process may traverse the directory and read the
        # signed assets. Scheduler backups remain readable only by root.
        chmod 0711 "$TEMPORARY"
        chmod 0755 "$release"
        chmod 0644 "$release/waakr-machine.manifest" "$release/waakr-machine.manifest.sig"
    fi
}

# The kernel's list of killed processes is in the system journal, which the
# agent may not read. A second account may, and does nothing else: it runs
# only this script, which the agent cannot change. The agent gets the few
# matching lines, never the journal.
install_oom() {
    OOM_CRON=""
    # Nobody has to read the journal for something that is not sent.
    if grep -q '"killed_processes"' "$CONF"; then return 0; fi
    if ! command -v journalctl >/dev/null || ! getent group systemd-journal >/dev/null; then return 0; fi
    local reader="$NAME-journal"
    id "$reader" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir "/var/lib/$reader" \
        --shell /usr/sbin/nologin --groups systemd-journal "$reader"
    # New files take the group of the folder, so the agent can read them.
    install -d -m 2750 -o "$reader" -g "$NAME" "/var/lib/$reader"
    sed "s/waakr-machine/$NAME/g" > "$LIBRARY/collect-oom-kills" <<'COLLECTOR'
#!/bin/sh
set -eu
export LC_ALL=C
umask 077
snapshot="$(mktemp /var/lib/waakr-machine-journal/oom-kills.XXXXXX)"
diagnostics="$snapshot.stderr"
trap 'rm -f "$snapshot" "$diagnostics"' EXIT
status=0
timeout --kill-after=1s 5s journalctl --quiet --no-pager --since '24 hours ago' \
    --reverse --lines=200 --output=json --output-fields=MESSAGE --case-sensitive=yes \
    --grep '^(Memory cgroup out of memory|Out of memory): Killed process ' _TRANSPORT=kernel > "$snapshot" 2>"$diagnostics" || status=$?
if [ "$status" -ne 0 ] && { [ "$status" -ne 1 ] || [ -s "$diagnostics" ]; }; then
    cat "$diagnostics" >&2
    exit "$status"
fi
chmod 0640 "$snapshot"
mv -f "$snapshot" /var/lib/waakr-machine-journal/oom-kills.jsonl
COLLECTOR
    chown root:root "$LIBRARY/collect-oom-kills"
    chmod 0755 "$LIBRARY/collect-oom-kills"
    # Every version of the agent reads this path.
    ln -sfn "/var/lib/$reader/oom-kills.jsonl" "$CONFIG/oom-kills.jsonl"
    OOM_CRON="* * * * * $reader $LIBRARY/collect-oom-kills >/dev/null 2>&1"
    runuser -u "$reader" -- "$LIBRARY/collect-oom-kills" || echo "Could not read OOM kills from the kernel journal." >&2
}

read_cron() {
    if [ "$MODE" = system ]; then
        if [ -f "$CRON_FILE" ]; then
            cat "$CRON_FILE"
        fi
    elif ! LC_ALL=C crontab -l 2>"$TEMPORARY/crontab-error"; then
        grep -qi 'no crontab for' "$TEMPORARY/crontab-error" || fail "Cannot read the existing user crontab."
    fi
}

write_cron() {
    if [ "$MODE" = system ]; then
        local draft
        draft="$(mktemp "/etc/cron.d/.$NAME.XXXXXX")" || return 1
        install -m 0644 "$1" "$draft" && mv -f "$draft" "$CRON_FILE"
    else
        crontab - < "$1"
    fi
}

# Classify only the exact jobs of this installation. A custom task, a
# second installation, a wrapper or an unknown schedule blocks the switch.
split_cron() {
    local line file user="" suffix=" >/dev/null 2>&1" prefix job
    [ "$MODE" != system ] || user="$NAME "
    : > "$TEMPORARY/other"
    : > "$TEMPORARY/own"
    TICKS=0 RUNS=0 UPDATES=0 GUARDED=0
    while IFS= read -r line || [ -n "$line" ]; do
        file=other
        if [ "$line" = "$GUARD" ]; then
            GUARDED=1
            file=own
        elif [[ "$line" =~ ^[[:space:]]*# ]] || [ "$line" = "* * * * * root $LIBRARY/collect-oom-kills$suffix" ] \
            || [ "$line" = "* * * * * $NAME-journal $LIBRARY/collect-oom-kills$suffix" ]; then
            :
        elif [[ "$line" == */waakr-machine.phar* || "$line" == */pingpong-machine.phar* ]]; then
            fail "The PHP machine agent runs here. Remove it with --uninstall, then install again with the same key."
        elif [[ "$line" == *waakr-machine* || "$line" == *pingpong-machine* ]]; then
            [[ "$line" == *"$suffix" ]] || fail "Unknown machine job. No schedule changed."
            prefix="${line%"$suffix"}"
            if [[ "$prefix" == "* * * * * $user"* ]]; then
                prefix="${prefix#"* * * * * $user"}"
                job=tick
            elif [[ "$prefix" =~ ^([0-9]|[1-5][0-9])\ 4\ \*\ \*\ \*\  ]] && [[ "$prefix" == *" 4 * * * $user"* ]]; then
                prefix="${prefix#*" 4 * * * $user"}"
                job=self-update
            else
                fail "Unknown machine scheduler. No schedule changed."
            fi
            if [ "$job" = tick ] && [ "$prefix" = "$CONFIG_VAR=$CONF $ENTRY run" ]; then
                file=own
                RUNS=$((RUNS + 1))
            elif [ "$prefix" = "$CONFIG_VAR=$CONF $ENTRY $job" ]; then
                file=own
                if [ "$job" = tick ]; then TICKS=$((TICKS + 1)); else UPDATES=$((UPDATES + 1)); fi
            else
                fail "Unrecognised machine command. No schedule changed."
            fi
        fi
        printf '%s\n' "$line" >> "$TEMPORARY/$file"
    done < "$TEMPORARY/before"
    if [ "$((TICKS + RUNS))" -gt 1 ] || [ "$UPDATES" -gt 1 ]; then fail "Conflicting machine schedules."; fi
}

# The service, with everything it does not need taken away (protected), or
# as it was before v1.17.0 and still is for one account (plain). It reads
# /proc, the logs of apt and dpkg and the size of each disk, and writes only
# its own state. `apt list` needs /tmp, where every account may write. A
# private one would hide a disk mounted below it. Updates run from cron.
service_unit() {
    local user="" target=default.target type=simple
    if [ "$MODE" = system ]; then user="User=$NAME"; target=multi-user.target; fi
    if [ "$1" = protected ]; then type="exec"; fi
    cat <<UNIT
[Unit]
Description=Waakr machine agent
After=network-online.target

[Service]
Type=$type
$user
Environment=$CONFIG_VAR=$CONF
ExecStart=$ENTRY run
Restart=always
RestartSec=2
TimeoutStopSec=15
UMask=0027
NoNewPrivileges=yes
UNIT
    if [ "$1" = protected ]; then
        cat <<UNIT
ProtectSystem=strict
ReadWritePaths=$WRITABLE /tmp
ProtectHome=read-only
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
CapabilityBoundingSet=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UNIT
    fi
    printf '\n[Install]\nWantedBy=%s\n' "$target"
}

write_service() {
    local wanted=protected
    # The service manager of one account cannot take these rights away.
    if [ "$MODE" = user ]; then wanted=plain; fi
    service_unit plain > "$TEMPORARY/service.plain"
    service_unit "$wanted" > "$TEMPORARY/service"
    mkdir -p "$SERVICE_DIR"
    if [ ! -e "$SERVICE_DIR/$UNIT" ]; then
        install -m 0644 "$TEMPORARY/service" "$SERVICE_DIR/$UNIT"
        NEW_UNIT=1
    elif cmp -s "$TEMPORARY/service" "$SERVICE_DIR/$UNIT"; then
        :
    elif cmp -s "$TEMPORARY/service.plain" "$SERVICE_DIR/$UNIT" || [ "$CHOSEN" = service ]; then
        cp "$SERVICE_DIR/$UNIT" "$TEMPORARY/service.previous"
        if ! cmp -s "$TEMPORARY/service.plain" "$SERVICE_DIR/$UNIT"; then
            install -m 0644 "$SERVICE_DIR/$UNIT" "$LIBRARY/service.before"
        fi
        # From here on cron reports whenever the service does not run.
        if [ "$GUARDED" = 0 ]; then guard_service "$TEMPORARY/planned"; fi
        CHANGED_UNIT=1
        install -m 0644 "$TEMPORARY/service" "$SERVICE_DIR/$UNIT"
    else
        fail "$SERVICE_DIR/$UNIT differs from what this script writes. Move your changes to a drop-in (systemctl edit $UNIT) and run this again with --service, which replaces the file and keeps a copy in $LIBRARY/service.before."
    fi
    "${SYSTEMCTL[@]}" daemon-reload
}

# Whether the service keeps running: the same process, a second later. The
# tick that cron starts meanwhile can hold the lock, up to 42 seconds when
# collecting and sending are slow. systemd then tries again every two seconds,
# and that must not look like a service that cannot run.
service_runs() {
    local pid="" now
    for _ in {1..45}; do
        now="$("${SYSTEMCTL[@]}" show "$UNIT" -p MainPID --value)" || return 1
        if [ "$now" != 0 ] && [ "$now" = "$pid" ] && "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"; then return 0; fi
        pid="$now"
        sleep 1
    done
    return 1
}

restart_service() {
    # Failed starts of before must not count against this one.
    "${SYSTEMCTL[@]}" reset-failed "$UNIT" 2>/dev/null || true
    "${SYSTEMCTL[@]}" enable "$UNIT" && "${SYSTEMCTL[@]}" restart "$UNIT" && service_runs
}

start_service() {
    # An interrupted run can have left the service running as it was before.
    if [ "$CHANGED_UNIT" = 1 ] || [ "$GUARDED" = 1 ]; then
        restart_service && return 0
    else
        "${SYSTEMCTL[@]}" enable --now "$UNIT" && service_runs && return 0
    fi
    # A container can lack what the protection needs. Reporting matters more.
    if cmp -s "$TEMPORARY/service.plain" "$SERVICE_DIR/$UNIT"; then return 1; fi
    install -m 0644 "$TEMPORARY/service.plain" "$SERVICE_DIR/$UNIT"
    "${SYSTEMCTL[@]}" daemon-reload
    restart_service || return 1
    echo "The service does not start with all its protection here, as in some containers. It runs without, still not as root." >&2
}

stop_service() {
    local state
    "${SYSTEMCTL[@]}" disable --now "$UNIT" || return 1
    state="$("${SYSTEMCTL[@]}" show "$UNIT" -p ActiveState --value)" || return 1
    [ "$state" = inactive ] || [ "$state" = failed ]
}

cleanup() {
    local status=$? safe=1
    trap - EXIT
    set +e
    if [ "$status" -ne 0 ]; then
        if [ "$CHANGED_UNIT" = 1 ]; then
            install -m 0644 "$TEMPORARY/service.previous" "$SERVICE_DIR/$UNIT" && "${SYSTEMCTL[@]}" daemon-reload \
                && restart_service || safe=0
        fi
        if [ "$NEW_UNIT" = 1 ]; then
            stop_service && rm -f "$SERVICE_DIR/$UNIT" && "${SYSTEMCTL[@]}" daemon-reload || safe=0
        fi
        # A failed systemctl call can still have changed the running state.
        # Leave the locked cron tick in place until the outcome is known.
        if [ "$safe" = 0 ]; then
            echo "Service state unconfirmed. Review --check before retrying." >&2
        elif [ "$REPLACED" = 1 ]; then
            if read_cron > "$TEMPORARY/after" && cmp -s "$TEMPORARY/after" "$ACTIVE_SCHEDULE"; then
                write_cron "$TEMPORARY/before" || echo "Review the previous machine schedule." >&2
            else
                echo "Scheduler changed independently. Review it before retrying." >&2
            fi
        fi
    fi
    # The choices of an earlier attempt stay when this one did not replace them.
    if [ -f "$TEMPORARY/unfinished.json" ] && [ ! -e "$CONF" ]; then mv -f "$TEMPORARY/unfinished.json" "$CONF"; fi
    rm -rf "$TEMPORARY"
    exit "$status"
}

choose_scheduler() {
    local service_available=0
    if [ "$MODE" = system ]; then
        if [ -d /run/systemd/system ] && command -v systemctl >/dev/null; then service_available=1; fi
    elif command -v loginctl >/dev/null && [ "$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null || true)" = yes ] \
        && systemctl --user show-environment >/dev/null 2>&1; then
        service_available=1
    fi
    if [ "$SCHEDULER" = auto ]; then
        if [ "$GUARDED" = 1 ]; then SCHEDULER=service
        elif [ "$RUNS" = 1 ]; then SCHEDULER=cron-live
        elif [ "$TICKS" = 1 ]; then SCHEDULER=cron
        elif [ "$service_available" = 1 ]; then SCHEDULER=service
        else SCHEDULER=cron; fi
    fi
    if [ "$SCHEDULER" = service ] && [ "$service_available" != 1 ]; then
        fail "No persistent service manager available. Use --cron-live if the host allows a continuous process, or --cron for minute reporting only."
    fi
    if [ -e "$SERVICE_DIR/$UNIT" ]; then
        grep -Fxq "ExecStart=$ENTRY run" "$SERVICE_DIR/$UNIT" || fail "Unknown machine service."
        if ! { [ "$SCHEDULER" = service ] && [ "$TICKS" = "$GUARDED" ] && [ "$RUNS" = 0 ]; }; then fail "Multiple active machine schedules."; fi
        if [ "$ACTION" = install ] && [ "$GUARDED" = 0 ] && [ ! -f "$FRESH" ] && [ "$CHOSEN" != service ] && ! "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"; then
            fail "The service $UNIT is stopped. Run this again with --service to start it."
        fi
    elif [ "$service_available" = 1 ] && "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"; then
        fail "Another machine service is active."
    fi
    if [ "$MODE" = system ]; then
        local other=waakr-machine
        [ -d /etc/cron.d ] || fail "A daily update schedule requires cron.d."
        if [ "$service_available" = 1 ] && ! systemctl is-active --quiet cron.service && ! systemctl is-active --quiet crond.service; then
            fail "Cron is not running. Cannot guarantee the daily update check."
        fi
        [ "$NAME" != waakr-machine ] || other=pingpong-machine
        if [ -e "/etc/cron.d/$other" ] || [ -e "$SERVICE_DIR/$other.service" ]; then fail "Another machine installation exists."; fi
        if id "$NAME" >/dev/null 2>&1 && crontab -u "$NAME" -l 2>/dev/null | grep -Eq '(waakr|pingpong)-machine'; then
            fail "The system account has another machine schedule."
        fi
    fi
}

keep_schedule() {
    local next="${1:-$TEMPORARY/planned}"
    read_cron > "$TEMPORARY/recheck"
    cmp -s "$ACTIVE_SCHEDULE" "$TEMPORARY/recheck" || fail "The schedule changed during installation."
    if ! cmp -s "$next" "$ACTIVE_SCHEDULE"; then
        write_cron "$next"
        ACTIVE_SCHEDULE="$next"
        REPLACED=1
    fi
}

# Leave the current jobs intact until an atomic replacement is ready.
# Matching only our own commands also leaves the OOM exporter untouched.
wait_for_exit() {
    local uid process="$1" status
    if [ "$MODE" = system ]; then uid="$(id -u "$NAME")"; else uid="$(id -u)"; fi
    command -v pgrep >/dev/null || fail "Cannot verify the previous machine process."
    for _ in {1..15}; do
        if pgrep -u "$uid" -f "(^| )$process (run|tick|update|self-update|rollback)( |$)" >/dev/null; then
            sleep 1
        else
            status=$?
            [ "$status" = 1 ] || fail "Cannot inspect the previous machine process."
            return 0
        fi
    done
    fail "A machine job is still running."
}

cron_line() {
    local prefix=""
    if [ "$MODE" = system ]; then prefix="$NAME "; fi
    printf '* * * * * %s%s=%s %s %s >/dev/null 2>&1\n' "$prefix" "$CONFIG_VAR" "$CONF" "$ENTRY" "${1:-tick}"
}

# Cron starts this process again as soon as it is gone. Put the minute tick
# back first: the state lock holds it off while the process still runs, and
# an interrupted switch leaves a complete cron installation behind.
stop_run() {
    local uid pid
    if [ "$MODE" = system ]; then uid="$(id -u "$NAME")"; else uid="$(id -u)"; fi
    cp "$TEMPORARY/other" "$TEMPORARY/ticking"
    {
        cron_line
        grep -F "$ENTRY self-update " "$TEMPORARY/own"
    } >> "$TEMPORARY/ticking"
    keep_schedule "$TEMPORARY/ticking"
    for pid in $(pgrep -u "$uid" -f "^$ENTRY run$"); do
        kill "$pid" 2>/dev/null || true
    done
    wait_for_exit "$ENTRY"
    TICKS=1 RUNS=0
}

# A crash between exchanging cron and starting or stopping systemd must
# still leave a reporter. The daemon holds the same state lock as tick,
# so this fallback can only report while the daemon is absent.
guard_service() {
    cp "$TEMPORARY/other" "$TEMPORARY/guarded"
    {
        printf '%s\n' "$GUARD"
        cron_line
        grep -F "$ENTRY self-update " "$1"
    } >> "$TEMPORARY/guarded"
    keep_schedule "$TEMPORARY/guarded"
}

install_agent() {
    local prefix="" minute address command=configure existing=0 replace=0
    [ ! -L "$ENTRY" ] || existing=1
    # Before anything on the machine changes.
    if [ "$ACTION" = install ] && [ "$existing" = 0 ] && [ ! -f "$CONF" ] && [ -z "$KEY" ]; then
        fail "Set WAAKR_KEY to the machine key from Waakr: Servers, Add server."
    fi
    umask 077
    TEMPORARY="$(mktemp -d)"
    NEW_UNIT=0 CHANGED_UNIT=0 REPLACED=0
    trap cleanup EXIT
    unset WAAKR_KEY PINGPONG_KEY
    if [ "$ACTION" != check ]; then
        if [ "$MODE" = system ]; then
            if [ ! -d "$LIBRARY" ]; then install -d -m 0755 "$LIBRARY"; fi
        else
            mkdir -p "$LIBRARY"
        fi
        exec 9>"$LIBRARY/.install.lock"
        flock -n 9 || fail "A machine installer is already running."
    fi
    ACTIVE_SCHEDULE="$TEMPORARY/before"
    read_cron > "$ACTIVE_SCHEDULE"
    split_cron
    choose_scheduler

    if [ "$ACTION" = check ]; then
        printf 'Architecture %s\nMode %s\nConfiguration %s\nScheduler %s\nTicks from cron %d\nRuns from cron %d\nDaily updates %d\n' \
            "$(uname -m)" "$MODE" "$CONF" "$SCHEDULER" "$TICKS" "$RUNS" "$UPDATES"
        if [ "$existing" = 1 ]; then as_agent "$ENTRY" doctor; else echo "No machine agent installed."; fi
        return 0
    fi

    if [ "$existing" = 1 ] && [ "$((TICKS + RUNS))" = 0 ] && [ ! -e "$SERVICE_DIR/$UNIT" ] && [ ! -f "$FRESH" ] && [ "$CHOSEN" = auto ]; then
        fail "The agent is installed, but nothing starts it. Run this again with --service, --cron-live or --cron."
    fi
    if [ "$existing" = 0 ] && [ -f "$CONF" ] && [ ! -f "$FRESH" ]; then
        fail "Found $CONF without an agent. Remove what is left with --uninstall, then install again."
    fi
    if [ "$existing" = 1 ] && [ -n "${WAAKR_MACHINE_TAG:-}" ]; then
        fail "The agent is already installed, and WAAKR_MACHINE_TAG only chooses the version of a new installation."
    fi
    if [ -f "$CONF" ] && [ -n "$SKIP$UPDATES_OFF" ] && { [ "$existing" = 1 ] || [ ! -f "$FRESH" ] || [ -z "$KEY" ]; }; then
        fail "The agent already has its settings. Change skip and updates in $CONF instead."
    fi
    if [ "$ROTATE" = 1 ]; then
        if [ "$existing" = 0 ] || [ -z "$KEY" ]; then fail "Rotation requires an installed agent and a key."; fi
        command=rotate-key
    elif [ "$existing" = 0 ] && [ -f "$CONF" ] && [ -n "$KEY" ]; then
        # It stopped halfway before. Its choices stay, unless this run makes
        # new ones, and what was left out is never sent by accident.
        if [ -z "$SKIP$UPDATES_OFF$URL" ]; then
            command=rotate-key
        elif [ -z "$SKIP" ] && grep -q '"skip"' "$CONF"; then
            fail "The earlier attempt left parts out. Give --skip again as well, or start over with --uninstall."
        else
            replace=1
        fi
    fi

    if [ "$existing" = 0 ] || [ -n "$KEY" ]; then
        fetch_release
        if [ "$MODE" = system ]; then
            id "$NAME" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir "$STATE" --shell /usr/sbin/nologin "$NAME"
            if [ ! -d "$CONFIG" ]; then install -d -m 0750 -g "$NAME" "$CONFIG"; fi
            if [ ! -d "$STATE" ]; then install -d -m 0750 -o "$NAME" -g "$NAME" "$STATE"; fi
            if [ ! -d "$ROOT" ]; then install -d -m 0700 -o "$NAME" -g "$NAME" "$ROOT"; fi
        else
            mkdir -p "$CONFIG" "$ROOT"
        fi
        if [ "$replace" = 1 ]; then
            mv -f "$CONF" "$TEMPORARY/unfinished.json"
            echo "This replaces the settings of the attempt that did not finish. Give every option again, also --url and --no-updates."
        fi
        if [ ! -f "$CONF" ]; then : > "$FRESH"; fi
        WAAKR_MACHINE_CONFIG="$CONF" WAAKR_INSTALL_MODE="$MODE" WAAKR_KEY="$KEY" WAAKR_URL="$URL" \
            WAAKR_SKIP="$SKIP" WAAKR_UPDATES="$UPDATES_OFF" "$VERIFIED" "$command"
        if [ "$existing" = 0 ]; then
            if [ "$MODE" = system ]; then
                chown "root:$NAME" "$CONF"
                chmod 0640 "$CONF"
            fi
            as_agent "$VERIFIED" install-release
        fi
    fi
    if [ "$MODE" = system ]; then
        # The configuration can name another folder for the state.
        WRITABLE="$(sed -nE 's/.*"state_dir"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p' "$CONF")"
        WRITABLE="${WRITABLE//\\/}"
        WRITABLE="${WRITABLE:-$STATE}"
        if [ ! -d "$WRITABLE" ]; then install -d -m 0750 -o "$NAME" -g "$NAME" "$WRITABLE"; fi
    fi
    as_agent "$ENTRY" doctor

    cp "$TEMPORARY/other" "$TEMPORARY/planned"
    if [ "$MODE" = system ]; then
        prefix="$NAME "
        # Versions before 1.1.0 added a `du` that could read every file.
        rm -f "$LIBRARY/du"
        install_oom
        # Versions before 1.16.0 ran the collector as root.
        grep -Fvx -e "* * * * * root $LIBRARY/collect-oom-kills >/dev/null 2>&1" \
            -e "* * * * * $NAME-journal $LIBRARY/collect-oom-kills >/dev/null 2>&1" "$TEMPORARY/other" > "$TEMPORARY/planned" || true
        if [ -n "$OOM_CRON" ]; then printf '%s\n' "$OOM_CRON" >> "$TEMPORARY/planned"; fi
    fi
    case "$SCHEDULER" in
        cron) cron_line >> "$TEMPORARY/planned" ;;
        cron-live) cron_line run >> "$TEMPORARY/planned" ;;
    esac
    minute="$(awk '/ self-update / {print $1; exit}' "$TEMPORARY/own")"
    minute="${minute:-$((RANDOM % 60))}"
    printf '%s 4 * * * %s%s=%s %s self-update >/dev/null 2>&1\n' "$minute" "$prefix" "$CONFIG_VAR" "$CONF" "$ENTRY" >> "$TEMPORARY/planned"

    if [ "$RUNS" = 1 ] && [ "$SCHEDULER" != cron-live ]; then stop_run; fi
    if [ "$SCHEDULER" = service ]; then
        if [ "$TICKS" = 1 ] && [ "$GUARDED" = 0 ]; then guard_service "$TEMPORARY/planned"; fi
        write_service
        start_service || fail "Cannot verify the machine service started."
    fi
    keep_schedule
    REPLACED=0 NEW_UNIT=0 CHANGED_UNIT=0
    rm -f "$FRESH"
    if [ "$existing" = 1 ]; then
        if grep -Eq '"updates"[[:space:]]*:[[:space:]]*false' "$CONF"; then address="Automatic updates are off."
        else address="It looks for a new one by itself, once a day."; fi
        echo "The Waakr machine agent stays at version $(as_agent "$ENTRY" version). $address"
        address="$(sed -nE 's/.*"url"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p' "$CONF")"
        address="${address//\\/}"
        if [ -n "$URL" ] && [ "${URL%/}" != "${address%/}" ]; then
            echo "It keeps reporting to $address. To change that, edit url in $CONF." >&2
        fi
        return 0
    fi
    case "$SCHEDULER" in
        service) echo "Installed the Waakr machine agent as the service $UNIT." ;;
        cron-live) echo "Installed the Waakr machine agent. Cron starts it at the next minute and again whenever it is gone." ;;
        cron) echo "Installed the Waakr machine agent. Cron runs it once a minute, without live readings." ;;
    esac
    echo "The server shows its first readings in Waakr within a minute or two."
}

# Everything below, up to the end of uninstall_one, undoes an installation.
# Each step leaves things so that --uninstall can run again after a failure.
uninstall_paths() {
    NAME="$1"
    if [ "$(id -u)" -eq 0 ]; then
        LIBRARY="/usr/local/lib/$NAME" CONFIG="/etc/$NAME" STATE="/var/lib/$NAME"
        CRON_FILE="/etc/cron.d/$NAME"
        UNIT_FILE="/etc/systemd/system/$NAME.service"
        SYSTEMCTL=(systemctl)
        ACCOUNT="$NAME"
    else
        LIBRARY="$HOME/.local/lib/$NAME" CONFIG="$HOME/.config/$NAME" STATE="$HOME/.local/state/$NAME"
        CRON_FILE=""
        UNIT_FILE="$HOME/.config/systemd/user/$NAME.service"
        SYSTEMCTL=(systemctl --user)
        ACCOUNT="$(id -un)"
    fi
}

uninstall_read_cron() {
    if [ -n "$CRON_FILE" ]; then
        cat "$CRON_FILE" 2>/dev/null || true
    elif command -v crontab >/dev/null; then
        crontab -l 2>/dev/null || true
    fi
}

# Every job of ours runs a file in the library, so a line that does not name
# it belongs to someone else and stays.
uninstall_schedule() {
    local before rest
    before="$(uninstall_read_cron)"
    [[ "$before" == *"$LIBRARY/"* ]] || return 0
    rest="$(printf '%s\n' "$before" | grep -Fv -e "$LIBRARY/" -e "# Temporary $NAME service handover" \
        -e '# The machine agent of Waakr: https://github.com/' \
        -e '# The machine agent of PingPong: https://github.com/' || true)"
    if [ -z "$CRON_FILE" ]; then
        printf '%s' "${rest:+$rest$'\n'}" | crontab -
    elif [ -z "${rest//[[:space:]]/}" ]; then
        rm -f "$CRON_FILE"
    else
        printf '%s\n' "$rest" > "$CRON_FILE"
        echo "Kept $CRON_FILE, it holds jobs this script did not add."
    fi
    FOUND=1
}

uninstall_processes() {
    local pids
    if [ -e "$UNIT_FILE" ]; then
        "${SYSTEMCTL[@]}" disable --now "$NAME.service" \
            || fail "Cannot stop $NAME.service, so its files stay. Stop it and run --uninstall again."
        rm -f "$UNIT_FILE"
        "${SYSTEMCTL[@]}" daemon-reload
        FOUND=1
    fi
    if [ ! -d "$LIBRARY" ] || ! id "$ACCOUNT" >/dev/null 2>&1; then return 0; fi
    if ! command -v pgrep >/dev/null; then
        echo "Cannot look for a running agent without pgrep. One that runs from cron stops at the next reboot." >&2
        return 0
    fi
    for _ in {1..15}; do
        pids="$(pgrep -u "$(id -u "$ACCOUNT")" -f "(^| )$LIBRARY/[^ ]+ (run|tick|update|self-update|rollback)( |$)" || true)"
        [ -n "$pids" ] || return 0
        # shellcheck disable=SC2086 # One argument per process id.
        kill $pids 2>/dev/null || true
        sleep 1
    done
    fail "The machine agent is still running, so its files stay. Run --uninstall again."
}

# An operator can keep the configuration or the state elsewhere. Name such a
# path instead of deleting something this script did not create.
uninstall_name_leftovers() {
    local file custom
    file="$({ uninstall_read_cron; cat "$UNIT_FILE" 2>/dev/null || true; } \
        | grep -F "$LIBRARY/" -B 2 | sed -nE 's/.*(WAAKR|PINGPONG)_MACHINE_CONFIG=([^ ]+).*/\2/p' | head -n 1 || true)"
    file="${file:-$CONFIG/config.json}"
    [ -f "$file" ] || return 0
    if [ "$file" != "$CONFIG/config.json" ]; then echo "Left $file in place. It holds the machine key."; fi
    custom="$(sed -nE 's/.*"state_dir"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p' "$file")"
    if [ -n "$custom" ] && [ "${custom%/}" != "$STATE" ]; then echo "Left $custom in place. The agent kept its state there."; fi
}

uninstall_files() {
    local path account
    local -a paths=("$LIBRARY" "$CONFIG" "$STATE")
    if [ "$(id -u)" -eq 0 ]; then paths+=("/var/lib/$NAME-journal"); fi
    for path in "${paths[@]}"; do
        if [ -e "$path" ]; then
            rm -rf "$path"
            echo "Removed $path"
            FOUND=1
        fi
    done
    [ "$(id -u)" -eq 0 ] || return 0
    for account in "$NAME-journal" "$ACCOUNT"; do
        id "$account" >/dev/null 2>&1 || continue
        # The collector stops by itself within seconds.
        for _ in {1..10}; do pgrep -u "$account" >/dev/null 2>&1 || break; sleep 1; done
        userdel "$account"
        echo "Removed the system user $account"
        FOUND=1
    done
}

# The schedule goes first, so cron cannot start the agent again meanwhile.
uninstall_one() {
    uninstall_paths "$1"
    uninstall_name_leftovers
    uninstall_schedule
    uninstall_processes
    uninstall_files
}

uninstall() {
    if [ "$(id -u)" -ne 0 ] && [[ "${HOME:-}" != /?* ]]; then fail "Set HOME to the account that installed the agent."; fi
    FOUND=0
    uninstall_one waakr-machine
    uninstall_one pingpong-machine
    if [ "$FOUND" = 0 ]; then
        echo "No machine agent found for $(id -un). Run this as the account that installed it."
    else
        echo "Removed the machine agent. Revoke its key in Waakr, or Waakr reports this machine as silent."
    fi
}

if [ "$ACTION" = uninstall ]; then
    uninstall
else
    resolve_paths
    install_agent
fi
