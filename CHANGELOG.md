# Changelog

**English** · [简体中文](CHANGELOG.zh-CN.md)

What changed in each release, and what to do when upgrading.

## [Unreleased]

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
