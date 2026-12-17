#!/usr/bin/env bash
# 决定 ci.yml 这次运行是否发布，结果（release、tag、sha）写入 $GITHUB_OUTPUT。
#
# 唯一的依据是 internal/cli/app.go 中的版本号：它还没有已发布的 GitHub Release 时，
# 就把当前提交发布为 v<版本号>。所以“改版本号并合并到 main”就是全部的发布操作。
# 手动推送的 tag 必须与代码中的版本号一致。
#
# 需要 gh（GH_TOKEN、GH_REPO）和完整的 git 历史与 tag。
set -euo pipefail

out=${GITHUB_OUTPUT:-/dev/stdout}
version=$(go run ./tools/release version)
tag="v$version"
sha=$(git rev-parse HEAD)

if [ "${GITHUB_REF_TYPE:-branch}" = tag ] && [ "${GITHUB_REF_NAME:-}" != "$tag" ]; then
  echo "::error::推送的 tag 是 ${GITHUB_REF_NAME:-}，但 internal/cli/app.go 中的版本号是 $version。请用 go run ./tools/release bump 修改版本号。"
  exit 1
fi

# 已经发布过（不是草稿）就什么也不做：平时推送到 main 都走这里。
if [ "$(gh release view "$tag" --json isDraft --jq .isDraft 2>/dev/null || true)" = false ]; then
  echo "$tag 已经发布，无需操作"
  printf 'release=false\ntag=%s\nsha=%s\n' "$tag" "$sha" >> "$out"
  exit 0
fi

# tag 已存在（比如上次发布中途失败）时，只能为它指向的那个提交补发。
if tagged=$(git rev-parse -q --verify "refs/tags/$tag^{commit}"); then
  if [ "$tagged" != "$sha" ]; then
    echo "::error::tag $tag 已指向提交 $tagged，而不是当前提交 $sha。要发布当前提交，请先用 go run ./tools/release bump 升级版本号。"
    exit 1
  fi
fi

# 两份更新日志必须有这个版本的章节，否则在这里失败，不会进入构建。
go run ./tools/release check "$tag"

echo "将把 $sha 发布为 $tag"
printf 'release=true\ntag=%s\nsha=%s\n' "$tag" "$sha" >> "$out"
