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
# waakr-machine runs it from cron every minute. Without root (shared
# hosting) it installs for you alone, in your home directory and your
# crontab.
#
# The key can also come from WAAKR_KEY, so it stays out of your shell
# history.

set -euo pipefail

# The phar of the newest release, never of a branch: what reaches a server
# is what someone released.
BASE="${WAAKR_DIST:-${PINGPONG_DIST:-https://github.com/kobalt-digital/waakr-agent/releases/latest/download}}"
URL="${WAAKR_URL:-${PINGPONG_URL:-}}"
KEY="${WAAKR_KEY:-${PINGPONG_KEY:-}}"
PHP="${WAAKR_PHP:-${PINGPONG_PHP:-}}"

while [ $# -gt 0 ]; do
    case "$1" in
        --url) URL="${2:?--url needs a destination}"; shift 2 ;;
        --key) KEY="$2"; shift 2 ;;
        --php) PHP="$2"; shift 2 ;;
        *) echo "Unknown option $1" >&2; exit 1 ;;
    esac
done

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

    OOM_CRON=""
    if command -v journalctl >/dev/null; then
        # Keep the collector and its output in root-owned directories. The
        # self-updating agent can read only the filtered journal snapshot.
        sed "s/waakr-machine/$NAME/g" > "$LIBRARY/collect-oom-kills" <<'COLLECTOR'
#!/bin/sh
set -eu
export LC_ALL=C
umask 077
snapshot="$(mktemp /etc/waakr-machine/oom-kills.XXXXXX)"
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
chgrp waakr-machine "$snapshot"
chmod 0640 "$snapshot"
mv -f "$snapshot" /etc/waakr-machine/oom-kills.jsonl
COLLECTOR
        chmod 0750 "$LIBRARY/collect-oom-kills"
        OOM_CRON="* * * * * root $LIBRARY/collect-oom-kills >/dev/null 2>&1"
        "$LIBRARY/collect-oom-kills" || echo "Could not read OOM kills from the kernel journal." >&2
    fi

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
