package runner

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nov12/backupload/internal/config"
)

func TestRun_RecordsLastResult(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	bad := newMockWebDAVServer("user", "pass")
	defer bad.Close()

	source := env.writeSource("a.txt", "hello")
	cfg := config.Config{
		Global: env.global("none", false),
		Storage: map[string]config.Storage{
			"box": {Type: "local", Root: filepath.Join(env.work, "box"), Retry: 1},
			"bad": webStorage(bad, 1),
		},
		Tasks: []config.Task{{Name: "docs", Sources: []string{source}, Targets: []config.TaskTarget{{Storage: "box"}}}},
	}
	run := func(options RunOptions) error {
		return NewEngine(io.Discard, "error").Run(context.Background(), cfg, options)
	}

	if err := run(RunOptions{}); err != nil {
		t.Fatalf("run: %v", err)
	}
	ok := env.state().Tasks["docs"]
	if ok.LastResult != ResultSuccess || ok.LastError != "" || ok.LastAttemptAt.IsZero() || ok.LastRunAt.IsZero() {
		t.Fatalf("after success: result=%q error=%q attempt=%v run=%v", ok.LastResult, ok.LastError, ok.LastAttemptAt, ok.LastRunAt)
	}

	// A failing target: the failure and its reason are recorded, LastRunAt
	// (last fully successful run) stays where it was.
	bad.failPutRemaining = 1000
	cfg.Tasks[0].Targets = []config.TaskTarget{{Storage: "bad", RemotePath: "/b/"}}
	env.writeSource("a.txt", "changed")
	if err := run(RunOptions{}); err == nil {
		t.Fatal("expected the upload to fail")
	}
	failed := env.state().Tasks["docs"]
	if failed.LastResult != ResultFailed || !strings.Contains(failed.LastError, "upload") {
		t.Fatalf("after failure: result=%q error=%q", failed.LastResult, failed.LastError)
	}
	if !failed.LastRunAt.Equal(ok.LastRunAt) {
		t.Fatalf("LastRunAt moved on failure: %v -> %v", ok.LastRunAt, failed.LastRunAt)
	}
	if !failed.LastAttemptAt.After(ok.LastAttemptAt) {
		t.Fatalf("LastAttemptAt did not move: %v -> %v", ok.LastAttemptAt, failed.LastAttemptAt)
	}

	// Dry runs never touch the recorded result.
	if err := run(RunOptions{DryRun: true}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if after := env.state().Tasks["docs"]; after.LastResult != ResultFailed || !after.LastAttemptAt.Equal(failed.LastAttemptAt) {
		t.Fatalf("dry-run changed the result: %q at %v", after.LastResult, after.LastAttemptAt)
	}
}

func TestTruncateError(t *testing.T) {
	long := strings.Repeat("错", maxStoredError) // 3 bytes per rune
	got := truncateError(long)
	if len(got) > maxStoredError+3 || !strings.HasSuffix(got, "...") {
		t.Fatalf("len=%d suffix=%q", len(got), got[len(got)-3:])
	}
	if strings.ToValidUTF8(got, "?") != got {
		t.Fatal("truncation split a UTF-8 sequence")
	}
	if truncateError("short") != "short" {
		t.Fatal("short messages must be kept as is")
	}
}
