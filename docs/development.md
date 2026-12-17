# Development

**English** · [简体中文](development.zh-CN.md)

## Building

Requires Go (see `go.mod` for the version).

```bash
go build -o backupload .                  # CLI
go build -tags webui -o backupload .      # with the web UI

# Release-style build: static, stripped, with the version set
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/nov12/backupload/internal/cli.version=0.1.0" -o backupload .

# Cross-compiling, e.g. for OpenWRT on MT7621
CGO_ENABLED=0 GOOS=linux GOARCH=mipsle GOMIPS=softfloat go build -trimpath -ldflags "-s -w" -o backupload .
```

The web UI code and assets (`internal/webui`, `internal/selfupdate`) are only compiled in with `-tags webui`; the CLI build contains none of it.

## Testing

```bash
go test ./...
go test -tags webui ./...
go test -race ./... && go test -race -tags webui ./...   # needs a C compiler
```

CI runs `gofmt`, `go vet` and the tests with `-race` for both builds.

## Web UI translations

Every visible text of the web UI lives in `internal/webui/locales/en.json` and `zh-CN.json` (flat `key → text` tables). Templates use `{{t "key"}}`, `{{th "key"}}` for texts containing `<strong>` / `<code>`, and `{{tn "key" n}}` for `key.one` / `key.other` plurals; Go code uses `loc.T(...)`. Add or change a text in both files. The tests fail when the two files differ in keys or format verbs, when a key is missing or unused, or when Chinese text appears in templates, Go code or `app.js`. Log lines stay in English.

## Project layout

```text
.
├── .github/
│   ├── scripts/            # CI helpers: install UPX, check the MIPS builds are compressed, plan and publish releases
│   └── workflows/ci.yml    # checks every push and PR; publishes new versions from main
├── .goreleaser.yaml        # release platforms, build flags and archives
├── assets/icon/            # icon sources (SVG and PNG sizes)
├── CHANGELOG.md            # changes per release (English; CHANGELOG.zh-CN.md in Chinese)
├── docs/                   # documentation (install guides, configuration, web UI) and screenshots
├── config.toml             # commented example configuration, shipped in releases
├── main.go
├── tools/release/          # changelog checks, version bumps and release notes (not part of the program)
└── internal/
    ├── cli/                # flags and commands; serve.go is webui-only, serve_stub.go for other builds
    ├── config/             # TOML parsing, defaults, secrets, validation, templates
    ├── runner/             # pipeline: collect → archive → hash → encrypt → upload → retention; run lock, state file
    ├── selfupdate/         # download, verify and replace the binary from GitHub Releases (used by serve only)
    └── webui/              # web UI: routes, login and CSRF, jobs, upgrade banner, templates, static files,
                            # and the translations in locales/en.json and locales/zh-CN.json
```

Tasks run one after another to avoid CPU and bandwidth spikes. Every upload protocol implements the same `Uploader` interface (`EnsureDir` / `Stat` / `Upload`), so adding one means implementing it.

## Releasing

Versions follow [Semantic Versioning](https://semver.org/). A release is published automatically whenever `main` carries a version that has no GitHub Release yet, so releasing means changing the version.

**Commits**

The subject is `type(scope): one sentence in Chinese`; the body, after a blank line, lists the details as `- ` lines:

```
fix(runner): 修复补传时重复上传已成功的目标

- 状态文件记录每个归档已到达的目标
- 补传只上传给失败的目标
```

The types are `feat`, `fix`, `perf`, `refactor`, `docs`, `test`, `ci`, `build` and `chore`; the scope names the part changed (`webui`, `runner`, `config`, …), `deps` for dependency updates and `security` for security fixes. Mark a change that needs action from users with `!` (`feat(config)!: …`) or a `- BREAKING CHANGE: …` line. The release notes list the subjects grouped by type.

**Changelog**

Add every user-facing change to `## [Unreleased]` in **both** [`CHANGELOG.md`](../CHANGELOG.md) and [`CHANGELOG.zh-CN.md`](../CHANGELOG.zh-CN.md), under `### Upgrade notes`, `Added`, `Changed`, `Fixed`, `Security` or `Removed` (`升级注意`, `新增`, `改进`, `修复`, `安全`, `移除`). Describe what changes for users and what they must do, not the implementation.

**Releasing**

1. `go run ./tools/release bump X.Y.Z` sets `version` in `internal/cli/app.go` and moves the `[Unreleased]` entries of both changelogs into `## [vX.Y.Z] - <today>`. If `[Unreleased]` is empty, it lists the commit subjects since the last release instead and asks you to rewrite them.
2. Commit (`chore(release): vX.Y.Z`) and merge to `main`.
3. The CI run of that push sees that `vX.Y.Z` has no release yet. After the checks pass, it tags the commit, builds both flavours for all platforms with [GoReleaser](https://goreleaser.com/) (and checks that the MIPS builds are UPX-compressed), and publishes the GitHub Release with the packages and `checksums.txt`.

The notes come from `go run ./tools/release notes vX.Y.Z`, never by hand: the version's section of each changelog, the commits since the previous release grouped by type, the Go version and dependency changes, and links to the full changes and to the install section of the README. Every CI run that does not release shows a preview in the summary of its build job.

Versions with a suffix such as `-rc.1` become pre-releases, which in-place upgrades never offer. Pushing a tag `vX.Y.Z` by hand, or running the workflow on `main` from the Actions page, releases the same way; use the latter to retry a failed release.

When adding or removing a platform in `.goreleaser.yaml`, update the platform tables in both READMEs and `docs/install*.md`; the `tools/release` tests check that they agree with each other and with the package names in-place upgrades look for (`internal/selfupdate.AssetName`).
