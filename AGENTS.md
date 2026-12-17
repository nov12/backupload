# Project Instructions

- Every user-facing change gets an entry under `## [Unreleased]` in both `CHANGELOG.md` and `CHANGELOG.zh-CN.md`, in the same change.
- Commit messages: `type(scope): 中文一句话简介`, a blank line, then the details as `- ` lines. See "Releasing" in `docs/development.md` for types, scopes and breaking changes.
- A release is a version change: `go run ./tools/release bump X.Y.Z`, then merge to `main`; CI tags, builds and publishes. Never write release notes or create tags and releases by hand.
- Docs come in English (`*.md`) and Chinese (`*.zh-CN.md`), web UI text in `internal/webui/locales/en.json` and `zh-CN.json`: change both. Logs, CLI output and config keys stay English.
- Before finishing, run `go vet` and `go test` with and without `-tags webui`.
- Commits, pushes, tags and releases need the user's go-ahead.
