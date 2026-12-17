#!/usr/bin/env bash
# 安装固定版本的 UPX，供 goreleaser 压缩 MIPS 版本使用。
# 升级 UPX：修改 version 和 sha256（取自 GitHub Release 页面中该文件的 sha256 digest）。
set -euo pipefail

version="5.3.1"
sha256="a559745c9de96101f77cab4a71c396556181b748fcade73e51cc5a6268dcecad"
name="upx-${version}-amd64_linux"

tmp="$(mktemp -d)"
curl -fsSL -o "$tmp/upx.tar.xz" "https://github.com/upx/upx/releases/download/v${version}/${name}.tar.xz"
echo "${sha256}  $tmp/upx.tar.xz" | sha256sum -c -
tar -xJf "$tmp/upx.tar.xz" -C "$tmp"
sudo install -m 0755 "$tmp/$name/upx" /usr/local/bin/upx
upx --version | head -n 1
