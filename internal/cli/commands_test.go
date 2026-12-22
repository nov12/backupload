package cli

import (
	"bytes"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// These tests hold every command, including ones added later, to the same
// rules, so that mistakes fixed after 0.1.0 cannot come back: arguments that
// are silently ignored, help that exits with an error, flags that mean
// different things in different commands, and docs that miss a command.

// leafCommand is a command that runs (not a group of subcommands).
type leafCommand struct {
	path []string
	cmd  *command
}

func leafCommands() []leafCommand {
	var leaves []leafCommand
	var walk func(path []string, list []*command)
	walk = func(path []string, list []*command) {
		for _, cmd := range list {
			p := append(append([]string(nil), path...), cmd.name)
			if len(cmd.sub) > 0 {
				walk(p, cmd.sub)
				continue
			}
			leaves = append(leaves, leafCommand{p, cmd})
		}
	}
	walk(nil, commands())
	return leaves
}

func runMain(args ...string) (stdout, stderr string, code int) {
	var out, errOut bytes.Buffer
	app := NewApp(&out, &errOut)
	app.stdin = strings.NewReader("")
	code = app.Main(args)
	return out.String(), errOut.String(), code
}

func TestEveryCommandHasHelpThatExitsZero(t *testing.T) {
	for _, leaf := range leafCommands() {
		name := strings.Join(leaf.path, " ")
		for _, flag := range []string{"-h", "--help"} {
			stdout, stderr, code := runMain(append(append([]string(nil), leaf.path...), flag)...)
			if code != exitOK || stderr != "" {
				t.Errorf("%s %s: exit %d, stderr %q", name, flag, code, stderr)
			}
			if !strings.Contains(stdout, "Usage:\n  backupload "+name+" [flags]") {
				t.Errorf("%s %s: no usage line:\n%s", name, flag, stdout)
			}
		}
		help, _, code := runMain(append([]string{"help"}, leaf.path...)...)
		flagHelp, _, _ := runMain(append(append([]string(nil), leaf.path...), "-h")...)
		if code != exitOK || help != flagHelp {
			t.Errorf("help %s differs from %s -h:\n%s\n---\n%s", name, name, help, flagHelp)
		}
		if leaf.cmd.summary == "" || strings.HasSuffix(leaf.cmd.summary, ".") {
			t.Errorf("%s: summary must be set and not end with a period: %q", name, leaf.cmd.summary)
		}
	}
	for _, group := range []string{"service"} {
		for _, args := range [][]string{{group, "-h"}, {group, "help"}, {"help", group}} {
			stdout, _, code := runMain(args...)
			if code != exitOK || !strings.Contains(stdout, "Subcommands:") {
				t.Errorf("%v: exit %d\n%s", args, code, stdout)
			}
		}
		if _, stderr, code := runMain(group); code != exitUsage || !strings.Contains(stderr, "missing subcommand") {
			t.Errorf("%s without subcommand: exit %d %q", group, code, stderr)
		}
	}
}

// No command may ignore an argument: one too many is a usage error (exit 2)
// before the command does anything.
func TestEveryCommandRejectsExtraArguments(t *testing.T) {
	for _, leaf := range leafCommands() {
		name := strings.Join(leaf.path, " ")
		if (leaf.cmd.args == "") != (leaf.cmd.maxArgs == 0) {
			t.Errorf("%s: args synopsis %q does not match maxArgs %d", name, leaf.cmd.args, leaf.cmd.maxArgs)
		}
		if leaf.cmd.maxArgs < 0 {
			continue
		}
		args := append([]string(nil), leaf.path...)
		for i := 0; i <= leaf.cmd.maxArgs; i++ {
			args = append(args, "extra")
		}
		_, stderr, code := runMain(args...)
		if code != exitUsage || !strings.Contains(stderr, `unexpected argument "extra"`) {
			t.Errorf("%s with too many arguments: exit %d, stderr %q", name, code, stderr)
		}
		if _, stderr, code := runMain(append(append([]string(nil), leaf.path...), "--no-such-flag")...); code != exitUsage ||
			!strings.Contains(stderr, "backupload help "+name) {
			t.Errorf("%s with an unknown flag: exit %d, stderr %q", name, code, stderr)
		}
	}
	for _, args := range [][]string{{"no-such-command"}, {"--no-such-flag"}, {"help", "no-such-command"}, {"service", "no-such-subcommand"}} {
		if _, _, code := runMain(args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// A short flag means the same long flag in every command (no -f for
// --format here and --force there).
func TestShortFlagsAreConsistent(t *testing.T) {
	meaning := map[string]string{}
	where := map[string]string{}
	for _, leaf := range leafCommands() {
		name := strings.Join(leaf.path, " ")
		fs, _ := leaf.cmd.flags(NewApp(&bytes.Buffer{}, &bytes.Buffer{}), name, &globalOptions{config: defaultConfigPath})
		for _, spec := range fs.specs {
			if spec.short == "" {
				continue
			}
			if spec.long == "" {
				t.Errorf("%s: -%s needs a long name", name, spec.short)
			}
			if other, ok := meaning[spec.short]; ok && other != spec.long {
				t.Errorf("-%s means --%s in %s but --%s in %s", spec.short, other, where[spec.short], spec.long, name)
			}
			meaning[spec.short], where[spec.short] = spec.long, name
		}
	}
}

func TestRootHelpListsEveryCommand(t *testing.T) {
	stdout, _, code := runMain()
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	commandsPart, deprecatedPart, _ := strings.Cut(stdout, "\nDeprecated")
	for _, cmd := range commands() {
		listed := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(cmd.name) + ` `)
		part := commandsPart
		if cmd.deprecated != "" {
			part = deprecatedPart
		}
		if !listed.MatchString(part) {
			t.Errorf("command %s (deprecated=%q) is not listed where it belongs:\n%s", cmd.name, cmd.deprecated, stdout)
		}
	}
	if help, _, _ := runMain("--help"); help != stdout {
		t.Error("--help and no arguments must print the same help")
	}
}

// documentedCommands returns the commands in the commands table of a README,
// and the whole commands section.
func documentedCommands(t *testing.T, path, heading string) ([]string, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "\n"+heading+"\n")
	if start < 0 {
		t.Fatalf("%s: no %q section", path, heading)
	}
	section := text[start+len(heading)+2:]
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}
	var names []string
	for _, match := range regexp.MustCompile("(?m)^\\| `([a-z-]+)").FindAllStringSubmatch(section, -1) {
		names = append(names, match[1])
	}
	sort.Strings(names)
	return names, section
}

// The commands table lists every current command; deprecated ones are
// mentioned in the same section, so readers learn what replaces them.
func TestReadmesDocumentEveryCommand(t *testing.T) {
	var want, deprecated []string
	for _, cmd := range commands() {
		switch {
		case cmd.deprecated != "":
			deprecated = append(deprecated, cmd.name)
		case cmd.name != "help":
			want = append(want, cmd.name)
		}
	}
	sort.Strings(want)
	for path, heading := range map[string]string{"../../README.md": "## Commands", "../../README.zh-CN.md": "## 命令"} {
		got, section := documentedCommands(t, path, heading)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s documents %v, the CLI has %v", path, got, want)
		}
		for _, name := range deprecated {
			if !strings.Contains(section, "`"+name+"`") {
				t.Errorf("%s does not mention the deprecated command %s", path, name)
			}
		}
	}
}

// A deprecated command keeps working (exit 0, same output as before), warns
// on stderr naming its replacement, and says so in its help. Retiring a
// command therefore never breaks a script without notice.
func TestDeprecatedCommandsWarnButKeepWorking(t *testing.T) {
	path := writeCLIConfig(t, twoTaskConfig)
	for _, leaf := range leafCommands() {
		if leaf.cmd.deprecated == "" {
			continue
		}
		name := strings.Join(leaf.path, " ")
		args := append([]string(nil), leaf.path...)
		if leaf.cmd.config {
			args = append([]string{"-c", path}, args...)
		}
		stdout, stderr, code := runMain(args...)
		if code != exitOK || stdout == "" {
			t.Errorf("%s must keep working: exit %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		if !strings.Contains(stderr, "'backupload "+name+"' is deprecated") || !strings.Contains(stderr, leaf.cmd.deprecated) {
			t.Errorf("%s must warn and name the replacement on stderr, got %q", name, stderr)
		}
		if strings.Contains(stdout, "deprecated") {
			t.Errorf("%s: the warning must not go to stdout, which scripts parse:\n%s", name, stdout)
		}
		help, helpErr, _ := runMain(append(append([]string(nil), leaf.path...), "-h")...)
		if !strings.Contains(help, "Deprecated:") || !strings.Contains(help, leaf.cmd.deprecated) || helpErr != "" {
			t.Errorf("%s -h must say it is deprecated:\n%s", name, help)
		}
	}
}

func TestFlagsAfterPositionalArguments(t *testing.T) {
	t.Parallel()
	fs := newFlagSet("run")
	var dryRun bool
	var tasks []string
	fs.boolVar(&dryRun, "n", "dry-run", false, "")
	fs.listVar(&tasks, "t", "tasks", "<a,b>", "")
	positional, err := fs.parse([]string{"docs", "--dry-run", "photos", "-t", "a,b", "-t", "c", "--", "-odd-name"})
	if err != nil {
		t.Fatal(err)
	}
	if !dryRun || strings.Join(positional, " ") != "docs photos -odd-name" || strings.Join(tasks, " ") != "a b c" {
		t.Fatalf("dryRun=%v positional=%q tasks=%q", dryRun, positional, tasks)
	}
}
