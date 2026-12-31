# Changelog

This file records releases of the Waakr machine agent.

## v1.17.1

v1.17.0 was never published. Its changes are in this version.

* **A repository of its own.** The agent no longer shares its code and version with the Laravel Agent. Servers with v1.16.0 find new releases here by themselves.
* **A shorter installer.** It says what it does before it does it, needs no PHP and stops before it changes anything when the machine key is missing.
* **Releases anyone can check.** GitHub records which commit and workflow built each file. A release is only visible once all its files are there.
* **Fewer details of a process.** The value of an option of Node or Python that the agent does not know, such as the file name after `--env-file-if-exists`, could end up in the name of a process. So could a folder or an argument that a program puts in its own name, as PM2 and npm do. Neither does any more. A process you follow under such a name, such as `npm run build`, is now called `npm`.
* **The machine key stays out of the process list** during the installation, with the new command.
* **You decide what is sent.** Leave out the processes, package names, killed processes or live readings with `skip`, and turn off automatic updates with `updates`. Everything stays on until you change it. See [the settings](docs/operating.md#settings).
* **Whether your services run.** The agent also reports the state of well known systemd services, such as nginx, PHP-FPM, MySQL, PostgreSQL and Redis, so Waakr can warn when one stops. It never sends the name of any other service. Leave this out with `services` in `skip`. See [what it sends](docs/payload.md#services).
* **`doctor` shows how the last look for a new version ended.** Until now a failed update was not visible anywhere.
* **Live readings use the proxy of the environment,** as the reports already did, when its address starts with `http://` or `socks5://`.
* **A stricter service.** systemd now keeps the agent from writing anywhere but in its own state and `/tmp`, and takes away every right it does not need. Run the installer again on a server that has the agent to get this.
* **Built with Go 1.27.5**, which fixes known vulnerabilities in Go 1.27.4 that a server or proxy could use to make the agent use more memory or processor time.
* **The PHP version is gone.** It keeps reporting where it still runs, without updates. See [the former PHP agent](docs/operating.md#the-former-php-agent).

## v1.16.0 and earlier

These versions came from the repository of the Laravel Agent. Their notes are on [its releases page](https://github.com/kobalt-digital/waakr-agent/releases).
