# Web 界面

[English](web-ui.md) · **简体中文**

`backupload-webui` 版本多出 `serve` 命令。启动后可以在浏览器里：

- 查看每个任务的上次结果、上次运行和成功时间、待补传的归档或文件数量
- 查看单个任务的设置、上传目标、待补传归档（以及已经传到了哪些目标）、本地保留的归档
- 运行某个任务或全部任务、只补传，实时查看输出，必要时中止
- 查看 `global.log_file` 的最新内容（cron 和网页发起的运行都会写进去）
- 查看配置概要、`plan -a` 的结果和配置警告
- 发现新版本时一键[在线升级](#在线升级)

它**不修改 config.toml**（改完刷新页面即生效，注释和格式不受影响），也**不负责定时**，定时由 [`service install`](#作为系统服务运行) 安装的定时运行（或 cron）负责。

## 界面语言

界面支持英文和简体中文。默认跟随浏览器语言（`Accept-Language` 中任何中文变体都显示中文，其他语言显示英文）；在每个页面底部（包括登录页）都可以手动切换，选择保存在 Cookie 里一年。日志始终是英文。

## 启用

```bash
# 1. 生成密码哈希（交互输入两次；也可以 echo "$PW" | backupload hash-password）
backupload hash-password

# 2. 写入 config.toml
#    [webui]
#    username = "admin"
#    password_hash = "$2a$10$..."

# 3. 启动，然后打开 http://127.0.0.1:8080
backupload serve

# 4. 或者开机自动启动，见“作为系统服务运行”
sudo backupload -c /etc/backupload/config.toml service install
```

| 配置项 | 说明 |
|---|---|
| `webui.listen` | 监听地址，默认 `127.0.0.1:8080`（只允许本机访问），[容器镜像](docker.zh-CN.md#web-界面)里默认 `0.0.0.0:8080`；也可以用 `serve -l` 临时指定 |
| `webui.username` | 登录用户名 |
| `webui.password_hash` / `password_hash_file` | `hash-password` 生成的 bcrypt 哈希，同样支持 `${ENV}` 和 `_file` 写法；不要写明文密码 |
| `webui.session_ttl` | 登录有效期，默认 `"12h"` |
| `webui.tls_cert_file` / `tls_key_file` | 两项都设置时直接提供 HTTPS |
| `webui.check_update` | 定期检查新版本并提供在线升级，默认 `true` |

`[webui]` 写错只会让 `serve` 拒绝启动；`run` / `validate` 只给出警告，不影响备份。

## 与 cron 一起用

网页上的「运行」在 `serve` 进程里执行，与 `backupload run` 使用同一个运行锁：cron 正在运行时，网页上的运行会在片刻后失败并说明锁被哪个进程持有，反之亦然，两者不会同时操作同一个待传目录和状态文件。[同步任务](configuration.zh-CN.md#同步任务)各有自己的锁：某个任务正在同步时，网页发起的运行会跳过它。网页同一时间只允许一个运行；运行记录保存在内存里（最近 10 次），重启 `serve` 后清空，完整记录看日志文件。

`serve` 收到 SIGTERM / Ctrl-C 时会先中止正在进行的运行、保存状态再退出。

## 在线升级

`serve` 启动时和之后每 6 小时查询一次 GitHub 上的最新版本（[nov12/backupload](https://github.com/nov12/backupload/releases)），页脚显示检查结果，也可以点「检查更新」立即检查。有新版本时页面顶部出现横幅：

![升级横幅](screenshots/update-banner.zh-CN.png)

点「立即升级」后：

1. 下载本机平台的 `backupload-webui` 安装包，用同一版本的 `checksums.txt` 校验 SHA256；
2. 解压出新程序，放在原程序旁边，先运行一次 `version`，确认它能在本机运行、版本号正确；
3. 用一次改名替换原程序文件（权限保持不变），然后 `serve` 原地重启到新版本：进程号不变，所以 systemd / procd 照常管理；已登录的浏览器保持登录，页面自动刷新并显示「已升级到 …」。

任何一步失败，原程序都不会被改动，横幅显示原因并可重试。升级期间网页上不能发起新的运行；有运行正在进行时需要等它结束才能升级。由 cron 启动的 `backupload run` 不受影响：替换文件不会打断已经在运行的进程，下一次 cron 就会用新版本。

注意：

- **程序所在目录必须对运行 `serve` 的用户可写**（替换需要在同一目录创建文件并改名）。不可写时横幅会说明原因并给出下载链接，需要手动替换。以专用用户运行时，可以把程序放在该用户拥有的目录，如 `/opt/backupload/`。systemd 的 `ProtectSystem=strict` 等只读保护也会阻止升级。
- 只支持 Linux 等类 Unix 系统。
- [容器镜像](docker.zh-CN.md#升级)中不支持：横幅只提示有新版本，请改为拉取新镜像。
- 需要能访问 `api.github.com` 和 `github.com`；需要代理时为 `serve` 设置环境变量 `HTTPS_PROXY`。
- 离线环境或不希望访问 GitHub 时，设置 `check_update = false`，页面不再检查和提示。
- 升级到哪个版本只由 GitHub 上的最新正式版决定（不含预发布版）；不会自动安装，必须有人点按钮。
- 命令行下用 `backupload upgrade` 也能完成同样的升级。作为服务运行的 Web 界面在重启前仍是旧版本，命令会提示如何重启。

## 安全

- 默认只监听 `127.0.0.1`。需要从其他设备访问时，推荐放在 HTTPS 反向代理后面，或配置 `tls_cert_file` / `tls_key_file`；以明文 HTTP 监听非本机地址时，启动会给出警告。
- 登录用 bcrypt 校验；同一 IP 15 分钟内失败 5 次后暂停登录。会话 Cookie 为 `HttpOnly` + `SameSite=Strict`。
- 所有会改变状态的请求（运行、中止、升级、退出）都校验 CSRF 令牌，并拒绝跨站请求；页面带严格的 Content-Security-Policy。
- 页面不显示任何密码或密钥（与 `plan` 相同）。
- `service install` 默认以 root 运行 Web 界面（除非用 `--user` 指定其他用户），因为它要执行需要读取所有备份源的任务。请让它只监听 `127.0.0.1` 或放在带认证的 HTTPS 反向代理后面，并使用强密码。

反向代理示例（Caddy，自动申请证书）：

```
backup.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

## 作为系统服务运行

```sh
sudo /opt/backupload/backupload -c /etc/backupload/config.toml service install
```

使用 `backupload-webui` 安装包并设置了 `webui.username` / `webui.password_hash` 时，这条命令会把 Web 界面安装为开机启动、崩溃后自动重启的服务：systemd 上是 `backupload-webui.service`，OpenWrt 上是 `/etc/init.d/backupload`（procd）。同时还会安装每天的定时运行，以及[同步任务](configuration.zh-CN.md#同步任务)的定时同步（`--no-schedule` 跳过，`--no-webui` 只安装定时运行）。`backupload service status` 查看两者状态，`--print` 只显示文件内容而不安装，`service uninstall` 删除它们。

服务需要以能读取备份源、写入 `work_dir` 的用户运行（`--user`，默认 root）。要使用在线升级，该用户还需要能写程序所在目录，例如 `/opt/backupload/`；生成的单元文件不使用 `ProtectSystem=` 之类的只读沙箱，因为那会阻止升级。
