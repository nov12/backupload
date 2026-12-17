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
- **没变化就不传**：先比对文件清单，再比对归档内容；并定期（默认 7 天）做一次完整比对，补上快速判断的盲区。
- **适合大文件和不稳定的网络**：默认不限上传总时长，用停滞检测识别卡死的连接并退避重试。传失败的归档留在队列里，下次运行自动补传，只补给没传成功的目标。
- **放心交给 cron**：运行锁防止重叠执行；Ctrl-C 时保存状态再退出；单个任务失败不影响其他任务。
- **保留策略只删自己的文件**：`all` / `latest` / `latest:N` / `none`，只会删除本任务产生的归档。
- **路由器、NAS、服务器都能跑**：静态编译并内置时区数据，支持 Linux 上的 x86_64、32 位 x86、ARM（v5 到 64 位）、MIPS 和 MIPS64、LoongArch、RISC-V，以及 pfSense、OPNsense、TrueNAS CORE 所用的 FreeBSD（实验性）；路由器用的 MIPS 版本经 UPX 压缩，约 2.5 MB。
- **可选 Web 界面**（中英双语）：查看任务状态和日志、一键运行或补传，发现新版本时顶部横幅提示并可在线升级。

## 安装

从 [Releases](https://github.com/nov12/backupload/releases/latest) 下载压缩包，解压得到 `backupload`。每个版本有两种包，备份功能完全相同：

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

1. 写一个 `config.toml`。压缩包里的 [`config.toml`](config.toml) 带全部选项的中文注释；最小配置如下：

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

2. 检查配置，再试跑一次（只在本地生成归档，不上传）：

   ```bash
   backupload validate          # 拼错的配置项（如 stall_timout）会给出警告
   backupload plan              # 每个目标实际的路径、超时和重试次数
   backupload run --dry-run     # 归档写到 work_dir/dry-run/，不上传
   backupload run
   ```

3. 加入定时任务，例如用 `crontab -e` 每天凌晨 3 点运行：

   ```cron
   0 3 * * * /usr/local/bin/backupload -c /etc/backupload/config.toml run
   ```

## Web 界面

使用 `backupload-webui` 版本：

```bash
backupload hash-password     # 输出 bcrypt 哈希，填到 [webui] 的 password_hash
backupload serve             # 然后打开 http://127.0.0.1:8080
```

```toml
[webui]
username = "admin"
password_hash = "$2a$10$..."
```

页面显示每个任务的上次结果和待补传归档，可以随时运行任务，并查看日志文件的最新内容。界面支持中文和英文，默认跟随浏览器语言，也可以在每个页面底部切换。它不修改 `config.toml`，也不负责定时：定时仍交给 cron，两者共用同一个运行锁。有新版本时页面顶部会出现横幅，可一键下载、按 `checksums.txt` 校验并重启到新版本。安全设置、反向代理、systemd 和在线升级的细节见 [Web 界面](docs/web-ui.zh-CN.md)。

## 命令

| 命令 | 说明 |
|---|---|
| `validate` | 校验配置并输出警告 |
| `show [-f json]` | 打印解析后的配置（不会输出密码） |
| `plan [-a]` | 打印每个任务的执行计划；`-a` 包含已禁用的任务 |
| `run` | 运行所有已启用的任务。`-t a,b` 只运行指定任务，`-n` 干跑，`-p` 只补传待传归档，`--fail-fast` 遇到失败立即停止，`-v` 调试日志 |
| `serve [-l host:port]` | 启动 Web 界面（webui 版本） |
| `hash-password` | 生成 `webui.password_hash`（webui 版本） |
| `version` | 打印版本号；webui 版本带 `(webui)` 后缀 |

全局参数：`-c, --config <路径>`（默认 `./config.toml`）。全部任务成功时退出码为 0，否则为 1。

## 文档

- [安装指南](docs/install.zh-CN.md)：路由器、NAS、服务器和树莓派的分步说明
- [配置说明](docs/configuration.zh-CN.md)：全部配置项、文件名模板、密码与密钥、超时、保留策略、未变化判断、加密
- [Web 界面](docs/web-ui.zh-CN.md)：启用、安全、反向代理、systemd、在线升级
- [开发说明](docs/development.zh-CN.md)：构建、目录结构、发布流程
- [更新日志](CHANGELOG.zh-CN.md)：每个版本的变化

## 许可证

[MIT](LICENSE)
