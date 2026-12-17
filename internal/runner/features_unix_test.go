//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package runner

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FIFO in a source directory used to block the backup forever on open().
func TestCollectEntries_SkipsFIFOInsteadOfHanging(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo not supported: %v", err)
	}

	done := make(chan struct{})
	var entries []FileEntry
	var skipped []EntrySkip
	var err error
	go func() {
		entries, skipped, err = collectEntries([]string{dir}, nil, false)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("collectEntries hung on a FIFO")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || len(skipped) != 1 || !strings.Contains(skipped[0].Err.Error(), "not a regular file") {
		t.Fatalf("entries=%d skipped=%+v", len(entries), skipped)
	}
}
