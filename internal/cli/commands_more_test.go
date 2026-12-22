package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/nov12/backupload/internal/runner"
	"github.com/nov12/backupload/internal/selfupdate"
	"github.com/nov12/backupload/internal/service"
	"github.com/nov12/backupload/internal/status"
)

func TestStatusExitCodeAndJSON(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	stdout, _, code := runMain("-c", path, "status")
	if code != exitFailure || !strings.Contains(stdout, "docs: no successful run yet") || strings.Contains(stdout, "old: ") {
		t.Fatalf("never-run tasks need attention, disabled ones not: exit %d\n%s", code, stdout)
	}
	if _, _, err := runCLI("-c", path, "run"); err != nil {
		t.Fatal(err)
	}
	stdout, _, code = runMain("-c", path, "status")
	if code != exitOK || !strings.Contains(stdout, "docs") || !strings.Contains(stdout, "success") || !strings.Contains(stdout, "old (disabled)") {
		t.Fatalf("after a good run: exit %d\n%s", code, stdout)
	}

	// An archive waiting for upload needs attention.
	pending := filepath.Join(filepath.Dir(path), "data", "pending", "photos")
	if err := os.MkdirAll(pending, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pending, "photos_1.tar.gz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, code = runMain("-c", path, "status", "-f", "json", "photos")
	var report status.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || code != exitFailure || report.OK ||
		len(report.Tasks) != 1 || len(report.Tasks[0].Pending) != 1 {
		t.Fatalf("pending archive: exit %d %v\n%s", code, err, stdout)
	}
	if _, _, code := runMain("-c", path, "status", "docs"); code != exitOK {
		t.Fatalf("status docs: exit %d", code)
	}
	// A last success older than --max-age needs attention.
	store := runner.NewStateStore(filepath.Join(filepath.Dir(path), "data", "state.json"))
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	docs := state.Tasks["docs"]
	docs.LastRunAt = docs.LastRunAt.Add(-72 * time.Hour)
	state.Tasks["docs"] = docs
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	if stdout, _, code := runMain("-c", path, "status", "docs", "--max-age", "2d"); code != exitFailure || !strings.Contains(stdout, "more than 2d") {
		t.Fatalf("last success 72h ago with --max-age 2d: exit %d\n%s", code, stdout)
	}
	if _, _, code := runMain("-c", path, "status", "docs", "--max-age", "4d"); code != exitOK {
		t.Fatalf("last success 72h ago with --max-age 4d: exit %d", code)
	}
	if _, _, code := runMain("-c", path, "status", "--max-age", "soon"); code != exitUsage {
		t.Fatalf("invalid --max-age: exit %d", code)
	}
}

func useExampleConfig(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile("../../config.toml")
	if err != nil {
		t.Fatal(err)
	}
	old := ExampleConfig
	ExampleConfig = data
	t.Cleanup(func() { ExampleConfig = old })
}

// Not parallel: replaces ExampleConfig.
func TestInitWritesAValidPrivateConfig(t *testing.T) {
	useExampleConfig(t)
	path := filepath.Join(t.TempDir(), "etc", "backupload", "config.toml")
	stdout, _, err := runCLI("-c", path, "init")
	if err != nil || !strings.Contains(stdout, "validate --remote") {
		t.Fatalf("init: %v %s", err, stdout)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config must be private: %v %v", info.Mode(), err)
	}
	if _, _, err := runCLI("-c", path, "validate"); err != nil {
		t.Fatalf("the example config must validate: %v", err)
	}
	if err := os.WriteFile(path, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("-c", path, "init"); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("init must not overwrite: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "# mine\n" {
		t.Fatal("the existing file was changed")
	}
	if _, _, err := runCLI("-c", path, "init", "--force"); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("--force must leave a private file, got %v", info.Mode().Perm())
	}
}

// localCLIConfig is cliConfig uploading to a local directory only.
var localCLIConfig = strings.Replace(cliConfig, `storage = "nas"`, `storage = "box"`, 1)

func runCLIWithStdin(stdin string, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	app := NewApp(&stdout, &stderr)
	app.stdin = strings.NewReader(stdin)
	err := app.Run(args)
	return stdout.String(), stderr.String(), err
}

func TestDecryptOpenSSLArchive(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, localCLIConfig)
	if _, _, err := runCLI("-c", path, "run", "docs"); err != nil {
		t.Fatal(err)
	}
	archives, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "out", "*.enc"))
	if len(archives) != 1 {
		t.Fatalf("expected one kept archive, got %v", archives)
	}
	encrypted := archives[0]
	plain := strings.TrimSuffix(encrypted, ".enc")

	// a wrong password leaves nothing behind
	if _, _, err := runCLIWithStdin("wrong\n", "decrypt", encrypted); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("wrong password: %v", err)
	}
	if leftovers := listDir(t, filepath.Dir(encrypted)); len(leftovers) != 1 {
		t.Fatalf("files left behind: %v", leftovers)
	}

	if _, stderr, err := runCLI("-c", path, "decrypt", "--task", "docs", encrypted); err != nil || !strings.Contains(stderr, "Decrypted") {
		t.Fatalf("decrypt --task: %v %s", err, stderr)
	}
	data, err := os.ReadFile(plain)
	if err != nil || len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		t.Fatalf("expected a gzip archive at %s: %v", plain, err)
	}
	if _, _, err := runCLIWithStdin("TOP-SECRET-ENC\n", "decrypt", encrypted); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("decrypt must not overwrite: %v", err)
	}
	stdout, _, err := runCLIWithStdin("TOP-SECRET-ENC\n", "decrypt", "-o", "-", encrypted)
	if err != nil || stdout != string(data) {
		t.Fatalf("decrypt -o -: %v (%d bytes)", err, len(stdout))
	}
	if _, _, err := runCLI("decrypt", path); err == nil || !strings.Contains(err.Error(), "not encrypted by backupload") {
		t.Fatalf("a plain file: %v", err)
	}
}

// A decrypted archive in a pending directory would be uploaded unencrypted
// by the next run.
func TestDecryptRefusesTheWorkDirectory(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, localCLIConfig)
	if _, _, err := runCLI("-c", path, "run", "docs"); err != nil {
		t.Fatal(err)
	}
	archives, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "out", "*.enc"))
	pendingDir := filepath.Join(filepath.Dir(path), "work", "pending", "docs")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(archives[0])
	pending := filepath.Join(pendingDir, filepath.Base(archives[0]))
	if err := os.WriteFile(pending, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{pending}, {"-o", filepath.Join(filepath.Dir(path), "work", "plain.tar.gz"), archives[0]}} {
		_, _, err := runCLIWithStdin("TOP-SECRET-ENC\n", append([]string{"decrypt"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "uploaded unencrypted") {
			t.Fatalf("decrypt %v: %v", args, err)
		}
	}
	if files := listDir(t, pendingDir); len(files) != 1 {
		t.Fatalf("nothing may be written into the pending directory: %v", files)
	}
}

func TestDecryptAgeWithIdentity(t *testing.T) {
	t.Parallel()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	config := strings.Replace(localCLIConfig, `encryption_method = "openssl"`, `encryption_method = "age"
age_recipient = "`+identity.Recipient().String()+`"`, 1)
	path := writeCLIConfig(t, config)
	if _, _, err := runCLI("-c", path, "run", "docs"); err != nil {
		t.Fatal(err)
	}
	archives, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "out", "*.age"))
	if len(archives) != 1 {
		t.Fatalf("expected one age archive, got %v", archives)
	}
	if _, _, err := runCLI("-c", path, "decrypt", "--task", "docs", archives[0]); err == nil || !strings.Contains(err.Error(), "-i key.txt") {
		t.Fatalf("a recipient-encrypted task needs the identity: %v", err)
	}
	key := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(key, []byte(identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("decrypt", "-i", key, archives[0]); err != nil {
		t.Fatalf("decrypt -i: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(archives[0], ".age")); err != nil {
		t.Fatal(err)
	}
}

// ---------- service ----------

type fakeServiceHost struct {
	host     *serviceHost
	commands []string
	root     bool
}

func newFakeServiceHost(t *testing.T, kind string) *fakeServiceHost {
	t.Helper()
	f := &fakeServiceHost{root: true}
	dir := t.TempDir()
	marker := map[string]string{"systemd": "run/systemd/system/.keep", "openwrt": "etc/openwrt_release"}[kind]
	if marker != "" {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, marker)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, marker), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.host = &serviceHost{
		sys: service.System{Root: dir, Run: func(name string, args ...string) (string, error) {
			line := strings.Join(append([]string{name}, args...), " ")
			f.commands = append(f.commands, line)
			switch {
			case strings.Contains(line, "is-enabled"):
				return "enabled", nil
			case strings.Contains(line, "is-active"):
				return "active", nil
			}
			return "", nil
		}},
		executable: func() (string, error) { return "/usr/local/bin/backupload", nil },
		isRoot:     func() bool { return f.root },
	}
	return f
}

func (f *fakeServiceHost) run(args ...string) (string, string, int) {
	var stdout, stderr bytes.Buffer
	app := NewApp(&stdout, &stderr)
	app.services = f.host
	code := app.Main(args)
	return stdout.String(), stderr.String(), code
}

func TestServiceInstallStatusUninstall(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	f := newFakeServiceHost(t, "systemd")

	if _, _, code := f.run("-c", path, "service", "status"); code != exitFailure {
		t.Fatalf("nothing installed: exit %d", code)
	}
	stdout, stderr, code := f.run("-c", path, "service", "install", "--at", "02:15")
	if code != exitOK {
		t.Fatalf("install: exit %d\n%s\n%s", code, stdout, stderr)
	}
	unit, err := os.ReadFile(filepath.Join(f.host.sys.Root, "etc/systemd/system/backupload.service"))
	if err != nil || !strings.Contains(string(unit), "ExecStart=/usr/local/bin/backupload -c "+path+" run") {
		t.Fatalf("the unit must run this binary with the absolute config path: %v\n%s", err, unit)
	}
	timer, _ := os.ReadFile(filepath.Join(f.host.sys.Root, "etc/systemd/system/backupload.timer"))
	if !strings.Contains(string(timer), "OnCalendar=*-*-* 02:15:00") {
		t.Fatalf("timer:\n%s", timer)
	}
	if _, err := os.Stat(filepath.Join(f.host.sys.Root, "etc/systemd/system/backupload-webui.service")); err == nil && buildVariant == "" {
		t.Fatal("the CLI build has no web UI service to install")
	}
	if stdout, _, code := f.run("service", "status"); code != exitOK || !strings.Contains(stdout, "enabled, active") {
		t.Fatalf("status: exit %d\n%s", code, stdout)
	}
	if stdout, _, code := f.run("service", "uninstall"); code != exitOK || !strings.Contains(stdout, "removed /etc/systemd/system/backupload.timer") {
		t.Fatalf("uninstall: exit %d\n%s", code, stdout)
	}
}

func TestServiceInstallChecks(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)

	f := newFakeServiceHost(t, "systemd")
	f.root = false
	if _, stderr, code := f.run("-c", path, "service", "install"); code != exitFailure || !strings.Contains(stderr, "needs root") {
		t.Fatalf("not root: exit %d %s", code, stderr)
	}
	if stdout, _, code := f.run("-c", path, "service", "install", "--print"); code != exitOK || !strings.Contains(stdout, "# Then run:") {
		t.Fatalf("--print needs no root: exit %d\n%s", code, stdout)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.host.sys.Root, "etc")); len(entries) != 0 || len(f.commands) != 0 {
		t.Fatalf("--print must change nothing: %v %v", entries, f.commands)
	}

	f = newFakeServiceHost(t, "systemd")
	f.host.executable = func() (string, error) { return filepath.Join(os.TempDir(), "backupload"), nil }
	if _, stderr, code := f.run("-c", path, "service", "install"); code != exitFailure || !strings.Contains(stderr, "temporary directory") {
		t.Fatalf("binary in /tmp: exit %d %s", code, stderr)
	}

	f = newFakeServiceHost(t, "systemd")
	for _, args := range [][]string{{"--at", "25:00"}, {"--tz", "Mars/Olympus"}, {"--init", "launchd"}, {"--user", "root\nUser=x"}} {
		if _, _, code := f.run(append([]string{"-c", path, "service", "install"}, args...)...); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}

	f = newFakeServiceHost(t, "none")
	if _, stderr, code := f.run("-c", path, "service", "install"); code != exitFailure || !strings.Contains(stderr, "--print --init cron") {
		t.Fatalf("no service manager: exit %d %s", code, stderr)
	}
}

// cron turns % into a line break; such paths are refused, not mangled.
func TestServiceInstallRejectsPercentForCron(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "100%")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(twoTaskConfig, "src.txt", "/etc/hostname")), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeServiceHost(t, "openwrt")
	if _, stderr, code := f.run("-c", path, "service", "install"); code != exitFailure || !strings.Contains(stderr, "cron cannot run paths containing %") {
		t.Fatalf("exit %d %s", code, stderr)
	}
	if _, stderr, code := f.run("-c", path, "service", "install", "--print", "--init", "systemd"); code != exitOK {
		t.Fatalf("systemd escapes %%: exit %d %s", code, stderr)
	}
}

// Not parallel: changes the working directory. A config in compatibility
// mode resolves relative paths against the current directory; a service
// starts elsewhere and would quietly start over with another state.
func TestServiceInstallRefusesCompatibilityMode(t *testing.T) {
	path := writeCLIConfig(t, twoTaskConfig)
	oldCwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(oldCwd, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldCwd, "data", "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(oldCwd)
	f := newFakeServiceHost(t, "systemd")
	stdout, stderr, code := f.run("-c", path, "service", "install")
	if code != exitFailure || !strings.Contains(stderr, "compatibility mode") || len(f.commands) != 0 {
		t.Fatalf("exit %d\n%s\n%s\ncommands %v", code, stdout, stderr, f.commands)
	}
	// plan says which directory relative paths follow.
	if stdout, _, _ := runMain("-c", path, "plan"); !strings.Contains(stdout, "Relative paths: relative to the current directory "+oldCwd) {
		t.Fatalf("plan must show compatibility mode:\n%s", stdout)
	}
}

func TestServiceInstallOnOpenWrt(t *testing.T) {
	t.Parallel()
	path := writeCLIConfig(t, twoTaskConfig)
	f := newFakeServiceHost(t, "openwrt")
	if _, stderr, code := f.run("-c", path, "service", "install", "--tz", "Asia/Shanghai"); code != exitOK {
		t.Fatalf("install: exit %d %s", code, stderr)
	}
	crontab, err := os.ReadFile(filepath.Join(f.host.sys.Root, "etc/crontabs/root"))
	if err != nil || !strings.Contains(string(crontab), "30 3 * * * TZ=Asia/Shanghai /usr/local/bin/backupload -c "+path+" run") {
		t.Fatalf("crontab: %v\n%s", err, crontab)
	}
}

// ---------- upgrade ----------

type fakeUpdates struct {
	release   *selfupdate.Release
	err       error
	blocked   error
	installed bool
}

func (f *fakeUpdates) latest(context.Context) (*selfupdate.Release, error) { return f.release, f.err }
func (f *fakeUpdates) executable() (string, error)                         { return "/opt/backupload/backupload", nil }
func (f *fakeUpdates) installable(*selfupdate.Release, string) error       { return f.blocked }
func (f *fakeUpdates) install(_ context.Context, _ *selfupdate.Release, _ string, progress func(int64, int64)) error {
	progress(50, 100)
	progress(100, 100)
	f.installed = true
	return nil
}

func runUpgrade(updates *fakeUpdates, args ...string) (string, string, int) {
	var stdout, stderr bytes.Buffer
	app := NewApp(&stdout, &stderr)
	app.updates = updates
	app.services = &serviceHost{sys: service.System{Root: os.TempDir() + "/no-such-root"}}
	code := app.Main(append([]string{"upgrade"}, args...))
	return stdout.String(), stderr.String(), code
}

func TestUpgrade(t *testing.T) {
	t.Parallel()
	current := &fakeUpdates{release: &selfupdate.Release{TagName: "v" + version}}
	if stdout, _, code := runUpgrade(current); code != exitOK || !strings.Contains(stdout, "up to date") || current.installed {
		t.Fatalf("up to date: exit %d %s", code, stdout)
	}

	newer := &fakeUpdates{release: &selfupdate.Release{TagName: "v99.0.0"}}
	if stdout, _, code := runUpgrade(newer, "--check"); code != exitOK || !strings.Contains(stdout, "v99.0.0 is available") || newer.installed {
		t.Fatalf("--check: exit %d %s", code, stdout)
	}
	stdout, stderr, code := runUpgrade(newer)
	if code != exitOK || !newer.installed || !strings.Contains(stdout, "Upgraded to backupload v99.0.0") || !strings.Contains(stderr, "downloaded 100%") {
		t.Fatalf("upgrade: exit %d\n%s\n%s", code, stdout, stderr)
	}

	blocked := &fakeUpdates{release: &selfupdate.Release{TagName: "v99.0.0"}, blocked: selfupdate.ErrNotWritable}
	if _, stderr, code := runUpgrade(blocked); code != exitFailure || !strings.Contains(stderr, "sudo") || blocked.installed {
		t.Fatalf("not writable: exit %d %s", code, stderr)
	}
	offline := &fakeUpdates{err: errors.New("dial tcp: no route to host")}
	if _, stderr, code := runUpgrade(offline); code != exitFailure || !strings.Contains(stderr, "no route") {
		t.Fatalf("offline: exit %d %s", code, stderr)
	}
}
