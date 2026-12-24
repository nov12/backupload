package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"
	"github.com/nov12/backupload/internal/runner"
)

func TestResultOf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ts   runner.TaskState
		want string
	}{
		{runner.TaskState{}, ResultNever},
		{runner.TaskState{LastRunAt: time.Now()}, ResultUnknown},
		{runner.TaskState{LastRunAt: time.Now(), LastResult: runner.ResultFailed}, runner.ResultFailed},
	}
	for _, c := range cases {
		if got := ResultOf(c.ts); got != c.want {
			t.Errorf("ResultOf(%+v) = %q, want %q", c.ts, got, c.want)
		}
	}
}

func TestListArchivesSkipsHiddenAndDirectories(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if files, err := ListArchives(filepath.Join(dir, "missing")); err != nil || files != nil {
		t.Fatalf("missing dir: %v %v", files, err)
	}
	for name, age := range map[string]time.Duration{"old.tar.gz": 2 * time.Hour, "new.tar.gz": time.Hour, ".upload.tmp": 0} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-age)
		_ = os.Chtimes(path, mtime, mtime)
	}
	_ = os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	files, err := ListArchives(dir)
	if err != nil || len(files) != 2 || files[0].Name != "new.tar.gz" || files[1].Name != "old.tar.gz" {
		t.Fatalf("got %+v %v", files, err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ok := Task{Result: runner.ResultSuccess, LastSuccess: now.Add(-time.Hour)}
	if problems := Check(ok, now, 0, false); len(problems) != 0 {
		t.Fatalf("healthy task: %v", problems)
	}
	if problems := Check(ok, now, 30*time.Minute, false); len(problems) != 1 || !strings.Contains(problems[0], "more than 30m") {
		t.Fatalf("stale task: %v", problems)
	}
	failed := Task{Result: runner.ResultFailed, LastError: "upload failed\nmore detail", PendingDir: "/p", Pending: []Archive{{Name: "a"}}}
	if problems := Check(failed, now, 0, true); len(problems) != 1 {
		t.Fatalf("archives are pending during every run, no problem then: %v", problems)
	}
	problems := Check(failed, now, 0, false)
	if len(problems) != 2 || problems[0] != "last run failed: upload failed" || !strings.Contains(problems[1], "1 archive(s) waiting for upload in /p") {
		t.Fatalf("failed task: %v", problems)
	}
	if problems := Check(Task{Result: ResultNever}, now, 0, false); len(problems) != 1 {
		t.Fatalf("never run: %v", problems)
	}
}

func TestCollect(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Config{
		Path:   filepath.Join(dir, "config.toml"),
		Global: config.GlobalConfig{WorkDir: filepath.Join(dir, "work"), StateFile: filepath.Join(dir, "work", "state.json")},
	}
	disabled := false
	tasks := []config.ResolvedTask{
		{Name: "docs", Enabled: true, PendingDir: filepath.Join(dir, "work", "pending", "docs"), Targets: []config.ResolvedTarget{{Name: "nas"}}},
		{Name: "off", Enabled: disabled, PendingDir: filepath.Join(dir, "work", "pending", "off")},
	}
	now := time.Now()
	store := runner.NewStateStore(cfg.Global.StateFile)
	if err := os.MkdirAll(filepath.Dir(cfg.Global.StateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(runner.State{Tasks: map[string]runner.TaskState{
		"docs": {LastResult: runner.ResultSuccess, LastRunAt: now, LastAttemptAt: now},
	}}); err != nil {
		t.Fatal(err)
	}

	report := Collect(cfg, tasks, now, 0)
	if !report.OK || report.Running || len(report.Tasks) != 2 || report.ConfigPath != cfg.Path {
		t.Fatalf("report: %+v", report)
	}
	if report.Tasks[0].Targets[0] != "nas" || report.Tasks[1].Result != ResultNever || len(report.Tasks[1].Problems) != 0 {
		t.Fatalf("a disabled task that never ran is no problem: %+v", report.Tasks)
	}

	if err := os.MkdirAll(tasks[0].PendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasks[0].PendingDir, "docs.tar.gz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	report = Collect(cfg, tasks, now, 0)
	if report.OK || len(report.Tasks[0].Pending) != 1 || len(report.Tasks[0].Problems) != 1 {
		t.Fatalf("pending archive must be reported: %+v", report.Tasks[0])
	}
}

func TestSyncTasks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	task := config.ResolvedTask{Name: "photos", Mode: config.ModeSync, Enabled: true, SyncDir: dir}

	// The state file of archive tasks says nothing about a sync task.
	if got := TaskOf(task, runner.TaskState{LastResult: runner.ResultSuccess}); got.Result != ResultNever || got.Sync == nil {
		t.Fatalf("never synced: %+v", got)
	}
	state := `{"last_result":"success","last_run_at":"2026-12-17T10:00:00Z","files":7,"pending_files":1}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	got := TaskOf(task, runner.TaskState{})
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if got.Result != runner.ResultSuccess || got.Waiting() != 1 || got.Sync.Files != 7 {
		t.Fatalf("synced: %+v", got)
	}
	if problems := Check(got, now, 0, false); len(problems) != 0 {
		t.Fatalf("a file that changed while it was read is no problem: %v", problems)
	}
	if problems := Check(got, now, time.Hour, false); len(problems) != 1 {
		t.Fatalf("but the last success gets old if it never rests: %v", problems)
	}

	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if problems := Check(TaskOf(task, runner.TaskState{}), now, 0, false); len(problems) != 2 || !strings.Contains(strings.Join(problems, "\n"), "cannot read the sync state") {
		t.Fatalf("damaged state: %v", problems)
	}
}
