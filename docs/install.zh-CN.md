# 安装 backupload

[English](install.md) · **简体中文**

backupload 只有一个静态编译的程序，不需要运行时、依赖库或包管理器。选好对应设备的安装包，把程序放在重启和系统升级后都还在的位置，写好 `config.toml`（见[配置说明](configuration.zh-CN.md)），再定时运行 `backupload run` 即可。下面命令中的 `<version>` 换成[最新版本](https://github.com/nov12/backupload/releases/latest)的版本号，例如 `0.1.0`。

机器上有 Docker 的话，可以跳过这些步骤，直接使用[容器镜像](docker.zh-CN.md)。

## 选择安装包

每个版本、每个平台都有两种安装包，备份功能相同：`backupload_<version>_<platform>.tar.gz`（命令行）和 `backupload-webui_<version>_<platform>.tar.gz`（命令行加 [Web 界面](web-ui.zh-CN.md)）。包里还带一份有中文注释的示例 `config.toml`。

| 平台 | 适用设备 | `uname -m` |
|---|---|---|
| `linux_amd64` | x86_64 服务器和 PC、多数 NAS（群晖、威联通、TrueNAS SCALE、Unraid、OpenMediaVault）、x86 软路由 | `x86_64` |
| `linux_arm64` | 64 位系统的树莓派 3/4/5、ARM 服务器、较新的路由器（如联发科 Filogic、瑞芯微 RK3568）和 ARM NAS | `aarch64` |
| `linux_armv7` | 带 VFPv3 浮点单元的 32 位 ARM：许多路由器和 NAS（Cortex-A7/A9/A15）、32 位系统的树莓派 2/3 | `armv7l` |
| `linux_armv6` | 树莓派 Zero、Zero W 和 1 | `armv6l` |
| `linux_armv5` | 所有 32 位 ARM，包括没有浮点单元的：老款 NAS（Marvell Kirkwood）、博通 BCM4708/4709 路由器（如网件 R7000、华硕 RT-AC68U） | `armv5tel`、`armv5tejl`、`armv7l` |
| `linux_386` | 支持 SSE2 的 32 位 x86（奔腾 4、凌动及更新） | `i686`、`i586` |
| `linux_mips_softfloat` | MIPS 大端路由器，如 OpenWrt `ath79`（高通 Atheros） | `mips` |
| `linux_mipsle_softfloat` | MIPS 小端路由器，如 OpenWrt `ramips`（联发科 MT7621、MT7620、MT7628） | `mips` |
| `linux_mips64_softfloat` | MIPS64 大端，如 Cavium Octeon 路由器 | `mips64` |
| `linux_mips64le_softfloat` | MIPS64 小端，如龙芯 3A1000–3A4000 | `mips64` |
| `linux_loong64` | LoongArch：龙芯 3A5000 / 3A6000 及更新 | `loongarch64` |
| `linux_riscv64` | 64 位 RISC-V 开发板 | `riscv64` |
| `freebsd_amd64` | FreeBSD x86_64：pfSense、OPNsense、TrueNAS CORE（[实验性](#freebsdpfsenseopnsensetruenas-core实验性)） | `amd64` |
| `freebsd_arm64` | FreeBSD 64 位 ARM，如 Netgate 1100 / 2100（实验性） | `arm64` |

`linux_armv7` 需要 VFPv3 浮点单元：`grep -o vfpv3 /proc/cpuinfo` 应该有输出。没有的话程序无法启动（报 “Illegal instruction” 或提示缺少 VFPv3），请改用所有 32 位 ARM 都能运行的 `linux_armv5`。

MIPS 上 `uname -m` 看不出大小端。可以看任意一个程序文件的第 6 个字节：`od -An -tx1 -j5 -N1 /bin/sh` 输出 `01` 是小端（`mipsle`、`mips64le`），`02` 是大端（`mips`、`mips64`）。OpenWrt 上也可以看 `/etc/openwrt_release` 里的 `DISTRIB_ARCH`：`mipsel_…` 是小端，`mips_…` 是大端。

32 位 MIPS 安装包经 [UPX](https://upx.github.io/) 压缩，命令行版约 2.5 MB、Web 版约 3.5 MB。它们每次启动都要先解压到内存，因此多占 10–15 MB 内存；`upx -d backupload` 可以还原成 10–15 MB 的普通程序。

校验并解压下载的文件（GNU 和 BusyBox 工具都适用）：

```sh
grep backupload_<version>_linux_amd64.tar.gz checksums.txt | sha256sum -c -
tar -xzf backupload_<version>_linux_amd64.tar.gz
./backupload version
```

## 路由器（OpenWrt）

**开始之前**

- 确认平台：`grep DISTRIB_ARCH /etc/openwrt_release`。

  | `DISTRIB_ARCH` | 安装包 |
  |---|---|
  | `mipsel_24kc`、`mipsel_74kc`、`mipsel_mips32` | `linux_mipsle_softfloat` |
  | `mips_24kc`、`mips_mips32`、`mips_4kec` | `linux_mips_softfloat` |
  | `mips64_*` | `linux_mips64_softfloat` |
  | 名字里带 `vfp` 或 `neon` 的 `arm_cortex-a*`，如 `arm_cortex-a7_neon-vfpv4`、`arm_cortex-a9_vfpv3-d16` | `linux_armv7` |
  | `arm_arm1176jzf-s_vfp` | `linux_armv6` |
  | 其他 `arm_*`，如 `arm_cortex-a9`（博通 BCM4708/4709，没有浮点单元）、`arm_arm926ej-s`、`arm_xscale` | `linux_armv5` |
  | `aarch64_*` | `linux_arm64` |
  | `x86_64` | `linux_amd64` |
  | `i386_pentium4`（`i386_pentium-mmx` 不支持 SSE2，无法使用） | `linux_386` |

- 空间：用 `df -h /overlay` 查看剩余空间。16 MB 闪存的路由器往往只剩几 MB，这时把程序放在 U 盘上，例如 `/mnt/sda1/backupload/`。
- 内存：命令行版建议至少 64 MB 内存，Web 版至少 128 MB。路由器上请用 `archive_format = "tar.gz"`：在 x86_64 上实测，`tar.gz` 一次运行的内存峰值约 16 MiB，`tar.zst` 约 35 MiB，加上 `compression_level = "best"` 约 68 MiB。Web 界面空闲时约 12 MiB、运行任务时约 21 MiB，MIPS 版还要再加上解压占用的 10–15 MB。
- `work_dir`（状态文件和待上传的归档）请放在 U 盘上，不要放在内置闪存：每个归档上传前都要先写到这里。`/tmp` 在内存里，重启后清空。
- 上传到 HTTPS 目标（WebDAV、S3、FTPS）需要 CA 证书：`opkg install ca-bundle`（使用 apk 的版本为 `apk add ca-bundle`）。
- 时区：程序不认 OpenWrt 的 `TZ` 写法（如 `CST-8`），文件名里的日期会变成 UTC。`service install` 会使用系统设置里的时区名称；手动运行时在命令前加上时区名，例如 `TZ=Asia/Shanghai backupload run`。程序自带时区数据库。

**安装**

```sh
cd /tmp
wget https://github.com/nov12/backupload/releases/download/v<version>/backupload_<version>_linux_mipsle_softfloat.tar.gz
wget https://github.com/nov12/backupload/releases/download/v<version>/checksums.txt
grep backupload_<version>_linux_mipsle_softfloat.tar.gz checksums.txt | sha256sum -c -
tar -xzf backupload_<version>_linux_mipsle_softfloat.tar.gz backupload config.toml
mv backupload /usr/bin/                 # 或 /mnt/sda1/backupload/
mkdir -p /etc/backupload && mv config.toml /etc/backupload/
backupload version
```

路由器无法用 HTTPS 下载时，先在电脑上下载，再用 `scp -O backupload_<version>_linux_mipsle_softfloat.tar.gz root@192.168.1.1:/tmp/` 传上去（OpenWrt 的 SSH 服务不支持 SFTP，所以要加 `-O`）。

路由器上常见的备份对象是它的设置（`/etc/config`、`/etc/dropbear`、`/etc/crontabs`）和接在它上面的硬盘（`/mnt/sda1/...`）。

**定时运行**（每天 03:30）：

```sh
backupload -c /etc/backupload/config.toml service install --at 03:30
backupload -c /etc/backupload/config.toml service status
```

它会在 `/etc/crontabs/root` 里加一行并启用 cron；配置里有[同步任务](configuration.zh-CN.md#同步任务)时再加一行，每 5 分钟同步一次。运行时使用「系统 → 系统」中选择的时区（backupload 通过 `uci` 读取时区名称，因为它不认识 `TZ=CST-8` 这种写法），输出写入系统日志：`logread -e backupload`。使用 Web 界面版本且 `[webui]` 配置完整时，还会安装 `/etc/init.d/backupload`，由 procd 开机启动 Web 界面，停止后自动重启。`--print` 只显示 crontab 行和脚本，不做任何修改；`service uninstall` 删除两者，crontab 里的其他内容保持不变。

Web 界面默认监听 `127.0.0.1:8080`。要从局域网访问，可以设置 `webui.listen = "192.168.1.1:8080"`（路由器的局域网地址），或者保持默认，用 `ssh -L 8080:127.0.0.1:8080 root@192.168.1.1` 转发。

## NAS

请以 root（或管理员）身份运行，这样才能读取所有共享文件夹；程序、`config.toml` 和 `work_dir` 都放在数据卷上，因为系统升级可能会替换系统分区。NAS 系统在自己的界面里管理计划任务，所以 `service install` 不会改动它们；用 `backupload -c <配置文件> service install --print --init cron` 可以打印出要在那里填写的命令。

### 群晖 DSM

- 平台：开启 SSH（控制面板 → 终端机和 SNMP）后执行 `uname -m`：`x86_64` → `linux_amd64`，`aarch64` → `linux_arm64`，`armv7l` → `linux_armv7`，`armv5tel` → `linux_armv5`。老款 PowerPC 机型不支持。
- 安装：新建一个文件夹，例如 `/volume1/backupload/`，用 File Station 上传安装包，再通过 SSH 执行 `sudo tar -xzf backupload_<version>_linux_amd64.tar.gz -C /volume1/backupload/`。共享文件夹的路径是 `/volume1/<名称>`。
- 定时运行：控制面板 → 任务计划 → 新增 → 计划的任务 → 用户定义的脚本。用户选 `root`，命令为 `/volume1/backupload/backupload -c /volume1/backupload/config.toml run`。任务失败时程序退出码为 1，勾选“通过电子邮件发送运行详细信息 … 只在脚本异常终止时发送”就能收到失败通知。
- Web 界面：任务计划 → 新增 → 触发的任务 → 用户定义的脚本，事件选“开机”，用户 `root`，命令为 `/volume1/backupload/backupload -c /volume1/backupload/config.toml serve >> /volume1/backupload/serve.log 2>&1 &`。

### 威联通 QTS / QuTS hero

- 平台：通过 SSH 执行 `uname -m`：`x86_64`、`aarch64` 或 `armv7l`。
- 安装到一个共享文件夹，例如 `/share/CACHEDEV1_DATA/backupload/`（第一个数据卷）。
- 定时运行：QTS 会根据 `/etc/config/crontab` 重建 crontab，所以要把任务写进这个文件再重新加载：

  ```sh
  echo '30 3 * * * /share/CACHEDEV1_DATA/backupload/backupload -c /share/CACHEDEV1_DATA/backupload/config.toml run' >> /etc/config/crontab
  crontab /etc/config/crontab && /etc/init.d/crond.sh restart
  ```

- 开机启动 Web 界面：在“控制台 → 硬件 → 常规”中启用“启动时运行用户定义的进程”后，系统开机时会运行 `autorun.sh`。`autorun.sh` 的位置因机型而异，请参考威联通的官方说明。

### TrueNAS SCALE

- 平台：`linux_amd64`。把文件放在一个数据集上，例如 `/mnt/tank/apps/backupload/`。该数据集必须允许执行程序（`zfs get exec tank/apps` 显示 `on`）。
- 定时运行：System Settings → Advanced → Cron Jobs → Add，命令为 `/mnt/tank/apps/backupload/backupload -c /mnt/tank/apps/backupload/config.toml run`，以 `root` 运行。
- Web 界面：System Settings → Advanced → Init/Shutdown Scripts → Add，类型 Command，时机 Post Init，命令为 `/mnt/tank/apps/backupload/backupload -c /mnt/tank/apps/backupload/config.toml serve >> /mnt/tank/apps/backupload/serve.log 2>&1 &`。
- TrueNAS CORE 基于 FreeBSD：见 [FreeBSD](#freebsdpfsenseopnsensetruenas-core实验性)。

### Unraid

- 平台：`linux_amd64`。Unraid 的根文件系统在内存里，`/usr/local/bin` 等位置的文件重启后就没了。请把程序放在阵列或存储池上，例如 `/mnt/user/appdata/backupload/`。
- 定时运行：安装 User Scripts 插件（Apps），新建脚本运行 `/mnt/user/appdata/backupload/backupload -c /mnt/user/appdata/backupload/config.toml run`，计划选自定义，例如 `30 3 * * *`。
- Web 界面：再建一个脚本，计划选 “At Startup of Array”，在后台运行 `serve` 命令（`… serve >> /mnt/user/appdata/backupload/serve.log 2>&1 &`）。

### OpenMediaVault

OpenMediaVault 基于 Debian：按[服务器](#服务器)的方式安装，然后在“系统 → 计划任务”中定时运行 `backupload run`（用户 `root`），或者使用下面的 systemd 定时器。

## 服务器

任何 Linux 发行版都可以（Debian、Ubuntu、RHEL 及其衍生版、Alpine……）：程序是静态编译的，不依赖 glibc 或 musl。

```sh
tar -xzf backupload_<version>_linux_amd64.tar.gz
sudo install -m 0755 backupload /usr/local/bin/backupload
sudo install -d -m 0700 /etc/backupload
sudo install -m 0600 config.toml /etc/backupload/config.toml   # 里面有密码
```

检查配置和上传目标，再用 systemd 定时器每天运行一次：

```sh
sudo backupload -c /etc/backupload/config.toml validate --remote
sudo backupload -c /etc/backupload/config.toml service install --at 03:30
systemctl list-timers backupload.timer      # 下次运行时间
journalctl -u backupload.service            # 历次运行的输出
backupload -c /etc/backupload/config.toml status
```

`service install` 会在 `/etc/systemd/system` 下写入 `backupload.service` 和 `backupload.timer`（`Persistent=true` 会在关机错过运行后补跑一次）；使用 Web 界面版本且 `[webui]` 配置完整时，还会写入 `backupload-webui.service`。再次执行即可修改时间（`--at 01:00,13:00`）或安装内容：没有选中的组件（`--no-schedule`、`--no-webui`）会被删除。`--user backup` 以其他用户运行；`--print` 只显示单元文件，不安装；`service uninstall` 删除它们。手动写过的同名单元文件，不加 `--force` 绝不会被替换。

配置里有 `mode = "sync"` 的[同步任务](configuration.zh-CN.md#同步任务)时，还会写入 `backupload-sync.service` 和 `backupload-sync.timer`，每 5 分钟同步一次（`--sync-every 1m` 修改间隔）；输出用 `journalctl -u backupload-sync.service` 查看。

没有 systemd 的系统（如使用 OpenRC 的 Alpine），用 `service install --print --init cron` 打印 crontab 行，再用 `crontab -e` 添加。

Web 界面作为服务运行、放在反向代理之后以及在线升级，见 [Web 界面](web-ui.zh-CN.md#作为系统服务运行)。要使用在线升级，请把程序装在服务用户可写的目录，例如 `/opt/backupload/`。

## 树莓派和其他开发板

- 平台：`uname -m` 输出 `aarch64` → `linux_arm64`；`armv7l` → `linux_armv7`（运行 32 位系统的树莓派 3/4/5 也是这个）；`armv6l` → `linux_armv6`（树莓派 Zero、Zero W、1）。
- 按[服务器](#服务器)的方式安装和定时运行。
- SD 卡容易写坏：备份量大或频繁时，把 `work_dir` 放在 U 盘或移动硬盘上。

## FreeBSD：pfSense、OPNsense、TrueNAS CORE（实验性）

FreeBSD 安装包和其他平台用同一份代码构建，但还没有在真实的 FreeBSD 系统上测试过。遇到问题请[提交 issue](https://github.com/nov12/backupload/issues)。

- 平台：`uname -m` 输出 `amd64` → `freebsd_amd64`，`arm64` → `freebsd_arm64`（如 Netgate 1100 / 2100）。
- 安装（FreeBSD 自带的 `fetch` 支持 HTTPS 下载）：

  ```sh
  cd /tmp
  fetch https://github.com/nov12/backupload/releases/download/v<version>/backupload_<version>_freebsd_amd64.tar.gz
  fetch https://github.com/nov12/backupload/releases/download/v<version>/checksums.txt
  grep backupload_<version>_freebsd_amd64.tar.gz checksums.txt | sha256sum -c -
  tar -xzf backupload_<version>_freebsd_amd64.tar.gz backupload config.toml
  install -m 0755 backupload /usr/local/bin/backupload
  mkdir -p /usr/local/etc/backupload && install -m 0600 config.toml /usr/local/etc/backupload/
  ```

- **pfSense**：安装 Cron 软件包（System → Package Manager），在 Services → Cron 中添加任务；pfSense 会重写 `/etc/crontab`，直接改它会丢失。
- **OPNsense**：定时命令要通过 configd。把下面的内容保存为 `/usr/local/opnsense/service/conf/actions.d/actions_backupload.conf`，执行 `service configd restart`，再在 System → Settings → Cron 中添加任务，命令选 “backupload run”：

  ```ini
  [run]
  command:/usr/local/bin/backupload -c /usr/local/etc/backupload/config.toml run
  parameters:
  type:script
  message:backupload run
  description:backupload run
  ```

- **TrueNAS CORE**：程序和配置放在存储池的数据集上（如 `/mnt/tank/apps/backupload/`），不要放在升级时会被替换的 `/usr/local`。在 Tasks → Cron Jobs 中定时运行；Web 界面在 Tasks → Init/Shutdown Scripts 中设为 Post Init 启动。
- 其他 FreeBSD 系统启动 Web 界面：在 root 的 crontab 中加一行 `@reboot /usr/local/bin/backupload -c /usr/local/etc/backupload/config.toml serve >> /var/log/backupload-serve.log 2>&1`。

## 升级

- **升级前先看该版本 Release 说明里的“升级注意”。** 配置和状态文件都会保留。
- 命令行：`sudo backupload upgrade` 会下载本平台、本版本类型的安装包，按 `checksums.txt` 校验，先运行一次新程序，确认无误后才替换；`backupload upgrade --check` 只报告是否有新版本。正在进行的运行继续使用旧版本，下一次定时运行用上新版本；作为服务运行的 Web 界面在重启前仍是旧版本（命令会提示如何重启）。
- 手动升级：解压新安装包，用新程序覆盖旧程序，例如 `mv backupload /usr/bin/backupload`。`mv` 一步完成替换，程序正在运行时也可以；用 `cp` 覆盖正在运行的程序会报 “Text file busy”。
- Web 版：点页面顶部横幅里的“立即升级”（[工作方式](web-ui.zh-CN.md#在线升级)）。安装包会先下载到临时目录（多数路由器上在内存里），还需要在程序旁边有放得下新程序的空间。任何一项不够，升级都会停止，旧版本继续运行，这时按上面的方法手动升级即可。

## 暂不支持

- Windows 和 macOS：还没有安装包。
- 32 位 PowerPC（部分老款群晖）以及 ARMv4 及更早的 ARM：Go 无法为它们编译。
