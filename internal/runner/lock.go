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

// lockedError is returned by acquireRunLock when another process holds the
// lock; errors.Is(err, errLocked) recognises it.
type lockedError struct {
	path, holder string
}

func (e *lockedError) Error() string {
	return fmt.Sprintf("another backupload run is already in progress (lock file %s, %s)", e.path, e.holder)
}

func (e *lockedError) Is(target error) bool { return target == errLocked }

// runLock is an exclusive lock on work_dir held for the whole run, so that
// overlapping runs (e.g. cron firing while a long upload is still going) can
// never touch the same pending_dir and state file. The operating system
// releases it automatically if the process dies, so it cannot go stale.
//
// It covers the archive tasks. Every sync task has a lock of its own in its
// sync directory (config.SyncDirFor), next to its own state.
type runLock struct {
	file *os.File
}

// lockFileName is the run lock inside work_dir.
const lockFileName = "backupload.lock"

// lockRetries × lockRetryDelay is how long acquireRunLock waits for a lock
// that is only held for an instant: RunInProgress (`status`) takes it to
// probe, and must never make a cron run fail.
const (
	lockRetries    = 10
	lockRetryDelay = 50 * time.Millisecond
)

// acquireRunLock takes the work_dir lock, failing after a moment when
// another run holds it.
func acquireRunLock(workDir string) (*runLock, error) {
	path := filepath.Join(workDir, lockFileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	err = lockFile(file)
	for attempt := 1; errors.Is(err, errLocked) && attempt < lockRetries; attempt++ {
		time.Sleep(lockRetryDelay)
		err = lockFile(file)
	}
	if err != nil {
		holder := readLockHolder(file)
		_ = file.Close()
		if errors.Is(err, errLocked) {
			return nil, &lockedError{path: path, holder: holder}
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

// RunInProgress reports whether a run (`backupload run`, or one started from
// the web UI) holds the run lock of workDir (or of a sync task, given its
// sync directory), and who holds it. It never
// creates the lock file or work_dir, and only needs read access, so users
// other than the one running the backups can ask too.
func RunInProgress(workDir string) (running bool, holder string, err error) {
	path := filepath.Join(workDir, lockFileName)
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("open lock file: %w", err)
	}
	defer file.Close()
	switch err := lockFile(file); {
	case errors.Is(err, errLocked):
		return true, strings.TrimPrefix(readLockHolder(file), "held by "), nil
	case err != nil:
		return false, "", fmt.Errorf("lock %s: %w", path, err)
	}
	_ = unlockFile(file)
	return false, "", nil
}
