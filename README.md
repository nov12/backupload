<p align="center"><img src="assets/icon/icon.svg" width="88" height="88" alt=""></p>

<h1 align="center">backupload</h1>

<p align="center">
  Archive, encrypt and upload backups with one static binary, from a server down to an OpenWRT router.<br>
  Optional web UI with one-click runs and in-place upgrades.
</p>

<p align="center">
  <a href="https://github.com/nov12/backupload/actions/workflows/ci.yml"><img src="https://github.com/nov12/backupload/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/nov12/backupload/releases/latest"><img src="https://img.shields.io/github/v/release/nov12/backupload?sort=semver" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/nov12/backupload" alt="MIT License"></a>
</p>

<p align="center"><b>English</b> · <a href="README.zh-CN.md">简体中文</a></p>

<table>
  <tr>
    <td width="74%" valign="top"><a href="docs/screenshots/overview.png"><img src="docs/screenshots/overview.png" alt="Web UI overview: tasks, last results and archives waiting for upload"></a></td>
    <td width="26%" valign="top"><a href="docs/screenshots/overview-mobile.png"><img src="docs/screenshots/overview-mobile.png" alt="The same overview on a phone"></a></td>
  </tr>
</table>

<details>
  <summary>More screenshots: task details, run output, upgrade banner</summary>
  <p><img src="docs/screenshots/task.png" alt="Task details with the last error and the archive waiting for re-upload"></p>
  <p><img src="docs/screenshots/job.png" alt="Live output of a run started from the web UI"></p>
  <p><img src="docs/screenshots/update-banner.png" alt="Banner offering a new release with an upgrade button"></p>
</details>

## Features

- **One pipeline per task**: collect files → archive (`tar.zst`, `tar.gz`, `zip`) → encrypt (age or OpenSSL AES-256) → upload to WebDAV, FTP/FTPS, S3, or local / NFS / SMB paths. Everything streams, so memory use does not grow with file size.
- **Only uploads what changed**: compares the file list first, then the archive content, with a periodic full check (every 7 days by default) to catch changes the quick check misses.
- **Made for big files and flaky links**: no total upload timeout by default; stalled transfers are detected and retried with backoff. Failed uploads stay queued, are retried on the next run, and only go to the targets that missed them.
- **Safe under cron**: a run lock prevents overlapping runs, Ctrl-C saves state, and one failing task does not stop the others.
- **Retention you can trust**: keep `all`, `latest`, `latest:N` or `none`; only archives this task created are ever deleted.
- **Routers, NAS and servers**: static binaries with built-in time zone data for Linux on x86_64, 32-bit x86, ARM (v5 to 64-bit), MIPS and MIPS64, LoongArch and RISC-V, and (experimental) FreeBSD for pfSense, OPNsense and TrueNAS CORE. The router (MIPS) builds are UPX-compressed to about 2.5 MB.
- **Optional web UI** in English and Chinese: task status, logs, run or re-upload with one click, and a banner that installs new releases in place.

## Install

Download an archive from [Releases](https://github.com/nov12/backupload/releases/latest) and extract the `backupload` binary. Each release has two flavours with identical backup features:

| Archive | Contains | Size (x86_64 / MIPS) |
|---|---|---|
| `backupload_<version>_<platform>.tar.gz` | CLI | ~9.4 MB / 2.5 MB |
| `backupload-webui_<version>_<platform>.tar.gz` | CLI + [web UI](#web-ui) | ~13.9 MB / 3.5 MB |

| Platform | Devices |
|---|---|
| `linux_amd64` | x86_64 servers and PCs, most NAS, x86 soft routers |
| `linux_arm64` | Raspberry Pi 3/4/5 (64-bit OS), ARM servers, newer routers and NAS |
| `linux_armv7` | 32-bit ARM with VFPv3: many routers and NAS, Raspberry Pi 2/3 (32-bit OS) |
| `linux_armv6` | Raspberry Pi Zero / Zero W / 1 |
| `linux_armv5` | any 32-bit ARM, also without FPU: older NAS, Broadcom BCM4708/4709 routers |
| `linux_386` | 32-bit x86 with SSE2 |
| `linux_mips_softfloat` | MIPS big-endian routers, e.g. OpenWrt `ath79` |
| `linux_mipsle_softfloat` | MIPS little-endian routers, e.g. OpenWrt `ramips` (MT7621) |
| `linux_mips64_softfloat` | MIPS64 big-endian, e.g. Cavium Octeon routers |
| `linux_mips64le_softfloat` | MIPS64 little-endian, e.g. Loongson 3A1000–3A4000 |
| `linux_loong64` | LoongArch: Loongson 3A5000 / 3A6000 and newer |
| `linux_riscv64` | 64-bit RISC-V boards |
| `freebsd_amd64` | FreeBSD x86_64: pfSense, OPNsense, TrueNAS CORE (experimental) |
| `freebsd_arm64` | FreeBSD 64-bit ARM, e.g. Netgate 1100 / 2100 (experimental) |

**[Install guide](docs/install.md)**: picking the right package, and step-by-step setup for OpenWrt routers, Synology, QNAP, TrueNAS SCALE, Unraid and OpenMediaVault, Linux servers (systemd timer), Raspberry Pi, and pfSense / OPNsense / TrueNAS CORE. To build from source, see [Development](docs/development.md).

## Quick start

1. Write a `config.toml`. The [`config.toml`](config.toml) in every archive documents all options; a minimal one looks like this:

   ```toml
   [storage.nas]
   type = "webdav"
   endpoint = "https://dav.example.com/remote.php/dav/files/me/"
   username = "me"
   password = "${NAS_PASSWORD}"   # read from the environment, or use password_file

   [[tasks]]
   name = "documents"
   sources = ["/home/me/Documents"]
   exclude = ["*.tmp", ".cache"]

   [[tasks.targets]]
   storage = "nas"
   remote_path = "/backup/documents/"
   ```

2. Check it, then try a run that writes the archive locally without uploading:

   ```bash
   backupload validate          # flags typos such as "stall_timout"
   backupload plan              # effective paths, timeouts and retries per target
   backupload run --dry-run     # archive into work_dir/dry-run/, no upload
   backupload run
   ```

3. Schedule it, e.g. every night at 03:00 with `crontab -e`:

   ```cron
   0 3 * * * /usr/local/bin/backupload -c /etc/backupload/config.toml run
   ```

## Web UI

With the `backupload-webui` flavour:

```bash
backupload hash-password     # prints a bcrypt hash; put it into [webui] password_hash
backupload serve             # then open http://127.0.0.1:8080
```

```toml
[webui]
username = "admin"
password_hash = "$2a$10$..."
```

It shows every task's last result and the archives waiting for upload, runs tasks on demand, and tails the log file. It speaks English and Chinese, following the browser's language or the switcher at the bottom of every page. It never edits `config.toml` and does not schedule anything; cron keeps doing that, and both share the same run lock. When a new release is out, a banner offers to download it, verify it against `checksums.txt` and restart into it. See [Web UI](docs/web-ui.md) for security, reverse proxies, systemd and upgrades.

## Commands

| Command | Description |
|---|---|
| `validate` | Check the configuration and print warnings |
| `show [-f json]` | Print the resolved configuration (secrets are never printed) |
| `plan [-a]` | Print what each task will do; `-a` includes disabled tasks |
| `run` | Run all enabled tasks. `-t a,b` only these tasks, `-n` dry run, `-p` only re-upload pending archives, `--fail-fast` stop at the first failure, `-v` debug log |
| `serve [-l host:port]` | Start the web UI (webui flavour) |
| `hash-password` | Generate `webui.password_hash` (webui flavour) |
| `version` | Print the version; the webui flavour adds `(webui)` |

Global flag: `-c, --config <path>` (default `./config.toml`). The exit code is 0 when every task succeeded and 1 otherwise.

## Documentation

- [Install guide](docs/install.md): routers, NAS, servers and Raspberry Pi, step by step
- [Configuration](docs/configuration.md): every option, file name templates, secrets, timeouts, retention, change detection, encryption
- [Web UI](docs/web-ui.md): setup, security, reverse proxy, systemd, in-place upgrades
- [Development](docs/development.md): building, project layout, release process
- [Changelog](CHANGELOG.md): what changed in each release

## License

[MIT](LICENSE)
