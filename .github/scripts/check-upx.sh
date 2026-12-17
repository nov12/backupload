#!/usr/bin/env bash
# 确认 dist/ 中 32 位 MIPS 的可执行文件（命令行版和 Web 版，大端和小端，共 4 个）确实经过 UPX 压缩。
# goreleaser 找不到 upx 时只会跳过压缩，这里让构建直接失败，避免发布 10 MB 的路由器版本。
# MIPS64 不在此列：UPX 不支持它。
set -euo pipefail

shopt -s nullglob
bins=(dist/*_linux_mips_softfloat/backupload dist/*_linux_mipsle_softfloat/backupload)
if [ "${#bins[@]}" -ne 4 ]; then
  echo "dist/ 中应有 4 个 32 位 MIPS 可执行文件，实际找到 ${#bins[@]} 个" >&2
  exit 1
fi
for bin in "${bins[@]}"; do
  upx -t "$bin"
  ls -l "$bin"
done
