# 更新日志

[English](CHANGELOG.md) · **简体中文**

每个版本的变化，以及升级时需要注意的事项。

## [Unreleased]

## [v0.3.0] - 2026-12-27

### 新增

- **Docker 镜像** `ghcr.io/nov12/backupload`（amd64、arm64、32 位 ARM、386、riscv64），带 Web 界面，不用下载安装。[Compose 示例](examples/docker)和[使用说明](docs/docker.zh-CN.md)涵盖挂载、定时、Web 界面和升级。容器内 `webui.listen` 默认 `0.0.0.0:8080`，升级方式是拉取新镜像。
- `backupload daemon` 前台常驻，完成 `service install` 配置的那些事：每天运行（`--at`）、同步（`--sync-every`）和 Web 界面，用于容器等没有 systemd 或 cron 的环境。
- **同步任务**：`mode = "sync"` 的任务不打包，每次运行逐个上传新增或内容有变化的文件，保留目录结构，也可以逐个加密（`a.jpg` → `a.jpg.age`），单独下载、单独解密。单向上传：在本地删除的文件，远端副本仍然保留。没写 `mode` 的任务和以前一样打包归档。每个同步任务有自己的运行锁和状态，频繁同步不会让归档任务因抢不到锁而失败，反之亦然。限制和注意事项见[配置说明](docs/configuration.zh-CN.md#同步任务)。
- `run --mode sync` / `run --mode archive` 只运行某一种任务。对同步任务，`run -n` 列出将要上传的文件，`run -p` 只重试没传成功的文件。
- 配置里有同步任务时，`service install` 还会每 5 分钟同步一次（systemd 定时器或 OpenWrt 的 cron），用 `--sync-every 1m` 修改间隔，`--sync-every 0` 关闭；`service status` 一并显示。加入第一个同步任务后请再执行一次 `service install`。
- `status`、`plan` 和 Web 界面支持同步任务：文件总数、待传文件数、每个源上传到哪里。`status -f json` 和 `plan -f json` 的每个任务新增 `mode` 字段。

### 修复

- 在自身没有时区数据的系统上（如 OpenWrt 路由器），`TZ` 现在能生效了：此前尽管程序内置了时区数据库，文件名里的日期仍是 UTC。这类系统上设置了 `TZ` 的，新文件名里的日期和时间改为该时区的。

## [v0.2.0] - 2026-12-22

### 升级注意

- **`config.toml` 中的相对路径现在相对于配置文件所在目录**，cron、`service install` 和 Web 界面因此总是使用同一个状态文件和运行锁。现有安装不受影响、照常工作：只要之前运行留下的文件（状态文件、日志文件、输出目录、备份源）只能相对于启动 backupload 时的目录找到，就继续按该目录解析相对路径（兼容模式），并且每个命令都会给出警告，列出应当设置的绝对路径。切换方法：改用绝对路径，或把这些文件移到 `config.toml` 旁边；切换之前 `service install` 会拒绝执行。兼容模式将在以后的版本中移除。0.1.0 记录在状态文件里的归档路径会在第一次运行时转换为绝对路径。

### 新增

- `service install` / `uninstall` / `status`：设置每天运行 `run`（systemd 定时器；OpenWrt 上用 cron，并使用路由器设置里的时区），Web 界面版本还会让 `serve` 开机启动（systemd 或 procd）。用 `--at 03:30,15:30` 指定时间，`--user` 指定运行用户；NAS 等有自己计划任务界面的系统，用 `--print` 查看需要手动填写的内容。再次执行时减少的组件会被删除；不是它写入的文件，只有加 `--force` 才会被替换。
- `status`：每个任务的上次结果、上次运行、上次成功时间和待补传归档，以及是否有运行正在进行。有任务需要处理时退出码为 1；`--max-age 26h` 还会报告过旧的备份，`-f json` 方便接入监控。
- `upgrade`（以及 `upgrade --check`）：在命令行安装最新版本，两种版本都支持，和 Web 界面的在线升级一样按 `checksums.txt` 校验。
- `validate --remote` 逐个登录上传目标并查询其中的文件，地址、密码或存储桶写错在第一次运行前就能发现。只能写入的 S3 密钥和只允许上传的 WebDAV 共享会通过检查并附带说明。
- `decrypt` 解密 `.enc`（OpenSSL）和 `.age` 归档，密码可以交互输入、从文件读取或取自任务配置，也可以使用 age 私钥文件。只有解密成功后才会生成结果文件，并且绝不会写进工作目录（下次运行会上传其中待传目录里的文件）。
- `init` 以 0600 权限写出带注释的示例配置；不加 `--force` 绝不替换已有文件。
- `plan -f json`，以及 `plan <任务名>...` 只看指定任务；`plan` 还会显示配置文件、工作目录、状态文件和日志文件的位置。
- 每个命令都有帮助（`backupload help <命令>` 或 `<命令> -h`），并支持 `backupload --version`。

### 改进

- `run`、`plan` 和 `status` 可以直接写任务名（`run docs photos`），参数也可以写在任务名后面。`-t a,b` 仍然可用。
- 命令行写错时退出码由 1 改为 2（其他失败仍为 1）：未知的参数和不存在的任务名。命令不接受的多余参数会报错，不再被忽略：以前 `validate config.toml` 实际检查的是 `./config.toml`，现在会提示改用 `-c`。
- 命令行中指定了已禁用（`enabled = false`）的任务时，`run` 会给出警告并像以前一样跳过，不再悄悄跳过；其他任务照常运行。
- `show` 已弃用：仍可使用、输出不变，但会在 stderr 上给出警告。请改用 `plan -a`，或用 `plan -a -f json` 得到相同的 JSON。它将在以后的版本中移除。
- 找不到配置文件时，会说明如何用 `-c` 指定其他文件，或用 `init` 新建一个。
- `-k` / `--keep-going`（本来就是默认行为）不再出现在帮助中，但仍然可以使用。

### 修复

- `run docs --dry-run` 会忽略 `docs` 及其后的所有内容，真的运行全部任务：任务名后面的参数被悄悄丢弃了。现在参数写在哪里都会被识别，所有命令都不会忽略参数。
- `<命令> -h` 打印帮助后仍以 `flag: help requested` 报错，退出码为 1。
- 配置里使用相对路径时，从不同目录启动的 cron、systemd 和 Web 界面会使用不同的状态文件和运行锁，因而可能同时运行（见升级注意）。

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
