package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// errLocked is returned by lockFile when another process holds the lock.
var errLocked = errors.New("locked by another process")

// runLock is an exclusive lock on work_dir held for the whole run, so that
// overlapping runs (e.g. cron firing while a long upload is still going) can
// never touch the same pending_dir and state file. The operating system
// releases it automatically if the process dies, so it cannot go stale.
type runLock struct {
	file *os.File
}

// acquireRunLock takes the work_dir lock or fails immediately.
func acquireRunLock(workDir string) (*runLock, error) {
	path := filepath.Join(workDir, "backupload.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	if err := lockFile(file); err != nil {
		holder := readLockHolder(file)
		_ = file.Close()
		if errors.Is(err, errLocked) {
			return nil, fmt.Errorf("another backupload run is already in progress (lock file %s, %s)", path, holder)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	info := fmt.Sprintf("pid=%d started=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))
	_ = file.Truncate(0)
	_, _ = file.WriteAt([]byte(info), 0)
	return &runLock{file: file}, nil
}

// Release unlocks and closes the lock file. The file itself is kept: removing
// it would race with a process that is just opening it.
func (l *runLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = unlockFile(l.file)
	_ = l.file.Close()
	l.file = nil
}

func readLockHolder(file *os.File) string {
	data, err := io.ReadAll(io.NewSectionReader(file, 0, 256))
	text := strings.TrimSpace(string(data))
	if err != nil || text == "" {
		return "holder unknown"
	}
	return "held by " + text
}
