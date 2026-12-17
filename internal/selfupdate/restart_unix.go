//go:build unix

package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// restartSupported reports whether this OS can replace and re-exec a running binary.
const restartSupported = true

// Restart replaces the current process with executable, keeping the PID, the
// command-line arguments and the working directory, so service managers
// (systemd, procd) keep tracking it. It only returns on error.
func Restart(executable string, env []string) error {
	return syscall.Exec(executable, os.Args, env)
}

// installLock is an flock on the binary's directory, held for one whole
// upgrade so two processes cannot replace the same binary at once. The
// directory inode does not change when the binary is renamed over, and the
// kernel drops the lock if the process dies.
type installLock struct {
	file *os.File
}

// tryInstallLock returns nil without error when another process holds the lock.
func tryInstallLock(executable string) (*installLock, error) {
	file, err := os.Open(filepath.Dir(executable))
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return &installLock{file: file}, nil
	}
	_ = file.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return nil, nil
	}
	return nil, err
}

func (l *installLock) Close() error {
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	return l.file.Close()
}
