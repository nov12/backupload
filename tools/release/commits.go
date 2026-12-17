package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"

	"github.com/nov12/backupload/internal/selfupdate"
)

func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// previousTag returns the newest release tag below version that target
// contains, or "" for the first release. A stable version is compared with
// the previous stable one, so v0.2.0 lists everything since v0.1.0, not
// just what came after v0.2.0-rc.1.
func previousTag(version, target string) (string, error) {
	out, err := git("tag", "--list", "v*", "--merged", target)
	if err != nil {
		return "", err
	}
	stable := !strings.Contains(version, "-")
	best := ""
	for _, tag := range strings.Fields(out) {
		v, err := tagVersion(tag)
		if err != nil || selfupdate.Compare(v, version) >= 0 || (stable && strings.Contains(v, "-")) {
			continue
		}
		if best == "" || selfupdate.Compare(v, best[1:]) > 0 {
			best = tag
		}
	}
	return best, nil
}

type commit struct{ sha, subject, body string }

// commitsBetween lists the commits after from up to to, newest first,
// without merge commits. An empty from means the whole history.
func commitsBetween(from, to string) ([]commit, error) {
	rev := to
	if from != "" {
		rev = from + ".." + to
	}
	out, err := git("log", "--no-merges", "--format=%H%x1f%s%x1f%b%x1e", rev)
	if err != nil {
		return nil, err
	}
	var commits []commit
	for _, record := range strings.Split(out, "\x1e") {
		fields := strings.SplitN(strings.TrimLeft(record, "\n"), "\x1f", 3)
		if len(fields) == 3 {
			commits = append(commits, commit{sha: fields[0], subject: fields[1], body: fields[2]})
		}
	}
	return commits, nil
}

// Commit groups in the release notes, in display order.
const (
	groupBreaking = "breaking"
	groupFeature  = "feat"
	groupFix      = "fix"
	groupPatch    = "patch"
	groupImprove  = "improve"
	groupDocs     = "docs"
	groupOther    = "other"
)

var commitGroups = []struct{ key, title string }{
	{groupBreaking, "Breaking changes"},
	{groupFeature, "Features"},
	{groupFix, "Fixes"},
	{groupPatch, "Security and dependencies"},
	{groupImprove, "Improvements"},
	{groupDocs, "Documentation"},
	{groupOther, "Other"},
}

var conventionalRE = regexp.MustCompile(`^([A-Za-z]+)(?:\(([^)]*)\))?(!)?:\s*(.+)$`)

type change struct {
	group string
	scope string
	text  string
	sha   string
}

// classify sorts a commit by its Conventional Commits type. Commits that
// only touch tests, CI, the build or chores (ok=false) stay out of the
// notes, as do the release commits themselves.
func classify(c commit) (ch change, ok bool) {
	ch.sha = c.sha
	m := conventionalRE.FindStringSubmatch(c.subject)
	if m == nil {
		ch.group, ch.text = groupOther, c.subject
		return ch, true
	}
	kind, scope, desc := strings.ToLower(m[1]), m[2], m[4]
	ch.scope, ch.text = scope, desc
	if kind == "chore" && scope == "release" {
		return ch, false
	}
	if note := breakingNote(c.body); m[3] != "" || note != "" {
		ch.group = groupBreaking
		if note != "" {
			ch.text = desc + ": " + note
		}
		return ch, true
	}
	switch {
	case scope == "deps" || scope == "security" || kind == "security" || kind == "deps":
		ch.group = groupPatch
	case kind == "feat":
		ch.group = groupFeature
	case kind == "fix":
		ch.group = groupFix
	case kind == "perf" || kind == "refactor" || kind == "revert":
		ch.group = groupImprove
	case kind == "docs":
		ch.group = groupDocs
	case kind == "test" || kind == "ci" || kind == "build" || kind == "chore" || kind == "style":
		return ch, false
	default:
		ch.group = groupOther
	}
	return ch, true
}

// breakingNote finds a "BREAKING CHANGE: ..." line in a commit body, also
// as a list item ("- BREAKING CHANGE: ...").
func breakingNote(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "- ")
		for _, prefix := range []string{"BREAKING CHANGE:", "BREAKING-CHANGE:"} {
			if note, ok := strings.CutPrefix(line, prefix); ok {
				return strings.TrimSpace(note)
			}
		}
	}
	return ""
}

// goMod is what the notes compare between two releases' go.mod files.
type goMod struct {
	goVersion string
	toolchain string
	requires  map[string]requirement
}

type requirement struct {
	version  string
	indirect bool
}

func parseGoMod(text string) goMod {
	mod := goMod{requires: map[string]requirement{}}
	inRequire := false
	for _, line := range strings.Split(text, "\n") {
		code, comment, _ := strings.Cut(line, "//")
		fields := strings.Fields(code)
		switch {
		case inRequire && len(fields) == 1 && fields[0] == ")":
			inRequire = false
		case len(fields) == 2 && fields[0] == "require" && fields[1] == "(":
			inRequire = true
		case len(fields) == 2 && fields[0] == "go":
			mod.goVersion = fields[1]
		case len(fields) == 2 && fields[0] == "toolchain":
			mod.toolchain = fields[1]
		case len(fields) == 3 && fields[0] == "require":
			mod.requires[fields[1]] = requirement{fields[2], strings.TrimSpace(comment) == "indirect"}
		case inRequire && len(fields) == 2:
			mod.requires[fields[0]] = requirement{fields[1], strings.TrimSpace(comment) == "indirect"}
		}
	}
	return mod
}

func goModAt(rev string) (goMod, error) {
	text, err := git("show", rev+":go.mod")
	if err != nil {
		return goMod{}, err
	}
	return parseGoMod(text), nil
}

// dependencyChanges describes what changed in go.mod between two
// revisions: the Go version, the toolchain and every direct dependency;
// indirect ones are counted.
func dependencyChanges(from, to string) ([]string, error) {
	before, err := goModAt(from)
	if err != nil {
		return nil, err
	}
	after, err := goModAt(to)
	if err != nil {
		return nil, err
	}
	var lines []string
	if before.goVersion != after.goVersion {
		lines = append(lines, fmt.Sprintf("Go (go.mod): %s → %s", orNone(before.goVersion), orNone(after.goVersion)))
	}
	if before.toolchain != after.toolchain {
		lines = append(lines, fmt.Sprintf("Go toolchain: %s → %s", orNone(before.toolchain), orNone(after.toolchain)))
	}
	names := map[string]bool{}
	for name := range before.requires {
		names[name] = true
	}
	for name := range after.requires {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	indirect := 0
	for _, name := range sorted {
		old, hadOld := before.requires[name]
		cur, hasNew := after.requires[name]
		if hadOld && hasNew && old.version == cur.version {
			continue
		}
		if (hasNew && cur.indirect) || (!hasNew && old.indirect) {
			indirect++
			continue
		}
		switch {
		case !hadOld:
			lines = append(lines, fmt.Sprintf("`%s` %s (new)", name, cur.version))
		case !hasNew:
			lines = append(lines, fmt.Sprintf("`%s` %s (removed)", name, old.version))
		default:
			lines = append(lines, fmt.Sprintf("`%s`: %s → %s", name, old.version, cur.version))
		}
	}
	if indirect > 0 {
		lines = append(lines, fmt.Sprintf("%d indirect dependencies changed", indirect))
	}
	return lines, nil
}

func orNone(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
