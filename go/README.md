# Waakr machine service for Linux

This service replaces the PHP machine job on one installation. It runs on
Linux amd64 and arm64 without PHP, Composer or a listening port. The
Laravel agent installed inside an application remains independent.

## Before changing a server

Use the reviewed installer from the same stable release as the signed
assets. During the rollout the hosted installer can still point at an
older PHP release. Never run that installer on an upgraded machine.
Confirm the release tag with the release operator and set
`WAAKR_MACHINE_TAG` to that tag. Omit it only to select the latest stable
release.

Run the installer as the account that owns the existing installation.
Use root for a system installation. It runs the agent as the original
system account. Use the original Unix account for a home installation.
Pass the original `WAAKR_MACHINE_CONFIG` or `PINGPONG_MACHINE_CONFIG` if
the job uses a custom path. A path without an explicit mode has the same
defaults as the PHP configuration.

```bash
bash machine/install.sh --check
```

Check the effective configuration, state, account, machine identity, cron
jobs, external schedulers and recent receipts in Waakr. Resolve a duplicate
or unknown schedule before continuing. Leave paused, disabled, custom and
unmanaged installations alone. Inspect the host if the command cannot
account for a scheduler. On a user installation, confirm that a user
service survives logout and boot. Without a persistent process manager
choose `--cron-live` if the host allows a continuous process, or `--cron`
if it only allows scheduled jobs. No extra privileges are necessary.

## Install or replace

For a fresh installation supply the machine key as the protected
`WAAKR_KEY` environment variable. The production base URL is
`https://ping.waakr.com`. The agent adds `/api/machine/tick` and refuses
redirects. Use `WAAKR_URL` only for an intentional alternative.

```bash
bash machine/install.sh --go --service
```

For migration leave the key unset. Wait for Waakr to confirm a tick for
the current UTC minute on the original registration. Use its Unix timestamp
divided by 60, rounded down, as `confirmed_slot`. A value derived just from
the local clock does not prove delivery. Choose one scheduler.

```bash
bash machine/install.sh --migrate-go --confirmed-slot "$confirmed_slot" --service
```

Use `--cron-live` instead of `--service` on a host without a persistent
service manager. Cron then starts `run` every minute. The state lock turns
away each extra start, so one process stays and cron replaces it within a
minute after a stop, an update or a reboot. Use `--cron` on a host limited
to scheduled jobs.
The installer preserves the old configuration, PHAR and owned cron lines
in `.before-go` under the installation library. It waits for PHP to finish,
saves `state.before-go.json` in the original state directory and reserves
the last confirmed slot. It keeps other cron jobs and the OOM exporter.
Start early in a confirmed minute. The installer declines the last ten
seconds. An interrupted service switch still has a temporary cron tick
using the daemon's installation lock. This also covers a switch from Go
cron to a persistent service. If the service manager cannot confirm
recovery, leave that tick in place. Check the service, run `--check` and
resume with `--go --service` under the same account. The first Go report
is due the next minute. Confirm three consecutive unique minutes, the
same registration, process groups, package cursor, incident decisions
and one active scheduler before enabling live access.

Reinstall with the same installer and account. Use `--go --rotate-key`
with the replacement key only during an intentional key rotation.
A stopped or ambiguous installation needs operator review.

## Operation

The executable is `go/waakr-machine` under the installation library.
System libraries are under `/usr/local/lib` and user libraries under
`~/.local/lib`. Keep the existing `waakr-machine` or `pingpong-machine`
directory name. Use the absolute executable link as the agent account
with the active configuration in its environment.

| Command | Effect |
| --- | --- |
| `doctor` | Check state access, Linux counters, schedules, last receipt and live connection |
| `version` | Show the signed build version |
| `run` | Keep running with a five minute memory buffer, under a service or `--cron-live` |
| `tick` | Submit the current minute from cron |
| `self-update` | Check the signed release and activate it with a health check |
| `rollback` | Restore the previous verified Go build and skip the rejected release |

Use only the configured scheduler for `run` and `tick`. The lock and
minute reservation reject a second sender. A service collects seconds
locally, including while nobody is watching. Only a viewer triggers an
upload of second readings. The live connection requires a separate short
grant and can fail independently of minute reports. A `--cron` installation
has no live readings and no continuous history. A restart clears the
volatile buffer.

Minute reports go to the configured URL. With a Waakr address the agent
asks for its live ticket and opens its socket on `https://live.waakr.com`.
A firewall that limits outgoing traffic must allow both hosts. A custom
URL serves both itself.

## Release and recovery

A stable repository tag publishes both PHP download names with their
checksums, two static Linux executables and their checksums, and
`waakr-machine.manifest` with its detached Ed25519 signature
`waakr-machine.manifest.sig`. Build the PHAR with the matching release
version as part of the existing shared release procedure. The signing key
is available only to the release job in the `machine-release` environment.
The pinned public keys in the installer and `internal/update/release.pub`
must match. Release the two components together only once.

```bash
cd machine/go
go mod verify
go vet ./...
go test -race -count=1 ./...
bash test-install.sh
bash build.sh "$version" "$output"
```

For the optional system installation test, set `WAAKR_TEST_SYSTEM_IMAGE`
to a local Debian based Go image without PHP. The test uses an isolated
container with no network. Run native tests on both target architectures.
After publishing, verify all assets against the release tag and public
key before moving the hosted installer pin. Keep PHP as the default until
the canaries have met the rollout criteria.

The daily job checks the signature, version, architecture, digest,
configuration and state before switching an atomic link. A service
restarts through that link. Cron picks it up on its next invocation.
Three consecutive recorded minutes confirm the update. A failed health
check restores the previous build. A later update check reconciles an
interrupted switch. A rejected release is skipped until a new signed
version is available.

If only live delivery fails, turn off the server feature and keep the
agent reporting. For a return to PHP first check the latest confirmed
minute and wait for the local cursor to be saved. Run the following
command with the original account and configuration override.

```bash
bash machine/install.sh --restore-php --confirmed-slot "$confirmed_slot"
```

Ensure the service has stopped and exactly one previous job resumes
with the latest state. Verify the next three minutes. Keep recovery
material protected for seven days and remove only the retired
installation files after final signoff.
