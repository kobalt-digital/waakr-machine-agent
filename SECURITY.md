# Security

## Reporting a vulnerability

Report it privately through GitHub: open the **Security** tab of this repository and choose [**Report a vulnerability**](https://github.com/kobalt-digital/waakr-machine-agent/security/advisories/new). Please do not open a public issue.

Tell us which version you use, what an attacker could do and how to reproduce it. Leave out real machine keys. We tell you in the report what we found and when a fix is out.

## Supported versions

Fixes go into the newest release. Servers update themselves within a day.

## How the agent is limited

* It does not run as root and has no extra rights. As a system service it is also locked in by systemd: the whole file system is read only except its own state and `/tmp`, where every account may write, it has no capabilities, and it cannot load modules, change kernel settings or use other kinds of network connections than IP and local sockets. `systemd-analyze security waakr-machine` shows the details. In a container that does not support this, and in an installation without root, the service sets only `NoNewPrivileges`. The agent owns its own program file, so that it can update without root. Someone who takes over the agent can therefore replace it, but does not get more rights than the agent has.
* It opens no port. It connects only to the configured Waakr address, the live host that belongs to it, and GitHub for updates.
* No answer from Waakr can run a command, read a file or change a setting. [What Waakr can answer](docs/payload.md#what-waakr-can-answer) lists all of it.
* A machine key belongs to one server. A key from **Add server** belongs to the first server that reports with it, and expires after a day when none does. Someone who has it can send false reports for that server, and see which accounts and processes are followed on it. It gives no access to anything else in Waakr. If a key leaks, rotate it in Waakr.

## How releases are protected

* The release workflow signs a manifest with the version and the checksums, using an Ed25519 key that is only available to a release tag. The workflow refuses a tag that is not on `main`, attaches every file to a draft and publishes it as the last step.
* The public key is part of the installer and of the program ([release.pub](internal/update/release.pub)). A file that does not match is never installed, wherever it was downloaded from. The program also knows [the key of the releases up to v1.16.0](internal/update/former.pub), which came from another repository.
* The agent never installs an older version by itself, so an old release with a known problem cannot be offered as an update. A new installation takes the newest release GitHub names. `WAAKR_MACHINE_TAG` fixes the version.
* Every change is checked for known vulnerabilities, leaked secrets and unsafe code, and so is `main` every week. A release lists what is in the program in `waakr-machine.spdx.json`.
* GitHub attests which commit and workflow built each file, and the build is reproducible. The [README](README.md#checking-a-release-yourself) shows how to check both.
