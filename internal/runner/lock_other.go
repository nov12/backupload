//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package runner

import "os"

// No portable file lock on this platform: runs are not protected against overlap.
func lockFile(file *os.File) error { return nil }

func unlockFile(file *os.File) error { return nil }
