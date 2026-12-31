# What a minute report contains

The agent sends one JSON report a minute to `https://ping.waakr.com/api/machine/tick`, with the machine key as a bearer token. [`contract/tick-v1.json`](../contract/tick-v1.json) is a complete example, and [a test](../internal/agent/payload_test.go) checks that a report has exactly those keys.

| Key | Type | Meaning |
| --- | --- | --- |
| `schema` | integer | Version of this format, currently `1` |
| `version` | string | Version of the agent |
| `agent_runtime` | string | `go` |
| `server` | string | Hostname |
| `machine_id` | string or null | `/etc/machine-id`, which stays the same when the machine is renamed |
| `os_name` | string or null | `PRETTY_NAME` from `/etc/os-release` |
| `kernel` | string or null | Release of the running kernel |
| `cores` | integer or null | Number of processors |
| `unix_user` | string | The account the agent runs as |
| `mode` | string | `system` when installed as root for the whole machine, `user` when installed for one account |
| `sent_at` | string | When the report was built, by the machine's clock |
| `tick_id` | integer | The minute the report belongs to, counted since 1970, so Waakr counts a repeated report once |
| `live_capable` | boolean | Whether this process can send live readings. `false` when cron starts it every minute |
| `signals` | object | The readings of the machine, see [`signals`](#signals) |
| `machine_summary` | object, optional | `count`, `min`, `max`, `avg` and `peak_at` over the previous minute, for processor use (`cpu_bp`, in hundredths of a percent), `load100`, `ram` and `swap` and, in `system` mode, network (`rx`, `tx`) and disk traffic (`read`, `write`) in bytes per second |
| `host` | object | Uptime, reboots, updates and package changes, see [`host`](#host) |
| `processes` | object or null | Processes per account, see [`processes`](#processes) |
| `oom_kill_events` | array | Processes the kernel killed for lack of memory in the last 24 hours, at most 100: `at` (microseconds since 1970), `pid`, `process` (its name), `scope` (`host` or `cgroup`), `uid` and `rss_bytes`. Always empty in `user` mode |
| `services` | array or null | Whether the well known services of the machine run, see [`services`](#services). `null` in `user` mode, without systemd, and when systemd gave no answer |
| `connectivity` | object or null | How long earlier reports did not get through: `unreachable_since`, `unreachable_until`, `failed_attempts` and `last_error`, a fixed word such as `dns` or `timeout`. `null` when the last one got through |

The owner of the server can [leave parts out](operating.md#leaving-parts-out). Then `processes`, `services`, `host.package_changes`, `host.update_packages` and `host.reboot_packages` are `null`, `oom_kill_events` is empty and `live_capable` is `false`.

## `signals`

A reading the machine does not offer is left out.

| Key | Meaning |
| --- | --- |
| `load` | Load average over 1, 5 and 15 minutes |
| `memory` | Total and available memory and swap in use, in bytes. Since boot: pages swapped in and out, and processes killed for lack of memory |
| `cpu` | Processor time since boot per state: `user`, `nice`, `system`, `idle`, `iowait`, `irq`, `softirq` and `steal` |
| `pressure` | The percentage of the last minute in which tasks waited on processor, memory or disk (Linux pressure stall information) |
| `disk` | Free and total bytes and inodes of `/`, or of the home directory in `user` mode |
| `disks` | The same for every local disk, with its `mount` and `type`, at most 32. Memory filesystems, overlays, snaps and network mounts are left out |

## `processes`

| Key | Type | Meaning |
|---|---|---|
| `interval_seconds` | integer or null | Seconds since the previous reading. `null` on the first one, and then every `cpu_seconds` is `null` too |
| `process_count`, `cpu_seconds_total` | | Over every process the agent can see |
| `scope` | string | `machine`, or `user` when `/proc` hides the processes of others |
| `users[]` | array | The users that use the most processor time, memory and swap, and those chosen in Waakr, at most 128: `user`, `processes` (how many), `cpu_seconds`, `rss_bytes`, `swap_bytes` and `names` |
| `users[].names[]` | array | The four busiest process groups of that user, and those chosen in Waakr, at most 32: `name`, `count`, `cpu_seconds` and `rss_bytes` |

A `name` is the short name the kernel gives a process, or one of `php-fpm: {pool}`, `php-fpm: master`, `php artisan {command}`, `node {script}` and `python {script}`. The agent reads the command line to make those five. Of a script it sends the file name without the folder it is in, and of Artisan the word after `artisan`. When Node or Python runs a folder as a program, that is the name of the folder. Of a name a program gave itself, such as `npm run build`, it sends only the first word. When that starts with a folder, the name is `unknown`. It sends no options, no values of options, no other arguments, no inline code and no environment. After an option of Node or Python it does not know, the name stays `node` or `python`, because the next word can be the value of that option.

## `services`

At most 50 systemd services, by name. The agent asks systemd once a minute, with `systemctl show`, and waits at most three seconds for the answer.

| Key | Type | Meaning |
| --- | --- | --- |
| `services[].unit` | string | The name systemd gives the service, without `.service`: `nginx`, `php8.4-fpm`, `postgresql@17-main` |
| `services[].active_state` | string | `active`, `reloading`, `activating`, `inactive`, `failed` or `deactivating` |
| `services[].sub_state` | string | What systemd says in more detail, such as `running`, `dead` or `auto-restart` |
| `services[].since` | integer or null | Since when it is in this state, in seconds since 1970. `null` when it was never started since boot |

Only services from [a fixed list](../internal/agent/services.go) are named: web servers, PHP-FPM per version, databases, caches, search, queues, Supervisor, Docker, mail, SSH, cron, Fail2ban and CrowdSec. The agent never sends the name of any other unit, so not that of a service you made yourself either.

* A service that is not installed, or that is masked, is not in the list.
* Of PostgreSQL and Postfix on Debian and Ubuntu the list has the instances, such as `postgresql@17-main`. The unit that only starts them always says `active`.
* SSH is left out when systemd starts it at the first connection (`ssh.socket`), because then it is normal that it does not run.

## `host`

| Key | Type | Meaning |
| --- | --- | --- |
| `host.uptime_seconds` | integer or null | Seconds since boot |
| `host.reboot_required` | boolean or null | Whether Debian or Ubuntu asks for a reboot |
| `host.reboot_packages` | array or null | The packages that asked for it |
| `host.updates_pending`, `host.updates_security` | integer or null | How many package updates wait, and how many of those are security updates |
| `host.update_packages` | array or null | The waiting updates by `name`, with the `version` on offer and whether it is a `security` update |
| `host.boot_id` | string or null | `/proc/sys/kernel/random/boot_id`, lower case: the kernel makes it once per boot, so a new one is a reboot, however short. `null` where it cannot be read (not Linux) |
| `host.package_changes` | array or null | What dpkg changed since the last tick Waakr accepted, oldest first, read from `/var/log/dpkg.log`. `null` where that log cannot be read. See below |
| `host.package_changes[].at` | string | When dpkg logged it, ISO 8601 with the offset the machine's timezone had then (`/etc/localtime`, else `/etc/timezone`, else UTC), such as `2026-11-26T06:12:04+01:00` |
| `host.package_changes[].action` | string | `install`, `upgrade`, `downgrade`, `remove` or `purge` |
| `host.package_changes[].package` | string | The package as dpkg logs it, with its architecture: `openssl:amd64` |
| `host.package_changes[].from` | string or null | The version before. `null` for an install |
| `host.package_changes[].to` | string or null | The version after. `null` for a removal or purge |
| `host.package_changes[].by` | string or null | Who ran it, from the apt run in `/var/log/apt/history.log` (or `history.log.1.gz`, read with zlib, for a run before its rotation) whose `Start-Date` and `End-Date` hold `at`: `unattended-upgrade` when its `Commandline` names it, else the Unix user of its `Requested-By` (apt run through sudo or pkexec). `null` when unknown: a bare `dpkg -i`, root running apt without sudo, or a history that cannot be read |

The agent keeps the inode of `dpkg.log` and the byte after the last line Waakr accepted in its state file, and reads from there: a tick that does not get a `2xx` leaves it, so the next tick sends the same changes again. Only lines that change a version count; `configure`, `trigproc`, `status` and `startup` lines are passed over. A tick carries at most 200 changes and reads at most 1 MiB of the log; the rest follow in the next ticks. When logrotate moved the log aside, the agent finishes `dpkg.log.1` from where it was before it reads the new log from its start, and a log that shrank is read from its start. The first tick of a new install starts at the end of the log: history begins there.

## Live readings

An agent that runs all the time also keeps the last five minutes in memory, one reading a second of processor, load, memory and swap and, in `system` mode, network and disk traffic. While live readings are on for the server, it keeps a connection to `https://live.waakr.com` open. Once a minute it asks there for permission to continue, with the machine key, the name of its account and its `mode`. It sends readings over that connection only while someone has the graph open in Waakr: numbers with a time, and nothing else.

## What Waakr can answer

| Answer | Effect |
| --- | --- |
| `watch_users`, `watch_processes` | The next reports also name these accounts and process groups, because someone follows them in Waakr |
| `status` | `recorded` when the report was saved. `paused` when Waakr did not save it, for example because the server has no place in the plan |
| `tick_receipts` | Waakr recognises a repeated report. The agent then keeps the last report on disk, and sends it once more in the same minute when the answer got lost |
| `machine_live` | The agent may open a live connection |
| a ticket and an address | Permission for the live connection. The agent refuses an address on any other host than the one it asked |
| `ready`, `renewed`, `watch` and `pause`, on the live connection | The connection stands, or someone opened or closed the graph |

The agent ignores anything else in an answer, reads at most 1 MiB of it and follows no redirect. An unknown message on the live connection ends that connection. No answer can run a command, read a file or change a setting on the machine. The names in `watch_users` and `watch_processes` do tell the machine what is followed in Waakr.
