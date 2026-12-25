# Web UI

**English** · [简体中文](web-ui.zh-CN.md)

The `backupload-webui` flavour adds a `serve` command. In the browser you can:

- see every task's last result, last run and last success, and how many archives or files wait for upload
- open a task: its settings, upload targets, pending archives (and which targets already have them), archives kept locally
- run one task or all, or only re-upload pending archives, watch the output live and abort if needed
- read the end of `global.log_file` (runs from cron and from the web UI both write to it)
- see a summary of the configuration, the output of `plan -a` and configuration warnings
- [upgrade in place](#in-place-upgrades) when a new release is out

It **never edits `config.toml`** (edit the file and reload the page; comments and formatting stay intact) and **does not schedule** anything; the scheduled run from [`service install`](#as-a-service) (or cron) does that.

## Language

The interface is available in English and Simplified Chinese. It follows the browser's language (`Accept-Language`: any Chinese variant gets Chinese, anything else English) until you pick one with the switcher at the bottom of every page, including the login page. The choice is kept in a cookie for a year. Log lines are always in English.

## Setup

```bash
# 1. Create a password hash (asks twice; or: echo "$PW" | backupload hash-password)
backupload hash-password

# 2. Add it to config.toml
#    [webui]
#    username = "admin"
#    password_hash = "$2a$10$..."

# 3. Start it and open http://127.0.0.1:8080
backupload serve

# 4. Or start it at boot, see "As a service"
sudo backupload -c /etc/backupload/config.toml service install
```

| Option | Description |
|---|---|
| `webui.listen` | Listen address, default `127.0.0.1:8080` (this machine only), in the [container image](docker.md#web-ui) `0.0.0.0:8080`; `serve -l` overrides it |
| `webui.username` | Login name |
| `webui.password_hash` / `password_hash_file` | The bcrypt hash from `hash-password`; `${ENV}` and `_file` work as for other secrets. Never put the plain password here |
| `webui.session_ttl` | How long a login lasts, default `"12h"` |
| `webui.tls_cert_file` / `tls_key_file` | Serve HTTPS directly when both are set |
| `webui.check_update` | Check for new releases and offer in-place upgrades, default `true` |

A broken `[webui]` section only stops `serve` from starting; `run` and `validate` merely warn, so backups are never affected.

## Running alongside cron

Runs started in the browser execute inside the `serve` process and take the same run lock as `backupload run`. While cron is running, a run from the web UI fails within a moment and names the process holding the lock, and vice versa, so the two never work on the same pending directory and state file. Every [sync task](configuration.md#sync-tasks) has a lock of its own: a run from the web UI skips one that is being synced. The web UI runs one job at a time and keeps the last 10 in memory (cleared when `serve` restarts); the log file has the full history.

On SIGTERM / Ctrl-C, `serve` aborts a running job, saves the state and exits.

## In-place upgrades

`serve` asks GitHub for the latest release of [nov12/backupload](https://github.com/nov12/backupload/releases) at start and every 6 hours after. The footer shows the result and has a "Check for updates" button. When a newer release exists, a banner appears at the top:

![Upgrade banner](screenshots/update-banner.png)

"Upgrade now":

1. downloads the `backupload-webui` package for this platform and checks its SHA-256 against the release's `checksums.txt`;
2. extracts the new binary next to the old one and runs `version` once, to prove it starts on this machine and is the expected version;
3. renames it over the old binary in one step (keeping its permissions) and restarts `serve` in place. The process ID stays the same, so systemd / procd keep managing it; logged-in browsers stay logged in, reload by themselves and show "Upgraded to …".

If any step fails, the installed binary is left untouched and the banner shows why, with a retry button. New runs cannot start during an upgrade, and the upgrade button is refused while a run started from the web UI is still in progress. A `backupload run` started by cron is not affected: replacing the file does not disturb running processes, and the next cron run uses the new version.

Notes:

- **The binary's directory must be writable by the user running `serve`** (the upgrade creates a file there and renames it). Otherwise the banner explains this and links to the download instead. When `serve` runs as a dedicated user, install the binary in a directory that user owns, e.g. `/opt/backupload/`. Read-only protections such as systemd's `ProtectSystem=strict` also block upgrades.
- Linux and other Unix systems only.
- Not in the [container image](docker.md#upgrading): the banner only reports the new release; pull the new image instead.
- `api.github.com` and `github.com` must be reachable; set `HTTPS_PROXY` for `serve` if you need a proxy.
- Set `check_update = false` for offline machines or if the web UI should not contact GitHub; it then neither checks nor shows anything.
- Only the latest stable release on GitHub is offered (never pre-releases), and nothing is installed until someone clicks the button.
- `backupload upgrade` does the same from the command line. A web UI service keeps running the old version until it restarts; the command prints how to restart it.

## Security

- Only `127.0.0.1` by default. To reach it from other devices, put it behind an HTTPS reverse proxy or set `tls_cert_file` / `tls_key_file`; listening on another address over plain HTTP logs a warning at start.
- Passwords are checked with bcrypt; 5 failed logins from one IP within 15 minutes pause logins from it. The session cookie is `HttpOnly` and `SameSite=Strict`.
- Every state-changing request (run, abort, upgrade, log out) needs the session's CSRF token, and cross-site requests are rejected. Pages carry a strict Content-Security-Policy.
- No password or key is ever shown (same as `plan`).
- `service install` runs the web UI as root unless `--user` names another user, because it runs backups that must read every source. Keep it on `127.0.0.1` or behind an authenticating HTTPS proxy, and use a strong password.

Reverse proxy with Caddy (automatic certificates):

```
backup.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

## As a service

```sh
sudo /opt/backupload/backupload -c /etc/backupload/config.toml service install
```

With the `backupload-webui` package and `webui.username` / `webui.password_hash` set, this installs the web UI as a service that starts at boot and restarts after a crash: `backupload-webui.service` on systemd, `/etc/init.d/backupload` (procd) on OpenWrt. It also schedules the daily run and, for [sync tasks](configuration.md#sync-tasks), frequent syncs (`--no-schedule` skips them, `--no-webui` leaves out the web UI). `backupload service status` shows them all, `--print` shows the files without installing them, and `service uninstall` removes them.

Run the service as a user that can read the backup sources and write `work_dir` (`--user`, default root). For in-place upgrades, that user also needs write access to the binary's directory, e.g. `/opt/backupload/`; the generated unit has no read-only sandboxing such as `ProtectSystem=`, which would block upgrades.
