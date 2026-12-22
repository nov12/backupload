//go:build unix

package status

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// During a run every new archive waits in the pending directory until it
// is uploaded; status must not report that as a problem (monitoring would
// flap during every long upload).
func TestCollectDuringARun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")
	pendingDir := filepath.Join(workDir, "pending", "docs")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pendingDir, "docs.tar.gz"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(workDir, "backupload.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.WriteString("pid=4242 started=now\n"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Skipf("flock: %v", err)
	}

	cfg := config.Config{Global: config.GlobalConfig{WorkDir: workDir, StateFile: filepath.Join(workDir, "state.json")}}
	tasks := []config.ResolvedTask{{Name: "docs", Enabled: true, PendingDir: pendingDir}}
	report := Collect(cfg, tasks, time.Now(), 0)
	if !report.Running || report.RunHolder != "pid=4242 started=now" {
		t.Fatalf("the run must be reported: %+v", report)
	}
	if len(report.Tasks[0].Pending) != 1 || len(report.Tasks[0].Problems) != 1 || report.Tasks[0].Problems[0] != "no successful run yet" {
		t.Fatalf("the pending archive of a running upload is no problem: %+v", report.Tasks[0])
	}
}
