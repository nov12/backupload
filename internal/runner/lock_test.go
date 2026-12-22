//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows

package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunInProgress(t *testing.T) {
	t.Parallel()
	workDir := filepath.Join(t.TempDir(), "work")

	running, _, err := RunInProgress(workDir)
	if err != nil || running {
		t.Fatalf("missing work_dir: running=%v err=%v", running, err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatal("RunInProgress must not create work_dir")
	}

	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireRunLock(workDir)
	if err != nil {
		t.Fatal(err)
	}
	running, holder, err := RunInProgress(workDir)
	if err != nil || !running || !strings.Contains(holder, "pid=") {
		t.Fatalf("held lock: running=%v holder=%q err=%v", running, holder, err)
	}
	lock.Release()

	if running, _, err := RunInProgress(workDir); err != nil || running {
		t.Fatalf("released lock: running=%v err=%v", running, err)
	}
}

// `status` probes the lock by taking it for an instant; runs starting while
// it probes again and again must never fail because of it.
func TestRunsSurviveConcurrentStatusProbes(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	stop := make(chan struct{})
	probing := make(chan struct{})
	go func() {
		defer close(probing)
		for {
			select {
			case <-stop:
				return
			default:
				if _, _, err := RunInProgress(workDir); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	for i := 0; i < 50; i++ {
		lock, err := acquireRunLock(workDir)
		if err != nil {
			t.Fatalf("run %d failed because of a status probe: %v", i, err)
		}
		if running, _, _ := RunInProgress(workDir); !running {
			t.Fatal("a held lock must be reported as running")
		}
		lock.Release()
	}
	close(stop)
	<-probing
}

// A lock held for an instant (a probe) is waited for, not reported as a
// conflicting run.
func TestRunLockToleratesAProbe(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	probe, err := acquireRunLock(workDir)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(3 * lockRetryDelay)
		probe.Release()
	}()
	lock, err := acquireRunLock(workDir)
	if err != nil {
		t.Fatalf("a run must wait out a short probe: %v", err)
	}
	lock.Release()
}
