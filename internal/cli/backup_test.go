package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const twoTaskConfig = `
[storage.box]
type = "local"
remote_path = "box"

[[tasks]]
name = "docs"
sources = ["src.txt"]

[[tasks.targets]]
storage = "box"

[[tasks]]
name = "photos"
sources = ["src.txt"]

[[tasks.targets]]
storage = "box"

[[tasks]]
name = "old"
enabled = false
sources = ["src.txt"]

[[tasks.targets]]
storage = "box"
`

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// `run docs --dry-run` used to stop parsing at "docs", drop --dry-run and
// really run every task.
func TestRunTaskArgumentsAndFlagsInAnyOrder(t *testing.T) {
	path := writeCLIConfig(t, twoTaskConfig)
	dir := filepath.Dir(path)
	stdout, stderr, err := runCLI("-c", path, "run", "docs", "--dry-run")
	if err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, stdout, stderr)
	}
	if boxed := listDir(t, filepath.Join(dir, "box")); len(boxed) != 0 {
		t.Fatalf("a dry run must not upload anything, got %v", boxed)
	}
	if dry := listDir(t, filepath.Join(dir, "data", "dry-run")); len(dry) != 1 || !strings.HasPrefix(dry[0], "docs_") {
		t.Fatalf("expected only the docs dry-run archive, got %v", dry)
	}

	if _, _, err := runCLI("-c", path, "run", "photos", "-t", "docs"); err != nil {
		t.Fatal(err)
	}
	boxed := listDir(t, filepath.Join(dir, "box"))
	if len(boxed) != 2 || !strings.HasPrefix(boxed[0], "docs_") || !strings.HasPrefix(boxed[1], "photos_") {
		t.Fatalf("positional and -t tasks must both run, got %v", boxed)
	}
}

// A task named on the command line is never skipped silently. Disabled
// ones are skipped as in 0.1.0 (enabled = false pauses a task, also for cron
// lines that name it), but with a warning; the others still run.
func TestRunWarnsAboutDisabledTasksAndRefusesUnknownOnes(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	_, stderr, code := runMain("-c", path, "run", "-t", "old,docs")
	if code != exitOK || !strings.Contains(stderr, "WARNING: skipping disabled task(s) old") {
		t.Fatalf("run old,docs: exit %d, stderr %q", code, stderr)
	}
	if boxed := listDir(t, filepath.Join(filepath.Dir(path), "box")); len(boxed) != 1 || !strings.HasPrefix(boxed[0], "docs_") {
		t.Fatalf("docs must still run, old must not: %v", boxed)
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(path), "box")); err != nil {
		t.Fatal(err)
	}
	// Only disabled tasks named: nothing runs. An empty selection must
	// never turn into "every task".
	if _, _, code := runMain("-c", path, "run", "old"); code != exitOK {
		t.Fatalf("run old: exit %d", code)
	}
	if boxed := listDir(t, filepath.Join(filepath.Dir(path), "box")); len(boxed) != 0 {
		t.Fatalf("naming only a disabled task must run nothing, got %v", boxed)
	}

	_, _, err := runCLI("-c", path, "run", "docs", "dosc")
	if err == nil || !strings.Contains(err.Error(), "dosc") || !strings.Contains(err.Error(), "configured: docs, old, photos") {
		t.Fatalf("expected an unknown-task error listing the tasks, got %v", err)
	}
	if boxed := listDir(t, filepath.Join(filepath.Dir(path), "box")); len(boxed) != 0 {
		t.Fatalf("nothing may run when a name is wrong, got %v", boxed)
	}
	// Wrong task names are command-line mistakes: exit code 2.
	for _, args := range [][]string{{"run", "nope"}, {"run", "-t", "nope"}, {"plan", "nope"}, {"status", "nope"}} {
		if _, _, code := runMain(append([]string{"-c", path}, args...)...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// Not parallel: changes the working directory. cron, systemd and serve
// start in different directories and must share one state and run lock.
func TestRelativePathsFollowTheConfigFile(t *testing.T) {
	path := writeCLIConfig(t, twoTaskConfig)
	dir := filepath.Dir(path)
	t.Chdir(t.TempDir())
	if _, _, err := runCLI("-c", path, "run", "docs"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"data/state.json", "data/backupload.lock", "box"} {
		if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
			t.Errorf("%s must be next to the config file: %v", want, err)
		}
	}
	if cwd, _ := os.Getwd(); len(listDir(t, cwd)) != 0 {
		t.Errorf("nothing may be written to the working directory, got %v", listDir(t, cwd))
	}
}

func TestPlanFiltersAndFormats(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	stdout, _, err := runCLI("-c", path, "plan")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	for _, want := range []string{"Config: " + path, "State file: " + filepath.Join(dir, "data", "state.json"), "Task docs", "Task photos"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("plan lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "Task old") {
		t.Error("plan without -a must hide disabled tasks")
	}
	if stdout, _, _ := runCLI("-c", path, "plan", "-a"); !strings.Contains(stdout, "Task old") {
		t.Error("plan -a must show disabled tasks")
	}
	if stdout, _, _ := runCLI("-c", path, "plan", "old"); !strings.Contains(stdout, "Task old") || strings.Contains(stdout, "Task docs") {
		t.Errorf("plan old must show exactly that task:\n%s", stdout)
	}

	stdout, _, err = runCLI("-c", path, "plan", "photos", "-f", "json")
	if err != nil {
		t.Fatal(err)
	}
	var tasks []map[string]any
	if err := json.Unmarshal([]byte(stdout), &tasks); err != nil || len(tasks) != 1 || tasks[0]["name"] != "photos" {
		t.Fatalf("plan -f json: %v %s", err, stdout)
	}
	if _, _, code := runMain("-c", path, "plan", "-f", "yaml"); code != exitUsage {
		t.Fatalf("unknown format: exit %d", code)
	}
}

func TestShowIsDeprecatedButWorks(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	stdout, stderr, err := runCLI("-c", path, "show")
	if err != nil || !strings.Contains(stdout, "Tasks: 3") || !strings.Contains(stderr, "deprecated") {
		t.Fatalf("show: %v\n%s\n%s", err, stdout, stderr)
	}
}

func TestVersionFlagAndMissingConfig(t *testing.T) {
	t.Parallel()
	stdout, _, code := runMain("--version")
	if code != exitOK || !strings.HasPrefix(stdout, "backupload "+version) {
		t.Fatalf("--version: %d %q", code, stdout)
	}
	missing := filepath.Join(t.TempDir(), "nope.toml")
	_, stderr, code := runMain("-c", missing, "validate")
	if code != exitFailure || !strings.Contains(stderr, missing+" not found") || !strings.Contains(stderr, "init") {
		t.Fatalf("missing config: %d %q", code, stderr)
	}
}

// `validate x.toml` used to validate ./config.toml and ignore x.toml.
func TestConfigPathAsArgumentGetsAHint(t *testing.T) {
	t.Parallel()
	_, stderr, code := runMain("validate", "/etc/backupload/config.toml")
	if code != exitUsage || !strings.Contains(stderr, "backupload -c /etc/backupload/config.toml validate") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

// -c after the command overrides the global one.
func TestConfigFlagAfterTheCommand(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	stdout, _, err := runCLI("-c", "/nonexistent.toml", "validate", "-c", path)
	if err != nil || !strings.Contains(stdout, "3 task(s)") {
		t.Fatalf("validate -c: %v %s", err, stdout)
	}
}

func TestValidateRemote(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	stdout, _, err := runCLI("-c", path, "validate", "--remote")
	if err != nil {
		t.Fatalf("validate --remote: %v\n%s", err, stdout)
	}
	if !strings.Contains(stdout, "ok    docs -> box (local)") || !strings.Contains(stdout, "first run creates it") || strings.Contains(stdout, "old ->") {
		t.Fatalf("unexpected output:\n%s", stdout)
	}

	broken := writeCLIConfig(t, strings.Replace(twoTaskConfig, `type = "local"
remote_path = "box"`, `type = "nfs"
root = "{dir}/not-mounted"
host = "127.0.0.1"
port = 1`, 1))
	stdout, _, err = runCLI("-c", broken, "validate", "-r")
	if err == nil || !strings.Contains(stdout, "FAIL  docs -> box (nfs)") {
		t.Fatalf("an unreachable target must fail: %v\n%s", err, stdout)
	}
}
