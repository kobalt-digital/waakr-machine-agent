# Waakr machine agent

[![Tests](https://github.com/kobalt-digital/waakr-machine-agent/actions/workflows/test.yml/badge.svg)](https://github.com/kobalt-digital/waakr-machine-agent/actions/workflows/test.yml)
[![Latest release](https://img.shields.io/github/v/release/kobalt-digital/waakr-machine-agent?style=flat-square)](https://github.com/kobalt-digital/waakr-machine-agent/releases/latest)

A small program that tells [Waakr](https://waakr.com) how a Linux server is doing: load, memory, disks, waiting updates and which account keeps it busy. You install it once per server.

It is one file without dependencies, for amd64 and arm64. It opens no port, runs no commands for Waakr and does not run as root. You need a Waakr account to use it.

> `https://waakr.com/install.sh` is on its way. Until then use `https://github.com/kobalt-digital/waakr-machine-agent/releases/latest/download/install.sh` in the commands below. It is the same file.

## Installation

Create a machine key in Waakr under **Servers**, **Add server**. Download the installer, read it, and run it:

```bash
curl -fsSLO https://waakr.com/install.sh
less install.sh
WAAKR_KEY=waakr_machine_... sudo --preserve-env=WAAKR_KEY bash install.sh
```

It is the file [install.sh](install.sh) of this repository, unchanged. Or do it in one line:

```bash
curl -fsSL https://waakr.com/install.sh | WAAKR_KEY=waakr_machine_... sudo --preserve-env=WAAKR_KEY bash
```

The server shows its first readings within a minute or two. The script needs `curl` and OpenSSL 3, which Debian 12, Ubuntu 22.04, RHEL 9 and later have. The key goes along as an environment variable, so other accounts on the server cannot read it in the process list. `sudo` can still write it to the system log, which root and the groups for reading logs can see. To avoid that, open a root shell first (`sudo -i`) and run the command there without `sudo --preserve-env=WAAKR_KEY`.

On shared hosting you leave out `sudo --preserve-env=WAAKR_KEY`. The agent then installs in your home directory and reports only what your account can see. See [operating the agent](docs/operating.md) for hosts without services, firewalls and other options.

## What it puts on your server

| What | Where |
| --- | --- |
| The program | `/usr/local/lib/waakr-machine` |
| The machine key and address, readable by root and the agent | `/etc/waakr-machine/config.json` |
| What it remembers between reports | `/var/lib/waakr-machine` |
| The lines about killed processes, on a server with a systemd journal | `/var/lib/waakr-machine-journal` |
| The service | `/etc/systemd/system/waakr-machine.service` |
| A daily update check, and the script below every minute | `/etc/cron.d/waakr-machine` |

Only the installer needs root. It adds two system users that cannot log in:

* `waakr-machine` runs the agent. It can read only what every account on the server can read.
* `waakr-machine-journal` may read the system journal. It runs one short script that copies the lines about processes the kernel killed for lack of memory, and nothing else. The agent cannot change the script and cannot read the journal itself. A server without a systemd journal does not get this user.

Without root everything goes in `~/.local/lib/waakr-machine`, `~/.config/waakr-machine` and `~/.local/state/waakr-machine`, with your own crontab.

## What it sends

Once a minute, to `https://ping.waakr.com`:

* **The server:** hostname, machine id, operating system, kernel and number of processors.
* **How busy it is:** load, processor time, memory, swap, pressure, network and disk traffic, and the space on every local disk.
* **Maintenance:** uptime, whether a reboot is needed, which updates wait, and which packages were installed, updated or removed, when and by which account.
* **Processes per account:** how many, and their processor time and memory. Only for the busiest accounts, at most 14, and those someone follows in Waakr.
* **Processes the kernel killed** for lack of memory in the last 24 hours, by name.
* **Well known services:** whether nginx, PHP-FPM, MySQL, PostgreSQL, Redis and the like run. The name of a service you made yourself is never sent.

When live readings are on for the server, the agent also keeps a connection open to `https://live.waakr.com`. It sends one reading a second there, only while someone has the graph open, and starts with those of the last five minutes.

### Names it sends

Some of this can say something about you or your customers:

* the hostname, the names of the accounts, and the folders where disks are mounted;
* a short name for each process. Usually that is the name of the program. For PHP, Node and Python it is the pool, the Artisan command or the file name of the script, such as `php-fpm: shop`, `php artisan queue:work` or `python invoice.py`, without the folder it is in.

### What it does not send

* The contents of your files, logs or databases, and environment variables.
* A list of all accounts on your server.
* The rest of a command line: options, their values, folders and code. The agent reads the command line on the server to find the names above. When it cannot tell a script from the value of an option, it sends only the name of the program.

You can leave out the processes, the package names, the killed processes, the services and the live readings, before the first report too: see [leaving parts out](docs/operating.md#leaving-parts-out).

[PRIVACY.md](PRIVACY.md) says for every field why it is sent, where it comes from and how long Waakr keeps it. [What a minute report contains](docs/payload.md) lists every key, with an example.

## Updates

Once a day the agent looks for a new release in this repository. It installs a release only when the signature matches the key built into the agent and the checksum matches the file. If the new version does not get three reports through, the agent goes back to the previous one. You can also [update by hand](docs/operating.md#updating-by-hand).

### Checking a release yourself

Every release is built by [a public workflow](.github/workflows/release.yml) from a commit on `main`. GitHub records which commit and workflow made each file:

```bash
gh attestation verify waakr-machine-linux-amd64 --repo kobalt-digital/waakr-machine-agent
```

You can also build it yourself and compare. The build gives the same file every time, with the Go version in `go.mod`:

```bash
git checkout v1.2.3
bash scripts/build.sh 1.2.3 /tmp/waakr
sha256sum /tmp/waakr/waakr-machine-linux-amd64
```

## Removing it

```bash
curl -fsSL https://waakr.com/install.sh | sudo bash -s -- --uninstall
```

This stops the agent and deletes everything in the table above, including both system users. It needs no key. Leave out `sudo` if you installed without it. Then revoke the machine key in Waakr, or Waakr reports the server as silent.

## Help and security

* Waakr customers get support through Waakr.
* Found a bug? [Open an issue](https://github.com/kobalt-digital/waakr-machine-agent/issues).
* Found a vulnerability? Report it privately, as described in [SECURITY.md](SECURITY.md).
* Want to change something? Read [CONTRIBUTING.md](CONTRIBUTING.md).

Do you want to follow a Laravel app as well? The [Laravel Agent](https://docs.waakr.com/agent) reports its scheduler, queue and database.

## License

MIT. See [LICENSE.md](LICENSE.md). Built by [Kobalt Digital](https://kobaltdigital.nl).
