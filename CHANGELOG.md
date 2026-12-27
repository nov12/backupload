# Changelog

**English** · [简体中文](CHANGELOG.zh-CN.md)

What changed in each release, and what to do when upgrading.

## [Unreleased]

## [v0.3.0] - 2026-12-27

### Added

- **Docker image** `ghcr.io/nov12/backupload` (amd64, arm64, 32-bit ARM, 386, riscv64) with the web UI: nothing to download or install. A [Compose example](examples/docker) and a [guide](docs/docker.md) cover volumes, the schedule, the web UI and upgrading. In the container, `webui.listen` defaults to `0.0.0.0:8080`, and upgrading means pulling the new image.
- `backupload daemon` stays in the foreground and does what `service install` sets up: the daily run (`--at`), syncs (`--sync-every`) and the web UI, for containers and other machines without systemd or cron.
- **Sync tasks**: a task with `mode = "sync"` makes no archive. Every run uploads the files that are new or whose content changed, one by one, keeping the directory structure, and can encrypt each on its own (`a.jpg` → `a.jpg.age`), so files can be fetched and decrypted one at a time. It is one-way: files deleted locally stay on the target. Tasks without `mode` make archives as before. Every sync task has its own run lock and state, so frequent syncs never make an archive run fail for want of the lock, or the other way round. See [Configuration](docs/configuration.md#sync-tasks) for limits and what to watch out for.
- `run --mode sync` / `run --mode archive` runs only tasks of that kind. For sync tasks, `run -n` lists what would be uploaded and `run -p` only retries files that could not be uploaded.
- When the config has sync tasks, `service install` also syncs every 5 minutes (systemd timer, or cron on OpenWrt); change that with `--sync-every 1m`, turn it off with `--sync-every 0`. `service status` shows it too. Run `service install` again after adding the first sync task.
- `status`, `plan` and the web UI know sync tasks: number of files, files waiting for upload, and where each source goes. Every task in `status -f json` and `plan -f json` has a new `mode` field.

### Fixed

- `TZ` now takes effect on systems without time zone files of their own, such as OpenWrt routers: despite the built-in time zone database, dates in file names were in UTC there. With `TZ` set on such a system, new file names carry the date and time of that zone.

## [v0.2.0] - 2026-12-22

### Upgrade notes

- **Relative paths in `config.toml` are now relative to the directory of the config file**, so cron, `service install` and the web UI always use the same state file and run lock. Existing installations keep working unchanged: while files of earlier runs (state file, log file, output directories, sources) are only found relative to the directory backupload is started in, it keeps resolving relative paths there (compatibility mode), and every command prints a warning with the absolute paths to set. Switch by setting absolute paths, or by moving those files next to `config.toml`; `service install` refuses to run until then. Compatibility mode will be removed in a later release. Archive paths that 0.1.0 recorded in the state file are made absolute on the first run.

### Added

- `service install` / `uninstall` / `status`: schedules a daily `run` (systemd timer, or cron on OpenWrt with the time zone from the router's settings) and, in the web UI flavour, starts `serve` at boot (systemd or procd). Choose the times with `--at 03:30,15:30` and the user with `--user`; `--print` shows what to enter by hand on NAS systems with their own task scheduler. Running it again with fewer components removes the ones left out; files it did not write are only replaced with `--force`.
- `status`: last result, last run, last success and archives waiting for upload of every task, and whether a run is in progress. Exit code 1 when a task needs attention; `--max-age 26h` also reports backups that are too old, `-f json` suits monitoring.
- `upgrade` (and `upgrade --check`) installs the latest release from the command line, in both flavours, verified against `checksums.txt` like the web UI's in-place upgrade.
- `validate --remote` logs in to every upload target and looks up a file there, so wrong addresses, passwords or buckets show up before the first run. Write-only S3 keys and upload-only WebDAV shares pass with a note.
- `decrypt` decrypts `.enc` (OpenSSL) and `.age` archives with a password (asked for, from a file, or from the task's configuration) or an age identity file. The result only appears once decryption succeeded, and never inside a work directory, whose pending archives the next run would upload.
- `init` writes the commented example configuration with mode 0600 and never replaces an existing file without `--force`.
- `plan -f json`, and `plan <task>...` for single tasks; `plan` also shows the config file, work directory, state file and log file.
- Help for every command (`backupload help <command>` or `<command> -h`) and `backupload --version`.

### Changed

- `run`, `plan` and `status` take task names as arguments (`run docs photos`), and flags may come after them. `-t a,b` still works.
- Mistakes on the command line exit with code 2 instead of 1 (other failures keep 1): unknown flags and unknown task names. Arguments a command does not take are rejected instead of ignored: `validate config.toml` used to check `./config.toml` and now explains `-c`.
- `run` warns about disabled tasks (`enabled = false`) named on the command line and skips them as before, instead of skipping them silently; the other tasks still run.
- `show` is deprecated: it still works with the same output, but prints a warning on stderr. Use `plan -a`, or `plan -a -f json` for the same JSON. It will be removed in a later release.
- A missing config file is reported with how to choose another one (`-c`) or create one (`init`).
- `-k` / `--keep-going` (the default) is no longer listed in the help; it is still accepted.

### Fixed

- `run docs --dry-run` ignored everything from `docs` on and really ran every task, because flags after a task name were silently dropped. Flags are now read wherever they appear, and no command ignores arguments.
- `<command> -h` printed the help but failed with `flag: help requested` and exit code 1.
- With relative paths in the config file, cron, systemd and the web UI used different state files and run locks when started in different directories, so runs could overlap (see Upgrade notes).

## [v0.1.0] - 2026-12-17

First public release.

### Added

- **Backups**: collect files and directories with exclude patterns, archive them as `tar.zst`, `tar.gz` or `zip`, optionally encrypt with age or OpenSSL-compatible AES-256, and upload to WebDAV, FTP/FTPS, S3 or local / NFS / SMB paths. Everything streams, so memory use does not grow with file size.
- **Change detection**: unchanged tasks are skipped after a quick file-list comparison, with a full content comparison every 7 days by default (`full_check_interval`).
- **Reliable uploads**: no wall-clock limit for large files; stalled transfers are detected and retried with backoff. Failed uploads stay queued, are retried on the next run or with `run --pending-only`, and only go to the targets that missed them.
- **Retention**: keep `all`, `latest`, `latest:N` or `none` locally; only archives the task created are ever deleted.
- **Safe under cron**: a run lock prevents overlapping runs, Ctrl-C saves the state before exiting, and one failing task does not stop the others.
- **Secrets outside the config file**: passwords and keys can come from environment variables (`${NAME}`) or files (`*_file`).
- **Web UI** (`backupload-webui` packages, `backupload serve`): task status, archives waiting for upload, logs, and runs or re-uploads on demand, in English and Chinese.
- **In-place upgrades**: the web UI checks GitHub for new releases and installs one after verifying it against `checksums.txt`. Turn the check off with `webui.check_update = false`.
- **Builds for routers, NAS and servers**: Linux on x86_64 and 32-bit x86, ARM (v5, v6, v7 and 64-bit), MIPS and MIPS64 (both byte orders), LoongArch and RISC-V, plus FreeBSD on x86_64 and 64-bit ARM for pfSense, OPNsense and TrueNAS CORE (experimental: not yet tested on real FreeBSD systems). All are static binaries with built-in time zone data. The 32-bit MIPS builds are UPX-compressed to about 2.5 MB for routers.
- **Install guides** for OpenWrt routers, Synology, QNAP, TrueNAS SCALE, Unraid and OpenMediaVault NAS, Linux servers, Raspberry Pi, and pfSense / OPNsense / TrueNAS CORE ([docs/install.md](docs/install.md)).
