# Docker

[English](docker.md) · **简体中文**

镜像 `ghcr.io/nov12/backupload` 让你不用下载安装就能使用 backupload。它包含命令行和 [Web 界面](web-ui.zh-CN.md)，默认运行 [`backupload daemon`](#定时运行)：一个容器完成每天的备份、频繁的[同步](configuration.zh-CN.md#同步任务)和 Web 界面。

| 标签 | 含义 |
|---|---|
| `latest` | 最新版本 |
| `0.3` | 该次版本号下的最新版本 |
| `0.3.0` | 固定这一个版本 |

支持的平台：`linux/amd64`、`linux/arm64`、`linux/arm/v7`、`linux/arm/v6`、`linux/386`、`linux/riscv64`。没有 MIPS 镜像，这类路由器请使用[安装包](install.zh-CN.md)。

## 用 Compose 快速开始

[`examples/docker/`](../examples/docker) 中的示例有三个文件：[`compose.yaml`](../examples/docker/compose.yaml)、[`config.toml`](../examples/docker/config.toml) 和 [`.env.example`](../examples/docker/.env.example)。

```sh
mkdir -p backupload/config && cd backupload
base=https://raw.githubusercontent.com/nov12/backupload/main/examples/docker
curl -fsSLo compose.yaml $base/compose.yaml
curl -fsSLo config/config.toml $base/config.toml
curl -fsSLo .env $base/.env.example && chmod 600 .env
```

然后修改这三个文件：`.env` 里的密码；`compose.yaml` 里的主机名、时区和要备份的目录；`config/config.toml` 里的存储和任务。

```sh
docker compose run --rm backupload validate --remote   # 逐个登录上传目标
docker compose run --rm backupload run --dry-run       # 只打包到 config/data/dry-run/，不上传
docker compose up -d
docker compose logs -f
```

backupload 的所有命令都可以这样用：在运行中的容器里执行 `docker compose exec backupload backupload status`，或者用 `docker compose run --rm backupload <命令>` 另起一个容器执行。

## 路径与挂载

容器读取 `/config/config.toml`，其中写的都是**容器内**的路径。

| 容器内路径 | 内容 |
|---|---|
| `/config` | `config.toml`，以及（未另行配置时）backupload 保存的所有东西：`data/`（状态、待传归档、日志）和 `output/`（本地保留的归档）。必须可写，并且不能随容器一起丢掉 |
| `/source/...` | 要备份的内容，只读挂载（`:ro`） |
| `/target` 等 | `local`、`nfs`、`smb` 存储的目标目录 |

- `./data` 这类相对路径[相对于 `/config`](configuration.zh-CN.md#相对路径)。
- 同步任务会保留源目录的名字：`/source/photos/a.jpg` 上传为 `<remote_path>/photos/a.jpg`，挂载点的名字请按此选择。
- **`local` 存储必须放在挂载进来的目录上。** `local` 的根目录不存在时会自动创建，忘了挂载的话备份会写在容器内部，容器重建后就没了。`nfs` / `smb` 请先在宿主机挂载共享，再把该目录挂进容器；这类根目录不会被自动创建。

## 主机名

文件名和远端路径里的 `{hostname}` 是容器的主机名。Docker 会给每个新容器随机生成一个，所以**务必设置 `hostname:`**（`docker run` 用 `--hostname`）。否则每次升级都会换一个远端目录，同步任务还会把所有文件重传一遍。

## 定时运行

镜像的默认命令是 `backupload daemon`：它在前台常驻，每天 03:30 执行 `run`；有 `mode = "sync"` 的任务时，每 5 分钟执行 `run --mode sync`。在 `compose.yaml` 里修改：

```yaml
    command: ["daemon", "--at", "01:00,13:00", "--sync-every", "15m"]
```

- 请设置 `TZ`（如 `Asia/Shanghai`），否则定时时间和文件名里的日期都是 UTC。
- 修改 `config.toml` 在下一次运行时生效；修改 `[webui]` 后执行 `docker compose restart`，修改 `compose.yaml` 后执行 `docker compose up -d`。
- 容器停止期间错过的运行不会补跑，可以手动执行：`docker compose exec backupload backupload run`。
- `docker compose stop` 会让正在运行的备份先保存状态再退出，没传完的下次补传。`stop_grace_period` 为此留出时间。
- 想由宿主机来定时（cron、NAS 的计划任务）时，不用 daemon，每次备份起一个容器即可：`docker compose run --rm backupload run`。

## Web 界面

1. 生成密码哈希：`docker compose run --rm backupload hash-password`。
2. 写进 `config/config.toml`：

   ```toml
   [webui]
   username = "admin"
   password_hash = "$2a$10$..."
   ```

3. `docker compose restart`，然后打开 <http://127.0.0.1:8080>。

在容器内，Web 界面默认监听 `0.0.0.0:8080`，这样端口才能发布出来。谁能访问由 `ports` 决定：示例只发布在宿主机的 `127.0.0.1` 上。它提供的是明文 HTTP，要从其他设备访问，请放在 HTTPS 反向代理后面，或配置 `webui.tls_cert_file` / `tls_key_file`。见[安全](web-ui.zh-CN.md#安全)。

## 密码

示例从环境变量读取密码（`password = "${NAS_PASSWORD}"`，在 `.env` 里设置）。环境变量能在 `docker inspect` 里看到，[Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/) 则不会：

```yaml
services:
  backupload:
    secrets: [nas_password]
secrets:
  nas_password:
    file: ./nas_password
```

```toml
password_file = "/run/secrets/nas_password"
```

## 运行用户与权限

容器默认以 root 运行，这样能读取所有挂载进来的备份源，它写到 `./config` 里的文件也属于 root。要换一个用户运行，设置 `user: "1000:1000"`；该用户需要能读取备份源和 `config.toml`，并能写入 `/config`。

## 监控

有任务需要处理时 `backupload status` 的退出码为 1，可以直接用作健康检查（示例中已注释）：

```yaml
    healthcheck:
      test: ["CMD", "backupload", "status", "--max-age", "26h"]
      interval: 1h
      start_period: 26h
```

## 不用 Compose

```sh
docker run -d --name backupload --hostname my-server --restart unless-stopped \
  -e TZ=Asia/Shanghai -e NAS_PASSWORD \
  -v "$PWD/config:/config" -v /home/me/Documents:/source/documents:ro \
  -p 127.0.0.1:8080:8080 --stop-timeout 60 \
  ghcr.io/nov12/backupload

# 一次性命令
docker exec backupload backupload status
docker run --rm -it ghcr.io/nov12/backupload hash-password
```

## 升级

先看该版本的“升级注意”，然后：

```sh
docker compose pull && docker compose up -d
```

容器里停用了 `backupload upgrade` 和 Web 界面的“立即升级”：在容器里替换的程序会随容器一起丢失。有新版本时 Web 界面仍会提示。想自己决定何时升级，就用 `0.3` 这样的版本标签代替 `latest`。

## 自己构建镜像

```sh
git clone https://github.com/nov12/backupload.git && cd backupload
docker build -t backupload .
```
