# Installing backupload

**English** · [简体中文](install.zh-CN.md)

backupload is one static binary: it needs no runtime, libraries or package manager. Pick the package for your device, put the binary somewhere that survives reboots and system updates, write a `config.toml` ([Configuration](configuration.md)) and schedule `backupload run`. In the commands below, replace `<version>` with the [latest release](https://github.com/nov12/backupload/releases/latest), e.g. `0.1.0`.

If the machine runs Docker, you can skip all of this and use the [container image](docker.md).

## Pick a package

Every release has two packages per platform, with the same backup features: `backupload_<version>_<platform>.tar.gz` (command line) and `backupload-webui_<version>_<platform>.tar.gz` (command line plus the [web UI](web-ui.md)). Each also contains a commented example `config.toml`.

| Platform | Devices | `uname -m` |
|---|---|---|
| `linux_amd64` | x86_64 servers and PCs, most NAS (Synology, QNAP, TrueNAS SCALE, Unraid, OpenMediaVault), x86 soft routers | `x86_64` |
| `linux_arm64` | Raspberry Pi 3/4/5 with a 64-bit OS, ARM servers, newer routers (e.g. MediaTek Filogic, Rockchip RK3568) and ARM NAS | `aarch64` |
| `linux_armv7` | 32-bit ARM with a VFPv3 floating-point unit: many routers and NAS (Cortex-A7/A9/A15), Raspberry Pi 2/3 with a 32-bit OS | `armv7l` |
| `linux_armv6` | Raspberry Pi Zero, Zero W and 1 | `armv6l` |
| `linux_armv5` | any 32-bit ARM, also without a floating-point unit: older NAS (Marvell Kirkwood), routers with Broadcom BCM4708/4709 (e.g. Netgear R7000, Asus RT-AC68U) | `armv5tel`, `armv5tejl`, `armv7l` |
| `linux_386` | 32-bit x86 with SSE2 (Pentium 4, Atom or newer) | `i686`, `i586` |
| `linux_mips_softfloat` | MIPS big-endian routers, e.g. OpenWrt `ath79` (Qualcomm Atheros) | `mips` |
| `linux_mipsle_softfloat` | MIPS little-endian routers, e.g. OpenWrt `ramips` (MediaTek MT7621, MT7620, MT7628) | `mips` |
| `linux_mips64_softfloat` | MIPS64 big-endian, e.g. Cavium Octeon routers | `mips64` |
| `linux_mips64le_softfloat` | MIPS64 little-endian, e.g. Loongson 3A1000–3A4000 | `mips64` |
| `linux_loong64` | LoongArch: Loongson 3A5000 / 3A6000 and newer | `loongarch64` |
| `linux_riscv64` | 64-bit RISC-V boards | `riscv64` |
| `freebsd_amd64` | FreeBSD x86_64: pfSense, OPNsense, TrueNAS CORE ([experimental](#freebsd-pfsense-opnsense-truenas-core-experimental)) | `amd64` |
| `freebsd_arm64` | FreeBSD 64-bit ARM, e.g. Netgate 1100 / 2100 (experimental) | `arm64` |

`linux_armv7` needs a VFPv3 floating-point unit: `grep -o vfpv3 /proc/cpuinfo` must print something. Without one, the program does not start (it fails with "Illegal instruction" or a message about missing VFPv3); use `linux_armv5`, which runs on every 32-bit ARM.

On MIPS, `uname -m` does not tell the byte order. Look at the sixth byte of any binary: `od -An -tx1 -j5 -N1 /bin/sh` prints `01` for little-endian (`mipsle`, `mips64le`) and `02` for big-endian (`mips`, `mips64`). On OpenWrt, `DISTRIB_ARCH` in `/etc/openwrt_release` also tells: `mipsel_…` is little-endian, `mips_…` big-endian.

The MIPS packages (32-bit) are compressed with [UPX](https://upx.github.io/) to about 2.5 MB (command line) and 3.5 MB (web UI). They unpack themselves into memory on every start, which takes 10–15 MB of RAM more; `upx -d backupload` turns one back into a normal 10–15 MB binary.

Check and unpack a download (works with GNU and BusyBox tools):

```sh
grep backupload_<version>_linux_amd64.tar.gz checksums.txt | sha256sum -c -
tar -xzf backupload_<version>_linux_amd64.tar.gz
./backupload version
```

## Routers (OpenWrt)

**Before you start**

- Find the platform: `grep DISTRIB_ARCH /etc/openwrt_release`.

  | `DISTRIB_ARCH` | Package |
  |---|---|
  | `mipsel_24kc`, `mipsel_74kc`, `mipsel_mips32` | `linux_mipsle_softfloat` |
  | `mips_24kc`, `mips_mips32`, `mips_4kec` | `linux_mips_softfloat` |
  | `mips64_*` | `linux_mips64_softfloat` |
  | `arm_cortex-a*` with `vfp` or `neon` in the name, e.g. `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a9_vfpv3-d16` | `linux_armv7` |
  | `arm_arm1176jzf-s_vfp` | `linux_armv6` |
  | any other `arm_*`, e.g. `arm_cortex-a9` (Broadcom BCM4708/4709, no floating-point unit), `arm_arm926ej-s`, `arm_xscale` | `linux_armv5` |
  | `aarch64_*` | `linux_arm64` |
  | `x86_64` | `linux_amd64` |
  | `i386_pentium4` (`i386_pentium-mmx` lacks SSE2 and is not supported) | `linux_386` |

- Space: check `df -h /overlay`. Routers with 16 MB of flash often have only a few MB free; then keep the binary on a USB drive, e.g. `/mnt/sda1/backupload/`.
- Memory: plan for at least 64 MB of RAM for the command line and 128 MB for the web UI. Use `archive_format = "tar.gz"` on routers: measured on x86_64, a run with `tar.gz` peaks at about 16 MiB, while `tar.zst` needs about 35 MiB and with `compression_level = "best"` about 68 MiB. The web UI uses about 12 MiB idle and 21 MiB during a run, plus the 10–15 MB the MIPS packages unpack into.
- Keep `work_dir` (state and archives waiting for upload) on USB storage, not on the internal flash: every archive is written there before it is uploaded. `/tmp` is RAM and is cleared on reboot.
- HTTPS targets (WebDAV, S3, FTPS) need CA certificates: `opkg install ca-bundle` (`apk add ca-bundle` on releases that use apk).
- Time zone: OpenWrt's `TZ` setting (e.g. `CST-8`) is not understood, so dates in file names would be UTC. `service install` uses the zone name from the system settings; when you run backupload by hand, put a zone name in front, e.g. `TZ=Asia/Shanghai backupload run`. backupload carries its own time zone database.

**Install**

```sh
cd /tmp
wget https://github.com/nov12/backupload/releases/download/v<version>/backupload_<version>_linux_mipsle_softfloat.tar.gz
wget https://github.com/nov12/backupload/releases/download/v<version>/checksums.txt
grep backupload_<version>_linux_mipsle_softfloat.tar.gz checksums.txt | sha256sum -c -
tar -xzf backupload_<version>_linux_mipsle_softfloat.tar.gz backupload config.toml
mv backupload /usr/bin/                 # or /mnt/sda1/backupload/
mkdir -p /etc/backupload && mv config.toml /etc/backupload/
backupload version
```

If the router cannot download over HTTPS, download on a computer and copy the file over with `scp -O backupload_<version>_linux_mipsle_softfloat.tar.gz root@192.168.1.1:/tmp/` (`-O` because OpenWrt's SSH server has no SFTP).

Typical sources on a router are its settings (`/etc/config`, `/etc/dropbear`, `/etc/crontabs`) and the disks attached to it (`/mnt/sda1/...`).

**Schedule it** (daily at 03:30):

```sh
backupload -c /etc/backupload/config.toml service install --at 03:30
backupload -c /etc/backupload/config.toml service status
```

This adds a line to `/etc/crontabs/root` and enables cron; when the config has [sync tasks](configuration.md#sync-tasks), a second line syncs every 5 minutes. The run uses the time zone chosen under System → System (backupload reads its name with `uci`, since `TZ=CST-8` is not understood), and its output goes to the system log: `logread -e backupload`. With the web UI package and a complete `[webui]` section, it also installs `/etc/init.d/backupload`, which starts the web UI at boot under procd and restarts it if it stops. `--print` shows the crontab line and the script without changing anything; `service uninstall` removes both and leaves the rest of the crontab alone.

The web UI listens on `127.0.0.1:8080` by default. To open it from the LAN, set `webui.listen = "192.168.1.1:8080"` (the router's LAN address), or keep the default and use `ssh -L 8080:127.0.0.1:8080 root@192.168.1.1`.

## NAS

Run backupload as root (or an administrator) so it can read every shared folder, and keep the binary, `config.toml` and `work_dir` on a data volume: system updates can replace the system partition. NAS systems manage scheduled tasks in their own interface, so `service install` does not write to them; `backupload -c <config> service install --print --init cron` prints the exact commands to enter there.

### Synology DSM

- Platform: enable SSH (Control Panel → Terminal & SNMP) and run `uname -m`: `x86_64` → `linux_amd64`, `aarch64` → `linux_arm64`, `armv7l` → `linux_armv7`, `armv5tel` → `linux_armv5`. Older PowerPC models are not supported.
- Install: create a folder such as `/volume1/backupload/`, upload the package with File Station, then `sudo tar -xzf backupload_<version>_linux_amd64.tar.gz -C /volume1/backupload/` over SSH. Shared folders are `/volume1/<name>`.
- Schedule: Control Panel → Task Scheduler → Create → Scheduled Task → User-defined script. User: `root`; command: `/volume1/backupload/backupload -c /volume1/backupload/config.toml run`. backupload exits with 1 when a task fails, so "Send run details by email … only when the script terminates abnormally" reports failures.
- Web UI: Task Scheduler → Create → Triggered Task → User-defined script, event Boot-up, user `root`, command `/volume1/backupload/backupload -c /volume1/backupload/config.toml serve >> /volume1/backupload/serve.log 2>&1 &`.

### QNAP QTS / QuTS hero

- Platform: `uname -m` over SSH: `x86_64`, `aarch64` or `armv7l`.
- Install into a shared folder, e.g. `/share/CACHEDEV1_DATA/backupload/` (the first data volume).
- Schedule: QTS rebuilds the crontab from `/etc/config/crontab`. Add the line there and reload it:

  ```sh
  echo '30 3 * * * /share/CACHEDEV1_DATA/backupload/backupload -c /share/CACHEDEV1_DATA/backupload/config.toml run' >> /etc/config/crontab
  crontab /etc/config/crontab && /etc/init.d/crond.sh restart
  ```

- Web UI at boot: QNAP runs `autorun.sh` at startup once "Run user defined processes during startup" is enabled (Control Panel → Hardware → General). Where `autorun.sh` lives depends on the model; see QNAP's documentation.

### TrueNAS SCALE

- Platform: `linux_amd64`. Put the files on a dataset, e.g. `/mnt/tank/apps/backupload/`. The dataset must allow running programs (`zfs get exec tank/apps` shows `on`).
- Schedule: System Settings → Advanced → Cron Jobs → Add. Command `/mnt/tank/apps/backupload/backupload -c /mnt/tank/apps/backupload/config.toml run`, run as `root`.
- Web UI: System Settings → Advanced → Init/Shutdown Scripts → Add, type Command, when Post Init, command `/mnt/tank/apps/backupload/backupload -c /mnt/tank/apps/backupload/config.toml serve >> /mnt/tank/apps/backupload/serve.log 2>&1 &`.
- TrueNAS CORE runs FreeBSD: see [FreeBSD](#freebsd-pfsense-opnsense-truenas-core-experimental).

### Unraid

- Platform: `linux_amd64`. Unraid's root file system lives in RAM, so files in `/usr/local/bin` and similar places are gone after a reboot. Keep backupload on the array or a pool, e.g. `/mnt/user/appdata/backupload/`.
- Schedule: install the User Scripts plugin (Apps), add a script that runs `/mnt/user/appdata/backupload/backupload -c /mnt/user/appdata/backupload/config.toml run` and give it a custom schedule such as `30 3 * * *`.
- Web UI: a second user script, scheduled "At Startup of Array", that runs the `serve` command in the background (`… serve >> /mnt/user/appdata/backupload/serve.log 2>&1 &`).

### OpenMediaVault

OpenMediaVault is Debian: install as on a [server](#servers) and schedule `backupload run` under System → Scheduled Tasks (user `root`), or use the systemd timer below.

## Servers

Any Linux distribution works (Debian, Ubuntu, RHEL and its rebuilds, Alpine, …): the binary is static and needs neither glibc nor musl.

```sh
tar -xzf backupload_<version>_linux_amd64.tar.gz
sudo install -m 0755 backupload /usr/local/bin/backupload
sudo install -d -m 0700 /etc/backupload
sudo install -m 0600 config.toml /etc/backupload/config.toml   # it holds passwords
```

Check the configuration and the targets, then schedule a daily run with a systemd timer:

```sh
sudo backupload -c /etc/backupload/config.toml validate --remote
sudo backupload -c /etc/backupload/config.toml service install --at 03:30
systemctl list-timers backupload.timer      # next run
journalctl -u backupload.service            # output of past runs
backupload -c /etc/backupload/config.toml status
```

`service install` writes `backupload.service` and `backupload.timer` to `/etc/systemd/system` (`Persistent=true` catches up on a run missed while the machine was off) and, with the web UI package and a complete `[webui]` section, `backupload-webui.service`. Run it again to change the times (`--at 01:00,13:00`) or what is installed: components left out (`--no-schedule`, `--no-webui`) are removed. `--user backup` runs both as another user; `--print` shows the units without installing them; `service uninstall` removes them. Units you wrote by hand under the same names are never replaced without `--force`.

When a task has [`mode = "sync"`](configuration.md#sync-tasks), it also writes `backupload-sync.service` and `backupload-sync.timer`, which sync every 5 minutes (`--sync-every 1m` changes that); see the output with `journalctl -u backupload-sync.service`.

Without systemd (e.g. Alpine with OpenRC), `service install --print --init cron` prints the crontab line to add with `crontab -e`.

For the web UI as a service, behind a reverse proxy and with in-place upgrades, see [Web UI](web-ui.md#as-a-service). With in-place upgrades, install the binary in a directory the service user can write, e.g. `/opt/backupload/`.

## Raspberry Pi and other boards

- Platform: `uname -m` prints `aarch64` → `linux_arm64`; `armv7l` → `linux_armv7` (also a Pi 3/4/5 running a 32-bit OS); `armv6l` → `linux_armv6` (Pi Zero, Zero W, 1).
- Install and schedule as on a [server](#servers).
- SD cards wear out: put `work_dir` on a USB drive if backups are large or frequent.

## FreeBSD: pfSense, OPNsense, TrueNAS CORE (experimental)

The FreeBSD packages are built from the same code but have not been tested on a real FreeBSD system yet. Please [report problems](https://github.com/nov12/backupload/issues).

- Platform: `uname -m` prints `amd64` → `freebsd_amd64`, `arm64` → `freebsd_arm64` (e.g. Netgate 1100 / 2100).
- Install (FreeBSD's `fetch` downloads over HTTPS):

  ```sh
  cd /tmp
  fetch https://github.com/nov12/backupload/releases/download/v<version>/backupload_<version>_freebsd_amd64.tar.gz
  fetch https://github.com/nov12/backupload/releases/download/v<version>/checksums.txt
  grep backupload_<version>_freebsd_amd64.tar.gz checksums.txt | sha256sum -c -
  tar -xzf backupload_<version>_freebsd_amd64.tar.gz backupload config.toml
  install -m 0755 backupload /usr/local/bin/backupload
  mkdir -p /usr/local/etc/backupload && install -m 0600 config.toml /usr/local/etc/backupload/
  ```

- **pfSense**: install the Cron package (System → Package Manager) and add the job under Services → Cron; pfSense rewrites `/etc/crontab`, so edits there are lost.
- **OPNsense**: scheduled commands go through configd. Save this as `/usr/local/opnsense/service/conf/actions.d/actions_backupload.conf`, run `service configd restart`, then add a job with the command "backupload run" under System → Settings → Cron:

  ```ini
  [run]
  command:/usr/local/bin/backupload -c /usr/local/etc/backupload/config.toml run
  parameters:
  type:script
  message:backupload run
  description:backupload run
  ```

- **TrueNAS CORE**: keep the binary and configuration on a pool dataset (e.g. `/mnt/tank/apps/backupload/`), not in `/usr/local`, which upgrades replace. Schedule under Tasks → Cron Jobs; start the web UI under Tasks → Init/Shutdown Scripts (when Post Init).
- Web UI elsewhere: start it at boot from root's crontab with `@reboot /usr/local/bin/backupload -c /usr/local/etc/backupload/config.toml serve >> /var/log/backupload-serve.log 2>&1`.

## Upgrading

- **Read the release's "Upgrade notes" first.** The configuration and the state file carry over.
- Command line: `sudo backupload upgrade` downloads the package for this platform and flavour, checks it against `checksums.txt`, runs it once and only then replaces the binary; `backupload upgrade --check` only reports whether a newer release exists. A run in progress keeps going with the old version, the next scheduled run uses the new one, and a web UI service keeps the old version until it restarts (the command says how).
- By hand: unpack the new package and move the binary over the old one, e.g. `mv backupload /usr/bin/backupload`. `mv` replaces the file in one step, also while backupload is running; `cp` over a running binary fails with "Text file busy".
- Web UI: click "Upgrade now" in the banner ([how it works](web-ui.md#in-place-upgrades)). It downloads the package to the temporary directory (RAM on most routers) and needs free space next to the binary for the new one. If either is short, the upgrade stops, the old version keeps running, and you can upgrade by hand as above.

## Not supported yet

- Windows and macOS: no packages yet.
- 32-bit PowerPC (some older Synology models) and ARMv4 or older: Go cannot build for them.
