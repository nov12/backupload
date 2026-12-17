package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/nov12/backupload/internal/selfupdate"
)

var (
	versionLine = regexp.MustCompile(`(?m)^var version = "([^"]*)"$`)
	semverRE    = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$`)
	dateRE      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	headingRE   = regexp.MustCompile(`^## \[([^\]]+)\](?: - (\d{4}-\d{2}-\d{2}))?\s*$`)
)

// lang is one changelog language.
type lang struct {
	code      string
	changelog string
}

var langs = []lang{
	{code: "en", changelog: "CHANGELOG.md"},
	{code: "zh-CN", changelog: "CHANGELOG.zh-CN.md"},
}

// category is one "### " heading allowed in a release section. Sections
// list them in this order.
type category struct{ key, en, zh string }

var categories = []category{
	{"upgrade", "Upgrade notes", "升级注意"},
	{"added", "Added", "新增"},
	{"changed", "Changed", "改进"},
	{"fixed", "Fixed", "修复"},
	{"security", "Security", "安全"},
	{"removed", "Removed", "移除"},
}

func (c category) title(langCode string) string {
	if langCode == "en" {
		return c.en
	}
	return c.zh
}

func categoryIndex(langCode, title string) int {
	for i, c := range categories {
		if c.title(langCode) == title {
			return i
		}
	}
	return -1
}

func allowedTitles(langCode string) string {
	titles := make([]string, len(categories))
	for i, c := range categories {
		titles[i] = `"### ` + c.title(langCode) + `"`
	}
	return strings.Join(titles, ", ")
}

func readVersion(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	m := versionLine.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf(`%s has no line var version = "..."`, path)
	}
	return string(m[1]), nil
}

func writeVersion(path, version string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !versionLine.Match(data) {
		return fmt.Errorf(`%s has no line var version = "..."`, path)
	}
	data = versionLine.ReplaceAll(data, []byte(`var version = "`+version+`"`))
	return os.WriteFile(path, data, info.Mode().Perm())
}

// tagVersion returns the version of a tag such as v1.2.3 or v1.2.3-rc.1.
func tagVersion(tag string) (string, error) {
	if !strings.HasPrefix(tag, "v") || !semverRE.MatchString(tag[1:]) {
		return "", fmt.Errorf("%q is not a version tag like v1.2.3", tag)
	}
	return tag[1:], nil
}

// changelog is a parsed CHANGELOG file: the lines before the first "## "
// heading, then one section per heading.
type changelog struct {
	path     string
	preamble []string
	sections []*section
}

type section struct {
	name string // "Unreleased" or a tag such as v0.1.0
	date string
	body []string // without leading and trailing blank lines
}

func readChangelog(path string) (*changelog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseChangelog(path, string(data))
}

func parseChangelog(path, text string) (*changelog, error) {
	c := &changelog{path: path}
	var current *section
	for i, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.HasPrefix(line, "## ") {
			m := headingRE.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf(`%s:%d: section headings look like "## [v1.2.3] - 2026-01-31" or "## [Unreleased]", not %q`, path, i+1, line)
			}
			if c.find(m[1]) != nil {
				return nil, fmt.Errorf("%s:%d: [%s] appears twice", path, i+1, m[1])
			}
			current = &section{name: m[1], date: m[2]}
			c.sections = append(c.sections, current)
			continue
		}
		if current == nil {
			c.preamble = append(c.preamble, line)
		} else {
			current.body = append(current.body, line)
		}
	}
	c.preamble = trimBlank(c.preamble)
	for _, s := range c.sections {
		s.body = trimBlank(s.body)
	}
	return c, nil
}

// String renders the changelog in its canonical layout: one blank line
// between headings and their content.
func (c *changelog) String() string {
	var b strings.Builder
	b.WriteString(strings.Join(c.preamble, "\n"))
	for _, s := range c.sections {
		b.WriteString("\n\n## [" + s.name + "]")
		if s.date != "" {
			b.WriteString(" - " + s.date)
		}
		if len(s.body) > 0 {
			b.WriteString("\n\n" + strings.Join(s.body, "\n"))
		}
	}
	b.WriteString("\n")
	return b.String()
}

func (c *changelog) find(name string) *section {
	for _, s := range c.sections {
		if s.name == name {
			return s
		}
	}
	return nil
}

func trimBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// release is a parsed release section: free text first (a summary), then
// entries ("- ...") under the category headings.
type release struct {
	summary []string
	groups  []group
}

type group struct {
	category int // index into categories
	entries  int
}

func (r release) entries() int {
	n := 0
	for _, g := range r.groups {
		n += g.entries
	}
	return n
}

func parseRelease(path, langCode string, s *section) (release, error) {
	var r release
	where := fmt.Sprintf("%s [%s]", path, s.name)
	for _, line := range s.body {
		if title, ok := strings.CutPrefix(line, "### "); ok {
			index := categoryIndex(langCode, strings.TrimSpace(title))
			if index < 0 {
				return r, fmt.Errorf("%s: unknown heading %q; use %s", where, line, allowedTitles(langCode))
			}
			if n := len(r.groups); n > 0 && r.groups[n-1].category >= index {
				return r, fmt.Errorf("%s: %q is out of order or repeated; the order is %s", where, line, allowedTitles(langCode))
			}
			r.groups = append(r.groups, group{category: index})
			continue
		}
		isEntry := strings.HasPrefix(line, "- ")
		if len(r.groups) == 0 {
			if isEntry {
				return r, fmt.Errorf("%s: put %q under one of %s", where, line, allowedTitles(langCode))
			}
			r.summary = append(r.summary, line)
			continue
		}
		if isEntry {
			r.groups[len(r.groups)-1].entries++
		}
	}
	for _, g := range r.groups {
		if g.entries == 0 {
			return r, fmt.Errorf(`%s: "### %s" has no "- " entries`, where, categories[g.category].title(langCode))
		}
	}
	if r.entries() == 0 {
		return r, fmt.Errorf(`%s: no entries; list the changes as "- " lines under %s`, where, allowedTitles(langCode))
	}
	r.summary = trimBlank(r.summary)
	return r, nil
}

// sameShape reports how two languages' versions of a release differ: the
// same categories, in the same order, with the same number of entries.
func sameShape(name string, a, b release) error {
	describe := func(r release) string {
		parts := make([]string, len(r.groups))
		for i, g := range r.groups {
			parts[i] = fmt.Sprintf("%s: %d", categories[g.category].en, g.entries)
		}
		return strings.Join(parts, ", ")
	}
	if describe(a) != describe(b) {
		return fmt.Errorf("[%s] differs between %s (%s) and %s (%s); every entry needs both languages",
			name, langs[0].changelog, describe(a), langs[1].changelog, describe(b))
	}
	if (len(a.summary) == 0) != (len(b.summary) == 0) {
		return fmt.Errorf("[%s]: only one changelog has a summary paragraph; write it in both or neither", name)
	}
	return nil
}

// releaseSection is one language's section of a release.
type releaseSection struct {
	lang    lang
	section *section
	release release
}

// loadSections reads tag's section from every changelog and checks them.
func loadSections(tag string) ([]releaseSection, error) {
	if _, err := tagVersion(tag); err != nil {
		return nil, err
	}
	var out []releaseSection
	for _, l := range langs {
		c, err := readChangelog(l.changelog)
		if err != nil {
			return nil, err
		}
		s := c.find(tag)
		if s == nil {
			return nil, fmt.Errorf(`%s has no "## [%s] - YYYY-MM-DD" section; run "go run ./tools/release bump %s" to create it from [Unreleased]`, l.changelog, tag, tag[1:])
		}
		r, err := parseRelease(l.changelog, l.code, s)
		if err != nil {
			return nil, err
		}
		out = append(out, releaseSection{lang: l, section: s, release: r})
	}
	if err := sameShape(tag, out[0].release, out[1].release); err != nil {
		return nil, err
	}
	return out, nil
}

// bump sets the code version and moves each changelog's [Unreleased]
// entries into a new section for it. Without Unreleased entries, the
// section is filled from the commit messages since the last release.
func bump(version, date string, stdout, stderr io.Writer) error {
	if !semverRE.MatchString(version) {
		return fmt.Errorf("%q is not a version like 1.2.3", version)
	}
	if !dateRE.MatchString(date) {
		return fmt.Errorf("-date %q is not YYYY-MM-DD", date)
	}
	current, err := readVersion(appFile)
	if err != nil {
		return err
	}
	if selfupdate.Compare(version, current) <= 0 {
		return fmt.Errorf("%s is not newer than the current version %s", version, current)
	}
	tag := "v" + version

	var fill []string // from commits, shared by both languages
	filled := false
	logs := make([]*changelog, len(langs))
	var parsed []release
	for i, l := range langs {
		c, err := readChangelog(l.changelog)
		if err != nil {
			return err
		}
		if c.find(tag) != nil {
			return fmt.Errorf("%s already has a [%s] section", l.changelog, tag)
		}
		unreleased := c.find("Unreleased")
		if unreleased == nil || c.sections[0] != unreleased {
			return fmt.Errorf(`%s must start with a "## [Unreleased]" section`, l.changelog)
		}
		body := unreleased.body
		if !hasEntries(body) {
			if fill == nil {
				fill, err = changelogFromCommits(version)
				if err != nil {
					return err
				}
			}
			body = categorize(fill, l.code)
			filled = true
		}
		next := &section{name: tag, date: date, body: body}
		unreleased.body = nil
		c.sections = append([]*section{unreleased, next}, c.sections[1:]...)
		r, err := parseRelease(l.changelog, l.code, next)
		if err != nil {
			return err
		}
		logs[i], parsed = c, append(parsed, r)
	}
	if err := sameShape(tag, parsed[0], parsed[1]); err != nil {
		return err
	}

	for _, c := range logs {
		if err := os.WriteFile(c.path, []byte(c.String()), 0o644); err != nil {
			return err
		}
	}
	if err := writeVersion(appFile, version); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "version %s → %s; moved [Unreleased] into [%s] - %s in %s and %s\n",
		current, version, tag, date, langs[0].changelog, langs[1].changelog)
	if filled {
		fmt.Fprintf(stderr, "warning: [Unreleased] was empty, so [%s] lists the commit messages since the last release. "+
			"Rewrite them as user-facing changes, in English in %s and Chinese in %s, before committing.\n", tag, langs[0].changelog, langs[1].changelog)
	}
	fmt.Fprintf(stdout, "next: review the changes, commit them (e.g. \"chore(release): %s\") and merge to main; CI then publishes the GitHub Release.\n", tag)
	return nil
}

func hasEntries(lines []string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, "- ") {
			return true
		}
	}
	return false
}

// changelogFromCommits lists the user-facing commits since the last
// release as "category\x00entry" pairs.
func changelogFromCommits(version string) ([]string, error) {
	previous, err := previousTag(version, "HEAD")
	if err != nil {
		return nil, err
	}
	commits, err := commitsBetween(previous, "HEAD")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range commits {
		ch, ok := classify(c)
		if !ok {
			continue
		}
		key := map[string]string{
			groupBreaking: "upgrade", groupFeature: "added", groupImprove: "changed",
			groupOther: "changed", groupFix: "fixed", groupPatch: "security",
		}[ch.group]
		if key == "" { // documentation does not go into the changelog
			continue
		}
		out = append(out, key+"\x00"+ch.text)
	}
	if len(out) == 0 {
		where := "since " + previous
		if previous == "" {
			where = "in the history"
		}
		return nil, errors.New("[Unreleased] is empty and there are no user-facing commits " + where + `; add the entries to [Unreleased] first`)
	}
	return out, nil
}

// categorize renders "category\x00entry" pairs as category sections.
func categorize(pairs []string, langCode string) []string {
	var lines []string
	for _, c := range categories {
		var entries []string
		for _, pair := range pairs {
			if key, text, _ := strings.Cut(pair, "\x00"); key == c.key {
				entries = append(entries, "- "+text)
			}
		}
		if len(entries) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "### "+c.title(langCode), "")
		lines = append(lines, entries...)
	}
	return lines
}
