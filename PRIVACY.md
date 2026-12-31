# Privacy

What the Waakr machine agent reads, sends and keeps, and how you stop it. This page describes the code in this repository. A test checks that every main field of [the example report](contract/tick-v1.json) is named on this page. The details within a field are in [what a minute report contains](docs/payload.md).

## In short

* The agent sends numbers about your server once a minute, with some names: of the server, accounts, programs, packages and the folders of disks.
* It never sends the contents of your files, databases or logs, environment variables, passwords or keys, except its own machine key to prove which server it is.
* It names only well known services, such as nginx or MySQL. The name of a service you made yourself stays on the server.
* It reads command lines to find the name of a script, a PHP-FPM pool or an Artisan command. It does not send the rest of them.
* You can leave out the processes, packages, killed processes, services and live readings, [before the first report too](docs/operating.md#leaving-parts-out). That stops new data. What Waakr already has stays for [the periods below](#what-waakr-keeps).

The names can say something about people. An account can be called `anna`, a script `invoice-for-anna.py`. Look at the last column of each table for the fields where that can happen.

## Where it goes

| Address | What | How often |
| --- | --- | --- |
| `ping.waakr.com` | The report below | Every minute |
| `live.waakr.com` | A request for permission, with the name of the agent's account and its `mode` | Every minute while live readings are on |
| `live.waakr.com` | Readings of processor, load, memory and swap, first those of the last five minutes. Network and disk traffic only in an installation with root | Every second, only while someone has the live graph open |
| `github.com` and `*.githubusercontent.com` | A question for the newest release, and the download when there is one. GitHub sees the address of your server and no information from the agent | Once a day, unless you [turn it off](docs/operating.md#updating-by-hand) |

Everything goes over HTTPS with at least TLS 1.2. Every report and every request for permission has the machine key and the version of the agent. The live connection uses a temporary ticket instead. It stays open while live readings are on, but carries readings only while someone watches. Waakr stores the address your server reports from. If you installed the agent with another address (`--url`), that one replaces both hosts of Waakr.

## What is in a report

"Can be left out" names the part to put in `skip`. The other fields are always sent.

### The server

| Field | Type | Why | Read from | Can be left out | Can say something about people |
| --- | --- | --- | --- | --- | --- |
| `schema`, `version`, `agent_runtime` | number, text | Which agent this is | the program | no | no |
| `server` | text | To recognise the server | the hostname | no | yes, when the name does |
| `machine_id` | text | To keep one server one server when it is renamed | `/etc/machine-id`, or else `/var/lib/dbus/machine-id` | no | no, but it is unique to the server |
| `os_name`, `kernel` | text | Which updates and advice fit | `/etc/os-release`, `/proc` | no | no |
| `cores` | number | To judge the load | `/proc/stat` | no | no |
| `unix_user`, `mode` | text | To tell several installations on one server apart | the account the agent runs as | no | yes, in an installation for your own account |
| `sent_at`, `tick_id` | time, number | To notice a wrong clock and a repeated report | the clock | no | no |
| `live_capable` | yes or no | Whether the live graph can work | the way the agent runs | `live` makes it `false` | no |
| `connectivity` | object | To tell a silent server from a lost connection | the agent | no | no |

### Readings

| Field | Type | Why | Read from | Can be left out | Can say something about people |
| --- | --- | --- | --- | --- | --- |
| `signals.load`, `signals.memory`, `signals.cpu`, `signals.pressure` | numbers | To warn when the server is too busy | `/proc` | no | no |
| `signals.disk`, `signals.disks` | numbers, with the folder and type of each disk | To warn before a disk is full | `/proc/mounts` and the file system | no | yes, when a folder is named after someone |
| `machine_summary` | lowest, highest and average per minute of processor, load, memory and swap, with the time of the highest. In an installation with root also of network and disk traffic | To show short peaks | `/proc`, and the names of devices in `/sys` | no | no |

### Maintenance

| Field | Type | Why | Read from | Can be left out | Can say something about people |
| --- | --- | --- | --- | --- | --- |
| `host.uptime_seconds`, `host.boot_id` | number, text | To notice a reboot | `/proc` | no | no |
| `host.reboot_required` | yes or no | To remind you of a reboot | `/var/run/reboot-required` | no | no |
| `host.reboot_packages` | names | To say what asks for it | `/var/run/reboot-required.pkgs` | `packages` | no |
| `host.updates_pending`, `host.updates_security` | numbers | To remind you of updates | update-notifier or `apt list` | no | no |
| `host.update_packages` | names and versions | To say which | `apt list` | `packages` | no |
| `host.package_changes` | name, versions, what happened (installed, updated or removed), time and the account that did it | To show what changed before a problem | `/var/log/dpkg.log` and `/var/log/apt/history.log`, with the file before each | `packages` | yes, the account in `by` |

### Processes

| Field | Type | Why | Read from | Can be left out | Can say something about people |
| --- | --- | --- | --- | --- | --- |
| `processes` | per account: how many, processor time, memory, swap, and the names of the busiest programs | To say which site or program keeps the server busy | `/proc`, `/etc/passwd` and, for other accounts, the directory your server uses (`getent`) | `processes` | yes, names of accounts, scripts and pools |
| `oom_kill_events` | time, process name and number, number of the account, memory, and whether the whole server or one group of processes ran out | To say what the kernel killed for lack of memory | the system journal | `killed_processes` | yes, names of programs |

At most the 14 busiest accounts are named, and those someone follows in Waakr. [What a minute report contains](docs/payload.md) describes every field in detail.

### Services

| Field | Type | Why | Read from | Can be left out | Can say something about people |
| --- | --- | --- | --- | --- | --- |
| `services` | name, whether it runs, and since when | To warn when a web server, database or another well known service stops | systemd (`systemctl show`) | `services` | only the name you gave a PostgreSQL cluster, such as `main` in `postgresql@17-main` |

The names come from [a fixed list in the code](internal/agent/services.go). [What a minute report contains](docs/payload.md#services) says which kinds. An installation without root does not send this.

## What stays on your server

| File | What is in it |
| --- | --- |
| `/etc/waakr-machine/config.json` | The machine key, the address and your choices. Readable by root and the agent |
| `/var/lib/waakr-machine/state.json` | How far the logs were read, the processor time per process number, the accounts and processes followed in Waakr, the names of waiting updates, and the report that is being sent, until that attempt ends. If the agent stops halfway, it stays until the next report. Readable by the agent |
| `/var/lib/waakr-machine/live-status`, `update-status` | Whether the live connection stands, and how the last look for a new version ended |
| `/var/lib/waakr-machine-journal/oom-kills.jsonl` | The lines about killed processes of the last 24 hours. Readable by the agent and the account that reads the journal |

An installation without root keeps the first three below your home directory. One from before the name Waakr has `pingpong-machine` in these paths. The five minutes of live readings are only in memory. The program, the service and the schedule are listed in the [README](README.md#what-it-puts-on-your-server).

After you leave out `killed_processes` on a server that already reads them, run the installer again to stop the script. The file it wrote stays until you remove the agent.

[`--uninstall`](README.md#removing-it) removes all of these files and, in an installation with root, both accounts the installer added. If you keep the configuration or the state in another folder, that folder stays and the script tells you where it is.

## What Waakr keeps

Kobalt Digital in the Netherlands runs Waakr. The data is on servers in Germany. This is how long Waakr keeps it, as of December 2026:

| What | How long |
| --- | --- |
| The readings of every minute, and the processes | 14 days |
| Averages and peaks per hour of the readings and disks | 2 years |
| Package changes and reboots | 1 year |
| Live readings | Not kept. They pass through to who is watching |
| The list of alerts that were sent | 60 days |
| The activity history. It can name accounts and programs, and has the title of each alert and the email addresses or channels it went to | 1 year |
| Proof that a report arrived, with the names you follow | 1 day |
| The newest facts, such as the system, the kernel, the number of waiting updates and which services run | Until a new report replaces them |
| Earlier versions of the system and kernel | As long as your organisation uses Waakr |
| The hostname, the machine id, the address the server reports from, the names of all accounts that were ever in a report, and what you follow | As long as your organisation uses Waakr |
| Findings and Incidents, which can name processes and accounts | As long as your organisation uses Waakr |

After you leave out `packages`, the last list of waiting updates stays until no updates wait.

An alert can name the server, and the accounts and programs that kept it busy. It goes to the channels your organisation chose, such as mail or Slack, and stays there.

After you revoke the machine key, Waakr refuses every new report and stores nothing from it. The agent keeps trying until you remove it from the server. Revoking does not delete what Waakr has.

All of it is deleted with your organisation. An administrator can do that at any time. Otherwise it normally happens 30 days after the subscription lapses. Copies in backups stay until the backup cycle overwrites them. There is no button yet to delete one server. Ask us, through the address in the privacy statement below.

Your organisation decides what is measured, and Waakr processes it on your behalf. The [privacy statement](https://waakr.com/en/privacy), the [processing agreement](https://waakr.com/en/dpa) and the [list of subprocessors](https://waakr.com/en/subprocessors) say who else is involved and how to reach us.
