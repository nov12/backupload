# 更新日志

[English](CHANGELOG.md) · **简体中文**

每个版本的变化，以及升级时需要注意的事项。

## [Unreleased]

## [v0.1.0] - 2026-12-17

首个公开版本。

### 新增

- **备份**：按排除规则收集文件和目录，打包为 `tar.zst`、`tar.gz` 或 `zip`，可选用 age 或与 OpenSSL 兼容的 AES-256 加密，上传到 WebDAV、FTP/FTPS、S3 或本机 / NFS / SMB 目录。全程流式处理，内存占用与文件大小无关。
- **未变化判断**：先比对文件清单，没变化的任务直接跳过；并默认每 7 天做一次完整的内容比对（`full_check_interval`）。
- **可靠上传**：大文件不限上传总时长，用停滞检测识别卡死的连接并退避重试。传失败的归档留在队列里，下次运行或 `run --pending-only` 时补传，只补给没传成功的目标。
- **本地保留策略**：`all`、`latest`、`latest:N` 或 `none`，只会删除本任务产生的归档。
- **放心交给 cron**：运行锁防止重叠执行，Ctrl-C 时先保存状态再退出，单个任务失败不影响其他任务。
- **密钥不必写进配置文件**：密码和密钥可以从环境变量（`${NAME}`）或文件（`*_file`）读取。
- **Web 界面**（`backupload-webui` 安装包，`backupload serve`）：查看任务状态、待补传归档和日志，随时运行或补传，支持中文和英文。
- **在线升级**：Web 界面定期检查 GitHub 上的新版本，按 `checksums.txt` 校验后一键安装。设置 `webui.check_update = false` 可关闭检查。
- **覆盖路由器、NAS 和服务器的安装包**：Linux 上的 x86_64 和 32 位 x86、ARM（v5、v6、v7 和 64 位）、MIPS 和 MIPS64（大端、小端）、LoongArch 以及 RISC-V，另有供 pfSense、OPNsense、TrueNAS CORE 使用的 FreeBSD x86_64 和 64 位 ARM 版本（实验性：尚未在真实的 FreeBSD 系统上测试）。全部为静态编译并内置时区数据。32 位 MIPS 版本经 UPX 压缩，约 2.5 MB，适合路由器。
- **安装指南**：覆盖 OpenWrt 路由器，群晖、威联通、TrueNAS SCALE、Unraid、OpenMediaVault 等 NAS，Linux 服务器、树莓派，以及 pfSense / OPNsense / TrueNAS CORE（[docs/install.zh-CN.md](docs/install.zh-CN.md)）。
