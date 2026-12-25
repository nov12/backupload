<p align="center"><img src="assets/icon/icon.svg" width="88" height="88" alt=""></p>

<h1 align="center">backupload</h1>

<p align="center">
  一个静态可执行文件完成打包、加密、上传备份，服务器和 OpenWRT 路由器都能跑。<br>
  可选 Web 管理界面：一键运行、在线升级。
</p>

<p align="center">
  <a href="https://github.com/nov12/backupload/actions/workflows/ci.yml"><img src="https://github.com/nov12/backupload/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/nov12/backupload/releases/latest"><img src="https://img.shields.io/github/v/release/nov12/backupload?sort=semver" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/nov12/backupload" alt="MIT License"></a>
</p>

<p align="center"><a href="README.md">English</a> · <b>简体中文</b></p>

<table>
  <tr>
    <td width="74%" valign="top"><a href="docs/screenshots/overview.zh-CN.png"><img src="docs/screenshots/overview.zh-CN.png" alt="Web 界面概览：任务、上次结果和待补传归档"></a></td>
    <td width="26%" valign="top"><a href="docs/screenshots/overview-mobile.zh-CN.png"><img src="docs/screenshots/overview-mobile.zh-CN.png" alt="手机上的概览页"></a></td>
  </tr>
</table>

<details>
  <summary>更多截图：任务详情、运行输出、升级提醒</summary>
  <p><img src="docs/screenshots/task.zh-CN.png" alt="任务详情：上次失败原因与待补传归档"></p>
  <p><img src="docs/screenshots/job.zh-CN.png" alt="网页发起的运行，输出实时刷新"></p>
  <p><img src="docs/screenshots/update-banner.zh-CN.png" alt="发现新版本时的升级横幅"></p>
</details>

## 功能

- **每个任务一条流水线**：收集文件 → 打包（`tar.zst` / `tar.gz` / `zip`）→ 加密（age 或 OpenSSL AES-256）→ 上传到 WebDAV、FTP/FTPS、S3 或本机 / NFS / SMB 目录。全程流式处理，内存占用与文件大小无关。
- **也可以逐个文件同步**：`mode = "sync"` 的任务只上传新增或修改的文件，保留目录结构，可以逐个加密，每几分钟运行一次也不影响其他任务。
- **没变化就不传**：先比对文件清单，再比对归档内容；并定期（默认 7 天）做一次完整比对，补上快速判断的盲区。
- **适合大文件和不稳定的网络**：默认不限上传总时长，用停滞检测识别卡死的连接并退避重试。传失败的归档留在队列里，下次运行自动补传，只补给没传成功的目标。
- **放心交给 cron**：运行锁防止重叠执行；Ctrl-C 时保存状态再退出；单个任务失败不影响其他任务。
- **保留策略只删自己的文件**：`all` / `latest` / `latest:N` / `none`，只会删除本任务产生的归档。
- **路由器、NAS、服务器都能跑**：静态编译并内置时区数据，支持 Linux 上的 x86_64、32 位 x86、ARM（v5 到 64 位）、MIPS 和 MIPS64、LoongArch、RISC-V，以及 pfSense、OPNsense、TrueNAS CORE 所用的 FreeBSD（实验性）；路由器用的 MIPS 版本经 UPX 压缩，约 2.5 MB。
- **可选 Web 界面**（中英双语）：查看任务状态和日志、一键运行或补传，发现新版本时顶部横幅提示并可在线升级。

## 安装

**Docker**：不用下载安装。镜像 `ghcr.io/nov12/backupload` 一个容器就能完成每天的备份、频繁的同步和 Web 界面；从 [Compose 示例](docs/docker.zh-CN.md#用-compose-快速开始)开始即可。

**安装包**：从 [Releases](https://github.com/nov12/backupload/releases/latest) 下载压缩包，解压得到 `backupload`。每个版本有两种包，备份功能完全相同：

| 压缩包 | 内容 | 大小（x86_64 / MIPS） |
|---|---|---|
| `backupload_<版本>_<平台>.tar.gz` | 命令行 | 约 9.4 MB / 2.5 MB |
| `backupload-webui_<版本>_<平台>.tar.gz` | 命令行 + [Web 界面](#web-界面) | 约 13.9 MB / 3.5 MB |

| 平台 | 适用设备 |
|---|---|
| `linux_amd64` | x86_64 服务器和 PC、多数 NAS、x86 软路由 |
| `linux_arm64` | 树莓派 3/4/5（64 位系统）、ARM 服务器、较新的路由器和 NAS |
| `linux_armv7` | 带 VFPv3 的 32 位 ARM：许多路由器和 NAS、树莓派 2/3（32 位系统） |
| `linux_armv6` | 树莓派 Zero / Zero W / 1 |
| `linux_armv5` | 所有 32 位 ARM（含无浮点单元的）：老款 NAS、博通 BCM4708/4709 路由器 |
| `linux_386` | 支持 SSE2 的 32 位 x86 |
| `linux_mips_softfloat` | MIPS 大端路由器，如 OpenWrt `ath79` |
| `linux_mipsle_softfloat` | MIPS 小端路由器，如 OpenWrt `ramips`（MT7621） |
| `linux_mips64_softfloat` | MIPS64 大端，如 Cavium Octeon 路由器 |
| `linux_mips64le_softfloat` | MIPS64 小端，如龙芯 3A1000–3A4000 |
| `linux_loong64` | LoongArch：龙芯 3A5000 / 3A6000 及更新 |
| `linux_riscv64` | 64 位 RISC-V 开发板 |
| `freebsd_amd64` | FreeBSD x86_64：pfSense、OPNsense、TrueNAS CORE（实验性） |
| `freebsd_arm64` | FreeBSD 64 位 ARM，如 Netgate 1100 / 2100（实验性） |

**[安装指南](docs/install.zh-CN.md)**：怎么选安装包，以及 OpenWrt 路由器、群晖、威联通、TrueNAS SCALE、Unraid、OpenMediaVault、Linux 服务器（systemd 定时器）、树莓派，以及 pfSense / OPNsense / TrueNAS CORE 的分步说明。从源码构建见[开发说明](docs/development.zh-CN.md)。

## 快速开始

1. 写一个 `config.toml`：`backupload init` 会写出带全部选项中文注释的示例配置（即 [`config.toml`](config.toml)）。最小配置如下：

   ```toml
   [storage.nas]
   type = "webdav"
   endpoint = "https://dav.example.com/remote.php/dav/files/me/"
   username = "me"
   password = "${NAS_PASSWORD}"   # 从环境变量读取，也可以用 password_file

   [[tasks]]
   name = "documents"
   sources = ["/home/me/Documents"]
   exclude = ["*.tmp", ".cache"]

   [[tasks.targets]]
   storage = "nas"
   remote_path = "/backup/documents/"
   ```

   配置里的相对路径（`work_dir` 默认为 `./data`）都相对于配置文件所在目录（[详情](docs/configuration.zh-CN.md#相对路径)，包括从 0.1 升级时的情况）。

2. 检查配置，再试跑一次（只在本地生成归档，不上传）：

   ```bash
   backupload validate --remote # 拼错的配置项（如 stall_timout）会给出警告，再逐个登录上传目标
   backupload plan              # 每个目标实际的路径、超时和重试次数
   backupload run --dry-run     # 归档写到 work_dir/dry-run/，不上传
   backupload run
   ```

3. 加入定时运行：在 systemd 和 OpenWrt 上，`service install` 会设置每天运行一次（默认 03:30）：

   ```bash
   sudo backupload -c /etc/backupload/config.toml service install --at 03:00
   backupload -c /etc/backupload/config.toml status   # 各任务的上次结果；有需要处理的问题时退出码为 1
   ```

   配置里有 `mode = "sync"` 的任务时，还会每 5 分钟同步一次，见[同步任务](docs/configuration.zh-CN.md#同步任务)。

   NAS 系统有自己的计划任务界面，用 `service install --print --init cron` 查看要填写的内容（见[安装指南](docs/install.zh-CN.md)）。

## Web 界面

使用 `backupload-webui` 版本：

```bash
backupload hash-password     # 输出 bcrypt 哈希，填到 [webui] 的 password_hash
backupload serve             # 然后打开 http://127.0.0.1:8080
sudo backupload -c /etc/backupload/config.toml service install   # 或者开机自动启动（连同定时运行一起安装）
```

```toml
[webui]
username = "admin"
password_hash = "$2a$10$..."
```

页面显示每个任务的上次结果和待补传归档，可以随时运行任务，并查看日志文件的最新内容。界面支持中文和英文，默认跟随浏览器语言，也可以在每个页面底部切换。它不修改 `config.toml`，也不负责定时：定时运行由 `service install` 或 cron 负责，两者共用同一个运行锁。有新版本时页面顶部会出现横幅，可一键下载、按 `checksums.txt` 校验并重启到新版本。安全设置、反向代理、systemd 和在线升级的细节见 [Web 界面](docs/web-ui.zh-CN.md)。

## 命令

| 命令 | 说明 |
|---|---|
| `init` | 把带注释的示例配置写到 `-c` 指定的路径（权限 0600）；不加 `--force` 绝不覆盖已有文件 |
| `validate [-r]` | 校验配置并输出警告；`-r, --remote` 还会逐个登录上传目标 |
| `plan [-a] [-f json] [任务...]` | 打印每个任务的执行计划，包括解析后的路径；`-a` 包含已禁用的任务。不会输出密码 |
| `run [任务...]` | 运行所有已启用的任务，或只运行指定的任务。`-n` 干跑，`-p` 只补传待传归档，`--mode sync` 只运行同步任务，`--fail-fast` 遇到失败立即停止，`-v` 调试日志。参数可以写在任务名后面 |
| `status [-f json] [--max-age 26h] [任务...]` | 每个任务的上次结果、上次成功时间和待补传的归档或文件；有需要处理的问题时退出码为 1 |
| `decrypt [-o 输出] [-i key.txt] <文件>` | 解密 `.enc`（OpenSSL）或 `.age` 格式的归档或同步文件；密码来自 `--password-file`、`--task <任务名>`（读配置文件）或交互输入 |
| `daemon` | 前台常驻，自己按时运行每天的备份和频繁的同步，并启动 Web 界面（webui 版本）；用于[容器](docs/docker.zh-CN.md)等没有 systemd 或 cron 的环境。`--at 03:30`、`--sync-every 5m`、`--no-webui`、`--no-schedule` |
| `service install\|uninstall\|status` | 通过 systemd 定时器或 OpenWrt 的 cron 每天运行，每 5 分钟运行一次同步任务，并开机启动 Web 界面（webui 版本）；`--at 03:30`、`--sync-every 5m`、`--print` |
| `upgrade [--check]` | 下载最新版本，按 `checksums.txt` 校验后替换当前程序 |
| `serve [-l host:port]` | 启动 Web 界面（webui 版本） |
| `hash-password` | 生成 `webui.password_hash`（webui 版本） |
| `version` | 打印版本号；webui 版本带 `(webui)` 后缀 |

0.1.0 的 `show` 仍可使用，输出不变，但会提示已弃用，将在以后的版本中移除：请改用 `plan -a`（或 `plan -a -f json`，JSON 与之前相同）。

全局参数：`-c, --config <路径>`（默认 `./config.toml`）。`backupload help <命令>` 或 `<命令> -h` 列出全部参数。退出码：0 成功，1 失败（`run`：有任务失败），2 命令行有误。

## 文档

- [安装指南](docs/install.zh-CN.md)：路由器、NAS、服务器和树莓派的分步说明
- [配置说明](docs/configuration.zh-CN.md)：全部配置项、同步任务、文件名模板、密码与密钥、超时、保留策略、未变化判断、加密
- [Docker](docs/docker.zh-CN.md)：容器镜像、Compose 示例、挂载、定时、Web 界面、升级
- [Web 界面](docs/web-ui.zh-CN.md)：启用、安全、反向代理、systemd、在线升级
- [开发说明](docs/development.zh-CN.md)：构建、目录结构、发布流程
- [更新日志](CHANGELOG.zh-CN.md)：每个版本的变化

## 许可证

[MIT](LICENSE)
