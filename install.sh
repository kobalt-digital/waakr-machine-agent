#!/usr/bin/env bash
#
# Installs the machine agent of Waakr, or updates its key.
#
#   curl -fsSL https://api.waakr.com/server/install.sh | sudo WAAKR_URL=https://ping.waakr.com WAAKR_KEY=waakr_machine_... bash
#
# Waakr serves a short script that sets WAAKR_URL and runs this one.
# Run directly, pass --key and use --url only to override the destination.
#
# As root (a Forge server) it installs for the whole machine: a system user
# waakr-machine runs it from cron every minute. Nothing runs as root after
# this script ends. Without root (shared hosting) it installs for you alone,
# in your home directory and your crontab.
#
# The key can also come from WAAKR_KEY, so it stays out of your shell
# history.
#
# --uninstall removes everything this script installed for the account that
# runs it. It needs no key.

set -euo pipefail

# Plain `su` keeps the PATH of the regular account, without the folders that
# hold useradd and runuser.
if [ "$(id -u)" -eq 0 ]; then
    PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"
fi

# The phar of the newest release, never of a branch: what reaches a server
# is what someone released.
BASE="${WAAKR_DIST:-${PINGPONG_DIST:-https://github.com/kobalt-digital/waakr-agent/releases/latest/download}}"
URL="${WAAKR_URL:-${PINGPONG_URL:-}}"
KEY="${WAAKR_KEY:-${PINGPONG_KEY:-}}"
PHP="${WAAKR_PHP:-${PINGPONG_PHP:-}}"

GO_ACTION="" SCHEDULER=auto CONFIRMED="" ROTATE=0 UNINSTALL=0
while [ $# -gt 0 ]; do
    case "$1" in
        --go) GO_ACTION=go; shift ;;
        --migrate-go) GO_ACTION=migrate; shift ;;
        --check) GO_ACTION=check; shift ;;
        --restore-php) GO_ACTION=restore; shift ;;
        --confirmed-slot) CONFIRMED="${2:?--confirmed-slot needs a UTC minute}"; shift 2 ;;
        --cron) SCHEDULER=cron; shift ;;
        --cron-live) SCHEDULER=cron-live; shift ;;
        --service) SCHEDULER=service; shift ;;
        --rotate-key) ROTATE=1; shift ;;
        --uninstall) UNINSTALL=1; shift ;;
        --url) URL="${2:?--url needs a destination}"; shift 2 ;;
        --key) KEY="$2"; shift 2 ;;
        --php) PHP="$2"; shift 2 ;;
        *) echo "Unknown option $1" >&2; exit 1 ;;
    esac
done

# The kernel's list of killed processes is in the system journal, which the
# agent may not read. A second account may, and does nothing else: it runs
# only this script, which the agent cannot change. The agent gets the few
# matching lines, never the journal.
install_oom() {
    OOM_CRON=""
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

# The Go rollout is explicit until the installer pin has passed its rollout.
# Both the verification key and the installer are pinned by the release tag.
go_fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

go_paths() {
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
        || { [ "$MODE" = user ] && [ ! -f "$first" ] && [ -f "$HOME/.local/lib/pingpong-machine/pingpong-machine.phar" ]; }; then
        NAME=pingpong-machine
    fi
    if [ "$MODE" = system ]; then
        LIBRARY="/usr/local/lib/$NAME"
        PHP_FILE="$LIBRARY/agent/$NAME.phar"
        STATE="/var/lib/$NAME"
        CRON_FILE="/etc/cron.d/$NAME"
    else
        LIBRARY="$HOME/.local/lib/$NAME"
        PHP_FILE="$LIBRARY/$NAME.phar"
        STATE="$HOME/.local/state/$NAME"
        CRON_FILE=""
    fi
    CONFIG="$homebase/$NAME"
    CONF="${WAAKR_MACHINE_CONFIG:-${PINGPONG_MACHINE_CONFIG:-$CONFIG/config.json}}"
    GO_ROOT="$LIBRARY/go"
    ENTRY="$GO_ROOT/waakr-machine"
    UNIT="$NAME.service"
    FRESH="$LIBRARY/.installing-go"
    GUARD="# Temporary $NAME service handover"
    if [ -z "$GO_ACTION" ] && { [ -L "$ENTRY" ] || [ -e "$SERVICE_DIR/$UNIT" ]; }; then
        GO_ACTION=go
    fi
    if [ -n "$GO_ACTION" ]; then
        if [ -n "${WAAKR_MACHINE_CONFIG:-}" ] && [ -n "${PINGPONG_MACHINE_CONFIG:-}" ] && [ "$WAAKR_MACHINE_CONFIG" != "$PINGPONG_MACHINE_CONFIG" ]; then
            go_fail "Two different configuration overrides found."
        fi
        if [ -f "$first" ] && [ -f "$second" ]; then
            go_fail "Two machine installations found. Resolve the active scheduler first."
        fi
        for path in "$CONF" "$LIBRARY" "$SERVICE_DIR" "$STATE"; do
            if ! { [[ "$path" =~ ^/[A-Za-z0-9._/-]+$ ]] && [[ "$path" != */../* ]]; }; then go_fail "Unsupported machine installation path."; fi
        done
        [ ! -L "$CONF" ] || go_fail "A symlinked configuration needs a manual check."
        if [ "$MODE" = system ] && [ "$CONF" != "$CONFIG/config.json" ] && [ ! -f "$CONF" ]; then
            go_fail "Configure the custom system account before installation."
        fi
    fi
}

go_user() {
    if [ "$MODE" = system ]; then
        runuser -u "$NAME" -- env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$STATE" \
            "$CONFIG_VAR=$CONF" WAAKR_INSTALL_ROOT="$GO_ROOT" WAAKR_RELEASE_DIR="$TEMPORARY/dist" \
            WAAKR_CONFIRMED_SLOT="$CONFIRMED" "$@"
    else
        env "$CONFIG_VAR=$CONF" WAAKR_INSTALL_ROOT="$GO_ROOT" WAAKR_RELEASE_DIR="$TEMPORARY/dist" \
            WAAKR_CONFIRMED_SLOT="$CONFIRMED" "$@"
    fi
}

go_fetch() {
    local cpu release item sha version
    case "$(uname -m)" in
        x86_64|amd64) cpu=amd64 ;;
        aarch64|arm64) cpu=arm64 ;;
        *) go_fail "No machine release for this CPU." ;;
    esac
    [ "$(uname -s)" = Linux ] || go_fail "The machine service runs on Linux."
    [[ "$BASE" == https://* ]] || go_fail "A release source must use HTTPS."
    if [ -n "${WAAKR_MACHINE_TAG:-}" ]; then
        [[ "$WAAKR_MACHINE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || go_fail "Invalid machine release tag."
        BASE="https://github.com/kobalt-digital/waakr-agent/releases/download/$WAAKR_MACHINE_TAG"
    fi
    release="$TEMPORARY/dist"
    mkdir "$release"
    cat > "$TEMPORARY/release.pub" <<'WAAKR_PUBLIC'
-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEABZjFrk1UyP30/GETikhs3MM8J7wd3dMnmgGdsuv1K+A=
-----END PUBLIC KEY-----
WAAKR_PUBLIC
    for item in waakr-machine.manifest waakr-machine.manifest.sig; do
        curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
            --max-time 45 --max-filesize 1024 "$BASE/$item" -o "$release/$item"
    done
    openssl pkeyutl -verify -rawin -pubin -inkey "$TEMPORARY/release.pub" \
        -in "$release/waakr-machine.manifest" -sigfile "$release/waakr-machine.manifest.sig" >/dev/null \
        || go_fail "Machine release signature rejected."
    read -r item version < "$release/waakr-machine.manifest"
    if ! { [ "$item" = waakr-machine ] && [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; }; then go_fail "Invalid machine release."; fi
    [ -z "${WAAKR_MACHINE_TAG:-}" ] || [ "v$version" = "$WAAKR_MACHINE_TAG" ] || go_fail "Wrong tagged release."
    item="waakr-machine-linux-$cpu"
    sha="$(awk -v file="$item" 'NF == 2 && $2 == file { print $1 }' "$release/waakr-machine.manifest")"
    [[ "$sha" =~ ^[0-9a-f]{64}$ ]] || go_fail "No verified machine asset for this CPU."
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
        --max-time 90 --max-filesize 33554432 "$BASE/$item" -o "$release/$item"
    (cd "$release" && printf '%s  %s\n' "$sha" "$item" | sha256sum --check --quiet -)
    VERIFIED="$release/$item"
    chmod 0755 "$VERIFIED"
    [ "$(timeout 10 "$VERIFIED" version)" = "$version" ] || go_fail "Wrong executable version."
    if [ "$MODE" = system ]; then
        # The unprivileged process may traverse the directory and read the
        # signed assets. Scheduler backups remain readable only by root.
        chmod 0711 "$TEMPORARY"
        chmod 0755 "$release"
        chmod 0644 "$release/waakr-machine.manifest" "$release/waakr-machine.manifest.sig"
    fi
}

go_read_cron() {
    if [ "$MODE" = system ]; then
        if [ -f "$CRON_FILE" ]; then
            cat "$CRON_FILE"
        fi
    elif ! LC_ALL=C crontab -l 2>"$TEMPORARY/crontab-error"; then
        grep -qi 'no crontab for' "$TEMPORARY/crontab-error" || go_fail "Cannot read the existing user crontab."
    fi
}

go_write_cron() {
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
go_split_cron() {
    local line own user="" suffix=" >/dev/null 2>&1" prefix php_cmd go_cmd job
    [ "$MODE" != system ] || user="$NAME "
    : > "$TEMPORARY/other"
    : > "$TEMPORARY/php"
    : > "$TEMPORARY/go"
    PHP_TICKS=0 PHP_UPDATES=0 GO_TICKS=0 GO_RUNS=0 GO_UPDATES=0 GUARDED=0
    while IFS= read -r line || [ -n "$line" ]; do
        own=other
        if [ "$line" = "$GUARD" ]; then
            GUARDED=1
            own=go
        elif [[ "$line" =~ ^[[:space:]]*# ]] || [ "$line" = "* * * * * root $LIBRARY/collect-oom-kills$suffix" ] \
            || [ "$line" = "* * * * * $NAME-journal $LIBRARY/collect-oom-kills$suffix" ]; then
            :
        elif [[ "$line" == *waakr-machine* || "$line" == *pingpong-machine* ]]; then
            [[ "$line" == *"$suffix" ]] || go_fail "Unknown machine job. No schedule changed."
            prefix="${line%"$suffix"}"
            if [[ "$prefix" == "* * * * * $user"* ]]; then
                prefix="${prefix#"* * * * * $user"}"
                job=tick
            elif [[ "$prefix" =~ ^([0-9]|[1-5][0-9])\ 4\ \*\ \*\ \*\  ]] && [[ "$prefix" == *" 4 * * * $user"* ]]; then
                prefix="${prefix#*" 4 * * * $user"}"
                job=self-update
            else
                go_fail "Unknown machine scheduler. No schedule changed."
            fi
            # Older schedulers still use this one obsolete tick option.
            if [ "$job" = tick ] && [[ "$prefix" == *" $PHP_FILE tick --without-sites" ]]; then
                prefix="${prefix% --without-sites}"
            fi
            php_cmd="${prefix%" $PHP_FILE $job"}"
            php_cmd="${php_cmd#"WAAKR_MACHINE_CONFIG=$CONF "}"
            php_cmd="${php_cmd#"PINGPONG_MACHINE_CONFIG=$CONF "}"
            go_cmd="$CONFIG_VAR=$CONF $ENTRY $job"
            if [ "$job" = tick ] && [ "$prefix" = "$CONFIG_VAR=$CONF $ENTRY run" ]; then
                own=go
                GO_RUNS=$((GO_RUNS + 1))
            elif [ "$prefix" = "$go_cmd" ]; then
                own=go
                if [ "$job" = tick ]; then GO_TICKS=$((GO_TICKS + 1)); else GO_UPDATES=$((GO_UPDATES + 1)); fi
            elif [[ "$prefix" == *" $PHP_FILE $job" ]] && [[ "$php_cmd" =~ ^(/[-A-Za-z0-9._/]+/)?php[0-9.]*$ ]]; then
                if [ "$CONF" != "$CONFIG/config.json" ] && [[ "$prefix" != "$CONFIG_VAR=$CONF "* ]]; then
                    go_fail "The custom configuration differs from the active job."
                fi
                own=php
                if [ "$job" = tick ]; then PHP_TICKS=$((PHP_TICKS + 1)); else PHP_UPDATES=$((PHP_UPDATES + 1)); fi
            else
                go_fail "Unrecognised machine command. No schedule changed."
            fi
        fi
        printf '%s\n' "$line" >> "$TEMPORARY/$own"
    done < "$TEMPORARY/before"
    if ! { [ "$((PHP_TICKS + GO_TICKS + GO_RUNS))" -le 1 ] && [ "$((PHP_UPDATES + GO_UPDATES))" -le 1 ]; }; then go_fail "Conflicting machine schedules."; fi
}

go_service() {
    local user="" target=default.target
    if [ "$MODE" = system ]; then user="User=$NAME"; target=multi-user.target; fi
    cat > "$TEMPORARY/service" <<UNIT
[Unit]
Description=Waakr machine agent
After=network-online.target

[Service]
Type=simple
$user
Environment=$CONFIG_VAR=$CONF
ExecStart=$ENTRY run
Restart=always
RestartSec=2
TimeoutStopSec=15
UMask=0027
NoNewPrivileges=yes

[Install]
WantedBy=$target
UNIT
    mkdir -p "$SERVICE_DIR"
    if [ -e "$SERVICE_DIR/$UNIT" ]; then
        cmp -s "$TEMPORARY/service" "$SERVICE_DIR/$UNIT" || go_fail "An unknown service already uses this name."
    else
        install -m 0644 "$TEMPORARY/service" "$SERVICE_DIR/$UNIT"
        NEW_UNIT=1
    fi
    "${SYSTEMCTL[@]}" daemon-reload
}

go_start_service() {
    "${SYSTEMCTL[@]}" enable --now "$UNIT" && "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"
}

go_stop_service() {
    local state
    "${SYSTEMCTL[@]}" disable --now "$UNIT" || return 1
    state="$("${SYSTEMCTL[@]}" show "$UNIT" -p ActiveState --value)" || return 1
    [ "$state" = inactive ] || [ "$state" = failed ]
}

go_cleanup() {
    local status=$? safe=1
    trap - EXIT
    set +e
    if [ "$status" -ne 0 ]; then
        if [ "$RESTORE_UNIT" = 1 ]; then
            if [ ! -e "$SERVICE_DIR/$UNIT" ]; then mv "$BACKUP/service" "$SERVICE_DIR/$UNIT" || safe=0; fi
            [ "$safe" = 1 ] && "${SYSTEMCTL[@]}" daemon-reload && go_start_service || safe=0
        fi
        if [ "$NEW_UNIT" = 1 ]; then
            go_stop_service && rm -f "$SERVICE_DIR/$UNIT" && "${SYSTEMCTL[@]}" daemon-reload || safe=0
        fi
        # A failed systemctl call can still have changed the running state.
        # Leave the locked Go fallback in place until the outcome is known.
        if [ "$safe" = 0 ]; then
            echo "Service state unconfirmed. Review --check before retrying. Do not start PHP." >&2
        elif [ "$REPLACED" = 1 ]; then
            if go_read_cron > "$TEMPORARY/after" && cmp -s "$TEMPORARY/after" "$ACTIVE_SCHEDULE"; then
                go_write_cron "$TEMPORARY/before" || echo "Review the previous machine schedule." >&2
            else
                echo "Scheduler changed independently. Review it before retrying." >&2
            fi
        fi
    fi
    rm -rf "$TEMPORARY"
    exit "$status"
}

go_choose_scheduler() {
    local service_available=0
    if [ "$MODE" = system ]; then
        if [ -d /run/systemd/system ] && command -v systemctl >/dev/null; then service_available=1; fi
    elif command -v loginctl >/dev/null && [ "$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null || true)" = yes ] \
        && systemctl --user show-environment >/dev/null 2>&1; then
        service_available=1
    fi
    if [ "$SCHEDULER" = auto ]; then
        if [ "$GUARDED" = 1 ]; then SCHEDULER=service
        elif [ "$GO_RUNS" = 1 ]; then SCHEDULER=cron-live
        elif [ "$GO_TICKS" = 1 ]; then SCHEDULER=cron
        elif [ "$service_available" = 1 ]; then SCHEDULER=service
        else SCHEDULER=cron; fi
    fi
    if [ "$SCHEDULER" = service ] && [ "$service_available" != 1 ]; then
        go_fail "No persistent service manager available. Use --cron-live if the host allows a continuous process, or --cron for minute reporting only."
    fi
    if [ -e "$SERVICE_DIR/$UNIT" ]; then
        grep -Fxq "ExecStart=$ENTRY run" "$SERVICE_DIR/$UNIT" || go_fail "Unknown machine service."
        if ! { [ "$SCHEDULER" = service ] && [ "$GO_TICKS" = "$GUARDED" ] && [ "$((GO_RUNS + PHP_TICKS))" = 0 ]; }; then go_fail "Multiple active machine schedules."; fi
        if [ "$GO_ACTION" = go ] && [ "$GUARDED" = 0 ] && [ ! -f "$FRESH" ] && ! "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"; then
            go_fail "An inactive service needs a schedule review before activation."
        fi
    elif [ "$service_available" = 1 ] && "${SYSTEMCTL[@]}" is-active --quiet "$UNIT"; then
        go_fail "Another machine service is active."
    fi
    if [ "$MODE" = system ]; then
        local other=waakr-machine
        [ -d /etc/cron.d ] || go_fail "A daily update schedule requires cron.d."
        if [ "$service_available" = 1 ] && ! systemctl is-active --quiet cron.service && ! systemctl is-active --quiet crond.service; then
            go_fail "Cron is not running. Cannot guarantee the daily update check."
        fi
        [ "$NAME" != waakr-machine ] || other=pingpong-machine
        if [ -e "/etc/cron.d/$other" ] || [ -e "$SERVICE_DIR/$other.service" ]; then go_fail "Another machine installation exists."; fi
        if id "$NAME" >/dev/null 2>&1 && crontab -u "$NAME" -l 2>/dev/null | grep -Eq '(waakr|pingpong)-machine'; then
            go_fail "The system account has another machine schedule."
        fi
    fi
}

go_keep_schedule() {
    local next="${1:-$TEMPORARY/planned}"
    go_read_cron > "$TEMPORARY/recheck"
    cmp -s "$ACTIVE_SCHEDULE" "$TEMPORARY/recheck" || go_fail "The schedule changed during installation."
    if ! cmp -s "$next" "$ACTIVE_SCHEDULE"; then
        go_write_cron "$next"
        ACTIVE_SCHEDULE="$next"
        REPLACED=1
    fi
}

# Leave the current jobs intact until an atomic replacement is ready.
# Matching only our own commands also leaves the OOM exporter untouched.
go_drain() {
    local uid process="$1" status
    if [ "$MODE" = system ]; then uid="$(id -u "$NAME")"; else uid="$(id -u)"; fi
    command -v pgrep >/dev/null || go_fail "Cannot verify the previous machine process."
    for _ in {1..15}; do
        if pgrep -u "$uid" -f "(^| )$process (run|tick|self-update|rollback)( |$)" >/dev/null; then
            sleep 1
        else
            status=$?
            [ "$status" = 1 ] || go_fail "Cannot inspect the previous machine process."
            return 0
        fi
    done
    go_fail "A machine job is still running."
}

go_check_slot() {
    local now
    now="$(date +%s)"
    [ "$CONFIRMED" = "$((now / 60))" ] || go_fail "Confirm the current UTC minute in Waakr before switching."
    [ "$((now % 60))" -lt 50 ] || go_fail "Too close to the next tick. Confirm the next minute before switching."
}

go_tick_line() {
    local prefix=""
    if [ "$MODE" = system ]; then prefix="$NAME "; fi
    printf '* * * * * %s%s=%s %s %s >/dev/null 2>&1\n' "$prefix" "$CONFIG_VAR" "$CONF" "$ENTRY" "${1:-tick}"
}

# Cron starts this process again as soon as it is gone. Put the minute tick
# back first: the state lock holds it off while the process still runs, and
# an interrupted switch leaves a complete cron installation behind.
go_stop_run() {
    local uid pid
    if [ "$MODE" = system ]; then uid="$(id -u "$NAME")"; else uid="$(id -u)"; fi
    cp "$TEMPORARY/other" "$TEMPORARY/ticking"
    {
        go_tick_line
        grep -F "$ENTRY self-update " "$TEMPORARY/go"
    } >> "$TEMPORARY/ticking"
    go_keep_schedule "$TEMPORARY/ticking"
    for pid in $(pgrep -u "$uid" -f "^$ENTRY run$"); do
        kill "$pid" 2>/dev/null || true
    done
    go_drain "$ENTRY"
    GO_TICKS=1 GO_RUNS=0
}

# A crash between exchanging cron and starting or stopping systemd must
# still leave a reporter. The daemon holds the same state lock as tick,
# so this fallback can only report while the daemon is absent.
go_guard_service() {
    cp "$TEMPORARY/other" "$TEMPORARY/guarded"
    {
        printf '%s\n' "$GUARD"
        go_tick_line
        grep -F "$ENTRY self-update " "$1"
    } >> "$TEMPORARY/guarded"
    if [ "$GO_ACTION" != go ]; then go_check_slot; fi
    go_keep_schedule "$TEMPORARY/guarded"
}

go_restore_php() {
    if ! { [ -s "$BACKUP/cron" ] && [ -f "$PHP_FILE" ] && [ "$PHP_TICKS" = 0 ]; }; then go_fail "No previous PHP installation is available."; fi
    go_check_slot
    go_user "$ENTRY" confirm-restore
    if [ "$GO_RUNS" = 1 ]; then go_stop_run; fi
    cat "$TEMPORARY/other" "$BACKUP/cron" > "$TEMPORARY/planned"
    if [ -e "$SERVICE_DIR/$UNIT" ]; then
        go_guard_service "$TEMPORARY/go"
        RESTORE_UNIT=1
        go_stop_service || go_fail "Cannot verify the machine service stopped."
    fi
    go_drain "$ENTRY"
    if [ -e "$SERVICE_DIR/$UNIT" ]; then
        mv "$SERVICE_DIR/$UNIT" "$BACKUP/service"
        "${SYSTEMCTL[@]}" daemon-reload
    fi
    go_check_slot
    go_keep_schedule
    REPLACED=0 RESTORE_UNIT=0
    echo "The original PHP scheduler resumes next minute with the latest state."
}

go_install() {
    umask 077
    TEMPORARY="$(mktemp -d)"
    NEW_UNIT=0 REPLACED=0 RESTORE_UNIT=0
    trap go_cleanup EXIT
    unset WAAKR_KEY PINGPONG_KEY
    local prefix="" minute command existing=0
    BACKUP="$LIBRARY/.before-go"
    if [ "$GO_ACTION" != check ]; then
        if [ "$MODE" = system ]; then
            if [ ! -d "$LIBRARY" ]; then install -d -m 0755 "$LIBRARY"; fi
        else
            mkdir -p "$LIBRARY"
        fi
        exec 9>"$LIBRARY/.install.lock"
        flock -n 9 || go_fail "A machine installer is already running."
    fi
    ACTIVE_SCHEDULE="$TEMPORARY/before"
    go_read_cron > "$ACTIVE_SCHEDULE"
    go_split_cron
    go_choose_scheduler
    [ ! -L "$ENTRY" ] || existing=1

    if [ "$GO_ACTION" = check ]; then
        printf 'Architecture %s\n' "$(uname -m)"
        printf 'Mode %s\nConfiguration %s\nScheduler %s\nPHP ticks %d\nPHP updates %d\nGo ticks %d\nGo runs %d\nGo updates %d\n' \
            "$MODE" "$CONF" "$SCHEDULER" "$PHP_TICKS" "$PHP_UPDATES" "$GO_TICKS" "$GO_RUNS" "$GO_UPDATES"
        if [ "$existing" = 1 ]; then go_user "$ENTRY" doctor; fi
        return 0
    fi
    if [ "$GO_ACTION" = restore ]; then go_restore_php; return; fi
    if [ "$GO_ACTION" = go ] && [ "$existing" = 1 ] && [ "$((GO_TICKS + GO_RUNS))" = 0 ] && [ ! -e "$SERVICE_DIR/$UNIT" ] && [ ! -f "$FRESH" ]; then
        go_fail "An inactive installation needs a schedule review before activation."
    fi
    if [ "$GO_ACTION" = migrate ]; then
        if ! { [ "$PHP_TICKS" = 1 ] && [ -s "$CONF" ] && [ -f "$PHP_FILE" ]; }; then go_fail "Exactly one active PHP installation is required."; fi
        go_check_slot
    elif [ "$PHP_TICKS" != 0 ] || [ "$PHP_UPDATES" != 0 ] || { [ "$existing" = 0 ] && [ -f "$CONF" ] && [ ! -f "$FRESH" ]; }; then
        go_fail "Existing installation found. Use --check and --migrate-go after confirming a tick."
    fi
    if [ "$existing" = 0 ] && [ ! -f "$CONF" ] && [ -z "$KEY" ]; then go_fail "A fresh installation requires a key."; fi
    if [ "$MODE" = system ] && [ "$GO_ACTION" = migrate ]; then
        id "$NAME" >/dev/null 2>&1 || go_fail "The original system account is missing."
    fi
    if [ "$existing" = 0 ] || [ -n "$KEY" ]; then
        go_fetch
        if [ "$MODE" = system ]; then
            id "$NAME" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir "$STATE" --shell /usr/sbin/nologin "$NAME"
            if [ ! -d "$CONFIG" ]; then install -d -m 0750 -g "$NAME" "$CONFIG"; fi
            if [ ! -d "$STATE" ]; then install -d -m 0750 -o "$NAME" -g "$NAME" "$STATE"; fi
            if [ ! -d "$GO_ROOT" ]; then install -d -m 0700 -o "$NAME" -g "$NAME" "$GO_ROOT"; fi
        else
            mkdir -p "$CONFIG" "$GO_ROOT"
        fi
        if [ "$existing" = 0 ] && [ ! -f "$CONF" ] && [ "$GO_ACTION" = go ]; then
            : > "$FRESH"
        fi
        command=configure
        if [ "$ROTATE" = 1 ]; then
            if ! { [ "$GO_ACTION" = go ] && [ "$existing" = 1 ] && [ -n "$KEY" ]; }; then go_fail "Rotation requires an installed Go agent and a key."; fi
            command=rotate-key
        fi
        WAAKR_MACHINE_CONFIG="$CONF" WAAKR_INSTALL_MODE="$MODE" WAAKR_KEY="$KEY" WAAKR_URL="$URL" "$VERIFIED" "$command"
        if [ "$MODE" = system ] && [ "$existing" = 0 ] && [ "$GO_ACTION" != migrate ]; then
            chown "root:$NAME" "$CONF"
            chmod 0640 "$CONF"
        fi
        if [ "$existing" = 0 ]; then go_user "$VERIFIED" install-release; fi
    fi
    go_user "$ENTRY" doctor
    if [ "$MODE" = system ]; then prefix="$NAME "; fi
    cp "$TEMPORARY/other" "$TEMPORARY/planned"
    # Installations from before the second account ran the collector as root.
    if [ "$MODE" = system ]; then
        install_oom
        grep -Fvx -e "* * * * * root $LIBRARY/collect-oom-kills >/dev/null 2>&1" \
            -e "* * * * * $NAME-journal $LIBRARY/collect-oom-kills >/dev/null 2>&1" "$TEMPORARY/other" > "$TEMPORARY/planned" || true
        if [ -n "$OOM_CRON" ]; then printf '%s\n' "$OOM_CRON" >> "$TEMPORARY/planned"; fi
    fi
    case "$SCHEDULER" in
        cron) go_tick_line >> "$TEMPORARY/planned" ;;
        cron-live) go_tick_line run >> "$TEMPORARY/planned" ;;
    esac
    minute="$(awk '/ self-update / {print $1; exit}' "$TEMPORARY/go" "$TEMPORARY/php")"
    minute="${minute:-$((RANDOM % 60))}"
    printf '%s 4 * * * %s%s=%s %s self-update >/dev/null 2>&1\n' "$minute" "$prefix" "$CONFIG_VAR" "$CONF" "$ENTRY" >> "$TEMPORARY/planned"
    if [ "$GO_ACTION" = migrate ]; then
        mkdir -p "$BACKUP"
        chmod 0700 "$BACKUP"
        cp -p "$CONF" "$BACKUP/config.json"
        cp -p "$PHP_FILE" "$BACKUP/agent.phar"
        cp "$TEMPORARY/php" "$BACKUP/cron"
        go_check_slot
        go_drain "$PHP_FILE"
        go_user "$ENTRY" handover
        go_check_slot
        if [ "$SCHEDULER" = service ]; then go_guard_service "$TEMPORARY/planned"; fi
    fi
    if [ "$GO_RUNS" = 1 ] && [ "$SCHEDULER" != cron-live ]; then go_stop_run; fi
    if [ "$SCHEDULER" = service ]; then
        if [ "$GO_ACTION" = go ] && [ "$GO_TICKS" = 1 ] && [ "$GUARDED" = 0 ]; then
            go_guard_service "$TEMPORARY/planned"
        fi
        go_service
        go_start_service || go_fail "Cannot verify the machine service started."
    elif [ "$SCHEDULER" = cron-live ]; then
        echo "Cron starts the agent at the next minute and again whenever it is gone."
    else
        echo "Cron reports every minute. Live readings require --service or --cron-live."
    fi
    go_keep_schedule
    REPLACED=0 NEW_UNIT=0
    rm -f "$FRESH"
    echo "Installed the Go machine agent. Verify the next three minute receipts in Waakr."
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
            || go_fail "Cannot stop $NAME.service, so its files stay. Stop it and run --uninstall again."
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
        pids="$(pgrep -u "$(id -u "$ACCOUNT")" -f "(^| )$LIBRARY/[^ ]+ (run|tick|self-update|rollback)( |$)" || true)"
        [ -n "$pids" ] || return 0
        # shellcheck disable=SC2086 # One argument per process id.
        kill $pids 2>/dev/null || true
        sleep 1
    done
    go_fail "The machine agent is still running, so its files stay. Run --uninstall again."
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

if [ "$UNINSTALL" = 1 ]; then
    if [ "$(id -u)" -ne 0 ] && [[ "${HOME:-}" != /?* ]]; then go_fail "Set HOME to the account that installed the agent."; fi
    FOUND=0
    uninstall_one waakr-machine
    uninstall_one pingpong-machine
    if [ "$FOUND" = 0 ]; then
        echo "No machine agent found for $(id -un). Run this as the account that installed it."
        exit 0
    fi
    echo "Removed the machine agent. Revoke its key in Waakr, or Waakr reports this machine as silent."
    exit 0
fi

go_paths
if [ -n "$GO_ACTION" ]; then
    go_install
    exit 0
fi

if [ -z "$KEY" ]; then
    echo "Usage: install.sh --key waakr_machine_... [--url https://ping.waakr.com]" >&2
    exit 1
fi

PHP="${PHP:-$(command -v php || true)}"

if [ -z "$PHP" ] || ! "$PHP" -r 'exit(PHP_VERSION_ID >= 80200 ? 0 : 1);'; then
    echo "The machine agent needs PHP 8.2 or newer on the command line. Pass --php /path/to/php." >&2
    exit 1
fi

download() {
    if command -v curl >/dev/null; then
        curl -fsSL "$1" -o "$2"
    else
        wget -qO "$2" "$1"
    fi
}

# Where the download waits for its checks; removed however the script ends.
TEMPORARY=""
trap '[ -z "$TEMPORARY" ] || rm -rf "$TEMPORARY"' EXIT

# Downloads the phar into the given directory, checks it against its
# checksum and that it names its version within 30 seconds, as self-update
# does.
fetch_phar() {
    local directory="$1" version
    TEMPORARY="$(mktemp -d)"
    download "$BASE/$ARTIFACT.phar" "$TEMPORARY/$ARTIFACT.phar"
    download "$BASE/$ARTIFACT.phar.sha256" "$TEMPORARY/$ARTIFACT.phar.sha256"
    (cd "$TEMPORARY" && sha256sum -c --quiet "$ARTIFACT.phar.sha256")
    if ! command -v timeout >/dev/null; then
        echo "The installer needs timeout (coreutils) to try the machine agent before installing it." >&2
        exit 1
    fi
    # It has to end well within 30 seconds (a kill a second later if it
    # ignores the first signal) and name its version, as self-update asks.
    if ! version="$(timeout --kill-after=1s 30s "$PHP" "$TEMPORARY/$ARTIFACT.phar" version 2>/dev/null)" \
        || ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+ ]]; then
        echo "The downloaded machine agent does not run with $PHP." >&2
        exit 1
    fi
    # shellcheck disable=SC2016 # PHP reads its own argument list.
    if [ "$NAME" = waakr-machine ] && ! "$PHP" -r 'exit(version_compare($argv[1], "1.13.0", ">=") ? 0 : 1);' "$version"; then
        echo "This installation needs a machine agent that reads Waakr paths (1.13.0 or newer)." >&2
        exit 1
    fi
    install -m 0755 "$TEMPORARY/$ARTIFACT.phar" "$directory/$NAME.phar"
    rm -rf "$TEMPORARY"
    TEMPORARY=""
}

# Resolve the destination before replacing the binary. Only a fresh install
# gets a production default. Key rotation must preserve a custom destination.
prepare_config() {
    # shellcheck disable=SC2016 # Keep PHP variables out of shell interpolation.
    WAAKR_URL="$URL" WAAKR_KEY="$KEY" "$PHP" -r '
        $path = $argv[1];
        $config = (file_exists($path) || is_link($path))
            ? json_decode((string) file_get_contents($path))
            : (object) ["url" => "https://ping.waakr.com"];

        if (!is_object($config)) {
            fwrite(STDERR, "Cannot read the existing machine configuration.\n");
            exit(1);
        }

        if (getenv("WAAKR_URL") !== "") {
            $config->url = getenv("WAAKR_URL");
        }

        if (!is_string($config->url ?? null) || trim($config->url) === "") {
            fwrite(STDERR, "The existing configuration needs a destination. Pass --url.\n");
            exit(1);
        }

        $config->key = getenv("WAAKR_KEY");
        echo json_encode($config, JSON_THROW_ON_ERROR | JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES);
    ' "$1"
}

# Older mirrors may carry a binary that only reads PingPong paths.
ARTIFACT=waakr-machine
if [ -z "${WAAKR_DIST:-}" ] && [ -n "${PINGPONG_DIST:-}" ]; then
    ARTIFACT=pingpong-machine
fi

# An update must keep the existing Unix identity, state and cron entry.
NAME="$ARTIFACT"
if [ "$(id -u)" -eq 0 ]; then
    if [ -f /etc/pingpong-machine/config.json ] || [ -f /etc/cron.d/pingpong-machine ]; then
        NAME=pingpong-machine
    elif [ -f /etc/waakr-machine/config.json ] || [ -f /etc/cron.d/waakr-machine ]; then
        NAME=waakr-machine
    fi
    LIBRARY=/usr/local/lib/$NAME
    CONFIG=/etc/$NAME
    STATE=/var/lib/$NAME
    CONFIG_JSON="$(prepare_config "$CONFIG/config.json")"

    id "$NAME" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir "$STATE" --shell /usr/sbin/nologin "$NAME"

    # The phar belongs to the agent, in a folder of its own, so the
    # nightly self-update never runs as root: whatever it downloads runs with
    # no more rights than the agent has anyway.
    AGENT="$LIBRARY/agent"
    install -d -m 0755 "$LIBRARY"
    install -d -m 0755 -o "$NAME" -g "$NAME" "$AGENT"
    install -d -m 0750 -g "$NAME" "$CONFIG"
    install -d -m 0750 -o "$NAME" -g "$NAME" "$STATE"

    fetch_phar "$AGENT"
    chown "$NAME:$NAME" "$AGENT/$NAME.phar"

    (umask 077 && printf '%s\n' "$CONFIG_JSON" > "$CONFIG/config.json")
    chown "root:$NAME" "$CONFIG/config.json"
    chmod 0640 "$CONFIG/config.json"

    # Versions before 1.1.0 measured the sites with a copy of du that could
    # read every file. Nothing uses it any more, so it should not stay.
    rm -f "$LIBRARY/du"

    install_oom

    MINUTE=$((RANDOM % 60))
    cat > /etc/cron.d/$NAME <<CRON
# The machine agent of Waakr: https://github.com/kobalt-digital/waakr-agent
$OOM_CRON
* * * * * $NAME $PHP $AGENT/$NAME.phar tick >/dev/null 2>&1
$MINUTE 4 * * * $NAME $PHP $AGENT/$NAME.phar self-update >/dev/null 2>&1
CRON
    chmod 0644 "/etc/cron.d/$NAME"

    echo "Installed for the whole machine. Sending the first tick..."
    runuser -u "$NAME" -- "$PHP" "$AGENT/$NAME.phar" tick && echo "Waakr took it."
else
    if [ -f "$HOME/.config/pingpong-machine/config.json" ]; then
        NAME=pingpong-machine
    elif [ -f "$HOME/.config/waakr-machine/config.json" ]; then
        NAME=waakr-machine
    fi
    LIBRARY="$HOME/.local/lib/$NAME"
    CONFIG="$HOME/.config/$NAME"
    CONFIG_JSON="$(prepare_config "$CONFIG/config.json")"

    install -d -m 0700 "$LIBRARY" "$CONFIG"

    fetch_phar "$LIBRARY"

    (umask 077 && printf '%s\n' "$CONFIG_JSON" > "$CONFIG/config.json")

    MINUTE=$((RANDOM % 60))
    { crontab -l 2>/dev/null | grep -Fv "$NAME.phar" || true
      echo "* * * * * $PHP $LIBRARY/$NAME.phar tick >/dev/null 2>&1"
      echo "$MINUTE 4 * * * $PHP $LIBRARY/$NAME.phar self-update >/dev/null 2>&1"
    } | crontab -

    echo "Installed for $(id -un). Sending the first tick..."
    "$PHP" "$LIBRARY/$NAME.phar" tick && echo "Waakr took it."
fi
