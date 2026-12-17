#!/usr/bin/env bash
# 把 dist/ 中的安装包和 checksums.txt 发布为 GitHub Release。
#
#   publish-release.sh <tag> <说明文件>
#
# tag 由 ci.yml 的 release 任务在本次提交上创建；远端还没有时先推送（用 GITHUB_TOKEN 推送的 tag
# 不会再次触发工作流）。上次失败留下的同名草稿会先删除。需要 gh（GH_TOKEN、GH_REPO）。
set -euo pipefail

tag=$1
notes=$2

shopt -s nullglob
archives=(dist/*.tar.gz)
if [ "${#archives[@]}" -eq 0 ] || [ ! -f dist/checksums.txt ]; then
  echo "dist/ 中没有安装包或 checksums.txt" >&2
  exit 1
fi

if ! git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null; then
  git push origin "refs/tags/$tag"
fi

if [ "$(gh release view "$tag" --json isDraft --jq .isDraft 2>/dev/null || true)" = true ]; then
  gh release delete "$tag" --yes
fi

flags=(--title "backupload $tag" --notes-file "$notes" --verify-tag)
case "$tag" in
  *-*) flags+=(--prerelease) ;; # v1.2.3-rc.1 这类预发布版不会推送给在线升级
esac
gh release create "$tag" "${archives[@]}" dist/checksums.txt "${flags[@]}"
gh release view "$tag" --json url --jq .url
