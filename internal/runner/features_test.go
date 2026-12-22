package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"

	"golang.org/x/crypto/pbkdf2"
)

// ---------- helpers ----------

type testEnv struct {
	t       *testing.T
	work    string
	workDir string
	outDir  string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	work := t.TempDir()
	return &testEnv{t: t, work: work, workDir: filepath.Join(work, "workdir"), outDir: filepath.Join(work, "out")}
}

func (e *testEnv) writeSource(name, content string) string {
	e.t.Helper()
	path := filepath.Join(e.work, "src", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *testEnv) global(keep string, skipUnchanged bool) config.GlobalConfig {
	return config.GlobalConfig{
		WorkDir:    e.workDir,
		StateFile:  filepath.Join(e.workDir, "state.json"),
		RetryDelay: &config.Duration{Duration: 10 * time.Millisecond},
		BackupOptions: config.BackupOptions{
			Compress:              boolPtr(true),
			ArchiveFormat:         stringPtr("tar.gz"),
			CompressionLevel:      stringPtr("default"),
			OutputDir:             stringPtr(e.outDir),
			FileNameTemplate:      stringPtr("{task}_{rand}.{ext}"),
			DateFormat:            stringPtr("{y}{m}{d}"),
			TimeFormat:            stringPtr("{h}{m}{s}"),
			KeepArchiveMode:       stringPtr(keep),
			SkipUploadIfUnchanged: boolPtr(skipUnchanged),
		},
	}
}

func (e *testEnv) state() State {
	e.t.Helper()
	state, err := NewStateStore(filepath.Join(e.workDir, "state.json")).Load()
	if err != nil {
		e.t.Fatal(err)
	}
	return state
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func webStorage(server *mockWebDAVServer, retry int) config.Storage {
	return config.Storage{Type: "webdav", Endpoint: server.URL(), Username: "user", Password: "pass", Retry: retry}
}

// ---------- local/nfs/smb path nesting ----------

func TestRun_LocalTargetIsNotNestedUnderStoragePath(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dest := filepath.Join(env.work, "backup", "default")

	cfg := config.Config{
		Global:  env.global("none", false),
		Storage: map[string]config.Storage{"box": {Type: "local", RemotePath: dest, Retry: 1}},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a.txt", "hello")},
			Targets: []config.TaskTarget{{Storage: "box"}},
		}},
	}
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if files := listFiles(t, dest); len(files) != 1 {
		t.Fatalf("expected the archive directly in %s, found %v", dest, files)
	}
	if _, err := os.Stat(filepath.Join(dest, strings.TrimPrefix(dest, string(filepath.Separator)))); err == nil {
		t.Fatal("archive was nested under storage.remote_path again")
	}
}

// ---------- task-name prefix collisions ----------

func TestRun_TasksWithPrefixNamesStayIsolated(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dbFile := env.writeSource("db.sql", "v1")
	fullFile := env.writeSource("full.sql", "v1")

	cfg := config.Config{
		Global: env.global("latest:1", false), // both tasks share output_dir
		Storage: map[string]config.Storage{
			"box": {Type: "local", RemotePath: filepath.Join(env.work, "dest"), Retry: 1},
		},
		Tasks: []config.Task{
			{Name: "db", Sources: []string{dbFile}, Targets: []config.TaskTarget{{Storage: "box", Subdir: "db/"}}},
			{Name: "db_full", Sources: []string{fullFile}, Targets: []config.TaskTarget{{Storage: "box", Subdir: "full/"}}},
		},
	}
	engine := NewEngine(io.Discard, "error")
	for round := 0; round < 3; round++ {
		if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
			t.Fatalf("run %d: %v", round, err)
		}
	}

	var db, full int
	for _, name := range listFiles(t, env.outDir) {
		switch {
		case strings.HasPrefix(name, "db_full_"):
			full++
		case strings.HasPrefix(name, "db_"):
			db++
		}
	}
	if db != 1 || full != 1 {
		t.Fatalf("each task must keep exactly its own latest archive, got db=%d db_full=%d (%v)", db, full, listFiles(t, env.outDir))
	}
}

// ---------- migration from the legacy layout ----------

func TestRun_MigratesLegacyLayout(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	legacy := filepath.Join(env.workDir, "pending")
	for _, name := range []string{"db_20260101.tar.gz", "db_full_20260101.tar.gz", "orphan.bin"} {
		if err := os.MkdirAll(legacy, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(env.outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"db_1.tar.gz", "db_full_1.tar.gz", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(env.outDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewStateStore(filepath.Join(env.workDir, "state.json")).Save(State{Tasks: map[string]TaskState{
		"db": {PendingArchives: []string{filepath.Join(legacy, "db_20260101.tar.gz")}},
	}}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Global:  env.global("latest:5", false),
		Storage: map[string]config.Storage{},
		Tasks: []config.Task{
			{Name: "db", Sources: []string{env.writeSource("x", "x")}},
			{Name: "db_full", Sources: []string{env.writeSource("y", "y")}},
		},
	}
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{PendingOnly: true, DryRun: true}); err != nil {
		t.Fatalf("run: %v", err)
	}

	if got := listFiles(t, config.PendingDirFor(env.workDir, "db")); len(got) != 1 || got[0] != "db_20260101.tar.gz" {
		t.Fatalf("db pending = %v", got)
	}
	if got := listFiles(t, config.PendingDirFor(env.workDir, "db_full")); len(got) != 1 || got[0] != "db_full_20260101.tar.gz" {
		t.Fatalf("db_full pending = %v (must not be claimed by task db)", got)
	}
	if got := listFiles(t, legacy); len(got) != 1 || got[0] != "orphan.bin" {
		t.Fatalf("unclaimed legacy files must stay, got %v", got)
	}

	state := env.state()
	if state.Version != currentStateVersion {
		t.Fatalf("state version = %d", state.Version)
	}
	if got := state.Tasks["db"].RetainedArchives; len(got) != 1 || filepath.Base(got[0]) != "db_1.tar.gz" {
		t.Fatalf("db retained = %v", got)
	}
	if got := state.Tasks["db_full"].RetainedArchives; len(got) != 1 || filepath.Base(got[0]) != "db_full_1.tar.gz" {
		t.Fatalf("db_full retained = %v", got)
	}
}

// ---------- run lock ----------

func TestRunLock_PreventsOverlappingRuns(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	if err := os.MkdirAll(env.workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := acquireRunLock(env.workDir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}

	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{env.writeSource("a", "a")}}},
	}
	err = NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "already in progress") || !strings.Contains(err.Error(), "pid=") {
		t.Fatalf("expected lock error naming the holder, got %v", err)
	}

	held.Release()
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("run after release: %v", err)
	}
}

// ---------- remote exists check compares size ----------

func TestUpload_ExistingRemoteWithDifferentSizeIsReplaced(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	local := writeTempFile(t, 4096)
	remote := "/artifact.bin"
	factory := func(context.Context) (Uploader, error) {
		return newUploader(context.Background(), config.Storage{Type: "local", RemotePath: dest}, TransferOptions{})
	}

	// A truncated leftover of an interrupted upload.
	localCopy := filepath.Join(dest, "artifact.bin")
	if err := os.WriteFile(localCopy, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := uploadWithRetry(context.Background(), quietLogger(), factory, local, remote, 1, true, TransferOptions{}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(localCopy); info.Size() != 4096 {
		t.Fatalf("partial remote file was not replaced, size=%d", info.Size())
	}

	// Same size: skipped (mtime unchanged).
	before, _ := os.Stat(localCopy)
	time.Sleep(20 * time.Millisecond)
	if err := uploadWithRetry(context.Background(), quietLogger(), factory, local, remote, 1, true, TransferOptions{}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(localCopy); !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("same-size remote file should have been skipped")
	}
}

// ---------- streaming openssl encryption ----------

func decryptOpenSSLForTest(t *testing.T, data []byte, password string) []byte {
	t.Helper()
	if !bytes.HasPrefix(data, []byte(opensslSaltedPrefix)) || len(data) < 16+aes.BlockSize || (len(data)-16)%aes.BlockSize != 0 {
		t.Fatalf("malformed ciphertext (len %d)", len(data))
	}
	derived := pbkdf2.Key([]byte(password), data[8:16], opensslIter, 48, sha256.New)
	block, _ := aes.NewCipher(derived[:32])
	plain := make([]byte, len(data)-16)
	cipher.NewCBCDecrypter(block, derived[32:48]).CryptBlocks(plain, data[16:])
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize {
		t.Fatalf("bad padding %d", pad)
	}
	return plain[:len(plain)-pad]
}

func TestOpenSSLStreamingEncryption(t *testing.T) {
	t.Parallel()
	opensslBin, _ := exec.LookPath("openssl")
	const password = "correct horse battery staple"
	dir := t.TempDir()

	for _, size := range []int{0, 1, 16, 17, opensslChunkSize, 2*opensslChunkSize + 5} {
		plain := make([]byte, size)
		for i := range plain {
			plain[i] = byte(i*7 + size)
		}
		src := filepath.Join(dir, "plain.bin")
		enc := filepath.Join(dir, "enc.bin")
		if err := os.WriteFile(src, plain, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := encryptFileWithOpenSSL(context.Background(), src, enc, password); err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		data, _ := os.ReadFile(enc)
		if got := decryptOpenSSLForTest(t, data, password); !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip mismatch", size)
		}

		if opensslBin != "" {
			out := filepath.Join(dir, "dec.bin")
			cmd := exec.Command(opensslBin, "enc", "-d", "-aes-256-cbc", "-salt", "-pbkdf2", "-iter", "200000", "-md", "sha256",
				"-pass", "pass:"+password, "-in", enc, "-out", out)
			if msg, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("size %d: openssl CLI could not decrypt: %v %s", size, err, msg)
			}
			if got, _ := os.ReadFile(out); !bytes.Equal(got, plain) {
				t.Fatalf("size %d: openssl CLI output mismatch", size)
			}
		}
	}
	if opensslBin == "" {
		t.Log("openssl CLI not found; verified with the Go decrypter only")
	}
}

// ---------- temp files ----------

func TestRun_TempFilesLiveInWorkDir(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	started := time.Now()
	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{env.writeSource("a", strings.Repeat("a", 4096))}}},
	}
	cfg.Global.Encrypt = boolPtr(true)
	cfg.Global.EncryptionMethod = stringPtr("openssl")
	cfg.Global.Password = stringPtr("pw")

	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(os.TempDir())
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "plain-") {
			if info, err := entry.Info(); err == nil && info.ModTime().After(started) {
				t.Fatalf("temp artifact written to system temp dir: %s", entry.Name())
			}
		}
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("work_dir/tmp should be cleaned after the run: %v", err)
	}
	if files := listFiles(t, env.outDir); len(files) != 1 || !strings.HasSuffix(files[0], ".tar.gz.enc") {
		t.Fatalf("unexpected output: %v", files)
	}
}

// ---------- per-target progress ----------

func TestRun_PerTargetProgressIsRemembered(t *testing.T) {
	t.Parallel()
	good := newMockWebDAVServer("user", "pass")
	defer good.Close()
	bad := newMockWebDAVServer("user", "pass")
	bad.failPutRemaining = 1000
	defer bad.Close()

	env := newTestEnv(t)
	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{"good": webStorage(good, 1), "bad": webStorage(bad, 2)},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "payload")},
			Targets: []config.TaskTarget{{Storage: "good", RemotePath: "/b/"}, {Storage: "bad", RemotePath: "/b/"}},
		}},
	}
	engine := NewEngine(io.Discard, "error")

	if err := engine.Run(context.Background(), cfg, RunOptions{}); err == nil {
		t.Fatal("expected failure on bad target")
	}
	if good.putCalls != 1 || bad.putCalls != 2 {
		t.Fatalf("first run: good=%d bad=%d", good.putCalls, bad.putCalls)
	}
	state := env.state()
	pending := state.Tasks["docs"].PendingArchives
	if len(pending) != 1 || len(state.Tasks["docs"].UploadedTargets[filepath.Base(pending[0])]) != 1 {
		t.Fatalf("state should remember the good target: %+v", state.Tasks["docs"])
	}

	bad.mu.Lock()
	bad.failPutRemaining = 0
	bad.mu.Unlock()
	if err := engine.Run(context.Background(), cfg, RunOptions{PendingOnly: true}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if good.putCalls != 1 {
		t.Fatalf("good target must not receive the archive again, putCalls=%d", good.putCalls)
	}
	if bad.putCalls != 3 || len(bad.files) != 1 {
		t.Fatalf("bad target should now have the archive, putCalls=%d files=%d", bad.putCalls, len(bad.files))
	}
	if st := env.state().Tasks["docs"]; len(st.PendingArchives) != 0 || st.UploadedTargets != nil || st.LastBuiltPending {
		t.Fatalf("state not cleaned up: %+v", st)
	}
}

func TestRun_FailedTargetIsNotRetriedForEveryArchive(t *testing.T) {
	t.Parallel()
	bad := newMockWebDAVServer("user", "pass")
	bad.failPutRemaining = 1000
	defer bad.Close()

	env := newTestEnv(t)
	pendingDir := config.PendingDirFor(env.workDir, "docs")
	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docs_a.tar.gz", "docs_b.tar.gz", "docs_c.tar.gz"} {
		if err := os.WriteFile(filepath.Join(pendingDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{"bad": webStorage(bad, 2)},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "a")},
			Targets: []config.TaskTarget{{Storage: "bad", RemotePath: "/b/"}},
		}},
	}
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{PendingOnly: true}); err == nil {
		t.Fatal("expected failure")
	}
	if bad.putCalls != 2 {
		t.Fatalf("a dead target should cost one retry cycle per run, not one per archive: putCalls=%d", bad.putCalls)
	}
	if got := listFiles(t, pendingDir); len(got) != 3 {
		t.Fatalf("all archives must stay pending, got %v", got)
	}
}

// ---------- interruption ----------

func TestRun_InterruptSavesStateAndKeepsPending(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_, _ = io.Copy(io.Discard, r.Body)
			select { // never answer: hang until the client gives up
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	defer close(release)

	env := newTestEnv(t)
	cfg := config.Config{
		Global: env.global("all", false),
		Storage: map[string]config.Storage{
			"web": {Type: "webdav", Endpoint: server.URL, Username: "u", Password: "p", Retry: 3},
		},
		Tasks: []config.Task{
			{Name: "a", Sources: []string{env.writeSource("a", "a")}, Targets: []config.TaskTarget{{Storage: "web"}}},
			{Name: "b", Sources: []string{env.writeSource("b", "b")}, Targets: []config.TaskTarget{{Storage: "web"}}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	err := NewEngine(io.Discard, "error").Run(ctx, cfg, RunOptions{ContinueOnError: true})
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("expected interrupted error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("interrupt took too long: %s", elapsed)
	}
	if got := listFiles(t, config.PendingDirFor(env.workDir, "a")); len(got) != 1 {
		t.Fatalf("task a archive must stay pending, got %v", got)
	}
	if _, err := os.Stat(config.PendingDirFor(env.workDir, "b")); err == nil {
		if got := listFiles(t, config.PendingDirFor(env.workDir, "b")); len(got) != 0 {
			t.Fatalf("task b must not have started, got %v", got)
		}
	}
	if st := env.state().Tasks["a"]; len(st.PendingArchives) != 1 || !st.LastBuiltPending {
		t.Fatalf("state not saved on interrupt: %+v", st)
	}
}

// ---------- unchanged detection ----------

func TestRun_QuickUnchangedCheckSkipsArchiving(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dest := filepath.Join(env.work, "dest")
	src := env.writeSource("a.txt", "v1")
	cfg := config.Config{
		Global:  env.global("all", true),
		Storage: map[string]config.Storage{"box": {Type: "local", RemotePath: dest, Retry: 1}},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{src}, Targets: []config.TaskTarget{{Storage: "box"}}}},
	}
	run := func() string {
		var logs bytes.Buffer
		if err := NewEngine(&logs, "info").Run(context.Background(), cfg, RunOptions{}); err != nil {
			t.Fatalf("run: %v\n%s", err, logs.String())
		}
		return logs.String()
	}

	run()
	if logs := run(); !strings.Contains(logs, "skip archiving") {
		t.Fatalf("second run should use the quick check:\n%s", logs)
	}
	if files := listFiles(t, dest); len(files) != 1 {
		t.Fatalf("expected one upload, got %v", files)
	}

	// Content hash path still works when the quick check is disabled.
	cfg.Global.QuickUnchangedCheck = boolPtr(false)
	if logs := run(); !strings.Contains(logs, "unchanged artifact") {
		t.Fatalf("expected content-hash skip:\n%s", logs)
	}

	cfg.Global.QuickUnchangedCheck = boolPtr(true)
	if err := os.WriteFile(src, []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	_ = os.Chtimes(src, future, future)
	run()
	if files := listFiles(t, dest); len(files) != 2 {
		t.Fatalf("changed content must be uploaded, got %v", files)
	}
}

func TestRun_UnchangedSkipStillFlushesPending(t *testing.T) {
	t.Parallel()
	server := newMockWebDAVServer("user", "pass")
	server.failPutRemaining = 1
	defer server.Close()

	env := newTestEnv(t)
	cfg := config.Config{
		Global:  env.global("all", true),
		Storage: map[string]config.Storage{"web": webStorage(server, 1)},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "same")},
			Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/b/"}},
		}},
	}
	engine := NewEngine(io.Discard, "error")
	if err := engine.Run(context.Background(), cfg, RunOptions{}); err == nil {
		t.Fatal("expected first upload to fail")
	}
	if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if server.putCalls != 2 || len(server.files) != 1 {
		t.Fatalf("pending archive must be uploaded even though content is unchanged: putCalls=%d files=%d", server.putCalls, len(server.files))
	}
	if got := listFiles(t, config.PendingDirFor(env.workDir, "docs")); len(got) != 0 {
		t.Fatalf("pending should be empty, got %v", got)
	}
}

func TestRun_LostPendingArchiveIsRebuilt(t *testing.T) {
	t.Parallel()
	server := newMockWebDAVServer("user", "pass")
	server.failPutRemaining = 1
	defer server.Close()

	env := newTestEnv(t)
	cfg := config.Config{
		Global:  env.global("none", true),
		Storage: map[string]config.Storage{"web": webStorage(server, 1)},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "same")},
			Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/b/"}},
		}},
	}
	engine := NewEngine(io.Discard, "error")
	_ = engine.Run(context.Background(), cfg, RunOptions{})
	_ = os.RemoveAll(config.PendingDirFor(env.workDir, "docs")) // lost before it was uploaded

	if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(server.files) != 1 {
		t.Fatalf("unchanged content whose only archive was lost must be rebuilt and uploaded, files=%d", len(server.files))
	}
}

// ---------- dry-run ----------

func TestRun_DryRunDoesNotTouchStateOrPending(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dest := filepath.Join(env.work, "dest")
	cfg := config.Config{
		Global:  env.global("all", true),
		Storage: map[string]config.Storage{"box": {Type: "local", RemotePath: dest, Retry: 1}},
		Tasks: []config.Task{{
			Name: "docs", Sources: []string{env.writeSource("a", "a")},
			Targets: []config.TaskTarget{{Storage: "box"}},
		}},
	}
	engine := NewEngine(io.Discard, "error")
	if err := engine.Run(context.Background(), cfg, RunOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, filepath.Join(env.workDir, "dry-run")); len(got) != 1 {
		t.Fatalf("dry-run artifact missing: %v", got)
	}
	if got := listFiles(t, config.PendingDirFor(env.workDir, "docs")); len(got) != 0 {
		t.Fatalf("dry-run must not queue uploads: %v", got)
	}
	if st := env.state().Tasks["docs"]; st.LastPlainHash != "" {
		t.Fatalf("dry-run must not record a hash (it made the next real run skip the upload): %+v", st)
	}

	if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, dest); len(got) != 1 {
		t.Fatalf("real run after dry-run must upload, got %v", got)
	}
}

// ---------- {index} ----------

func TestRun_IndexPlaceholderPicksNextFreeNumber(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{env.writeSource("a", "a")}}},
	}
	cfg.Global.FileNameTemplate = stringPtr("{task}_{date}_{index}")
	engine := NewEngine(io.Discard, "error")
	for i := 0; i < 3; i++ {
		if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	date := time.Now().Format("20060102")
	want := []string{"docs_" + date + "_1.tar.gz", "docs_" + date + "_2.tar.gz", "docs_" + date + "_3.tar.gz"}
	if got := listFiles(t, env.outDir); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// ---------- archive robustness ----------

func TestCopyEntryData_FileChangingWhileRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() (*os.File, os.FileInfo) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		info, _ := f.Stat()
		return f, info
	}
	buf := make([]byte, 4)

	// Header said 16 bytes but only 10 are there: zero-padded.
	f, info := open()
	var out bytes.Buffer
	warning, err := copyEntryData(context.Background(), &out, f, info, 16, buf)
	f.Close()
	if err != nil || !strings.Contains(warning, "shrank") || out.String() != "0123456789\x00\x00\x00\x00\x00\x00" {
		t.Fatalf("shrink: err=%v warning=%q out=%q", err, warning, out.String())
	}

	// Header said 4 bytes but there are 10: truncated.
	f, info = open()
	out.Reset()
	warning, err = copyEntryData(context.Background(), &out, f, info, 4, buf)
	f.Close()
	if err != nil || !strings.Contains(warning, "grew") || out.String() != "0123" {
		t.Fatalf("grow: err=%v warning=%q out=%q", err, warning, out.String())
	}

	// Read error (reading a directory fails): padded, warning, no hard error.
	d, _ := os.Open(dir)
	dirInfo, _ := d.Stat()
	out.Reset()
	warning, err = copyEntryData(context.Background(), &out, d, dirInfo, 6, buf)
	d.Close()
	if err != nil || !strings.Contains(warning, "read error") || out.Len() != 6 {
		t.Fatalf("read error: err=%v warning=%q len=%d", err, warning, out.Len())
	}
}

func TestCreateArchive_VanishedFileIsAWarning(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"keep.txt", "gone.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, _, err := collectEntries([]string{dir}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, "gone.txt"))

	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	warnings, err := createArchive(context.Background(), archive, "tar.gz", "default", entries)
	if err != nil {
		t.Fatalf("a vanished file must not fail the archive: %v", err)
	}
	if len(warnings) != 1 || !strings.HasSuffix(warnings[0].Path, "gone.txt") {
		t.Fatalf("warnings = %+v", warnings)
	}

	file, _ := os.Open(archive)
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("archive corrupt: %v", err)
		}
		names = append(names, filepath.Base(header.Name))
	}
	if strings.Join(names, ",") != "keep.txt" {
		t.Fatalf("archive entries = %v", names)
	}
}

// ---------- retry backoff & progress ----------

func TestRetryBackoff(t *testing.T) {
	t.Parallel()
	got := []time.Duration{}
	for attempt := 1; attempt <= 9; attempt++ {
		got = append(got, retryBackoff(5*time.Second, attempt))
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("backoff = %v, want %v", got, want)
		}
	}
	if retryBackoff(0, 3) != 0 {
		t.Fatal("zero base must not wait")
	}
}

func TestUploadProgressIsLogged(t *testing.T) {
	t.Parallel()
	local := writeTempFile(t, 1000)
	factory := func(context.Context) (Uploader, error) {
		return &fakeUploader{upload: func(ctx context.Context, _ string, progress ProgressFunc) error {
			for i := 0; i < 10; i++ {
				time.Sleep(25 * time.Millisecond)
				progress(100)
			}
			return nil
		}}, nil
	}
	var logs bytes.Buffer
	err := uploadWithRetry(context.Background(), newLeveledLogger(&logs, "info"), factory, local, "/r/big.bin", 1, false,
		TransferOptions{ProgressInterval: 60 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "uploading /r/big.bin:") || !strings.Contains(logs.String(), "%)") {
		t.Fatalf("expected progress lines:\n%s", logs.String())
	}
}

// ---------- state file is valid JSON with version ----------

func TestStateFileHasVersion(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	cfg := config.Config{
		Global:  env.global("all", false),
		Storage: map[string]config.Storage{},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{env.writeSource("a", "a")}}},
	}
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(env.workDir, "state.json"))
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw["version"] != float64(currentStateVersion) {
		t.Fatalf("state = %s", data)
	}
}

// ---------- state written before config-relative paths ----------

// Earlier versions recorded archive paths as configured, so a relative
// output_dir left them relative to the working directory of that run.
// Without making them absolute, retention can no longer find old archives
// (they would stay forever) and pending files appear twice.
func TestRun_MakesRelativeStatePathsAbsolute(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for _, dir := range []string{env.outDir, filepath.Join(env.workDir, "pending", "docs")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(env.outDir, "docs_old.tar.gz")
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	relOld, _ := filepath.Rel(env.work, old)
	pending := filepath.Join(env.workDir, "pending", "docs", "docs_pending.tar.gz")
	if err := os.WriteFile(pending, []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	relPending, _ := filepath.Rel(env.work, pending)
	if err := NewStateStore(filepath.Join(env.workDir, "state.json")).Save(State{Version: 2, Tasks: map[string]TaskState{
		"docs": {RetainedArchives: []string{relOld}, LastArchivePath: relOld, PendingArchives: []string{relPending}},
	}}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Dir:     env.work, // the config file's directory; the test's working directory is elsewhere
		Global:  env.global("latest:1", false),
		Storage: map[string]config.Storage{},
		Tasks:   []config.Task{{Name: "docs", Sources: []string{env.writeSource("a", "a")}}},
	}
	if err := NewEngine(io.Discard, "error").Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("retention must find and delete the archive recorded with a relative path: %v", err)
	}
	state := env.state()
	if state.Version != currentStateVersion {
		t.Fatalf("state version %d", state.Version)
	}
	ts := state.Tasks["docs"]
	for _, p := range append(append([]string{ts.LastArchivePath}, ts.RetainedArchives...), ts.PendingArchives...) {
		if !filepath.IsAbs(p) {
			t.Fatalf("relative path left in the state: %q (%+v)", p, ts)
		}
	}
	seen := map[string]bool{}
	for _, p := range ts.PendingArchives {
		if seen[filepath.Base(p)] {
			t.Fatalf("pending archive listed twice: %v", ts.PendingArchives)
		}
		seen[filepath.Base(p)] = true
	}
}
