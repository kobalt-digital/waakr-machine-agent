# Waakr machine agent

The [Go service and migration guide](go/README.md) covers the staged
replacement, signed updates, live graphs and recovery. The commands below
describe the current PHP installation until the signed installer is enabled
in Waakr. Use the same installer generation for a reinstall.

One small program per machine that tells Waakr how the machine itself is
doing: its load, memory, CPU, disk and pending updates, and which Unix user
runs the processes that keep it busy. It runs outside every Laravel app, from cron, as one PHP archive with
nothing else to install: no Composer, no vendor directory. It needs PHP 8.2
or newer on the command line.

The Laravel agent in this repository reports one app. The machine agent
reports the machine those apps share, once, however many apps run on it, so
the Laravel agent leaves the machine out of its ticks (except inside an ECS
task, which cannot run this).

## Installing

Create a machine key on the server's page in Waakr. Download the installer
from `api.waakr.com` and set the production measurement address with
`WAAKR_URL`.

```bash
curl -fsSL https://api.waakr.com/server/install.sh | sudo WAAKR_URL=https://ping.waakr.com WAAKR_KEY=waakr_machine_... bash
```

The agent appends `/api/machine/tick` to the base URL. Always supply the
intended URL when using the hosted installer for a test or custom instance.

When you run [install.sh](install.sh) directly, a new installation only
needs `WAAKR_KEY`. It defaults to `https://ping.waakr.com`. An explicit
`--url` takes precedence over `WAAKR_URL`, then `PINGPONG_URL`. On a
reinstall without any of these, the script keeps the existing URL, mode
and state directory. A missing URL in an existing configuration requires
an explicit destination.

To change only the destination, set `url` to `https://ping.waakr.com` in
the active config file. The next cron run reads it. Leave the key, state
and cron entries in place.

New installs use the `waakr-machine` paths below. A machine that already has
`pingpong-machine` paths, such as `/etc/pingpong-machine/config.json`, keeps
them when you run the installer again.
Check the cron entry for a config path override before editing either file.

**As root** (a Forge server) it installs for the whole machine:

| What | Where |
|---|---|
| The phar (owned by `waakr-machine`) | `/usr/local/lib/waakr-machine/agent/waakr-machine.phar` |
| The config (key and URL, 0640) | `/etc/waakr-machine/config.json` |
| What it remembers between runs | `/var/lib/waakr-machine` |
| Cron | `/etc/cron.d/waakr-machine`: `tick` every minute and `self-update` once a day, both as the system user `waakr-machine` |
| The OOM collector (owned by root, only on a system with a systemd journal) | `/usr/local/lib/waakr-machine/collect-oom-kills`, every minute as `waakr-machine-journal` from the same cron file |
| What the collector found | `/var/lib/waakr-machine-journal`, linked from `/etc/waakr-machine/oom-kills.jsonl` |

Only the installer needs root. After it, nothing of the agent runs as root.
The agent and its updates run as the system user `waakr-machine`. It has no
special rights: it can read only what every account on the machine can read.

The kernel writes to the system journal which processes it killed for lack of
memory. A second system user, `waakr-machine-journal`, may read that journal
through the group `systemd-journal`. It runs one short shell script, the OOM
collector, which copies only the lines about killed processes of the last 24
hours to a file the agent can read. The script opens no connection, the agent
cannot change it, and that user cannot read the machine key.

Versions before 1.1.0 also installed a copy of `du` that could read every
file, to measure the sites. Running the installer again removes it.

**Without root** (shared hosting) it installs for you alone, in
`~/.local/lib/waakr-machine`, `~/.config/waakr-machine` and your crontab.
It then sees only your own processes (when `/proc` hides the others). Every user of a shared host can install one
with the server's key; Waakr keeps them apart by Unix user under that
server.

Running the installer again replaces the key and the phar.

For an existing system install, run the installer again as root with the
same server key after updating Waakr and releasing the new agent. This adds
the journal collector and its cron entry, and moves a collector that still
runs as root to its own user. Nightly self-update only replaces
the phar. On a system with `journalctl`, the collector exports recent kernel
OOM kills and the agent reports them with its minute tick.

## What it sends

**Every minute, a tick** to `POST /api/machine/tick`:

- who sends it: the hostname, the machine id (`/etc/machine-id`), the operating
  system, the kernel, the number of cores and the Unix user it runs as;
- the machine: load, memory, CPU time, pressure stall information, and the
  free space and inodes of `/` (of your home directory without root), read
  exactly as the Laravel agent reads them;
- every local disk (`disks`): each filesystem on a disk of the machine
  (ext4, xfs, btrfs, zfs and the like) once, by its shortest mount point,
  with its type, free space, size and inodes, at most 32. Memory filesystems,
  overlays, snaps and network or FUSE mounts are left out. The filesystem
  keeps these numbers itself, so reading them costs nothing however many
  files a disk holds;
- the host: uptime, the id the kernel gives this boot (a new one is a
  reboot), a reboot it waits for, pending updates (Ubuntu's
  update-notifier, else `apt list --upgradable`, so Debian too) and, while
  there are any, the packages by name (`apt list --upgradable`, run again
  only when apt's lists or the installed packages changed);
- the Package changes: every install, upgrade, downgrade, removal and purge
  dpkg logged in `/var/log/dpkg.log` since the last tick Waakr accepted,
  with both versions, the time and who ran it (unattended upgrades or the
  user apt names in `/var/log/apt/history.log`), at most 200 a tick. It keeps how far
  Waakr took them, so a tick that does not get through sends them again,
  and a rotated log loses no line. A first install starts at the end of the
  log;
- the kernel's OOM kills of the last 24 hours, at most 100: when, the name
  and id of the process, its user id and its memory (`oom_kill_events`,
  without root always empty);
- how long earlier ticks did not get through and why (`connectivity`);
- the processes per Unix user: how many, the CPU seconds they used since the
  previous tick, their memory and swap, and their top 4 normalized process
  groups with per-process count, CPU seconds and RSS memory (plus any
  `watch_users` and `watch_processes` Waakr asks for, up to 128 users and
  32 process groups per user). Kernel threads count as the user `kernel`.
  Only the users that use the most, and those chosen in Waakr or tied to a
  site there, are named: at most 14 a tick plus the chosen ones. There is no
  list of the accounts on the machine.

Every key is described in [docs/payloads.md](../docs/payloads.md#machine-tick).

Command lines are only inspected locally to normalize `php-fpm: {pool}`,
`php-fpm: master`, `php artisan <subcommand>`, `node <script>` and
`python <script>` into stable group names; flags, inline code and secrets
never leave the machine.

Reading the process table costs about 45 microseconds a process (26 ms for
600 processes); each process's `status` file, for its swap, is only read while
the machine swaps.

It never walks the files on a disk. Measuring every site and database with
`du` did, once an hour, and on a server with millions of files that cost
minutes of disk and CPU, so 1.1.0 stopped doing it.

## Commands

```bash
php waakr-machine.phar tick         # read and send; cron runs this every minute
php waakr-machine.phar self-update  # replace the phar with the one of the newest release
php waakr-machine.phar version
```

`WAAKR_MACHINE_CONFIG` points it at another config file.

Existing installations keep their `pingpong-machine` paths, Unix user and
cron entry. The installer and Agent still accept the original `PINGPONG_*`
variables. When both names are set, the Waakr value takes precedence.
Releases supply the same binary and a matching checksum under both names.

## Removing it

Run the installer with `--uninstall`, as the account that installed the
agent. It needs no key and no PHP.

```bash
curl -fsSLO https://raw.githubusercontent.com/kobalt-digital/waakr-agent/main/machine/install.sh
less install.sh
sudo bash install.sh --uninstall
```

It stops the agent, then deletes its cron jobs, its service, the program, the
configuration with the key, the state and both system users. It
prints each folder it deletes. Other lines in the same crontab stay. If you
keep the configuration or the state in a folder of your own, it names that
folder and leaves it in place.

Revoke the machine key in Waakr afterwards. Until then Waakr reports the
machine as silent.

## Building and releasing

Rebuild and commit `dist/waakr-machine.phar` and its checksum whenever the
agent or the shared `Host` class changes.

```bash
php -d phar.readonly=0 machine/build.php
```

Tests compare the archive with the source files and start it under both
release names. The release workflow also publishes `pingpong-machine.phar`
and a checksum that names that file so older installers can verify it.

Servers never take it from a branch. Publishing a GitHub release attaches the
phar and its checksum of the tagged commit to it
(`.github/workflows/attach-machine-agent.yml`), and `install.sh` and the
nightly `self-update` take them from the newest release. A push to `main`
therefore reaches no server until someone releases it. `Agent::VERSION` is
the version of the release that ships it, so set it to the coming tag
(without its `v`) and rebuild the phar before tagging: the workflow attaches
nothing to a release whose tag differs, and servers keep the phar they have. Before a new phar
replaces the old one it has to answer `version`, so one that does not start
stays where it is and the old one keeps reporting.

The Laravel agent is released from the same tags. It reaches an app only when
that app updates its Composer dependencies, so a release can carry the
machine agent without changing a single app.
