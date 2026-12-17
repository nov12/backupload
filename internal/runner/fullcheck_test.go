package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// ---------- periodic full check ----------

type fullCheckEnv struct {
	*testEnv
	cfg  config.Config
	src  string
	dest string
}

func newFullCheckEnv(t *testing.T) *fullCheckEnv {
	t.Helper()
	env := newTestEnv(t)
	dest := filepath.Join(env.work, "dest")
	src := env.writeSource("data.txt", "aaaa")
	return &fullCheckEnv{
		testEnv: env,
		src:     src,
		dest:    dest,
		cfg: config.Config{
			Global:  env.global("all", true),
			Storage: map[string]config.Storage{"box": {Type: "local", RemotePath: dest, Retry: 1}},
			Tasks:   []config.Task{{Name: "docs", Sources: []string{src}, Targets: []config.TaskTarget{{Storage: "box"}}}},
		},
	}
}

func (e *fullCheckEnv) run(options RunOptions) string {
	e.t.Helper()
	var logs bytes.Buffer
	if err := NewEngine(&logs, "info").Run(context.Background(), e.cfg, options); err != nil {
		e.t.Fatalf("run: %v\n%s", err, logs.String())
	}
	return logs.String()
}

func (e *fullCheckEnv) lastFullCheck() time.Time {
	return e.state().Tasks["docs"].LastFullCheckAt
}

func (e *fullCheckEnv) setLastFullCheck(at time.Time) {
	e.t.Helper()
	store := NewStateStore(filepath.Join(e.workDir, "state.json"))
	state, err := store.Load()
	if err != nil {
		e.t.Fatal(err)
	}
	ts := state.Tasks["docs"]
	ts.LastFullCheckAt = at
	state.Tasks["docs"] = ts
	if err := store.Save(state); err != nil {
		e.t.Fatal(err)
	}
}

func TestFullCheck_NotDueUsesQuickPath(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)

	env.run(RunOptions{})
	first := env.lastFullCheck()
	if first.IsZero() || time.Since(first) > time.Minute {
		t.Fatalf("first (full) run must record the check time, got %v", first)
	}

	logs := env.run(RunOptions{})
	if !strings.Contains(logs, "skip archiving") || strings.Contains(logs, "periodic full check") {
		t.Fatalf("second run should use the quick path:\n%s", logs)
	}
	if !env.lastFullCheck().Equal(first) {
		t.Fatalf("quick path must not move LastFullCheckAt: %v -> %v", first, env.lastFullCheck())
	}
}

func TestFullCheck_DueRebuildsAndUpdatesTimestamp(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.run(RunOptions{})

	old := time.Now().Add(-8 * 24 * time.Hour)
	env.setLastFullCheck(old)
	logs := env.run(RunOptions{})
	if !strings.Contains(logs, "periodic full check due") || !strings.Contains(logs, "full_check_interval=7d") {
		t.Fatalf("expected a periodic full check with its reason:\n%s", logs)
	}
	if !strings.Contains(logs, "unchanged artifact") {
		t.Fatalf("content is unchanged, the full check must conclude so:\n%s", logs)
	}
	if got := env.lastFullCheck(); !got.After(old) || time.Since(got) > time.Minute {
		t.Fatalf("LastFullCheckAt not updated after the full check: %v", got)
	}
	if files := listFiles(t, env.dest); len(files) != 1 {
		t.Fatalf("unchanged content must not be uploaded again, got %v", files)
	}
	if logs := env.run(RunOptions{}); !strings.Contains(logs, "skip archiving") {
		t.Fatalf("after a full check the quick path applies again:\n%s", logs)
	}
}

// The blind spot of the quick check: same size, same mtime, different bytes.
func TestFullCheck_DetectsChangeWithSameSizeAndMtime(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.run(RunOptions{})

	before, err := os.Stat(env.src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.src, []byte("bbbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(env.src, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}

	if logs := env.run(RunOptions{}); !strings.Contains(logs, "skip archiving") {
		t.Fatalf("the quick check is expected to miss this change:\n%s", logs)
	}
	if files := listFiles(t, env.dest); len(files) != 1 {
		t.Fatalf("quick path must not upload, got %v", files)
	}

	env.setLastFullCheck(time.Now().Add(-8 * 24 * time.Hour))
	logs := env.run(RunOptions{})
	if !strings.Contains(logs, "periodic full check due") || strings.Contains(logs, "unchanged artifact") {
		t.Fatalf("the full check must detect the change:\n%s", logs)
	}
	if files := listFiles(t, env.dest); len(files) != 2 {
		t.Fatalf("changed content must be uploaded, got %v", files)
	}
}

func TestFullCheck_ZeroIntervalNeverForces(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.cfg.Global.FullCheckInterval = &config.Duration{Duration: 0}
	env.run(RunOptions{})

	for _, at := range []time.Time{{}, time.Now().Add(-365 * 24 * time.Hour)} {
		env.setLastFullCheck(at)
		if logs := env.run(RunOptions{}); !strings.Contains(logs, "skip archiving") || strings.Contains(logs, "periodic full check") {
			t.Fatalf("full_check_interval=0 must never force a full check (last=%v):\n%s", at, logs)
		}
	}
}

func TestFullCheck_TaskIntervalOverridesGlobal(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.cfg.Global.FullCheckInterval = &config.Duration{Duration: 0}
	env.cfg.Tasks[0].FullCheckInterval = &config.Duration{Duration: time.Hour}
	env.run(RunOptions{})

	env.setLastFullCheck(time.Now().Add(-2 * time.Hour))
	if logs := env.run(RunOptions{}); !strings.Contains(logs, "full_check_interval=1h0m0s") {
		t.Fatalf("task-level interval must win over global:\n%s", logs)
	}
}

// State files written by 0.7.0 have no last_full_check_at: treat as due, no error.
func TestFullCheck_LegacyStateWithoutField(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.run(RunOptions{})

	statePath := filepath.Join(env.workDir, "state.json")
	var raw map[string]any
	data, _ := os.ReadFile(statePath)
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	task := raw["tasks"].(map[string]any)["docs"].(map[string]any)
	if _, ok := task["last_full_check_at"]; !ok {
		t.Fatalf("expected the field in the state written by this version: %s", data)
	}
	delete(task, "last_full_check_at")
	data, _ = json.MarshalIndent(raw, "", "  ")
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	logs := env.run(RunOptions{})
	if !strings.Contains(logs, "periodic full check due (no full check recorded yet)") {
		t.Fatalf("missing timestamp must count as due:\n%s", logs)
	}
	if env.lastFullCheck().IsZero() {
		t.Fatal("timestamp must be recorded after the full check")
	}
}

func TestFullCheck_DryRunAndPendingOnlyKeepTimestamp(t *testing.T) {
	t.Parallel()
	env := newFullCheckEnv(t)
	env.run(RunOptions{})

	old := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Second)
	env.setLastFullCheck(old)
	env.run(RunOptions{DryRun: true})
	if !env.lastFullCheck().Equal(old) {
		t.Fatalf("dry-run changed LastFullCheckAt: %v", env.lastFullCheck())
	}
	env.run(RunOptions{PendingOnly: true})
	if !env.lastFullCheck().Equal(old) {
		t.Fatalf("pending-only changed LastFullCheckAt: %v", env.lastFullCheck())
	}
}

func TestFullCheckDue(t *testing.T) {
	t.Parallel()
	now := time.Now()
	week := 7 * 24 * time.Hour
	cases := []struct {
		interval time.Duration
		last     time.Time
		due      bool
	}{
		{week, time.Time{}, true},
		{week, now.Add(-week), true},
		{week, now.Add(-week + time.Hour), false},
		{week, now.Add(48 * time.Hour), true}, // clock was set back
		{0, time.Time{}, false},
	}
	for _, c := range cases {
		if due, _ := fullCheckDue(c.interval, c.last, now); due != c.due {
			t.Fatalf("fullCheckDue(%s, %v) = %t, want %t", c.interval, c.last, due, c.due)
		}
	}
}

// ---------- local/nfs/smb paths stay inside the storage ----------

func TestRun_FilesystemTargetPathsResolveInsideRoot(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	root := filepath.Join(env.work, "nas")
	cfg := config.Config{
		Global: env.global("none", false),
		Storage: map[string]config.Storage{
			"nas": {Type: "local", Root: root, RemotePath: "/default/", Retry: 1},
		},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "a")},
			Targets: []config.TaskTarget{
				{Storage: "nas"},
				{Storage: "nas", RemotePath: "/backup/documents/", Subdir: "{task}/"},
			},
		}},
	}
	if err := NewEngine(nopWriter{}, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(root, "default"), filepath.Join(root, "backup", "documents", "docs")} {
		if files := listFiles(t, dir); len(files) != 1 {
			t.Fatalf("expected one archive in %s, got %v", dir, files)
		}
	}
}

func TestFilesystemUploader_RefusesToLeaveRoot(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "root")
	uploader, err := newUploader(context.Background(), config.Storage{Type: "local", Root: root}, TransferOptions{})
	if err != nil {
		t.Fatal(err)
	}
	src := writeTempFile(t, 10)
	for _, remote := range []string{"../escape.bin", "/sub/../../escape.bin", `..\escape.bin`} {
		if err := uploader.Upload(context.Background(), src, remote, nil); err == nil {
			t.Fatalf("upload to %q must be refused", remote)
		}
		if err := uploader.EnsureDir(context.Background(), remote); err == nil {
			t.Fatalf("EnsureDir(%q) must be refused", remote)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "escape.bin")); !os.IsNotExist(err) {
		t.Fatalf("a file was written outside the root: %v", err)
	}
}

func TestFilesystemUploader_NFSRootIsNeverCreated(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port

	missing := filepath.Join(t.TempDir(), "not-mounted")
	uploader, err := newUploader(context.Background(), config.Storage{Type: "nfs", Host: "127.0.0.1", Port: port, Root: missing}, TransferOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = uploader.EnsureDir(context.Background(), "/backup")
	if err == nil || !strings.Contains(err.Error(), "is the share mounted") {
		t.Fatalf("expected a missing-root error, got %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("nfs root must never be created on the local disk")
	}

	// A local root, in contrast, is created on demand.
	localRoot := filepath.Join(t.TempDir(), "new-root")
	local, _ := newUploader(context.Background(), config.Storage{Type: "local", Root: localRoot}, TransferOptions{})
	if err := local.EnsureDir(context.Background(), "/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "a")); err != nil {
		t.Fatal(fmt.Errorf("local root/subdir not created: %w", err))
	}
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
