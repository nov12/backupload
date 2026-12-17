package runner

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nov12/backupload/internal/config"

	filedriver "github.com/goftp/file-driver"
	ftpserver "github.com/goftp/server"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestWebDAVUploader_EnsureDirAndUpload(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	defer server.Close()

	uploader, err := newWebDAVUploader(config.Storage{
		Type:     "webdav",
		Endpoint: server.URL(),
		Username: "user",
		Password: "pass",
	}, testTransfer)
	if err != nil {
		t.Fatalf("new uploader: %v", err)
	}
	defer uploader.Close()

	tmpFile := filepath.Join(t.TempDir(), "artifact.bin")
	if err := os.WriteFile(tmpFile, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	ctx := context.Background()
	if err := uploader.EnsureDir(ctx, "/a/b/c"); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := uploader.Upload(ctx, tmpFile, "/a/b/c/file.bin", nil); err != nil {
		t.Fatalf("upload: %v", err)
	}

	remote, err := uploader.Stat(ctx, "/a/b/c/file.bin")
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !remote.Exists || remote.Size != int64(len("payload")) {
		t.Fatalf("expected uploaded file to exist")
	}
	if server.mkcolCalls < 3 {
		t.Fatalf("expected step-by-step MKCOL calls, got %d", server.mkcolCalls)
	}
}

func TestWebDAVUploader_EnsureDirWith404BeforeProbe(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	server.requirePropfindBeforeMkcol = true
	defer server.Close()

	uploader, err := newWebDAVUploader(config.Storage{
		Type:     "webdav",
		Endpoint: server.URL(),
		Username: "user",
		Password: "pass",
	}, testTransfer)
	if err != nil {
		t.Fatalf("new uploader: %v", err)
	}
	defer uploader.Close()

	ctx := context.Background()
	if err := uploader.EnsureDir(ctx, "/probe/a/b"); err != nil {
		t.Fatalf("ensure dir with 404+probe compatibility: %v", err)
	}

	if server.propfindCalls == 0 {
		t.Fatal("expected PROPFIND warm-up to be used")
	}
}

func TestFTPUploader_EnsureDirAndUpload(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	port := getFreePort(t)

	factory := &filedriver.FileDriverFactory{
		RootPath: rootDir,
		Perm:     ftpserver.NewSimplePerm("user", "group"),
	}
	ftp := ftpserver.NewServer(&ftpserver.ServerOpts{
		Factory:  factory,
		Hostname: "127.0.0.1",
		Port:     port,
		Auth:     &ftpserver.SimpleAuth{Name: "user", Password: "pass"},
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- ftp.ListenAndServe()
	}()
	defer ftp.Shutdown()

	waitForPort(t, port)

	uploader, err := newFTPUploader(context.Background(), config.Storage{
		Type:     "ftp",
		Host:     "127.0.0.1",
		Port:     port,
		Username: "user",
		Password: "pass",
	}, testTransfer)
	if err != nil {
		t.Fatalf("new uploader: %v", err)
	}
	defer uploader.Close()

	tmpFile := filepath.Join(t.TempDir(), "artifact.txt")
	if err := os.WriteFile(tmpFile, []byte("ftp-payload"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	ctx := context.Background()
	if err := uploader.EnsureDir(ctx, "/x/y/z"); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := uploader.Upload(ctx, tmpFile, "/x/y/z/file.txt", nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	remote, err := uploader.Stat(ctx, "/x/y/z/file.txt")
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !remote.Exists || remote.Size != int64(len("ftp-payload")) {
		t.Fatalf("expected file to exist on ftp")
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ftp server error: %v", err)
		}
	default:
	}
}

func TestS3Uploader_EnsureDirAndUpload(t *testing.T) {
	t.Parallel()

	backend := s3mem.New()
	fake := gofakes3.New(backend)
	ts := httptest.NewServer(fake.Server())
	defer ts.Close()

	endpoint := strings.TrimPrefix(ts.URL, "http://")
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4("ak", "sk", ""),
		Secure: false,
		Region: "us-east-1",
	})
	if err != nil {
		t.Fatalf("create minio client: %v", err)
	}

	ctx := context.Background()
	if err := client.MakeBucket(ctx, "demo-bucket", minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		t.Fatalf("make bucket: %v", err)
	}

	uploader, err := newS3Uploader(config.Storage{
		Type:      "s3",
		Endpoint:  ts.URL,
		Region:    "us-east-1",
		Bucket:    "demo-bucket",
		AccessKey: "ak",
		SecretKey: "sk",
	}, testTransfer)
	if err != nil {
		t.Fatalf("new uploader: %v", err)
	}
	defer uploader.Close()

	tmpFile := filepath.Join(t.TempDir(), "artifact.bin")
	if err := os.WriteFile(tmpFile, []byte("s3-payload"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	if err := uploader.EnsureDir(ctx, "/nested/dir/path"); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if err := uploader.Upload(ctx, tmpFile, "/nested/dir/path/file.bin", nil); err != nil {
		t.Fatalf("upload: %v", err)
	}
	remote, err := uploader.Stat(ctx, "/nested/dir/path/file.bin")
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !remote.Exists || remote.Size != int64(len("s3-payload")) {
		t.Fatalf("expected object to exist on s3")
	}

	// No "nested/", "nested/dir/"... directory marker objects.
	var keys []string
	for object := range client.ListObjects(ctx, "demo-bucket", minio.ListObjectsOptions{Recursive: true}) {
		keys = append(keys, object.Key)
	}
	if len(keys) != 1 || keys[0] != "nested/dir/path/file.bin" {
		t.Fatalf("expected only the uploaded object, got %v", keys)
	}
}

func TestFilesystemUploaders_LocalNFSSMB(t *testing.T) {
	t.Parallel()

	types := []string{"local", "nfs", "smb"}
	for _, storageType := range types {
		storageType := storageType
		t.Run(storageType, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			storageCfg := config.Storage{Type: storageType, RemotePath: root}
			var listener net.Listener
			var err error
			if storageType == "nfs" || storageType == "smb" {
				port := getFreePort(t)
				storageCfg.Host = "127.0.0.1"
				storageCfg.Port = port
				listener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					t.Fatalf("listen: %v", err)
				}
				defer listener.Close()
			}

			uploader, err := newUploader(context.Background(), storageCfg, testTransfer)
			if err != nil {
				t.Fatalf("new uploader: %v", err)
			}
			defer uploader.Close()

			src := filepath.Join(t.TempDir(), "artifact.txt")
			if err := os.WriteFile(src, []byte("filesystem-payload"), 0o600); err != nil {
				t.Fatalf("write source: %v", err)
			}

			ctx := context.Background()
			remoteDir := "/a/b/c" // a path inside the storage root
			if err := uploader.EnsureDir(ctx, remoteDir); err != nil {
				t.Fatalf("ensure dir: %v", err)
			}
			if err := uploader.Upload(ctx, src, remoteDir+"/file.txt", nil); err != nil {
				t.Fatalf("upload: %v", err)
			}

			remote, err := uploader.Stat(ctx, remoteDir+"/file.txt")
			if err != nil {
				t.Fatalf("stat: %v", err)
			}
			if !remote.Exists || remote.Size != int64(len("filesystem-payload")) {
				t.Fatalf("expected uploaded file to exist")
			}

			dst := filepath.Join(root, "a", "b", "c", "file.txt")
			data, err := os.ReadFile(dst)
			if err != nil {
				t.Fatalf("read destination: %v", err)
			}
			if string(data) != "filesystem-payload" {
				t.Fatalf("unexpected destination content: %q", string(data))
			}
		})
	}
}

func TestRunner_TaskIsolationAndPlainHashSkip(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	defer server.Close()

	work := t.TempDir()
	workDir := filepath.Join(work, "workdir")
	srcFile := filepath.Join(work, "src.txt")
	if err := os.WriteFile(srcFile, []byte("same-content"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	cfg := config.Config{
		Global: config.GlobalConfig{
			WorkDir:   workDir,
			StateFile: filepath.Join(workDir, "state.json"),
			BackupOptions: config.BackupOptions{
				Compress:              boolPtr(true),
				ArchiveFormat:         stringPtr("tar.gz"),
				CompressionLevel:      stringPtr("default"),
				OutputDir:             stringPtr(filepath.Join(work, "out")),
				FileNameTemplate:      stringPtr("{task}.{ext}"),
				DateFormat:            stringPtr("{y}{m}{d}"),
				TimeFormat:            stringPtr("{h}{m}{s}"),
				Encrypt:               boolPtr(true),
				EncryptionMethod:      stringPtr("openssl"),
				Password:              stringPtr("super-secret-password"),
				SkipUploadIfUnchanged: boolPtr(true),
				KeepArchiveMode:       stringPtr("latest"),
			},
		},
		Storage: map[string]config.Storage{
			"web": {
				Type:       "webdav",
				Endpoint:   server.URL(),
				Username:   "user",
				Password:   "pass",
				Retry:      1,
				RemotePath: "/backup/",
			},
		},
		Tasks: []config.Task{
			{
				Name:    "bad",
				Enabled: boolPtr(true),
				Sources: []string{filepath.Join(work, "missing.txt")},
				Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/backup/bad/"}},
			},
			{
				Name:    "good",
				Enabled: boolPtr(true),
				Sources: []string{srcFile},
				Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/backup/good/"}},
			},
		},
	}

	logBuf := &bytes.Buffer{}
	engine := NewEngine(logBuf, "debug")

	err := engine.Run(context.Background(), cfg, RunOptions{ContinueOnError: true})
	if err == nil {
		t.Fatalf("expected aggregated error because bad task should fail")
	}
	if !strings.Contains(err.Error(), "task bad failed") {
		t.Fatalf("expected bad task error, got %v", err)
	}
	if server.putCalls == 0 {
		t.Fatalf("expected good task upload to proceed despite bad task failure")
	}

	firstPutCount := server.putCalls
	err = engine.Run(context.Background(), cfg, RunOptions{ContinueOnError: true})
	if err == nil {
		t.Fatalf("expected bad task error on second run too")
	}
	if server.putCalls != firstPutCount {
		t.Fatalf("expected second run to skip unchanged good artifact upload")
	}

	// Verify temp plain artifacts are cleaned.
	tempEntries, _ := os.ReadDir(os.TempDir())
	for _, item := range tempEntries {
		if strings.HasPrefix(item.Name(), "plain-") {
			full := filepath.Join(os.TempDir(), item.Name())
			if stat, statErr := os.Stat(full); statErr == nil && time.Since(stat.ModTime()) < 2*time.Minute {
				t.Fatalf("found leaked temp artifact: %s", full)
			}
		}
	}
}

func TestRunner_RetryPendingArchivesWithoutRegeneration(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	server.failPutRemaining = 1
	defer server.Close()

	work := t.TempDir()
	srcFile := filepath.Join(work, "src.txt")
	if err := os.WriteFile(srcFile, []byte("retry-content"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	workDir := filepath.Join(work, "workdir")
	outputDir := filepath.Join(work, "out")
	cfg := config.Config{
		Global: config.GlobalConfig{
			WorkDir:   workDir,
			StateFile: filepath.Join(workDir, "state.json"),
			BackupOptions: config.BackupOptions{
				Compress:         boolPtr(true),
				ArchiveFormat:    stringPtr("tar.gz"),
				CompressionLevel: stringPtr("default"),
				OutputDir:        stringPtr(outputDir),
				// Use a deterministic template (no {rand}) so the second run generates the same
				// filename as the pending archive, triggering the filename-match skip.
				FileNameTemplate:      stringPtr("{task}.{ext}"),
				DateFormat:            stringPtr("{y}{m}{d}"),
				TimeFormat:            stringPtr("{h}{m}{s}"),
				Encrypt:               boolPtr(false),
				SkipUploadIfUnchanged: boolPtr(false),
				KeepArchiveMode:       stringPtr("latest:2"),
			},
		},
		Storage: map[string]config.Storage{
			"web": {
				Type:       "webdav",
				Endpoint:   server.URL(),
				Username:   "user",
				Password:   "pass",
				Retry:      1,
				RemotePath: "/backup/",
			},
		},
		Tasks: []config.Task{
			{
				Name:    "pending",
				Enabled: boolPtr(true),
				Sources: []string{srcFile},
				Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/backup/pending/"}},
			},
		},
	}

	engine := NewEngine(&bytes.Buffer{}, "debug")
	if err := engine.Run(context.Background(), cfg, RunOptions{}); err == nil {
		t.Fatal("expected first run upload failure")
	}

	// After failed upload, file should be in pending_dir (work_dir/pending),
	// not in output_dir yet.
	pendingDir := config.PendingDirFor(workDir, "pending")
	filesInPending, err := os.ReadDir(pendingDir)
	if err != nil {
		t.Fatalf("read pending dir: %v", err)
	}
	if len(filesInPending) != 1 {
		t.Fatalf("expected exactly one pending file after failed upload, got %d", len(filesInPending))
	}

	firstPutCalls := server.putCalls
	if firstPutCalls != 1 {
		t.Fatalf("expected one failed PUT call, got %d", firstPutCalls)
	}

	if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("expected pending upload retry to succeed, got %v", err)
	}

	// After successful upload, file should be moved to output_dir.
	filesAfterSecondRun, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("read output dir: %v", err)
	}
	// Second run must skip generation: the would-be filename matches the pending archive.
	// Output dir should have exactly one file (no new archive generated, only moved from pending).
	if len(filesAfterSecondRun) != 1 {
		t.Fatalf("expected one file in output_dir after successful upload, got %d", len(filesAfterSecondRun))
	}

	// Only the pending archive should be uploaded on the second run.
	if server.putCalls != firstPutCalls+1 {
		t.Fatalf("expected exactly one upload on second run (pending retry), putCalls=%d", server.putCalls)
	}
}

func TestRunner_UploadsAllHistoricalPendingArchives(t *testing.T) {
	t.Parallel()

	server := newMockWebDAVServer("user", "pass")
	defer server.Close()

	work := t.TempDir()
	workDir := filepath.Join(work, "workdir")
	outputDir := filepath.Join(work, "out")
	pendingDir := filepath.Join(workDir, "pending")

	if err := os.MkdirAll(pendingDir, 0o755); err != nil {
		t.Fatalf("mkdir pending dir: %v", err)
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		t.Fatalf("mkdir output dir: %v", err)
	}

	// Create historical pending archives in the pending_dir (simulating failed uploads from previous runs).
	// File names must start with taskname_ prefix to be discovered by scanTaskArchivesNewerThan.
	archiveA := filepath.Join(pendingDir, "pending_history-a.tar.gz")
	archiveB := filepath.Join(pendingDir, "pending_history-b.tar.gz")
	if err := os.WriteFile(archiveA, []byte("a"), 0o600); err != nil {
		t.Fatalf("write archive a: %v", err)
	}
	if err := os.WriteFile(archiveB, []byte("b"), 0o600); err != nil {
		t.Fatalf("write archive b: %v", err)
	}

	stateStore := NewStateStore(filepath.Join(workDir, "state.json"))
	if err := stateStore.Save(State{Tasks: map[string]TaskState{
		"pending": {
			PendingArchives: []string{archiveA, archiveB},
		},
	}}); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	srcFile := filepath.Join(work, "src.txt")
	if err := os.WriteFile(srcFile, []byte("ignored-when-pending"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	cfg := config.Config{
		Global: config.GlobalConfig{
			WorkDir:   workDir,
			StateFile: filepath.Join(workDir, "state.json"),
			BackupOptions: config.BackupOptions{
				Compress:              boolPtr(true),
				ArchiveFormat:         stringPtr("tar.gz"),
				CompressionLevel:      stringPtr("default"),
				OutputDir:             stringPtr(outputDir),
				FileNameTemplate:      stringPtr("{task}_{rand}.{ext}"),
				DateFormat:            stringPtr("{y}{m}{d}"),
				TimeFormat:            stringPtr("{h}{m}{s}"),
				Encrypt:               boolPtr(false),
				SkipUploadIfUnchanged: boolPtr(false),
				KeepArchiveMode:       stringPtr("all"),
			},
		},
		Storage: map[string]config.Storage{
			"web": {
				Type:       "webdav",
				Endpoint:   server.URL(),
				Username:   "user",
				Password:   "pass",
				Retry:      1,
				RemotePath: "/backup/",
			},
		},
		Tasks: []config.Task{
			{
				Name:    "pending",
				Enabled: boolPtr(true),
				Sources: []string{srcFile},
				Targets: []config.TaskTarget{{Storage: "web", RemotePath: "/backup/pending/"}},
			},
		},
	}

	engine := NewEngine(&bytes.Buffer{}, "debug")
	if err := engine.Run(context.Background(), cfg, RunOptions{}); err != nil {
		t.Fatalf("run with pending history: %v", err)
	}

	// The {rand} template ensures the would-be filename never matches the seeded pending archives,
	// so a new archive is generated and uploaded alongside both historical ones: 3 PUT calls total.
	if server.putCalls != 3 {
		t.Fatalf("expected new archive + 2 historical pending archives to be uploaded (3 total), got putCalls=%d", server.putCalls)
	}

	// After successful upload, all 3 archives should be moved from pending_dir to output_dir.
	filesInOutput, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatalf("read output dir: %v", err)
	}
	if len(filesInOutput) != 3 {
		t.Fatalf("expected 3 archives in output_dir after successful upload, got %d", len(filesInOutput))
	}
}

type mockWebDAVServer struct {
	url                        string
	server                     *httptest.Server
	username                   string
	password                   string
	mu                         sync.Mutex
	dirs                       map[string]struct{}
	files                      map[string][]byte
	mkcolCalls                 int
	putCalls                   int
	propfindCalls              int
	requirePropfindBeforeMkcol bool
	probedDirs                 map[string]struct{}
	failPutRemaining           int
}

func newMockWebDAVServer(username, password string) *mockWebDAVServer {
	m := &mockWebDAVServer{
		username:   username,
		password:   password,
		dirs:       map[string]struct{}{"/": {}},
		files:      map[string][]byte{},
		probedDirs: map[string]struct{}{},
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.authorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p := cleanRemotePath(r.URL.Path)
		if p == "." {
			p = "/"
		}

		m.mu.Lock()
		defer m.mu.Unlock()

		switch r.Method {
		case "MKCOL":
			m.mkcolCalls++
			if m.requirePropfindBeforeMkcol {
				if _, ok := m.probedDirs[p]; !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
			}
			if _, ok := m.dirs[p]; ok {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			m.dirs[p] = struct{}{}
			w.WriteHeader(http.StatusCreated)
		case "PROPFIND":
			m.propfindCalls++
			m.probedDirs[p] = struct{}{}
			if _, ok := m.dirs[p]; ok {
				w.WriteHeader(http.StatusMultiStatus)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			m.putCalls++
			if m.failPutRemaining > 0 {
				m.failPutRemaining--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data, _ := io.ReadAll(r.Body)
			m.files[p] = data
			w.WriteHeader(http.StatusCreated)
		case http.MethodHead:
			if data, ok := m.files[p]; ok {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	m.server = httptest.NewServer(handler)
	m.url = m.server.URL
	return m
}

func (m *mockWebDAVServer) URL() string {
	return m.url
}

func (m *mockWebDAVServer) Close() {
	m.server.Close()
}

func (m *mockWebDAVServer) authorized(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", m.username, m.password)))
	return auth == expected
}

func getFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitForPort(t *testing.T, port int) {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("port %d not ready", port)
}

func boolPtr(value bool) *bool {
	return &value
}

func stringPtr(value string) *string {
	return &value
}

// testTransfer mirrors the built-in defaults.
var testTransfer = TransferOptions{
	ConnectTimeout: config.DefaultConnectTimeout,
	UploadTimeout:  config.DefaultUploadTimeout,
	StallTimeout:   config.DefaultStallTimeout,
}
