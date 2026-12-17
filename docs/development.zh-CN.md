# 开发说明

[English](development.md) · **简体中文**

## 构建

需要 Go（版本见 `go.mod`）。

```bash
go build -o backupload .                  # 命令行版
go build -tags webui -o backupload .      # 带 Web 界面

# 发布构建：静态编译、去掉调试信息、写入版本号
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/nov12/backupload/internal/cli.version=0.1.0" -o backupload .

# 交叉编译，例如 OpenWRT MT7621
CGO_ENABLED=0 GOOS=linux GOARCH=mipsle GOMIPS=softfloat go build -trimpath -ldflags "-s -w" -o backupload .
```

Web 界面的代码和资源（`internal/webui`、`internal/selfupdate`）只在 `-tags webui` 时编译进去，命令行版不包含它们。

## 测试

```bash
go test ./...
go test -tags webui ./...
go test -race ./... && go test -race -tags webui ./...   # 需要 C 编译器
```

CI 同时运行这两种构建的 `gofmt`、`go vet` 和带 `-race` 的测试。

## Web 界面翻译

Web 界面的所有可见文案都在 `internal/webui/locales/en.json` 和 `zh-CN.json` 两张扁平的 `key → 文案` 表里。模板用 `{{t "key"}}`，含 `<strong>` / `<code>` 的文案用 `{{th "key"}}`，单复数用 `{{tn "key" n}}`（对应 `key.one` / `key.other`）；Go 代码用 `loc.T(...)`。新增或修改文案时两个文件都要改。两份文件的 key 或格式占位符不一致、key 缺失或没被用到、模板 / Go 代码 / `app.js` 里出现中文时，测试都会失败。日志始终是英文。

## 目录结构

```text
.
├── .github/
│   ├── scripts/            # CI：安装 UPX、检查 MIPS 版本已压缩、判断与发布 Release
│   └── workflows/ci.yml    # 检查每次推送和 PR；main 上有新版本号时发布
├── .goreleaser.yaml        # 发布平台、编译参数与打包规则
├── assets/icon/            # 图标源文件（SVG 与各尺寸 PNG）
├── CHANGELOG.md            # 各版本的变化（英文；中文为 CHANGELOG.zh-CN.md）
├── docs/                   # 文档（安装指南、配置、Web 界面）与截图
├── config.toml             # 带注释的示例配置（随发布包分发）
├── main.go
├── tools/release/          # 更新日志检查、升级版本号、生成 Release 说明（不属于程序本身）
└── internal/
    ├── cli/                # 参数解析与命令；serve.go 仅 webui 构建，serve_stub.go 为其余构建
    ├── config/             # TOML 解析、默认值、密钥读取、校验、模板
    ├── runner/             # 执行链：收集 → 打包 → 哈希 → 加密 → 上传 → 保留；运行锁、状态文件
    ├── selfupdate/         # 从 GitHub Releases 下载、校验并替换程序（仅 serve 使用）
    └── webui/              # Web 界面：路由、登录与 CSRF、任务运行、升级横幅、模板与静态资源，
                            # 以及 locales/en.json、locales/zh-CN.json 两份翻译
```

任务串行执行，避免同时打包上传带来的 CPU 和带宽尖峰。所有上传协议实现同一个 `Uploader` 接口（`EnsureDir` / `Stat` / `Upload`），新增协议只需实现它。

## 发布

版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。只要 `main` 上的版本号还没有 GitHub Release，就会自动发布，所以发布新版本就是修改版本号。

**提交信息**

标题为 `类型(范围): 中文一句话简介`，空一行后用 `- ` 逐行列出细节：

```
fix(runner): 修复补传时重复上传已成功的目标

- 状态文件记录每个归档已到达的目标
- 补传只上传给失败的目标
```

类型有 `feat`、`fix`、`perf`、`refactor`、`docs`、`test`、`ci`、`build`、`chore`；范围写改动的部分（`webui`、`runner`、`config` 等），依赖更新用 `deps`，安全修复用 `security`。需要用户做什么才能升级的变化，用 `!`（`feat(config)!: …`）或 `- BREAKING CHANGE: …` 一行标明。Release 说明按类型列出提交标题。

**更新日志**

每个面向使用者的变化都写进 [`CHANGELOG.md`](../CHANGELOG.md) 和 [`CHANGELOG.zh-CN.md`](../CHANGELOG.zh-CN.md) **两个文件**的 `## [Unreleased]`，放在 `### 升级注意`、`新增`、`改进`、`修复`、`安全`、`移除` 下（英文为 `Upgrade notes`、`Added`、`Changed`、`Fixed`、`Security`、`Removed`）。写清楚对使用者有什么变化、需要做什么，而不是实现细节。

**发布**

1. `go run ./tools/release bump X.Y.Z`：把 `internal/cli/app.go` 中的 `version` 改为 `X.Y.Z`，并把两份更新日志 `[Unreleased]` 中的条目移到 `## [vX.Y.Z] - <今天>`。`[Unreleased]` 为空时，改为列出上次发布以来的提交标题，并提示你改写。
2. 提交（`chore(release): vX.Y.Z`）并合并到 `main`。
3. 这次推送的 CI 发现 `vX.Y.Z` 还没有 Release，检查通过后给提交打 tag，用 [GoReleaser](https://goreleaser.com/) 构建两种版本的全部平台（并确认 MIPS 版本已经 UPX 压缩），然后发布 GitHub Release，附上安装包和 `checksums.txt`。

Release 说明由 `go run ./tools/release notes vX.Y.Z` 生成，不需要手写：两份更新日志中该版本的章节、上次发布以来按类型分组的提交、Go 版本和依赖变化，以及完整变更和 README 安装一节的链接。不发布的 CI 运行会在 build 任务的摘要页显示一份预览。

带 `-rc.1` 等后缀的版本发布为预发布版，不会推送给在线升级。手动推送 tag `vX.Y.Z`，或在 Actions 页面对 `main` 手动运行工作流，效果相同；后者可用于重试失败的发布。

在 `.goreleaser.yaml` 中增删平台时，要同步修改两份 README 和 `docs/install*.md` 中的平台表；`tools/release` 的测试会检查它们与在线升级查找的安装包名（`internal/selfupdate.AssetName`）一致。
