package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/nov12/backupload/internal/status"
)

const syncCLIConfig = `
[storage.box]
type = "local"
root = "{dir}/box"

[[tasks]]
name = "docs"
sources = ["src.txt"]
[[tasks.targets]]
storage = "box"
remote_path = "/docs/"

[[tasks]]
name = "photos"
mode = "sync"
sources = ["photos"]
{options}
[[tasks.targets]]
storage = "box"
remote_path = "/sync/"
`

func writeSyncConfig(t *testing.T, options string) (path, dir string) {
	t.Helper()
	path = writeCLIConfig(t, strings.Replace(syncCLIConfig, "{options}", options, 1))
	dir = filepath.Dir(path)
	if err := os.MkdirAll(filepath.Join(dir, "photos", "2026"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "photos", "2026", "a.jpg"), []byte("picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func TestRunModeSelectsTasks(t *testing.T) {
	t.Parallel()
	path, dir := writeSyncConfig(t, "")
	for _, args := range [][]string{{"--mode", "mirror"}, {"--mode", "sync", "photos"}, {"-t", "docs", "--mode", "archive"}} {
		if _, _, code := runMain(append([]string{"-c", path, "run"}, args...)...); code != exitUsage {
			t.Errorf("run %v: exit %d, want %d", args, code, exitUsage)
		}
	}
	if stdout, _, code := runMain("-c", path, "run", "--mode", "sync", "-n"); code != exitOK || !strings.Contains(stdout, "would upload "+filepath.Join(dir, "photos", "2026", "a.jpg")) {
		t.Fatalf("dry run: exit %d\n%s", code, stdout)
	}
	if boxed := listDir(t, filepath.Join(dir, "box")); len(boxed) != 0 {
		t.Fatalf("a dry run must not upload: %v", boxed)
	}

	if stdout, _, code := runMain("-c", path, "run", "--mode", "sync"); code != exitOK {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	if boxed := listDir(t, filepath.Join(dir, "box")); len(boxed) != 1 || boxed[0] != "sync" {
		t.Fatalf("only the sync task may run: %v", boxed)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "box", "sync", "photos", "2026", "a.jpg")); err != nil || string(data) != "picture" {
		t.Fatalf("uploaded file: %q, %v", data, err)
	}
	if _, _, code := runMain("-c", path, "run"); code != exitOK || len(listDir(t, filepath.Join(dir, "box", "docs"))) != 1 {
		t.Fatalf("run without --mode runs both, exit %d", code)
	}
}

func TestPlanShowsSyncTasks(t *testing.T) {
	t.Parallel()
	path, dir := writeSyncConfig(t, "encrypt = true\nencryption_method = \"openssl\"\npassword = \"TOP-SECRET\"")
	stdout, _, code := runMain("-c", path, "plan", "photos")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"Mode: sync", "encrypt=true method=openssl", "State: " + filepath.Join(dir, "data", "sync", "photos"),
		"-> /sync/photos/<path>.enc (" + filepath.Join(dir, "box", "sync", "photos", "<path>.enc") + ")"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("plan lacks %q:\n%s", want, stdout)
		}
	}
	for _, wrong := range []string{"Archive:", "Output:", "Pending:", "TOP-SECRET"} {
		if strings.Contains(stdout, wrong) {
			t.Errorf("plan of a sync task must not show %q:\n%s", wrong, stdout)
		}
	}
	stdout, _, _ = runMain("-c", path, "plan", "-f", "json")
	var tasks []map[string]any
	if err := json.Unmarshal([]byte(stdout), &tasks); err != nil || tasks[0]["mode"] != "archive" || tasks[1]["mode"] != "sync" {
		t.Fatalf("plan -f json: %v\n%s", err, stdout)
	}
}

func TestStatusOfSyncTasks(t *testing.T) {
	t.Parallel()
	path, dir := writeSyncConfig(t, "")
	if stdout, _, code := runMain("-c", path, "status", "photos"); code != exitFailure || !strings.Contains(stdout, "photos: no successful run yet") {
		t.Fatalf("never synced: exit %d\n%s", code, stdout)
	}
	if _, _, code := runMain("-c", path, "run"); code != exitOK {
		t.Fatalf("run: exit %d", code)
	}
	if stdout, _, code := runMain("-c", path, "status"); code != exitOK || !strings.Contains(stdout, "photos (sync)") || !strings.Contains(stdout, "0 of 1 files") {
		t.Fatalf("synced: exit %d\n%s", code, stdout)
	}

	// The target is a file now: uploads fail, and status says how to retry.
	if err := os.RemoveAll(filepath.Join(dir, "box")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "box"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "photos", "b.jpg"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append([]byte("[global]\nretry_delay = \"1ms\"\n"), config...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runMain("-c", path, "run", "photos"); code != exitFailure || !strings.Contains(stderr, "1 file(s) are not on every target") {
		t.Fatalf("run: exit %d %s", code, stderr)
	}
	stdout, _, code := runMain("-c", path, "status", "photos")
	if code != exitFailure || !strings.Contains(stdout, "1 of 2 files") || !strings.Contains(stdout, "last run failed") || !strings.Contains(stdout, "run --pending-only photos") {
		t.Fatalf("failed: exit %d\n%s", code, stdout)
	}
	stdout, _, _ = runMain("-c", path, "status", "-f", "json", "photos")
	var report status.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || report.Tasks[0].Mode != "sync" || report.Tasks[0].Sync == nil || report.Tasks[0].Sync.PendingFiles != 1 {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
}

// Every synced file can be decrypted on its own, as the help says.
func TestDecryptSyncedFile(t *testing.T) {
	t.Parallel()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	path, dir := writeSyncConfig(t, "encrypt = true\nage_recipient = \""+identity.Recipient().String()+"\"")
	if _, stderr, code := runMain("-c", path, "run", "photos"); code != exitOK {
		t.Fatalf("run: exit %d %s", code, stderr)
	}
	key := filepath.Join(dir, "key.txt")
	if err := os.WriteFile(key, []byte(identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	synced := filepath.Join(dir, "box", "sync", "photos", "2026", "a.jpg")
	if _, stderr, code := runMain("decrypt", "-i", key, synced+".age"); code != exitOK {
		t.Fatalf("decrypt: exit %d %s", code, stderr)
	}
	if data, _ := os.ReadFile(synced); string(data) != "picture" {
		t.Fatalf("decrypted %q", data)
	}
}

func TestServiceInstallSchedulesSyncTasks(t *testing.T) {
	t.Parallel()
	path, _ := writeSyncConfig(t, "")
	f := newFakeServiceHost(t, "systemd")
	timer := filepath.Join(f.host.sys.Root, "etc/systemd/system/backupload-sync.timer")

	stdout, stderr, code := f.run("-c", path, "service", "install")
	if code != exitOK || !strings.Contains(stdout, "run --mode sync, every 5m") {
		t.Fatalf("install: exit %d\n%s\n%s", code, stdout, stderr)
	}
	if data, err := os.ReadFile(timer); err != nil || !strings.Contains(string(data), "OnUnitInactiveSec=5m\n") {
		t.Fatalf("timer: %v\n%s", err, data)
	}
	if stdout, _, code := f.run("service", "status"); code != exitOK || !strings.Contains(stdout, "scheduled sync:\n  file:") {
		t.Fatalf("status: exit %d\n%s", code, stdout)
	}
	if _, _, code := f.run("-c", path, "service", "install", "--sync-every", "1h"); code != exitOK {
		t.Fatalf("reinstall: exit %d", code)
	}
	if data, _ := os.ReadFile(timer); !strings.Contains(string(data), "OnUnitInactiveSec=1h\n") {
		t.Fatalf("timer:\n%s", data)
	}
	if stdout, _, code := f.run("-c", path, "service", "install", "--sync-every", "0"); code != exitOK || !strings.Contains(stdout, "removed /etc/systemd/system/backupload-sync.timer") {
		t.Fatalf("--sync-every 0: exit %d\n%s", code, stdout)
	}

	for _, args := range [][]string{{"--sync-every", "7m"}, {"--sync-every", "30s"}, {"--sync-every", "soon"}, {"--sync-every", "5m", "--no-schedule"}} {
		if _, _, code := f.run(append([]string{"-c", path, "service", "install"}, args...)...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
	if stdout, _, code := f.run("-c", path, "service", "install", "--print", "--init", "cron", "--sync-every", "1m"); code != exitOK || !strings.Contains(stdout, "\n* * * * * /usr/local/bin/backupload -c "+path+" run --mode sync 2>&1") {
		t.Fatalf("--print: exit %d\n%s", code, stdout)
	}

	// Without sync tasks nothing changes for existing installations.
	plain := writeCLIConfig(t, twoTaskConfig)
	if stdout, _, code := f.run("-c", plain, "service", "install", "--print"); code != exitOK || strings.Contains(stdout, "sync") {
		t.Fatalf("no sync tasks: exit %d\n%s", code, stdout)
	}
	if _, stderr, code := f.run("-c", plain, "service", "install", "--sync-every", "5m"); code != exitFailure || !strings.Contains(stderr, "no enabled task") {
		t.Fatalf("no sync tasks: exit %d %s", code, stderr)
	}
}
