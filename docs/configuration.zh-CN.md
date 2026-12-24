# 配置说明

[English](configuration.md) · **简体中文**

配置文件为 TOML，默认读取当前目录的 `config.toml`（`-c` 指定其他路径）。发布包里的 [`config.toml`](../config.toml) 带全部选项的注释，可以直接改。

- [结构](#结构)
- [配置项](#配置项)
- [同步任务](#同步任务)
- [文件名模板](#文件名模板)
- [密码与密钥](#密码与密钥)
- [超时与重试](#超时与重试)
- [远端路径](#远端路径)
- [local / nfs / smb](#local--nfs--smb)
- [待传归档与多目标](#待传归档与多目标)
- [未变化判断](#未变化判断)
- [运行锁、中断与本地目录](#运行锁中断与本地目录)
- [加密](#加密)
- [日志](#日志)

## 结构

```toml
[global]            # 全局默认值，任务可以逐项覆盖
[storage.<名称>]     # 可复用的上传端点
[[tasks]]           # 一个备份任务
[[tasks.targets]]   # 任务上传到哪些 storage
[webui]             # Web 界面，仅 webui 版本使用，见 web-ui.zh-CN.md
```

拼错的键（例如 `stall_timout`）不会被静默忽略，`validate` / `run` 会给出 `unknown config key` 警告。

## 相对路径

相对路径（`work_dir`、`state_file`、`log_file`、`output_dir`、`sources`、local/nfs/smb 存储的根目录、各 `*_file`、`age_recipient = "file:..."`、`webui.tls_*_file`）都相对于配置文件所在目录，而不是启动 backupload 时的当前目录，因此 cron、systemd 和 Web 界面总是共用同一个状态文件和运行锁。`plan` 会显示解析后的路径。

**从 0.1 升级**（0.1 按当前目录解析相对路径）：在你切换之前什么都不会变。只要之前运行留下的文件（状态文件、日志文件、输出目录或备份源）只能相对于启动 backupload 时的目录找到，它就继续按那个目录解析相对路径，行为与之前完全相同，并且每个命令都会输出“compatibility mode”警告，列出应当设置的绝对路径。切换方法：在配置文件里改用绝对路径，或把这些文件移到配置文件旁边；状态文件出现在配置文件旁边后，兼容模式即结束。兼容模式下 `service install` 会拒绝执行，因为服务从另一个目录启动。兼容模式将在以后的版本中移除。0.1 记录在状态文件里的归档路径会在第一次运行时转换为绝对路径。

## 配置项

| 配置项 | 说明 |
|---|---|
| `global.log_file` | 运行日志同时写入该文件（空表示只输出到控制台） |
| `global.log_level` | `debug` / `info` / `warn` / `error`，默认 `info` |
| `global.work_dir` | 工作目录，默认为配置文件旁边的 `./data`，存放状态文件、待传归档、临时文件和运行锁 |
| `global.state_file` | 状态文件，默认 `{work_dir}/state.json` |
| `global.upload_timeout` | 单个文件单次上传的总时长上限，默认 `"0"`（不限制） |
| `global.stall_timeout` | 连续多久没有发出数据就判定卡死并重试，默认 `"10m"`，`"0"` 关闭 |
| `global.connect_timeout` | 建连、登录、建目录、存在性检查的单步上限，默认 `"60s"`；不限制传输本身 |
| `global.retry_delay` | 首次重试前的等待时间，之后每次翻倍，最长 5 分钟，默认 `"5s"` |
| `global.progress_interval` | 上传进度日志的间隔，默认 `"1m"`，`"0"` 关闭 |
| `global.keep_archive_mode` | 上传完成后本地保留：`all` / `latest` / `latest:N` / `none`（默认） |
| `global.output_dir` | 保留归档的目录，默认 `./output` |
| `global.skip_upload_if_unchanged` | 内容没变时跳过打包和上传，默认 `false` |
| `global.quick_unchanged_check` | 先用文件清单（路径、大小、修改时间）判断是否变化，默认 `true` |
| `global.full_check_interval` | 距上次完整比对超过该间隔时，即使清单没变也完整比对一次，默认 `"7d"`，`"0"` 从不强制 |
| `global.compress` / `archive_format` | 是否压缩（默认 `true`）及格式：`tar.gz`（默认）/ `tar.zst` / `zip` |
| `global.compression_level` | `fast` / `default`（默认）/ `best` |
| `global.filename_template` | 归档文件名模板，默认 `{task}_{date}.{ext}`，见[文件名模板](#文件名模板) |
| `global.encrypt` / `encryption_method` | 是否加密（默认 `false`）及方法：`age`（默认）/ `openssl` |
| `global.age_recipient` / `password` / `password_file` | 加密密钥，见[加密](#加密) |
| `global.follow_symlinks` | 是否跟随符号链接，默认 `false` |
| `tasks[].name` | 任务名，必须唯一 |
| `tasks[].mode` | `archive`（默认）：打包成一个归档上传；`sync`：逐个上传新增或修改的文件，见[同步任务](#同步任务) |
| `tasks[].enabled` | 设为 `false` 时跳过该任务 |
| `tasks[].sources` | 备份源（文件或目录）列表 |
| `tasks[].exclude` | 排除规则（glob） |
| `tasks[].targets` | 上传目标；`keep_archive_mode = "none"` 时至少要有一个，否则可以只保留在本地 |
| `storage.<名称>.type` | `webdav` / `ftp` / `s3` / `local` / `nfs` / `smb` |
| `storage.*.remote_path` | 存储内的默认路径，见[远端路径](#远端路径) |
| `storage.*.root` | local / nfs / smb 的存储根目录（nfs / smb 为挂载点） |
| `storage.*.retry` | 每个文件最多尝试上传几次（含第一次），默认 3 |
| `storage.*.check_remote_exists` | 上传前检查远端同名文件：大小相同则跳过，大小不同则重新上传 |
| `storage.*.upload_timeout` 等 | `upload_timeout` / `stall_timeout` / `connect_timeout` / `retry_delay` 可按存储覆盖全局值 |
| `storage.*.tls` / `tls_skip_verify` | FTP over TLS；默认校验证书，只有自签名证书才需要 `tls_skip_verify = true` |
| `storage.*.force_path_style` / `server_side_encryption` | S3 path-style 访问（MinIO 等）；服务端加密 `AES256` / `aws:kms` |

除 `log_*`、`work_dir`、`state_file` 和网络超时外，`global` 里的备份选项都可以在 `[[tasks]]` 中按任务覆盖。

时长可以写成 `"90s"`、`"30m"`、`"2h30m"`、`"7d"`，也可以直接写秒数 `1800`。

## 同步任务

```toml
[[tasks]]
name = "photos"
mode = "sync"
sources = ["/mnt/data/photos"]

[[tasks.targets]]
storage = "nas"
remote_path = "/backup/"
# /mnt/data/photos/2026/a.jpg → /backup/photos/2026/a.jpg
```

`mode = "sync"` 的任务不打包：每次运行把新增或内容有变化的文件逐个上传，保留源目录名和其中的目录结构。适合经常增改、需要单独取回的文件，例如照片和文档。需要保留历史版本，或要整批恢复（包括权限和修改时间）时，用默认的归档方式。同一批文件也可以两种任务都建。

**运行**

- `backupload run` 运行所有任务，先归档后同步；`run --mode sync` 只运行同步任务，`run photos` 只运行这一个。
- 配置里有已启用的同步任务时，`service install` 除了每天的运行，还会每 5 分钟执行一次 `run --mode sync`；用 `--sync-every 1m` 修改间隔，`--sync-every 0` 表示只随每天的运行同步。第一次加入同步任务后需要再执行一次 `service install`，之后再增加的会自动包含。
- 每个同步任务有自己的运行锁和状态（`work_dir/sync/<任务名>/`），所以同步和归档互不等待。上一次同步还没结束时，新的运行会跳过这个任务，不算失败。
- `run -n` 列出将要上传的文件；`run -p` 只重试上次没传成功的文件；`status` 显示还有多少文件待传。

**哪些文件会上传**

- 大小和修改时间都没变的文件视为没有变化；有变化时比较内容的 SHA-256，内容相同就不重传。`quick_unchanged_check` 和 `full_check_interval` 同样有效：默认每 7 天重新比对一次全部内容。
- 是否已上传以本地记录为准，每个目标分别记录。因此不会发现远端副本被别人删除或修改，`check_remote_exists` 对同步任务也不起作用。要全部重传时，删除 `work_dir/sync/<任务名>/`。把存储改到另一台服务器、另一个存储桶或路径后，会自动全部重传。
- 在本地删除或改名的文件，远端旧副本**不会删除**。
- 同一路径只保留最新内容：本地文件被误改或损坏后，下次同步会覆盖远端副本。需要旧版本时，请使用归档任务或存储端的版本功能。
- 上传期间被修改的文件，下次运行会重新上传。一直在写入的文件（如正在运行的数据库、虚拟机磁盘）不适合同步，请排除，或先导出再备份；有这样的文件时“上次成功”时间不会更新，`status --max-age` 能发现。
- 某个文件上传失败不影响其他文件；同一目标连续 3 个文件失败后，本次运行不再尝试它。
- 名称中含反斜杠或控制字符（如换行）的文件会跳过，并在日志中记为 `SKIP_FILE`。`work_dir` 和任务自己的本机目标目录位于源目录内时，不会被同步。
- WebDAV 和 FTP 直接写入目标文件，覆盖时如果传输中断，远端可能暂时留下不完整的文件，下次运行会重新上传。S3 和 local / nfs / smb 不受影响。

**配置限制**

- `remote_path` / `subdir` 里不能用 `{date}`、`{time}`、`{rand}`，否则每次路径都不同，会全部重传；`{task}`、`{hostname}` 可以用。
- 同一任务的多个源不能同名，不同同步任务也不能把同名的源传到同一位置，否则文件会互相覆盖。
- 压缩、`filename_template`、`keep_archive_mode`、`output_dir` 等归档相关设置不起作用，写在同步任务里会给出警告。

**加密**

- `encrypt = true` 时每个文件单独加密，文件名后加 `.age` 或 `.enc`。**文件名和目录名不加密。**
- 没有配置密钥时，配置检查直接报错，绝不会改为明文上传。
- `encryption_method = "age"` 必须配置 `age_recipient`：age 有意让密码加密变慢，每个文件约需 1 秒和 256 MB 内存。只想用密码时改用 `openssl`。
- 对已经同步过的任务开启加密，会以新文件名重新上传全部文件；之前上传的明文副本仍留在远端，日志会提醒，需要自行删除。
- 解密单个文件：`backupload decrypt -i key.txt a.jpg.age`；整个目录：`find photos -name '*.age' -exec backupload decrypt -i key.txt {} \;`。

## 文件名模板

可用变量：`{task}` `{date}` `{time}` `{hostname}` `{index}` `{rand}` `{ext}`

- `{ext}`：根据压缩和加密自动生成，如 `tar.gz`、`tar.zst.age`、`zip.enc`；不压缩时为 `raw`。模板里没有 `{ext}` 时会自动追加。
- `{date}` / `{time}` 的格式由 `date_format`（默认 `{y}{m}{d}`）和 `time_format`（默认 `{h}{m}{s}`）决定。
- `{index}`：从 1 开始、在待传目录和保留目录中尚未使用的序号。例如 `{task}_{date}_{index}` 同一天多次运行得到 `_1`、`_2`、`_3`。只能用在文件名里。
- `{rand}`：每次运行随机生成的 8 位字符；同一次运行中文件名和远端路径里的 `{rand}` 相同。`plan` 中显示为 `{rand}`。
- 默认模板 `{task}_{date}.{ext}` 同一天多次运行会得到同名文件，远端同名文件会被覆盖；需要保留每次结果时加上 `{time}` 或 `{index}`。

## 密码与密钥

所有 `password` / `access_key` / `secret_key`（以及 `username`）都可以不明文写在配置里：

```toml
password = "${NAS_PASSWORD}"                  # 整个值写成 ${变量名}：从环境变量读取，未设置则报错
password_file = "/run/secrets/nas"            # 从文件读取（去掉末尾换行）
password_file = "${CREDENTIALS_DIRECTORY}/nas"  # 路径里也可以用 ${变量名}（如 systemd LoadCredential）
```

S3 对应 `access_key_file` / `secret_key_file`。同一字段不能同时设置值和 `_file`。只有整个值形如 `${NAME}` 时才会替换，普通密码里出现 `$` 不受影响。`plan -f json` 只显示 `password_set`，不会输出密码本身。`_file` 的相对路径相对于配置文件所在目录。

## 超时与重试

- 文件传输默认**不设总时长上限**（`upload_timeout = "0"`），再大的文件也不会因为传得久而被中断。
- 卡死的连接由 `stall_timeout` 识别：连续 10 分钟（默认）没有发出任何数据才中止本次尝试。文件已全部发出、只在等待服务端确认时不算停滞。
- `connect_timeout` 只约束建连、TLS 握手、FTP 登录，以及建目录、存在性检查等轻量操作。
- 每次重试都建立新连接（连接阶段失败也会重试），等待时间从 `retry_delay` 开始翻倍，最长 5 分钟。
- 同一次运行中某个目标失败后，后续归档不再对它重复重试，避免一个宕机的目标拖慢整次运行。
- 大文件上传时每隔 `progress_interval` 输出一次进度；完成后输出大小、耗时和平均速度。

## 远端路径

`storage.remote_path`、任务的 `remote_path` 和 `subdir` 都是**存储内部**的路径：任务的 `remote_path` 替换存储的默认值，`subdir` 追加在后面，结果永远在存储之内。路径中出现 `..` 会在 `validate` 时报错，写入前还会再检查一次。

| 类型 | 存储根 |
|---|---|
| `webdav` | `endpoint` |
| `ftp` | FTP 根目录 |
| `s3` | `bucket` |
| `local` / `nfs` / `smb` | `root`（nfs / smb 为挂载点）；不写 `root` 时为 `remote_path` |

```toml
[storage.nas]
type = "nfs"
host = "nas.lan"
root = "/mnt/nas"                # 挂载点
remote_path = "/backup/default/"

# 任务没写 remote_path                          → /mnt/nas/backup/default/
# 任务 remote_path = "/backup/documents/"，subdir = "{task}/"
#                                               → /mnt/nas/backup/documents/<任务名>/
```

不写 `root` 时，`remote_path` 本身就是存储根。`backupload plan` 会在 `remote=... -> ...` 中显示每个目标最终写入的本机目录。

## local / nfs / smb

- `nfs` / `smb` 要求共享已由系统挂载；必须配置 `host`（`port` 默认 2049 / 445），每次文件操作前会对 `host:port` 做 TCP 探测，不可达直接报错。
- `nfs` / `smb` 的存储根必须已经存在，程序不会创建它，以免共享没挂载时写到本地磁盘；根下的子目录按需创建。`local` 的存储根不存在时会自动创建。
- 先写入同目录下的临时文件，完成后再改名，目标目录里不会出现写了一半的归档。

## 待传归档与多目标

- 新归档先写到 `work_dir/tmp/`，完整生成后才移到 `work_dir/pending/<任务名>/`，待传目录里不会出现写了一半的文件。
- 每个任务有自己的待传目录；任务名互为前缀（如 `db` 和 `db_full`）也不会互相认领归档。
- 一个归档上传到所有目标才算完成。某个目标失败时，已成功的目标记录在状态文件里，下次只补传给失败的那个。`run --pending-only` 只补传，不打包。
- 全部目标成功后，按 `keep_archive_mode` 移到 `output_dir` 或删除。
- 保留策略只删除状态文件中记录的、本任务产生的归档，多个任务共用 `output_dir` 也不会互删。

## 未变化判断

开启 `skip_upload_if_unchanged` 后：

1. `quick_unchanged_check = true`（默认）时先比较源文件清单（路径、大小、修改时间、权限），与上次相同则连打包都跳过。
2. 快速判断有盲区：内容变了但大小和修改时间都没变时发现不了。所以距上次完整比对超过 `full_check_interval`（默认 7 天）时，即使清单相同也会完整比对，日志写明 `periodic full check due`。
3. 完整比对：打包后比较压缩后、加密前的 SHA256，相同则丢弃新归档，不同则上传。
4. 如果上次的归档还没传完，以上情况都会继续补传它；如果它已经丢失（例如被手动删除），则重新打包上传。

每次完整比对都会在状态文件里记录 `last_full_check_at`；`--dry-run` 和 `--pending-only` 不会修改它。

## 运行锁、中断与本地目录

- 归档任务运行期间持有 `work_dir/backupload.lock`（每个[同步任务](#同步任务)另有自己的锁）。上一次运行（例如一个很大的上传）还没结束时再次启动会在片刻后报错退出，错误里带有持锁进程的 PID。锁由操作系统管理，进程异常退出后自动释放。`status` 会显示是否有运行正在进行。
- 第一次 Ctrl-C / SIGTERM：中止正在进行的打包或上传，清理临时文件，保存状态后退出；已生成但没传完的归档留在待传目录，下次继续。卡在无法中断的系统调用里时，再按一次 Ctrl-C 强制退出。
- `run` 会自动创建 `work_dir`、状态文件所在目录、各任务的 `output_dir` 和待传目录；状态文件不存在时自动初始化。
- 配置了 `log_file` 时会先尝试创建其目录和文件；不可写时输出 `WARN` 并只输出到控制台，不中断任务。

## 加密

- 归档任务 `encrypt = true` 却没有配置密钥时，`validate` 给出警告，`run` 记录警告后不加密继续执行；[同步任务](#同步任务)则直接报错。
- 增量判断用的哈希取自**压缩后、加密前**的内容，更换密钥不会导致重新上传。
- **age**（推荐）：用 `age_recipient` 配置公钥（`age-keygen` 生成），或只配置 `password`。
- **openssl**：用 `password` / `password_file` 配置口令，与 OpenSSL 兼容。该模式没有完整性校验，优先选 age。
- 解密：`backupload decrypt x.tar.gz.enc`（交互输入密码；`--task <任务名>` 从配置文件读取密码，`-i key.txt` 指定 age 私钥文件，`-o -` 输出到标准输出）。只有解密成功后才会生成结果文件，并且绝不会写进工作目录（下次运行会上传其中待传目录里的文件）。不用 backupload 时：`age -d -i key.txt -o x.tar.zst x.tar.zst.age`，或 `openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -md sha256 -in x.tar.gz.enc -out x.tar.gz`。
- 加密会同时隐藏内部的文件名和目录结构；未加密的 zip / tar 文件列表是明文，任何人都能看到。
- 归档本身的文件名（如 `documents_20261216.tar.zst.age`）不会被加密。不想在远端暴露任务名时，让 `filename_template` 不含 `{task}`（例如 `backup_{date}_{time}`），并给每个任务设置各自的 `remote_path` 或 `subdir`，避免不同任务的归档同名覆盖。

## 日志

- `debug`：完整调试信息（任务参数、哈希、路径初始化、每次上传尝试的参数）
- `info`：关键流程（任务开始、上传、进度、完成、跳过）
- `warn`：只输出警告和错误
- `error`：只输出错误

每行以 `[LEVEL]` 开头。常用关键字：`SKIP_FILE`（收集阶段跳过的文件）、`ARCHIVE_WARN`（打包期间变化或消失的文件）、`upload attempt`、`uploading ... %`、`run finished`。
