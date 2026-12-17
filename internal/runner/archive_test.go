package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestCollectEntries_SkipsUnreadableFiles(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("permission mode checks are not portable on windows")
	}

	srcDir := t.TempDir()
	readable := filepath.Join(srcDir, "ok.txt")
	blocked := filepath.Join(srcDir, "blocked.txt")

	if err := os.WriteFile(readable, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write readable file: %v", err)
	}
	if err := os.WriteFile(blocked, []byte("blocked"), 0o600); err != nil {
		t.Fatalf("write blocked file: %v", err)
	}
	if err := os.Chmod(blocked, 0o000); err != nil {
		t.Fatalf("chmod blocked file: %v", err)
	}
	defer func() {
		_ = os.Chmod(blocked, 0o600)
	}()

	entries, skipped, err := collectEntries([]string{srcDir}, nil, false)
	if err != nil {
		t.Fatalf("collect entries: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 readable entry, got %d", len(entries))
	}
	if filepath.Base(entries[0].AbsPath) != "ok.txt" {
		t.Fatalf("expected readable file to be selected, got %s", entries[0].AbsPath)
	}

	if len(skipped) != 1 {
		t.Fatalf("expected exactly 1 skipped entry, got %d", len(skipped))
	}
	if filepath.Base(skipped[0].Path) != "blocked.txt" {
		t.Fatalf("expected skipped file to be blocked.txt, got %s", skipped[0].Path)
	}
}

func TestCollectEntries_SkipsMissingSources(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	readable := filepath.Join(srcDir, "ok.txt")
	missing := filepath.Join(srcDir, "missing.txt")

	if err := os.WriteFile(readable, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write readable file: %v", err)
	}

	entries, skipped, err := collectEntries([]string{readable, missing}, nil, false)
	if err != nil {
		t.Fatalf("collect entries: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 readable entry, got %d", len(entries))
	}
	if entries[0].AbsPath != readable {
		t.Fatalf("expected readable file to be selected, got %s", entries[0].AbsPath)
	}

	if len(skipped) != 1 {
		t.Fatalf("expected exactly 1 skipped entry, got %d", len(skipped))
	}
	if skipped[0].Path != missing {
		t.Fatalf("expected skipped path to be missing file, got %s", skipped[0].Path)
	}
}

func TestIsSkippableEntryErr_PathError(t *testing.T) {
	t.Parallel()

	// Test that os.PathError with syscall errors (e.g., ENODEV) is skippable
	pathErr := &os.PathError{
		Op:   "open",
		Path: "/overlay/upper/etc/opkg",
		Err:  syscall.ENODEV,
	}
	if !isSkippableEntryErr(pathErr) {
		t.Fatalf("expected PathError with ENODEV to be skippable")
	}

	// Test that permission denied is still skippable
	permErr := &os.PathError{
		Op:   "open",
		Path: "/some/protected/file",
		Err:  syscall.EACCES,
	}
	if !isSkippableEntryErr(permErr) {
		t.Fatalf("expected PathError with EACCES to be skippable")
	}
}
