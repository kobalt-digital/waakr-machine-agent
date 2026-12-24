# Operating the agent

## Options of the installer

Pass options after `bash -s --`, or to the downloaded script.

```bash
curl -fsSL https://waakr.com/install.sh | sudo bash -s -- --check
```

| Option | Effect |
| --- | --- |
| `--check` | Shows what is installed and changes nothing |
| `--uninstall` | Removes everything the installer added |
| `--service` | Runs the agent as a systemd service |
| `--cron-live` | Lets cron keep the agent running, for a host without services that allows a continuous process |
| `--cron` | Lets cron start the agent once a minute. There are no live readings and no peaks within the minute |
| `--rotate-key` | Replaces the machine key with the one in `WAAKR_KEY` |
| `--url URL` | Reports to another Waakr than `https://ping.waakr.com`. Only for a new installation |

Without an option the installer uses a service where one can keep running, and otherwise `--cron`. Running it again keeps the way the agent runs now. For your own account a service only counts when it survives logging out (`loginctl enable-linger`).

`WAAKR_MACHINE_TAG=v1.2.3` installs that release instead of the newest one. It works for a new installation only: running the installer again repairs what is there, and never changes the version, the address or the key.

As root, pass on every variable you set: `WAAKR_KEY=... WAAKR_MACHINE_TAG=v1.2.3 sudo --preserve-env=WAAKR_KEY,WAAKR_MACHINE_TAG bash install.sh`.

## Firewall

A firewall that limits outgoing traffic must allow HTTPS to:

| Host | For |
| --- | --- |
| `ping.waakr.com` | The report every minute |
| `live.waakr.com` | Live readings |
| `waakr.com` | The installer |
| `github.com` and `*.githubusercontent.com` | The program and its updates |

The agent needs no incoming traffic.

## Commands

Run the program as the account it runs under, with its full path.

```bash
sudo -u waakr-machine /usr/local/lib/waakr-machine/go/waakr-machine doctor
```

| Command | Effect |
| --- | --- |
| `doctor` | Checks the configuration, the state, the schedule, the last accepted report and the live connection |
| `version` | Shows the version |
| `self-update` | Looks for a new release now |
| `rollback` | Goes back to the previous version and skips the one it leaves |
| `run`, `tick` | Used by the service and by cron. Only one process can report at a time |

## The service

The installer writes `/etc/systemd/system/waakr-machine.service` and leaves a version you edited alone, unless you run it with `--service`. Put your own settings in a drop-in, which always stays:

```bash
sudo systemctl edit waakr-machine
```

Servers from before v1.17.0 get the stricter service when you run the installer again as root. The nightly update does not have the rights to change it.

## Settings

`config.json` holds `key`, `url` and `mode`, and optionally `state_dir`. The agent reads it again every minute, so a new `key` or `url` works without a restart. If the agent runs as a system service, run the installer with `--service` right after you change `state_dir`. Until then the service has no right to write there, so it stops. In an installation without root, `WAAKR_MACHINE_CONFIG` can point to a file elsewhere. Give that variable to the installer as well.

## When an update fails

The agent restores the previous version by itself when a new one does not get three reports through within four minutes, and skips that release from then on. The next release installs as usual. `doctor` shows the version and the last accepted report.

To install the skipped release after all, remove the agent and install it again with the same key. That also starts the history of package changes anew.

## Installations from before the name Waakr

Waakr used to be called PingPong. A server that installed the agent under that name keeps its `pingpong-machine` folders, account and service, also after an update. The installer reads `PINGPONG_KEY`, `PINGPONG_URL` and `PINGPONG_MACHINE_CONFIG` when the `WAAKR_` variable is not set.

## The former PHP agent

Up to v1.16.0 there was also a version in PHP. It keeps reporting but gets no more updates. Remove it, then install again with the same key:

```bash
curl -fsSLO https://waakr.com/install.sh
sudo bash install.sh --uninstall
WAAKR_KEY=waakr_machine_... sudo --preserve-env=WAAKR_KEY bash install.sh
```
