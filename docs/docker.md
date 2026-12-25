# Docker

**English** · [简体中文](docker.zh-CN.md)

The image `ghcr.io/nov12/backupload` runs backupload without installing anything. It contains the command line and the [web UI](web-ui.md), and by default runs [`backupload daemon`](#schedule): the daily backup, frequent [syncs](configuration.md#sync-tasks) and the web UI in one container.

| Tag | Meaning |
|---|---|
| `latest` | the newest release |
| `0.3` | the newest release of that minor version |
| `0.3.0` | exactly that release |

Platforms: `linux/amd64`, `linux/arm64`, `linux/arm/v7`, `linux/arm/v6`, `linux/386`, `linux/riscv64`. There are no MIPS images: on such routers, use the [packages](install.md).

## Quick start with Compose

The example in [`examples/docker/`](../examples/docker) has three files: [`compose.yaml`](../examples/docker/compose.yaml), [`config.toml`](../examples/docker/config.toml) and [`.env.example`](../examples/docker/.env.example). Their comments are in Chinese; this page explains the same.

```sh
mkdir -p backupload/config && cd backupload
base=https://raw.githubusercontent.com/nov12/backupload/main/examples/docker
curl -fsSLo compose.yaml $base/compose.yaml
curl -fsSLo config/config.toml $base/config.toml
curl -fsSLo .env $base/.env.example && chmod 600 .env
```

Then edit all three: the password in `.env`; the host name, time zone and directories to back up in `compose.yaml`; the storage and tasks in `config/config.toml`.

```sh
docker compose run --rm backupload validate --remote   # logs in to every target
docker compose run --rm backupload run --dry-run       # archive into config/data/dry-run/, no upload
docker compose up -d
docker compose logs -f
```

Every backupload command works the same way: `docker compose exec backupload backupload status` in the running container, or `docker compose run --rm backupload <command>` in a new one.

## Paths and volumes

The container reads `/config/config.toml`, and paths in it are paths **inside the container**.

| In the container | Contents |
|---|---|
| `/config` | `config.toml` and, unless configured otherwise, everything backupload keeps: `data/` (state, archives waiting for upload, log) and `output/` (kept archives). It must be writable and should survive the container |
| `/source/...` | What to back up; mount it read-only (`:ro`) |
| `/target`, ... | Targets of `local`, `nfs` and `smb` storages |

- Relative paths such as `./data` are [relative to `/config`](configuration.md#relative-paths).
- A sync task keeps the name of its source directory: `/source/photos/a.jpg` is uploaded as `<remote_path>/photos/a.jpg`, so choose the mount point accordingly.
- **A `local` storage must be on a mounted volume.** A missing `local` root is created, so without the mount the backups land inside the container and are gone when it is recreated. For `nfs` / `smb`, mount the share on the host and mount that directory into the container; such a root is never created.

## Host name

`{hostname}` in file names and remote paths is the container's host name. Docker picks a random one for every new container, so **set `hostname:`** (`--hostname` with `docker run`). Otherwise every upgrade starts a new remote directory, and sync tasks upload everything again.

## Schedule

The image's default command is `backupload daemon`: it stays in the foreground, starts `run` every day at 03:30 and, when a task has `mode = "sync"`, `run --mode sync` every 5 minutes. Change that in `compose.yaml`:

```yaml
    command: ["daemon", "--at", "01:00,13:00", "--sync-every", "15m"]
```

- Set `TZ` (e.g. `Asia/Shanghai`), or the times and the dates in file names are UTC.
- Edits to `config.toml` apply to the next run; after changing `[webui]`, run `docker compose restart`, and after changing `compose.yaml`, `docker compose up -d`.
- A run missed while the container was stopped is not caught up. Start one by hand: `docker compose exec backupload backupload run`.
- `docker compose stop` stops running backups, which save their state first; what was not uploaded is retried by the next run. `stop_grace_period` gives them time to do so.
- To schedule from the host instead (cron, a NAS task scheduler), skip the daemon and run one container per backup: `docker compose run --rm backupload run`.

## Web UI

1. Create a password hash: `docker compose run --rm backupload hash-password`.
2. Add it to `config/config.toml`:

   ```toml
   [webui]
   username = "admin"
   password_hash = "$2a$10$..."
   ```

3. `docker compose restart`, then open <http://127.0.0.1:8080>.

Inside the container the web UI listens on `0.0.0.0:8080` by default, so that the port can be published. Who can reach it is decided by the `ports` entry: the example publishes it on the host's `127.0.0.1` only. It speaks plain HTTP, so to use it from other devices put it behind an HTTPS reverse proxy, or set `webui.tls_cert_file` / `tls_key_file`. See [security](web-ui.md#security).

## Passwords

The example reads the password from the environment (`password = "${NAS_PASSWORD}"`, set in `.env`). Environment variables show up in `docker inspect`; [Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/) do not:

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

## User and permissions

The container runs as root, so it can read every mounted source, and the files it writes into `./config` belong to root. To run as another user, set `user: "1000:1000"`; that user must be able to read the sources and `config.toml` and to write `/config`.

## Monitoring

`backupload status` exits with 1 when a task needs attention, so it can serve as a health check (commented out in the example):

```yaml
    healthcheck:
      test: ["CMD", "backupload", "status", "--max-age", "26h"]
      interval: 1h
      start_period: 26h
```

## Without Compose

```sh
docker run -d --name backupload --hostname my-server --restart unless-stopped \
  -e TZ=Europe/Berlin -e NAS_PASSWORD \
  -v "$PWD/config:/config" -v /home/me/Documents:/source/documents:ro \
  -p 127.0.0.1:8080:8080 --stop-timeout 60 \
  ghcr.io/nov12/backupload

# one-off commands
docker exec backupload backupload status
docker run --rm -it ghcr.io/nov12/backupload hash-password
```

## Upgrading

Read the release's "Upgrade notes", then:

```sh
docker compose pull && docker compose up -d
```

`backupload upgrade` and the web UI's "Upgrade now" are disabled in the container: a binary replaced there would be lost with the container. The web UI still tells you when a new release is out. To decide yourself when to move on, use a version tag such as `0.3` instead of `latest`.

## Build the image yourself

```sh
git clone https://github.com/nov12/backupload.git && cd backupload
docker build -t backupload .
```
