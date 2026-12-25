package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nov12/backupload/internal/selfupdate"
)

// ---------- the real repository ----------

func TestRepositoryChangelogs(t *testing.T) {
	t.Chdir("../..")
	version, err := readVersion(appFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loadSections("v" + version); err != nil {
		t.Fatalf("the code version needs matching changelog sections: %v", err)
	}
	for _, l := range langs {
		data, err := os.ReadFile(l.changelog)
		if err != nil {
			t.Fatal(err)
		}
		c, err := parseChangelog(l.changelog, string(data))
		if err != nil {
			t.Fatal(err)
		}
		if c.String() != string(data) {
			t.Errorf("%s is not in the layout bump writes (one blank line around headings, one newline at the end)", l.changelog)
		}
		for _, s := range c.sections {
			if s.name == "Unreleased" {
				continue
			}
			if _, err := parseRelease(l.changelog, l.code, s); err != nil {
				t.Error(err)
			}
		}
	}

}

// The platform list must agree everywhere it appears.
func TestPlatformListsAgree(t *testing.T) {
	t.Chdir("../..")
	data, err := os.ReadFile(".goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	flavours := map[string][]string{}
	for id, built := range goreleaserPlatforms(t, string(data)) {
		flavour := "command line"
		if strings.Contains(id, "webui") {
			flavour = "web UI"
		}
		flavours[flavour] = append(flavours[flavour], built...)
	}
	codes := sorted(flavours["command line"])
	if len(flavours) != 2 || len(codes) == 0 {
		t.Fatalf("expected command-line and web UI builds, got %v", flavours)
	}
	if web := sorted(flavours["web UI"]); strings.Join(web, " ") != strings.Join(codes, " ") {
		t.Errorf(".goreleaser.yaml builds the command line for %v but the web UI for %v", codes, web)
	}
	for _, file := range []string{"README.md", "README.zh-CN.md", "docs/install.md", "docs/install.zh-CN.md"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, code := range codes {
			if !bytes.Contains(text, []byte("`"+code+"`")) {
				t.Errorf("%s does not describe the platform `%s` that .goreleaser.yaml builds", file, code)
			}
		}
	}
	// In-place upgrades must ask for exactly these archive names.
	for _, code := range codes {
		os, arch, _ := strings.Cut(code, "_")
		p := selfupdate.Platform{OS: os, Arch: strings.TrimSuffix(arch, "_softfloat")}
		if v, ok := strings.CutPrefix(arch, "armv"); ok {
			p.Arch, p.ARM = "arm", v
		}
		if got, want := selfupdate.AssetName("backupload", "1.0.0", p), "backupload_1.0.0_"+code+".tar.gz"; got != want {
			t.Errorf("selfupdate.AssetName(%+v) = %s, the release has %s", p, got, want)
		}
	}
}

// goreleaserPlatforms returns, per build id, the platform codes it makes.
func goreleaserPlatforms(t *testing.T, text string) map[string][]string {
	t.Helper()
	type build struct{ lists map[string][]string }
	builds := map[string]*build{}
	var current *build
	key := ""
	inBuilds := false
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#") && line != "" {
			inBuilds = line == "builds:"
			current, key = nil, ""
			continue
		}
		if !inBuilds {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if id, ok := strings.CutPrefix(trimmed, "- id: "); ok {
			current = &build{lists: map[string][]string{}}
			builds[id] = current
			continue
		}
		if k, ok := strings.CutSuffix(trimmed, ":"); ok {
			key = k
			continue
		}
		if item, ok := strings.CutPrefix(trimmed, "- "); ok && current != nil {
			current.lists[key] = append(current.lists[key], strings.Trim(item, `"`))
		}
	}
	out := map[string][]string{}
	for id, b := range builds {
		var codes []string
		for _, goos := range b.lists["goos"] {
			for _, arch := range b.lists["goarch"] {
				switch {
				case arch == "arm":
					for _, v := range b.lists["goarm"] {
						codes = append(codes, goos+"_armv"+v)
					}
				case strings.HasPrefix(arch, "mips"):
					for _, v := range b.lists["gomips"] {
						codes = append(codes, goos+"_"+arch+"_"+v)
					}
				default:
					codes = append(codes, goos+"_"+arch)
				}
			}
		}
		out[id] = sorted(codes)
	}
	return out
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// ---------- parsing ----------

func TestParseReleaseRejectsBadSections(t *testing.T) {
	cases := map[string]string{
		"unknown heading":       "### Bugfixes\n\n- a",
		"entry outside":         "- a\n\n### Fixed\n\n- b",
		"empty category":        "### Added\n\n### Fixed\n\n- b",
		"out of order":          "### Fixed\n\n- a\n\n### Added\n\n- b",
		"repeated category":     "### Fixed\n\n- a\n\n### Fixed\n\n- b",
		"no entries at all":     "Just a summary.",
		"chinese heading in en": "### 修复\n\n- a",
	}
	for name, body := range cases {
		s := &section{name: "v1.0.0", body: strings.Split(body, "\n")}
		if _, err := parseRelease("CHANGELOG.md", "en", s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := &section{name: "v1.0.0", body: strings.Split("Summary.\n\n### Upgrade notes\n\n- a\n  continued\n\n### Fixed\n\n- b\n- c", "\n")}
	r, err := parseRelease("CHANGELOG.md", "en", s)
	if err != nil || r.entries() != 3 || len(r.summary) != 1 {
		t.Fatalf("valid section: %+v %v", r, err)
	}
}

func TestSameShape(t *testing.T) {
	parse := func(lang, body string) release {
		r, err := parseRelease("x", lang, &section{name: "v1.0.0", body: strings.Split(body, "\n")})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	en := parse("en", "### Added\n\n- a\n- b\n\n### Fixed\n\n- c")
	if err := sameShape("v1.0.0", en, parse("zh-CN", "### 新增\n\n- 甲\n- 乙\n\n### 修复\n\n- 丙")); err != nil {
		t.Fatalf("matching sections rejected: %v", err)
	}
	for name, zh := range map[string]string{
		"missing entry":    "### 新增\n\n- 甲\n\n### 修复\n\n- 丙",
		"missing category": "### 新增\n\n- 甲\n- 乙",
		"summary only zh":  "摘要。\n\n### 新增\n\n- 甲\n- 乙\n\n### 修复\n\n- 丙",
	} {
		if err := sameShape("v1.0.0", en, parse("zh-CN", zh)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		subject, body, group, text string
		hidden                     bool
	}{
		{"feat(webui): 新增按钮", "", groupFeature, "新增按钮", false},
		{"fix: 修复上传", "", groupFix, "修复上传", false},
		{"build(deps): bump x from 1 to 2", "", groupPatch, "bump x from 1 to 2", false},
		{"fix(security): 校验路径", "", groupPatch, "校验路径", false},
		{"perf: 更快", "", groupImprove, "更快", false},
		{"docs: 安装指南", "", groupDocs, "安装指南", false},
		{"feat!: 改配置", "", groupBreaking, "改配置", false},
		{"fix(config): 改默认值", "说明\n\nBREAKING CHANGE: 需要手动修改 x", groupBreaking, "改默认值: 需要手动修改 x", false},
		{"Update README", "", groupOther, "Update README", false},
		{"test: 补测试", "", "", "", true},
		{"ci: 调整", "", "", "", true},
		{"chore(release): v1.2.0", "", "", "", true},
	}
	for _, tc := range cases {
		ch, ok := classify(commit{sha: strings.Repeat("a", 40), subject: tc.subject, body: tc.body})
		if ok == tc.hidden || (!tc.hidden && (ch.group != tc.group || ch.text != tc.text)) {
			t.Errorf("classify(%q) = %+v, %v", tc.subject, ch, ok)
		}
	}
}

func TestAbsoluteLinks(t *testing.T) {
	const base = "https://example.com/r/blob/v1.0.0/"
	for in, want := range map[string]string{
		"[a](docs/a.md#b)":                   "[a](" + base + "docs/a.md#b)",
		"[a](./examples/docker), [b](/c.md)": "[a](" + base + "examples/docker), [b](" + base + "c.md)",
		"[a](#v090---2026-01-01)":            "[a](" + base + "CHANGELOG.md#v090---2026-01-01)",
		"[a](https://example.org/x)":         "[a](https://example.org/x)",
		"[a](mailto:x@example.org)":          "[a](mailto:x@example.org)",
		"`sources[0](x y)` and (see docs)":   "`sources[0](x y)` and (see docs)",
	} {
		if got := absoluteLinks(in, "https://example.com/r", "v1.0.0", "CHANGELOG.md"); got != want {
			t.Errorf("absoluteLinks(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseGoMod(t *testing.T) {
	mod := parseGoMod("module x\n\ngo 1.26.2\n\ntoolchain go1.26.4\n\nrequire example.com/one v1.0.0\n\nrequire (\n\texample.com/two v2.0.0\n\texample.com/three v0.3.0 // indirect\n)\n")
	if mod.goVersion != "1.26.2" || mod.toolchain != "go1.26.4" || len(mod.requires) != 3 ||
		mod.requires["example.com/two"].version != "v2.0.0" || !mod.requires["example.com/three"].indirect || mod.requires["example.com/one"].indirect {
		t.Fatalf("parseGoMod = %+v", mod)
	}
}

// ---------- a temporary repository ----------

func gitT(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func commitAll(t *testing.T, subject string, body ...string) {
	t.Helper()
	gitT(t, "add", "-A")
	args := []string{"commit", "-q", "--allow-empty", "-m", subject}
	for _, b := range body {
		args = append(args, "-m", b)
	}
	gitT(t, args...)
}

const changelogEN = `# Changelog

Intro.

## [Unreleased]
%s
## [v0.1.0] - 2026-01-01

First release.

### Added

- Everything.
`

const changelogZH = `# 更新日志

简介。

## [Unreleased]
%s
## [v0.1.0] - 2026-01-01

首个版本。

### 新增

- 全部功能。
`

func changelogs(en, zh string) map[string]string {
	return map[string]string{
		"CHANGELOG.md":       strings.Replace(changelogEN, "%s", en, 1),
		"CHANGELOG.zh-CN.md": strings.Replace(changelogZH, "%s", zh, 1),
	}
}

// newRepo creates a repository whose first commit is tagged v0.1.0.
func newRepo(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	gitT(t, "init", "-q", "-b", "main")
	files := changelogs("", "")
	files["internal/cli/app.go"] = "package cli\n\nvar version = \"0.1.0\"\n"
	files["go.mod"] = "module x\n\ngo 1.26.2\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/gone v0.1.0\n\texample.com/ind v0.1.0 // indirect\n)\n"
	write(t, files)
	commitAll(t, "feat: 首个版本")
	gitT(t, "tag", "v0.1.0")
}

func TestBumpMovesUnreleased(t *testing.T) {
	newRepo(t)
	write(t, changelogs("\n### Fixed\n\n- Fixed uploads.\n", "\n### 修复\n\n- 修复上传。\n"))
	var out, errOut bytes.Buffer
	if err := run([]string{"bump", "0.1.1", "-date", "2026-02-03"}, &out, &errOut); err != nil {
		t.Fatalf("bump: %v\n%s", err, errOut.String())
	}
	if v, _ := readVersion(appFile); v != "0.1.1" {
		t.Fatalf("version = %s", v)
	}
	en := read(t, "CHANGELOG.md")
	if !strings.Contains(en, "## [Unreleased]\n\n## [v0.1.1] - 2026-02-03\n\n### Fixed\n\n- Fixed uploads.\n\n## [v0.1.0]") {
		t.Fatalf("CHANGELOG.md after bump:\n%s", en)
	}
	if !strings.Contains(read(t, "CHANGELOG.zh-CN.md"), "## [v0.1.1] - 2026-02-03\n\n### 修复\n\n- 修复上传。") {
		t.Fatal("CHANGELOG.zh-CN.md not bumped")
	}
	if errOut.Len() != 0 {
		t.Fatalf("unexpected warning: %s", errOut.String())
	}
	if err := run([]string{"check", "v0.1.1"}, &out, &errOut); err != nil {
		t.Fatalf("check after bump: %v", err)
	}
	if err := run([]string{"bump", "0.1.1"}, &out, &errOut); err == nil {
		t.Fatal("bumping to the same version must fail")
	}
}

func TestBumpRefusesMismatchedChangelogs(t *testing.T) {
	newRepo(t)
	write(t, changelogs("\n### Fixed\n\n- One.\n- Two.\n", "\n### 修复\n\n- 一。\n"))
	before := read(t, "CHANGELOG.md") + read(t, "CHANGELOG.zh-CN.md") + read(t, appFile)
	var out, errOut bytes.Buffer
	err := run([]string{"bump", "0.2.0"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "every entry needs both languages") {
		t.Fatalf("expected a mismatch error, got %v", err)
	}
	if after := read(t, "CHANGELOG.md") + read(t, "CHANGELOG.zh-CN.md") + read(t, appFile); after != before {
		t.Fatal("a failed bump must not change any file")
	}
}

func TestBumpFillsEmptyUnreleasedFromCommits(t *testing.T) {
	newRepo(t)
	commitAll(t, "fix(upload): 修复超时")
	commitAll(t, "feat: 新增 S3 支持")
	commitAll(t, "test: 补测试")
	commitAll(t, "docs: 更新文档")
	var out, errOut bytes.Buffer
	if err := run([]string{"bump", "0.2.0", "-date", "2026-02-03"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "commit messages") {
		t.Fatalf("expected a warning to rewrite the entries, got %q", errOut.String())
	}
	if en := read(t, "CHANGELOG.md"); !strings.Contains(en, "### Added\n\n- 新增 S3 支持\n\n### Fixed\n\n- 修复超时") || strings.Contains(en, "补测试") || strings.Contains(en, "更新文档") {
		t.Fatalf("CHANGELOG.md:\n%s", en)
	}
	if !strings.Contains(read(t, "CHANGELOG.zh-CN.md"), "### 新增\n\n- 新增 S3 支持\n\n### 修复\n\n- 修复超时") {
		t.Fatal("CHANGELOG.zh-CN.md not filled")
	}
}

func TestBumpNeedsSomethingToRelease(t *testing.T) {
	newRepo(t)
	commitAll(t, "test: 补测试")
	var out, errOut bytes.Buffer
	if err := run([]string{"bump", "0.2.0"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "[Unreleased] is empty") {
		t.Fatalf("expected an error, got %v", err)
	}
}

func TestPreviousTag(t *testing.T) {
	newRepo(t)
	commitAll(t, "feat: a")
	gitT(t, "tag", "v0.2.0-rc.1")
	commitAll(t, "feat: b")
	for version, want := range map[string]string{"0.1.0": "", "0.2.0-rc.2": "v0.2.0-rc.1", "0.2.0": "v0.1.0", "0.1.1": "v0.1.0"} {
		if got, err := previousTag(version, "HEAD"); err != nil || got != want {
			t.Errorf("previousTag(%s) = %q, %v; want %q", version, got, err, want)
		}
	}
}

func TestNotes(t *testing.T) {
	newRepo(t)
	commitAll(t, "feat(webui): 新增按钮", "- 页面顶部多一个按钮")
	commitAll(t, "fix: 修复上传 (#12)")
	commitAll(t, "fix(config): 改默认值", "- 默认值改为 1\n- BREAKING CHANGE: 需要在配置中加上 x = 1")
	commitAll(t, "docs: 安装指南")
	commitAll(t, "test: 补测试")
	commitAll(t, "Update something")
	write(t, map[string]string{"go.mod": "module x\n\ngo 1.26.4\n\nrequire (\n\texample.com/a v1.1.0\n\texample.com/new v0.1.0\n\texample.com/ind v0.2.0 // indirect\n)\n"})
	commitAll(t, "build(deps): bump example.com/a")
	write(t, changelogs("\n### Upgrade notes\n\n- Add `x = 1`.\n\n### Fixed\n\n- Uploads work, see [the guide](docs/guide.md#a).\n", "\n### 升级注意\n\n- 加上 `x = 1`。\n\n### 修复\n\n- 上传正常，见[指南](docs/guide.zh-CN.md#甲)。\n"))
	var out, errOut bytes.Buffer
	if err := run([]string{"bump", "0.2.0", "-date", "2026-02-03"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	commitAll(t, "chore(release): v0.2.0")

	out.Reset()
	if err := run([]string{"notes", "v0.2.0"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	notes := out.String()
	repo := defaultRepo
	for _, want := range []string{
		"### Upgrade notes\n\n- Add `x = 1`.\n\n### Fixed\n\n- Uploads work, see [the guide](" + repo + "/blob/v0.2.0/docs/guide.md#a).\n\n---\n\n### 升级注意\n\n- 加上 `x = 1`。\n\n### 修复\n\n- 上传正常，见[指南](" + repo + "/blob/v0.2.0/docs/guide.zh-CN.md#甲)。\n\n---\n\n### Commits\n\n",
		"**Breaking changes**\n\n- **config**: 改默认值: 需要在配置中加上 x = 1 ([`",
		"**Features**\n\n- **webui**: 新增按钮 ([`",
		"**Fixes**\n\n- 修复上传 (#12) ([`",
		"**Security and dependencies**\n\n- **deps**: bump example.com/a ([`",
		"**Documentation**\n\n- 安装指南",
		"**Other**\n\n- Update something",
		"2 more commits only touch tests, CI or the build.\n\n### Dependencies\n\n- Built with go",
		"- Go (go.mod): 1.26.2 → 1.26.4\n",
		"- `example.com/a`: v1.0.0 → v1.1.0\n",
		"- `example.com/gone` v0.1.0 (removed)\n",
		"- `example.com/new` v0.1.0 (new)\n",
		"- 1 indirect dependencies changed\n",
		"\n**Full changes**: " + repo + "/compare/v0.1.0...v0.2.0 · **Which package?** [Install](" + repo + "/blob/v0.2.0/README.md#install) · [安装](" + repo + "/blob/v0.2.0/README.zh-CN.md#安装)\n",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes are missing %q", want)
		}
	}
	// No language labels, install guides, download tables or text repeated in
	// both languages: the changelogs speak for themselves.
	for _, unwanted := range []string{"## English", "## 中文", "首个版本", "补测试", "chore(release)", "页面顶部", "<details>", "· 新功能", "Downloads", "checksums"} {
		if strings.Contains(notes, unwanted) {
			t.Errorf("notes contain %q", unwanted)
		}
	}
	if regexp.MustCompile(`\]\((?:[^h#)]|h[^t])`).MatchString(notes) {
		t.Error("notes contain a relative link")
	}
}

func TestNotesForTheFirstRelease(t *testing.T) {
	newRepo(t)
	var out, errOut bytes.Buffer
	if err := run([]string{"notes", "v0.1.0"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	notes := out.String()
	for _, want := range []string{"First release.\n\n### Added\n\n- Everything.\n\n---\n\n首个版本。", "- 首个版本 ([`", "### Dependencies\n\n- Built with go", defaultRepo + "/commits/v0.1.0 ·"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes are missing %q", want)
		}
	}
	if strings.Count(notes, "\n- ") != 4 { // one entry per changelog, one commit, the Go version
		t.Errorf("unexpected entries in the first release's notes:\n%s", notes)
	}
	if err := run([]string{"notes", "v0.3.0"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "bump 0.3.0") {
		t.Fatalf("a version without a changelog section: %v", err)
	}
}
