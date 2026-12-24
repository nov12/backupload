package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	filedriver "github.com/goftp/file-driver"
	ftpserver "github.com/goftp/server"

	"github.com/nov12/backupload/internal/config"
)

// ---------- helpers ----------

// syncServer is a WebDAV server that can refuse files and act on uploads.
type syncServer struct {
	*httptest.Server
	mu       sync.Mutex
	files    map[string]string
	puts     []string
	requests int
	// refuse, if set, decides which uploads fail.
	refuse func(path string) bool
	// onPut, if set, runs after the body was read.
	onPut func(path string)
}

func newSyncServer(t *testing.T) *syncServer {
	s := &syncServer{files: map[string]string{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests++
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			if s.onPut != nil {
				s.onPut(r.URL.Path)
			}
			s.puts = append(s.puts, r.URL.Path)
			if s.refuse != nil && s.refuse(r.URL.Path) {
				w.WriteHeader(http.StatusInsufficientStorage)
				return
			}
			s.files[r.URL.Path] = string(data)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// takePuts returns the paths uploaded (or tried) since the last call.
func (s *syncServer) takePuts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	puts := s.puts
	s.puts = nil
	return puts
}

func (s *syncServer) storage() config.Storage {
	return config.Storage{Type: "webdav", Endpoint: s.URL, Username: "user", Password: "pass", Retry: 1}
}

type syncEnv struct {
	*testEnv
	cfg config.Config
	log bytes.Buffer
}

// newSyncEnv has one sync task "photos" for the directory src/photos,
// uploading to /up/ in each storage.
func newSyncEnv(t *testing.T, storages map[string]config.Storage) *syncEnv {
	env := &syncEnv{testEnv: newTestEnv(t)}
	task := config.Task{Name: "photos", Mode: config.ModeSync, Sources: []string{filepath.Join(env.work, "src", "photos")}}
	names := make([]string, 0, len(storages))
	for name := range storages {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		task.Targets = append(task.Targets, config.TaskTarget{Storage: name, RemotePath: "/up/"})
	}
	env.cfg = config.Config{Global: env.global("none", false), Storage: storages, Tasks: []config.Task{task}}
	return env
}

func (e *syncEnv) run(options RunOptions) error {
	e.log.Reset()
	return NewEngine(&e.log, "debug").Run(context.Background(), e.cfg, options)
}

func (e *syncEnv) mustRun() {
	e.t.Helper()
	if err := e.run(RunOptions{}); err != nil {
		e.t.Fatalf("run: %v\n%s", err, &e.log)
	}
}

func (e *syncEnv) syncDir() string { return config.SyncDirFor(e.workDir, "photos") }

func (e *syncEnv) syncState() SyncState {
	e.t.Helper()
	state, err := LoadSyncState(e.syncDir())
	if err != nil {
		e.t.Fatal(err)
	}
	return state
}

// treeOf maps the files below dir (hidden ones too) to their content.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(data)
		return err
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return files
}

func expect(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
	}
}

// ---------- what is uploaded ----------

func TestSync_UploadsOnlyNewAndChangedFiles(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	a := env.writeSource("photos/a.jpg", "aaaa")
	env.writeSource("photos/2026/b #1 50%.jpg", "bbbb")

	env.mustRun()
	expect(t, "first run", server.files, map[string]string{"/up/photos/a.jpg": "aaaa", "/up/photos/2026/b #1 50%.jpg": "bbbb"})
	state := env.syncState()
	if state.LastResult != ResultSuccess || state.Files != 2 || state.Bytes != 8 || state.PendingFiles != 0 || state.LastRunAt.IsZero() || state.LastUploadAt.IsZero() {
		t.Fatalf("state: %+v", state)
	}

	server.takePuts()
	env.mustRun()
	expect(t, "nothing changed", server.takePuts(), []string(nil))
	if !strings.Contains(env.log.String(), "up to date, 2 file(s)") {
		t.Fatalf("log:\n%s", &env.log)
	}

	// Same size, new content: a size check would miss it.
	if err := os.WriteFile(a, []byte("AAAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Second)
	_ = os.Chtimes(a, future, future)
	env.mustRun()
	expect(t, "changed file", server.takePuts(), []string{"/up/photos/a.jpg"})
	expect(t, "new content", server.files["/up/photos/a.jpg"], "AAAA")

	// Touched only: read again, not uploaded again.
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(a, later, later)
	env.mustRun()
	expect(t, "touched file", server.takePuts(), []string(nil))

	// Deleted here, kept there; back again, not uploaded again.
	if err := os.Rename(a, filepath.Join(env.work, "a.jpg")); err != nil {
		t.Fatal(err)
	}
	env.mustRun()
	if _, kept := server.files["/up/photos/a.jpg"]; !kept || env.syncState().Files != 1 {
		t.Fatal("deleting a file must not delete its remote copy")
	}
	if err := os.Rename(filepath.Join(env.work, "a.jpg"), a); err != nil {
		t.Fatal(err)
	}
	env.mustRun()
	expect(t, "file that came back", server.takePuts(), []string(nil))

	if entries, _ := os.ReadDir(filepath.Join(env.workDir)); len(entries) != 1 || entries[0].Name() != "sync" {
		t.Fatalf("a run of sync tasks only must not touch the files of archive tasks: %v", entries)
	}
}

func TestSync_FullCheckFindsHiddenChanges(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	a := env.writeSource("photos/a.jpg", "aaaa")
	env.writeSource("photos/b.jpg", "bbbb")
	info, _ := os.Stat(a)
	env.mustRun()
	server.takePuts()

	_ = os.WriteFile(a, []byte("AAAA"), 0o600)
	_ = os.Chtimes(a, info.ModTime(), info.ModTime())
	env.mustRun()
	expect(t, "size and mtime are the same", server.takePuts(), []string(nil))

	env.cfg.Global.FullCheckInterval = &config.Duration{Duration: time.Nanosecond}
	env.mustRun()
	expect(t, "full check due", server.takePuts(), []string{"/up/photos/a.jpg"})
	if !strings.Contains(env.log.String(), "compared the content of 1 unchanged file(s)") {
		t.Fatalf("log:\n%s", &env.log)
	}
}

func TestSync_AnotherServerGetsEverything(t *testing.T) {
	t.Parallel()
	first, second := newSyncServer(t), newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": first.storage()})
	env.writeSource("photos/a.jpg", "a")
	env.mustRun()
	env.cfg.Storage["nas"] = second.storage()
	env.mustRun()
	expect(t, "same storage name, other server", second.takePuts(), []string{"/up/photos/a.jpg"})
}

func TestSync_DryRunChangesNothing(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	env.writeSource("photos/a.jpg", "a")
	if err := env.run(RunOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.log.String(), "photos/a.jpg (1 B, new) -> nas:/up/photos/a.jpg") || !strings.Contains(env.log.String(), "1 of 1 file(s) (1 B) would be uploaded") {
		t.Fatalf("log:\n%s", &env.log)
	}
	expect(t, "requests", server.requests, 0)
	expect(t, "files left", listFiles(t, env.syncDir()), []string{lockFileName})
}

// ---------- encryption ----------

func TestSync_EncryptsEveryFile(t *testing.T) {
	t.Parallel()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	env.writeSource("photos/a.jpg", "secret a")
	env.writeSource("photos/b.jpg", "secret b")
	env.mustRun() // not encrypted yet
	server.takePuts()

	task := &env.cfg.Tasks[0]
	task.Encrypt = boolPtr(true)
	task.EncryptionMethod = stringPtr("age")
	if err := env.run(RunOptions{}); err == nil || !strings.Contains(err.Error(), "no encryption key") {
		t.Fatalf("without a key nothing may be uploaded: %v", err)
	}
	expect(t, "uploads without a key", server.takePuts(), []string(nil))

	task.AgeRecipient = stringPtr(identity.Recipient().String())
	env.mustRun()
	expect(t, "encryption turned on", server.takePuts(), []string{"/up/photos/a.jpg.age", "/up/photos/b.jpg.age"})
	if !strings.Contains(env.log.String(), "2 file(s) are now encrypted on nas, but the unencrypted copies") {
		t.Fatalf("must point out the plain copies:\n%s", &env.log)
	}
	for name, want := range map[string]string{"a.jpg": "secret a", "b.jpg": "secret b"} {
		plain, err := age.Decrypt(strings.NewReader(server.files["/up/photos/"+name+".age"]), identity)
		if err != nil {
			t.Fatal(err)
		}
		if data, _ := io.ReadAll(plain); string(data) != want {
			t.Fatalf("%s decrypts to %q", name, data)
		}
	}
	env.mustRun()
	expect(t, "nothing changed", server.takePuts(), []string(nil))
	if strings.Contains(env.log.String(), "unencrypted copies") {
		t.Fatal("the warning is for the run that encrypts them")
	}
	if _, err := os.Stat(filepath.Join(env.syncDir(), "tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary files left behind: %v", err)
	}
}

// ---------- failures ----------

func TestSync_RetriesOnlyTheTargetThatFailed(t *testing.T) {
	t.Parallel()
	good, bad := newSyncServer(t), newSyncServer(t)
	bad.refuse = func(string) bool { return true }
	env := newSyncEnv(t, map[string]config.Storage{"a-bad": bad.storage(), "b-good": good.storage()})
	for _, name := range []string{"1", "2", "3", "4", "5", "6"} {
		env.writeSource("photos/"+name, name)
	}
	err := env.run(RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "6 file(s) are not on every target") || !strings.Contains(err.Error(), "gave up on a-bad after 3 failures") {
		t.Fatalf("run: %v", err)
	}
	expect(t, "good target", len(good.takePuts()), 6)
	if tried := len(bad.takePuts()); tried > 4 { // one extra for a possibly stale connection
		t.Fatalf("a target that is down must not be tried for every file, got %d", tried)
	}
	state := env.syncState()
	if state.LastResult != ResultFailed || state.PendingFiles != 6 || !state.LastRunAt.IsZero() {
		t.Fatalf("state: %+v", state)
	}

	bad.mu.Lock()
	bad.refuse = nil
	bad.mu.Unlock()
	env.writeSource("photos/7", "7")
	if err := env.run(RunOptions{PendingOnly: true}); err != nil {
		t.Fatal(err)
	}
	expect(t, "pending only", len(bad.takePuts()), 6)
	expect(t, "good target has them", good.takePuts(), []string(nil))
	expect(t, "pending files", env.syncState().PendingFiles, 0)
	env.mustRun()
	expect(t, "new file", append(good.takePuts(), bad.takePuts()...), []string{"/up/photos/7", "/up/photos/7"})
}

// Files the server refuses for their own sake must not starve the others,
// not even when enough of them come first to look like a dead server.
func TestSync_RefusedFilesDoNotBlockOthers(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	server.refuse = func(path string) bool { return strings.Contains(path, "bad") }
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	for _, name := range []string{"a-bad1", "a-bad2", "a-bad3", "a-bad4", "good1", "good2"} {
		env.writeSource("photos/"+name, name)
	}
	for i := 0; i < 3; i++ {
		if err := env.run(RunOptions{}); err == nil {
			t.Fatal("refused files must fail the task")
		}
	}
	expect(t, "uploaded", server.files, map[string]string{"/up/photos/good1": "good1", "/up/photos/good2": "good2"})
	expect(t, "pending", env.syncState().PendingFiles, 4)
}

// The remote copy of a file that changes during the upload may mix both
// versions, so it must be uploaded again.
func TestSync_FileChangingDuringUploadIsUploadedAgain(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	a := env.writeSource("photos/a.log", "one")
	server.onPut = func(string) {
		_ = os.WriteFile(a, []byte("one two"), 0o600)
		server.onPut = nil
	}
	env.mustRun()
	state := env.syncState()
	if state.PendingFiles != 1 || !state.LastRunAt.IsZero() || !strings.Contains(env.log.String(), "changed while it was read") {
		t.Fatalf("state %+v, log:\n%s", state, &env.log)
	}
	env.mustRun()
	expect(t, "final content", server.files["/up/photos/a.log"], "one two")
	expect(t, "pending", env.syncState().PendingFiles, 0)
}

func TestSync_InterruptedRunKeepsProgress(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	for _, name := range []string{"1", "2", "3"} {
		env.writeSource("photos/"+name, name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	server.onPut = func(path string) {
		if strings.HasSuffix(path, "/2") {
			cancel()
			time.Sleep(50 * time.Millisecond)
		}
	}
	err := NewEngine(&env.log, "debug").Run(ctx, env.cfg, RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("run: %v", err)
	}
	state := env.syncState()
	if state.LastResult != ResultInterrupted || state.PendingFiles != 2 {
		t.Fatalf("state: %+v", state)
	}
	server.onPut = nil
	server.takePuts()
	env.mustRun()
	expect(t, "second run", server.takePuts(), []string{"/up/photos/2", "/up/photos/3"})
}

// ---------- locks ----------

func TestSync_AndArchiveRunsDoNotBlockEachOther(t *testing.T) {
	t.Parallel()
	env := newSyncEnv(t, map[string]config.Storage{"box": {Type: "local", Root: filepath.Join(t.TempDir(), "box"), Retry: 1}})
	env.writeSource("photos/a.jpg", "a")
	env.cfg.Tasks = append(env.cfg.Tasks, config.Task{Name: "docs", Sources: []string{env.writeSource("docs/d.txt", "d")}, Targets: []config.TaskTarget{{Storage: "box", RemotePath: "/docs/"}}})
	box := env.cfg.Storage["box"].Root

	// A long archive run holds the run lock: the sync still works, and the
	// archive task still reports the conflict.
	if err := os.MkdirAll(env.workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := acquireRunLock(env.workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.run(RunOptions{Mode: config.ModeSync}); err != nil {
		t.Fatalf("sync during an archive run: %v", err)
	}
	expect(t, "synced", treeOf(t, filepath.Join(box, "up")), map[string]string{"photos/a.jpg": "a"})
	env.writeSource("photos/b.jpg", "b")
	if err := env.run(RunOptions{ContinueOnError: true}); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("run: %v", err)
	}
	expect(t, "synced although archives could not run", treeOf(t, filepath.Join(box, "up")), map[string]string{"photos/a.jpg": "a", "photos/b.jpg": "b"})
	held.Release()

	// A long sync: archives are still made, the busy sync is no error.
	held, err = acquireRunLock(env.syncDir())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if err := env.run(RunOptions{}); err != nil {
		t.Fatalf("run during a sync: %v", err)
	}
	if len(listFiles(t, filepath.Join(box, "docs"))) != 1 || !strings.Contains(env.log.String(), "1 task(s) succeeded, 1 skipped") {
		t.Fatalf("archive missing or skip not logged:\n%s", &env.log)
	}
	if running, _, _ := RunInProgress(env.syncDir()); !running {
		t.Fatal("status must see the sync")
	}
}

func TestSync_StartedAtTheSameTimeAsArchives(t *testing.T) {
	t.Parallel()
	env := newSyncEnv(t, map[string]config.Storage{"box": {Type: "local", Root: filepath.Join(t.TempDir(), "box"), Retry: 1}})
	env.cfg.Tasks = append(env.cfg.Tasks, config.Task{Name: "docs", Sources: []string{env.writeSource("docs/d.txt", "d")}, Targets: []config.TaskTarget{{Storage: "box", RemotePath: "/docs/"}}})
	for round := 0; round < 10; round++ {
		env.writeSource("photos/a.jpg", strings.Repeat("a", round+1))
		errs := make(chan error, 2)
		for _, options := range []RunOptions{{Mode: config.ModeSync}, {Mode: config.ModeArchive}} {
			go func() { errs <- NewEngine(io.Discard, "error").Run(context.Background(), env.cfg, options) }()
		}
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	if state := env.state().Tasks["docs"]; state.LastResult != ResultSuccess {
		t.Fatalf("docs: %+v", state)
	}
}

func TestRun_ModeWithoutTasksRunsNothing(t *testing.T) {
	t.Parallel()
	env := newSyncEnv(t, map[string]config.Storage{"nas": {Type: "local", Root: t.TempDir()}})
	env.cfg.Tasks[0].Enabled = boolPtr(false)
	for _, mode := range config.Modes {
		if err := env.run(RunOptions{Mode: mode}); err != nil || !strings.Contains(env.log.String(), "no enabled task has mode") {
			t.Fatalf("%s: %v\n%s", mode, err, &env.log)
		}
	}
}

// ---------- names and places ----------

func TestSync_NamesThatWouldLeaveTheTargetAreSkipped(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	env.writeSource("photos/ok.jpg", "ok")
	env.writeSource(`photos/..\..\..\backup\x`, "escape")
	env.writeSource("photos/x\r\nDELE y", "inject")
	env.mustRun()
	expect(t, "uploaded", server.files, map[string]string{"/up/photos/ok.jpg": "ok"})
	if strings.Count(env.log.String(), "SKIP_FILE task=photos") != 2 {
		t.Fatalf("skipped files must be logged:\n%s", &env.log)
	}
}

// File names need not be UTF-8 (GBK on older NAS); JSON strings must be.
func TestSync_NamesThatAreNotUTF8(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	gbk := "photos/\xd5\xd5\xc6\xac.jpg"
	if path := filepath.Join(env.work, "src", gbk); os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, []byte("x"), 0o600) != nil {
		t.Skip("the file system only takes UTF-8 names")
	}
	env.mustRun()
	expect(t, "uploaded", server.takePuts(), []string{"/up/" + gbk})
	env.mustRun()
	expect(t, "uploaded again", server.takePuts(), []string(nil))
}

// A target or work_dir inside the source would grow with every run.
func TestSync_DoesNotSyncItsOwnFiles(t *testing.T) {
	t.Parallel()
	env := newSyncEnv(t, nil)
	source := filepath.Join(env.work, "src", "photos")
	env.writeSource("photos/a.jpg", "a")
	env.cfg.Global.WorkDir = filepath.Join(source, "data")
	env.cfg.Storage = map[string]config.Storage{"usb": {Type: "local", Root: filepath.Join(source, "usb"), Retry: 1}}
	env.cfg.Tasks[0].Targets = []config.TaskTarget{{Storage: "usb", RemotePath: "/"}}
	for i := 0; i < 3; i++ {
		env.mustRun()
	}
	expect(t, "target", treeOf(t, filepath.Join(source, "usb")), map[string]string{"photos/a.jpg": "a"})
}

func TestSync_WarnsAboutLeftArchives(t *testing.T) {
	t.Parallel()
	env := newSyncEnv(t, map[string]config.Storage{"box": {Type: "local", Root: t.TempDir(), Retry: 1}})
	env.writeSource("photos/a.jpg", "a")
	pending := config.PendingDirFor(env.workDir, "photos")
	_ = os.MkdirAll(pending, 0o755)
	_ = os.WriteFile(filepath.Join(pending, "photos_1.tar.gz"), []byte("x"), 0o600)
	env.mustRun()
	if !strings.Contains(env.log.String(), "1 archive(s) from before") {
		t.Fatalf("log:\n%s", &env.log)
	}
}

// ---------- index ----------

func TestSyncIndex_SurvivesDamageAndStaysSmall(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	env.writeSource("photos/a.jpg", "a")
	env.writeSource("photos/b.jpg", "b")
	env.mustRun()
	server.takePuts()

	// The last line was cut off by a power failure.
	path := filepath.Join(env.syncDir(), syncIndexFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data[:len(data)-10], 0o600); err != nil {
		t.Fatal(err)
	}
	env.mustRun()
	expect(t, "uploaded again", len(server.takePuts()), 1)
	env.mustRun()
	expect(t, "repaired", server.takePuts(), []string(nil))

	index, err := openSyncIndex(env.syncDir())
	if err != nil || index.rewrite || len(index.files) != 2 {
		t.Fatalf("index: %+v, %v", index, err)
	}
	for i := 0; i < 3000; i++ {
		index.put("photos/a.jpg", &syncRecord{Size: int64(i), Hash: "h"})
	}
	if err := index.close(); err != nil {
		t.Fatal(err)
	}
	index, err = openSyncIndex(env.syncDir())
	if err != nil || index.lines != 2 || index.files["photos/a.jpg"].Size != 2999 {
		t.Fatalf("outdated lines must go: %d lines, %v", index.lines, err)
	}

	if err := os.WriteFile(path, []byte("{\"version\":99}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.run(RunOptions{}); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("an index from the future: %v", err)
	}
}

// Files of a disk that is not mounted for a while are not forgotten at once.
func TestSyncIndex_ForgetsFilesGoneForLong(t *testing.T) {
	t.Parallel()
	server := newSyncServer(t)
	env := newSyncEnv(t, map[string]config.Storage{"nas": server.storage()})
	env.writeSource("photos/a.jpg", "a")
	b := env.writeSource("photos/b.jpg", "b")
	env.mustRun()
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	env.mustRun()
	index, _ := openSyncIndex(env.syncDir())
	record := *index.files["photos/b.jpg"]
	if record.Gone == 0 {
		t.Fatal("must be marked as gone")
	}
	record.Gone = time.Now().Add(-goneAfter - time.Hour).Unix()
	index.put("photos/b.jpg", &record)
	if err := index.close(); err != nil {
		t.Fatal(err)
	}
	env.mustRun()
	index, _ = openSyncIndex(env.syncDir())
	if _, still := index.files["photos/b.jpg"]; still || len(index.files) != 1 {
		t.Fatalf("files: %v", index.files)
	}
}

// ---------- connections ----------

type countingUploader struct {
	Uploader
	dirs, closed int
	fail         bool
}

func (u *countingUploader) EnsureDir(context.Context, string) error { u.dirs++; return nil }
func (u *countingUploader) Upload(context.Context, string, string, ProgressFunc) error {
	if u.fail {
		return errors.New("connection reset")
	}
	return nil
}
func (u *countingUploader) Close() error { u.closed++; return nil }

func TestUploadSession_ReusesConnectionUntilItFails(t *testing.T) {
	t.Parallel()
	var opened []*countingUploader
	session := &uploadSession{open: func(context.Context) (Uploader, error) {
		opened = append(opened, &countingUploader{})
		return opened[len(opened)-1], nil
	}}
	file := writeTempFile(t, 10)
	upload := func(remote string) error {
		return uploadWithRetry(context.Background(), quietLogger(), session.uploader, file, remote, 1, false, TransferOptions{})
	}
	for _, remote := range []string{"/up/a/1", "/up/a/2", "/up/3"} {
		if err := upload(remote); err != nil {
			t.Fatal(err)
		}
	}
	if len(opened) != 1 || opened[0].closed != 0 || opened[0].dirs != 1 {
		t.Fatalf("one connection, and /up/a made once (with its parents): %d opened, %+v", len(opened), opened[0])
	}
	opened[0].fail = true
	if err := upload("/up/4"); err == nil || opened[0].closed != 1 {
		t.Fatalf("a failed connection must be closed: %v", err)
	}
	if err := upload("/up/5"); err != nil || len(opened) != 2 || opened[1].dirs != 1 {
		t.Fatalf("the next upload starts over: %v, %d opened", err, len(opened))
	}
	session.lastUsed = time.Now().Add(-time.Hour)
	if err := upload("/up/6"); err != nil || len(opened) != 3 || opened[1].closed != 1 {
		t.Fatalf("a connection idle for long is not trusted: %v, %d opened", err, len(opened))
	}
	session.reset()
	if opened[2].closed != 1 {
		t.Fatal("the last connection must be closed")
	}
}

func TestSync_FTP(t *testing.T) {
	t.Parallel()
	root, port := t.TempDir(), getFreePort(t)
	server := ftpserver.NewServer(&ftpserver.ServerOpts{
		Factory:  &filedriver.FileDriverFactory{RootPath: root, Perm: ftpserver.NewSimplePerm("user", "group")},
		Hostname: "127.0.0.1", Port: port, Auth: &ftpserver.SimpleAuth{Name: "user", Password: "pass"},
		Logger: &ftpserver.DiscardLogger{},
	})
	go func() { _ = server.ListenAndServe() }()
	defer server.Shutdown()
	waitForPort(t, port)

	env := newSyncEnv(t, map[string]config.Storage{"ftp": {Type: "ftp", Host: "127.0.0.1", Port: port, Username: "user", Password: "pass", Retry: 1}})
	want := map[string]string{}
	for _, name := range []string{"photos/a.txt", "photos/x/b.txt", "photos/x/y/c d.txt", "photos/照片.txt"} {
		env.writeSource(name, name)
		want["up/"+name] = name
	}
	env.mustRun()
	expect(t, "uploaded", treeOf(t, root), want)
	env.writeSource("photos/a.txt", "a longer text than before")
	want["up/photos/a.txt"] = "a longer text than before"
	env.mustRun()
	expect(t, "replaced", treeOf(t, root), want)
}
