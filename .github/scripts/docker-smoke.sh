#!/usr/bin/env bash
# 实际运行一遍容器镜像：版本、示例、一次备份、默认命令（daemon）的启动、Web 界面和停止。
#
#   docker-smoke.sh <镜像>
set -euo pipefail

image=$1
name=backupload-smoke
dir=$(mktemp -d)
mkdir "$dir/config" "$dir/source" "$dir/target"
echo hello > "$dir/source/hello.txt"
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT

# 以当前用户运行，顺带确认不需要 root
opts=(--user "$(id -u):$(id -g)" -e TZ=Europe/Berlin
  -v "$dir/config:/config" -v "$dir/source:/source:ro" -v "$dir/target:/target")

version=$(docker run --rm "$image" version)
echo "$version"
[[ $version == *"(webui)" ]]

# 仓库中的示例
NAS_PASSWORD=x docker compose -f examples/docker/compose.yaml config -q
docker run --rm -e NAS_PASSWORD=x -v "$PWD/examples/docker:/config:ro" "$image" validate

hash=$(echo smoke-test-password | docker run --rm -i "$image" hash-password)
cat > "$dir/config/config.toml" <<TOML
[storage.disk]
type = "local"
root = "/target"

[[tasks]]
name = "smoke"
sources = ["/source"]

[[tasks.targets]]
storage = "disk"

[webui]
username = "admin"
password_hash = "$hash"
check_update = false
TOML

docker run --rm "${opts[@]}" "$image" run
ls -l "$dir/target"/smoke_*.tar.gz

docker run -d --name "$name" "${opts[@]}" -p 127.0.0.1:8080:8080 "$image"
if ! curl -fsS -o /dev/null --retry 30 --retry-delay 1 --retry-all-errors http://127.0.0.1:8080/login; then
  docker logs "$name"
  exit 1
fi
docker exec "$name" backupload status
docker stop "$name" >/dev/null
docker logs "$name" 2>&1 | tee "$dir/daemon.log"
# TZ 生效
grep -Eq 'daily at 03:30 \(CES?T' "$dir/daemon.log"
test "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0
